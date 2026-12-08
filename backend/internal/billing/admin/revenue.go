// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ── Umsatz-Balken (Story 4.4) ────────────────────────────────────────────────

// revenueMonths ist die Länge des Umsatz-Diagramms: 12 Monate.
const revenueMonths = 12

const revenueW, revenueH = 560.0, 230.0

// revenueBar ist ein Balken im serverseitig erzeugten SVG, Koordinaten in
// viewBox-Einheiten (revenueW × revenueH).
type revenueBar struct {
	Label   string // „Dez"
	Title   string // „Dezember 2026: 1.234,00 €" — Tooltip und Screenreader
	Value   string
	Cents   int64
	X, W    float64
	Y, H    float64
	LabelX  float64
	Current bool // aktueller Monat: Wert steht sichtbar über dem Balken
}

type revenueChart struct {
	Bars  []revenueBar
	Total string
	Empty bool
	W, H  float64
	Base  float64 // y der Grundlinie
}

// loadRevenue summiert bezahlte Rechnungen je Monat des Zahlungseingangs (Berlin),
// netto. Nur status = 'paid' — eine stornierte Rechnung ist kein Umsatz, auch wenn
// sie vorher bezahlt war. Freilizenzen buchen 0 € und ändern nichts.
func loadRevenue(ctx context.Context, db *pgxpool.Pool, now time.Time) (map[string]int64, error) {
	now = now.In(berlin)
	from := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, berlin).AddDate(0, -(revenueMonths - 1), 0)
	rows, err := db.Query(ctx, `
		SELECT to_char(paid_at AT TIME ZONE 'Europe/Berlin', 'YYYY-MM'), sum(net_amount_cents)::bigint
		  FROM billing_invoices
		 WHERE status = 'paid' AND paid_at IS NOT NULL AND paid_at >= $1
		 GROUP BY 1`, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var month string
		var cents int64
		if err := rows.Scan(&month, &cents); err != nil {
			return nil, err
		}
		out[month] = cents
	}
	return out, rows.Err()
}

// buildRevenue legt die Balken für die letzten 12 Monate an, ältester links. Ein
// Monat ohne Umsatz bleibt als leerer Platz stehen — eine Lücke ist auch eine
// Aussage. Kein Umsatz im ganzen Zeitraum: Empty, und die Seite sagt das ehrlich.
func buildRevenue(sums map[string]int64, now time.Time) revenueChart {
	now = now.In(berlin)
	short := [...]string{"Jan", "Feb", "Mär", "Apr", "Mai", "Jun", "Jul", "Aug", "Sep", "Okt", "Nov", "Dez"}
	long := [...]string{"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli",
		"August", "September", "Oktober", "November", "Dezember"}

	ch := revenueChart{W: revenueW, H: revenueH, Base: revenueH - 26}
	const top = 26.0 // Platz für den Wert über dem höchsten Balken
	var maxCents, total int64
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, berlin).AddDate(0, -(revenueMonths - 1), 0)
	months := make([]time.Time, revenueMonths)
	for i := range months {
		months[i] = start.AddDate(0, i, 0)
		c := sums[months[i].Format("2006-01")]
		total += c
		if c > maxCents {
			maxCents = c
		}
	}
	ch.Total, ch.Empty = eur(total), total == 0

	slot := revenueW / revenueMonths
	barW := slot * 0.58
	for i, m := range months {
		c := sums[m.Format("2006-01")]
		b := revenueBar{
			Label: short[m.Month()-1], Cents: c, Value: eur(c),
			Title:   fmt.Sprintf("%s %d: %s", long[m.Month()-1], m.Year(), eur(c)),
			X:       float64(i)*slot + (slot-barW)/2,
			W:       barW,
			LabelX:  float64(i)*slot + slot/2,
			Current: i == revenueMonths-1,
		}
		if maxCents > 0 && c > 0 {
			b.H = (ch.Base - top) * float64(c) / float64(maxCents)
			if b.H < 3 {
				b.H = 3 // ein kleiner Betrag soll sichtbar bleiben, nicht wie null aussehen
			}
		}
		b.Y = ch.Base - b.H
		ch.Bars = append(ch.Bars, b)
	}
	return ch
}

// actionCard ist eine Handlungskarte unter den Kacheln (Story 4.4): die wartende
// Zahl als Text und rot; null = „Nichts offen" in Grün, statt zu verschwinden.
type actionCard struct {
	Count  int
	Noun   string // „Anfrage" / „Anfragen"
	Rest   string // „warten auf Freigabe"
	Href   string
	Icon   string
	Linked string // Linktext
}

func buildActionCards(n tileCounts) []actionCard {
	plural := func(n int, one, many string) string {
		if n == 1 {
			return one
		}
		return many
	}
	cards := []actionCard{
		{Count: n.PendingRequests, Noun: plural(n.PendingRequests, "Anfrage", "Anfragen"),
			Rest: plural(n.PendingRequests, "wartet auf Freigabe", "warten auf Freigabe"),
			Href: "/customers?stage=lead", Icon: "inbox", Linked: "Zu den Leads"},
		{Count: n.OverdueInvoices, Noun: plural(n.OverdueInvoices, "Rechnung", "Rechnungen"),
			Rest: "überfällig (älter als 14 Tage)",
			Href: "/invoices", Icon: "receipt", Linked: "Zu den Rechnungen"},
		{Count: n.DueFollowups, Noun: plural(n.DueFollowups, "Wiedervorlage", "Wiedervorlagen"),
			Rest: "heute fällig oder überfällig",
			Href: "/followups", Icon: "calendar-clock", Linked: "Zu den Wiedervorlagen"},
	}
	// Löschkonzept (Story 7.4): Leads ohne Kontakt seit 12 Monaten. Die Karte gibt es
	// nur, wenn es etwas zu prüfen gibt — gelöscht wird nie automatisch.
	if n.StaleLeads > 0 {
		cards = append(cards, actionCard{Count: n.StaleLeads,
			Noun: plural(n.StaleLeads, "Lead", "Leads"),
			Rest: "seit 12 Monaten ohne Kontakt — Löschen prüfen",
			Href: "/customers?stage=lead&pruefen=1", Icon: "trash-2", Linked: "Zu den Leads ohne Kontakt"})
	}
	return cards
}
