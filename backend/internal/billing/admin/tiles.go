// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"context"
	"fmt"
	"time"
	_ "time/tzdata" // Das Image hat keine Zeitzonendatenbank; ohne sie wäre „heute" UTC.

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/matharnica/vakt/internal/billing/lexware"
)

// Kennzahl-Kacheln der Übersicht (Story 4.4). Alle Zahlen aus der eigenen
// Datenbank — keine Kachel ruft Lexware (Ladezeit, Rate-Limit).

var berlin = func() *time.Location {
	if l, err := time.LoadLocation("Europe/Berlin"); err == nil {
		return l
	}
	return time.UTC
}()

// period ist die Zeitraum-Auswahl der Übersicht (GET ?zeitraum=). Sie wirkt auf die
// Kachel „Neue Anfragen"; die anderen drei sind Stichtagszahlen.
type period struct {
	Key, Label, Compare string
	From, To            time.Time // [From, To)
	PrevFrom, PrevTo    time.Time
}

var periodKeys = []struct{ Key, Label string }{
	{"monat", "Dieser Monat"}, {"vormonat", "Letzter Monat"}, {"12m", "12 Monate"},
}

func periodFor(key string, now time.Time) period {
	now = now.In(berlin)
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, berlin)
	switch key {
	case "vormonat":
		from := month.AddDate(0, -1, 0)
		return period{Key: key, Label: "Letzter Monat", Compare: "ggü. dem Monat davor",
			From: from, To: month, PrevFrom: from.AddDate(0, -1, 0), PrevTo: from}
	case "12m":
		from := month.AddDate(-1, 1, 0)
		return period{Key: key, Label: "12 Monate", Compare: "ggü. den 12 Monaten davor",
			From: from, To: now, PrevFrom: from.AddDate(-1, 0, 0), PrevTo: from}
	default:
		return period{Key: "monat", Label: "Dieser Monat", Compare: "ggü. Vormonat",
			From: month, To: now, PrevFrom: month.AddDate(0, -1, 0), PrevTo: month}
	}
}

// trend ist das Badge einer Kachel: Pfeil UND Text, nie nur Farbe. Die Farbe folgt
// der Bedeutung, nicht der Richtung — bei offenen Rechnungen ist weniger gut.
type trend struct {
	Dir  string // up | down | flat
	Text string // „+12 %", „−3", „unverändert"
	Tone string // ok | bad | neutral
}

func makeTrend(cur, prev int64, goodWhenUp bool, money bool) trend {
	switch {
	case cur == prev:
		return trend{Dir: "flat", Text: "unverändert", Tone: "neutral"}
	case prev == 0:
		// Kein Prozentwert gegen null — „+∞ %" sagt nichts.
		t := trend{Dir: "up", Text: "neu"}
		t.Tone = toneFor(true, goodWhenUp)
		return t
	}
	up := cur > prev
	t := trend{Dir: "down", Tone: toneFor(up, goodWhenUp)}
	if up {
		t.Dir = "up"
	}
	if money {
		pct := (cur - prev) * 100 / prev
		t.Text = fmt.Sprintf("%+d %%", pct)
	} else {
		t.Text = fmt.Sprintf("%+d", cur-prev)
	}
	// Echtes Minuszeichen statt Bindestrich — liest sich als Zahl.
	if t.Text[0] == '-' {
		t.Text = "−" + t.Text[1:]
	}
	return t
}

func toneFor(up, goodWhenUp bool) string {
	if up == goodWhenUp {
		return "ok"
	}
	return "bad"
}

type tile struct {
	Label   string
	Value   string
	Detail  string // kleine Zeile unter der Zahl
	Compare string // „ggü. Vormonat"
	Trend   trend
	Href    string
	Icon    string
	Hero    bool // die hervorgehobene Kachel (MRR)
}

// tileCounts sind die Rohzahlen hinter den Kacheln — getrennt vom Formatieren, damit
// der DB-Test sie gegen eine SQL-Gegenprobe halten kann.
type tileCounts struct {
	MRRCents, PrevMRRCents int64

	OpenInvoices, OpenAtMonthStart, OverdueInvoices int
	OpenCents                                       int64

	ExpiringLicences, PrevExpiringLicences int

	NewRequests, PrevNewRequests, PendingRequests int

	// Slice 3: fällige Wiedervorlagen und Leads unter „Löschen prüfen".
	DueFollowups, StaleLeads int
}

// mrrFact ist, was es braucht, um den MRR zu einem vergangenen Stichtag
// zurückzurechnen. Der MRR wird nicht historisiert (Story 4.4) — deshalb ist der
// Vormonatswert eine Abschätzung aus paid_at/cancelled_at und wird so beschriftet.
type mrrFact struct {
	Product, Interval string
	Quantity          int
	Discount          int
	IsFree            bool
	PaidAt            *time.Time
	CancelledAt       *time.Time
}

// mrrAt rechnet den MRR zum Zeitpunkt at: Abos, die vorher bezahlt und bis dahin
// nicht gekündigt waren, nach Rabatt, Jahrespläne auf den Monat. Freilizenzen
// zählen nicht. Grenze: Sperren und Stornos von damals kennt die Rechnung nicht.
func mrrAt(facts []mrrFact, at time.Time) int64 {
	var sum int64
	for _, f := range facts {
		if f.IsFree || f.PaidAt == nil || !f.PaidAt.Before(at) {
			continue
		}
		if f.CancelledAt != nil && f.CancelledAt.Before(at) {
			continue
		}
		p, err := lexware.PlanFor(f.Product, f.Interval)
		if err != nil {
			continue
		}
		ch, err := p.Charge(f.Quantity, f.Discount)
		if err != nil {
			continue
		}
		cents := ch.NetCents
		if f.Interval == "year" {
			cents /= 12
		}
		sum += cents
	}
	return sum
}

// loadTileCounts liest alles außer dem aktuellen MRR (der kommt aus loadSubs — eine
// Wahrheit für Übersicht und Abo-Liste).
func loadTileCounts(ctx context.Context, db *pgxpool.Pool, p period, now time.Time) (tileCounts, error) {
	var n tileCounts
	month := periodFor("monat", now).From
	err := db.QueryRow(ctx, `
		SELECT
		  (SELECT count(*) FROM billing_invoices WHERE status = 'open'),
		  (SELECT COALESCE(sum(net_amount_cents), 0) FROM billing_invoices WHERE status = 'open'),
		  (SELECT count(*) FROM billing_invoices
		    WHERE status = 'open' AND created_at < $1::timestamptz - INTERVAL '14 days'),
		  -- Offen zu Monatsbeginn: damals schon angelegt und entweder noch offen oder
		  -- erst danach bezahlt. Stornos kennen kein Datum und fallen heraus.
		  (SELECT count(*) FROM billing_invoices
		    WHERE created_at < $2
		      AND (status = 'open' OR (status = 'paid' AND paid_at >= $2))),
		  (SELECT count(*) FROM billing_licenses
		    WHERE revoked_at IS NULL
		      AND expires_at BETWEEN $1::timestamptz AND $1::timestamptz + INTERVAL '30 days'),
		  -- Dieselbe Abfrage, um 30 Tage verschoben.
		  (SELECT count(*) FROM billing_licenses
		    WHERE (revoked_at IS NULL OR revoked_at > $1::timestamptz - INTERVAL '30 days')
		      AND expires_at BETWEEN $1::timestamptz - INTERVAL '30 days' AND $1::timestamptz),
		  (SELECT count(*) FROM billing_quote_requests WHERE created_at >= $3 AND created_at < $4),
		  (SELECT count(*) FROM billing_quote_requests WHERE created_at >= $5 AND created_at < $6),
		  (SELECT count(*) FROM billing_quote_requests WHERE status = 'requested'),
		  (SELECT count(*) FROM billing_followups WHERE done_at IS NULL AND due_on <= $7::date),
		  (SELECT count(*) FROM billing_customers c WHERE `+staleLeadSQL+`)`,
		now, month, p.From, p.To, p.PrevFrom, p.PrevTo, today(now)).
		Scan(&n.OpenInvoices, &n.OpenCents, &n.OverdueInvoices, &n.OpenAtMonthStart,
			&n.ExpiringLicences, &n.PrevExpiringLicences,
			&n.NewRequests, &n.PrevNewRequests, &n.PendingRequests,
			&n.DueFollowups, &n.StaleLeads)
	if err != nil {
		return n, err
	}

	rows, err := db.Query(ctx, `
		SELECT product, interval, quantity, discount_percent, is_free, paid_at, cancelled_at
		  FROM billing_quote_requests WHERE paid_at IS NOT NULL`)
	if err != nil {
		return n, err
	}
	defer rows.Close()
	var facts []mrrFact
	for rows.Next() {
		var f mrrFact
		if err := rows.Scan(&f.Product, &f.Interval, &f.Quantity, &f.Discount, &f.IsFree,
			&f.PaidAt, &f.CancelledAt); err != nil {
			return n, err
		}
		facts = append(facts, f)
	}
	n.PrevMRRCents = mrrAt(facts, month)
	return n, rows.Err()
}

// buildTiles formatiert die vier Kacheln. Jede ist ein Link auf die passende Liste.
func buildTiles(n tileCounts, p period) []tile {
	return []tile{
		{
			Label: "MRR", Value: eur(n.MRRCents), Hero: true, Icon: "trending-up", Href: "/subscriptions",
			Detail:  "Jahrespläne auf den Monat umgerechnet",
			Compare: "ggü. Vormonat (geschätzt)",
			Trend:   makeTrend(n.MRRCents, n.PrevMRRCents, true, true),
		},
		{
			Label: "Offene Rechnungen", Value: fmt.Sprint(n.OpenInvoices), Icon: "receipt", Href: "/invoices",
			Detail:  fmt.Sprintf("%s · davon %d überfällig", eur(n.OpenCents), n.OverdueInvoices),
			Compare: "ggü. Monatsanfang",
			Trend:   makeTrend(int64(n.OpenInvoices), int64(n.OpenAtMonthStart), false, false),
		},
		{
			Label: "Lizenzen laufen aus", Value: fmt.Sprint(n.ExpiringLicences), Icon: "key-round", Href: "/licences",
			Detail:  "in den nächsten 30 Tagen, nicht gesperrt",
			Compare: "ggü. den 30 Tagen davor",
			Trend:   makeTrend(int64(n.ExpiringLicences), int64(n.PrevExpiringLicences), false, false),
		},
		{
			Label: "Neue Anfragen", Value: fmt.Sprint(n.NewRequests), Icon: "inbox", Href: "/customers?stage=lead",
			Detail:  fmt.Sprintf("%s · %d warten auf Freigabe", p.Label, n.PendingRequests),
			Compare: p.Compare,
			Trend:   makeTrend(int64(n.NewRequests), int64(n.PrevNewRequests), true, false),
		},
	}
}

// greeting: „Guten Morgen, Stefan" und „Montag, 8. Dezember" — deutsch von Hand,
// ohne Locale-Paket.
func greeting(name string, now time.Time) (hello, date string) {
	now = now.In(berlin)
	switch h := now.Hour(); {
	case h < 11:
		hello = "Guten Morgen"
	case h < 18:
		hello = "Guten Tag"
	default:
		hello = "Guten Abend"
	}
	if name != "" {
		hello += ", " + name
	}
	days := [...]string{"Sonntag", "Montag", "Dienstag", "Mittwoch", "Donnerstag", "Freitag", "Samstag"}
	months := [...]string{"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli",
		"August", "September", "Oktober", "November", "Dezember"}
	date = fmt.Sprintf("%s, %d. %s", days[now.Weekday()], now.Day(), months[now.Month()-1])
	return hello, date
}
