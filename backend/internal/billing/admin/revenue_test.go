// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"bytes"
	"context"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestBuildRevenue(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, berlin)
	ch := buildRevenue(map[string]int64{"2026-12": 59800, "2026-06": 29900, "2025-12": 99999}, now)
	if len(ch.Bars) != 12 {
		t.Fatalf("%d Balken, erwartet 12", len(ch.Bars))
	}
	first, last := ch.Bars[0], ch.Bars[11]
	if first.Label != "Jan" || last.Label != "Dez" || !last.Current || first.Current {
		t.Errorf("Monate: erster %s, letzter %s (aktuell %v)", first.Label, last.Label, last.Current)
	}
	// Dezember 2025 liegt außerhalb der 12 Monate und zählt nicht.
	if ch.Total != eur(59800+29900) {
		t.Errorf("Summe %s, erwartet %s", ch.Total, eur(59800+29900))
	}
	jun := ch.Bars[5]
	if jun.Label != "Jun" || last.H <= 0 || jun.H*2 < last.H-0.01 || jun.H*2 > last.H+0.01 {
		t.Errorf("Höhen nicht proportional: Jun %.1f, Dez %.1f", jun.H, last.H)
	}
	if ch.Bars[1].H != 0 || ch.Bars[1].Y != ch.Base {
		t.Error("ein Monat ohne Umsatz hat einen Balken")
	}
	if !strings.Contains(last.Title, "Dezember 2026") || !strings.Contains(last.Title, "598,00") {
		t.Errorf("Tooltip %q", last.Title)
	}
	if !buildRevenue(nil, now).Empty || ch.Empty {
		t.Error("Empty stimmt nicht")
	}
}

// TestDashboardChartAndCards: Diagramm als Inline-SVG mit Tooltip, ehrlicher leerer
// Zustand, Handlungskarten mit Zahl als Text oder „Nichts offen".
func TestDashboardChartAndCards(t *testing.T) {
	r, err := NewRenderer()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	render := func(d dashboardData) string {
		var buf bytes.Buffer
		if err := r.Render(&buf, "dashboard.html", d, nil); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	full := render(dashboardData{
		Revenue: buildRevenue(map[string]int64{now.In(berlin).Format("2006-01"): 29900}, now),
		Cards:   buildActionCards(tileCounts{PendingRequests: 3, OverdueInvoices: 0}),
	})
	for _, want := range []string{`<svg class="bars"`, "<title>", "<rect", `fill="url(#bar-grad)"`,
		`<b class="wait">3 Anfragen</b> warten auf Freigabe`, `<b class="none">Nichts offen</b> — keine Rechnungen`} {
		if !strings.Contains(full, want) {
			t.Errorf("Übersicht enthält %q nicht", want)
		}
	}
	empty := render(dashboardData{Revenue: buildRevenue(nil, now), Cards: buildActionCards(tileCounts{})})
	if !strings.Contains(empty, "Noch keine bezahlten Rechnungen") || strings.Contains(empty, `<svg class="bars"`) {
		t.Error("ohne Umsatz kein ehrlicher leerer Zustand")
	}
}

// TestLicenceValidityExplainsTheStatus fängt den Widerspruch aus der Abnahme:
// „abgelaufen" neben „gültig bis" in der Zukunft. Der Status folgt aus dem bezahlten
// Anspruch (Periode + Karenz), nicht aus dem Ablaufdatum des Schlüssels — also muss
// genau dieses Datum neben dem Status stehen, auf allen drei Seiten.
func TestLicenceValidityExplainsTheStatus(t *testing.T) {
	r, err := NewRenderer()
	if err != nil {
		t.Fatal(err)
	}
	lic := licenceRow{ID: "88888888-8888-8888-8888-888888888888", SubID: "s", OrgName: "Nordlicht",
		Status: "abgelaufen", Expires: "28.12.2026", PaidThrough: "05.11.2026", KeyShort: "vakt…"}
	never := lic
	never.PaidThrough, never.OrgName = "", "Nie bezahlt"
	pages := map[string]any{
		"licences.html":     licencesData{Licences: []licenceRow{lic, never}},
		"customer.html":     customerDetail{Customer: sampleCustomer(), Licences: []licenceRow{lic, never}},
		"subscription.html": subDetail{Sub: subRow{ID: "s", Company: "Nordlicht", Plan: "pro/year", Quantity: 1, Status: "bezahlt"}, Licences: []licenceRow{lic, never}},
	}
	for name, data := range pages {
		var buf bytes.Buffer
		if err := r.Render(&buf, name, data, nil); err != nil {
			t.Fatal(err)
		}
		html := buf.String()
		for _, want := range []string{">abgelaufen</span>", "Anspruch bis 05.11.2026", "Schlüssel bis 28.12.2026", "(nichts bezahlt)"} {
			if !strings.Contains(html, want) {
				t.Errorf("%s: %q fehlt", name, want)
			}
		}
	}
}

// TestCustomersDB_LapsedLicenceShowsPaidThrough: Abo „bezahlt", Schlüssel läuft noch,
// aber keine bezahlte Rechnung -> Status abgelaufen, und die Seite sagt warum.
func TestCustomersDB_LapsedLicenceShowsPaidThrough(t *testing.T) {
	f := panelDB(t)
	cleanupCustomers(t, f, "zzz-panel@example.invalid")
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `DELETE FROM billing_invoices WHERE subscription_id = $1::uuid`, f.subID); err != nil {
		t.Fatal(err)
	}
	id := f.customerOf(t, f.subID)
	html := f.get(t, "/customers/"+id)
	for _, want := range []string{">abgelaufen</span>", "(nichts bezahlt)", "Schlüssel bis "} {
		if !strings.Contains(html, want) {
			t.Errorf("Kundenseite: %q fehlt", want)
		}
	}
	// Mit bezahlter Periode: bezahlt, und das Anspruchsdatum steht daneben.
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO billing_invoices (subscription_id, lexware_invoice_id, period_start, period_end,
		                              net_amount_cents, gross_amount_cents, status, created_at, paid_at)
		VALUES ($1::uuid, 'ZZZ-PANEL-PAID2', CURRENT_DATE, CURRENT_DATE + 365, 299000, 299000, 'paid', NOW(), NOW())`,
		f.subID); err != nil {
		t.Fatal(err)
	}
	html = f.get(t, "/customers/"+id)
	if !strings.Contains(html, ">bezahlt</span>") || strings.Contains(html, "(nichts bezahlt)") {
		t.Error("mit bezahlter Periode stimmt Status oder Anspruch nicht")
	}
	if strings.Contains(html, "Anspruch bis —") {
		t.Error("das Anspruchsdatum fehlt trotz bezahlter Periode")
	}
}

// TestCustomersDB_RevenueIgnoresVoided (Story Slice 3 AK 3, hier vorgezogen): Eine
// stornierte Rechnung zählt nicht zum Umsatz, eine bezahlte schon. Gebucht wird in
// einen Monat vor zehn Monaten — dort schreibt kein anderes Test-Paket hin, die
// Differenz ist also eindeutig.
func TestCustomersDB_RevenueIgnoresVoided(t *testing.T) {
	f := panelDB(t)
	ctx := context.Background()
	now := time.Now().In(berlin)
	at := time.Date(now.Year(), now.Month(), 15, 12, 0, 0, 0, berlin).AddDate(0, -10, 0)
	month := at.Format("2006-01")
	sum := func() int64 {
		m, err := loadRevenue(ctx, f.pool, now)
		if err != nil {
			t.Fatal(err)
		}
		return m[month]
	}
	insert := func(status string, cents int64) {
		if _, err := f.pool.Exec(ctx, `
			INSERT INTO billing_invoices (subscription_id, lexware_invoice_id, period_start, period_end,
			                              net_amount_cents, gross_amount_cents, status, created_at, paid_at)
			VALUES ($1::uuid, $2, CURRENT_DATE, CURRENT_DATE + 30, $3, $3, $4, $5, $5)`,
			f.subID, "ZZZ-REV-"+status+"-"+randTag(t), cents, status, at); err != nil {
			t.Fatal(err)
		}
	}
	before := sum()
	insert("voided", 777700)
	if got := sum(); got != before {
		t.Errorf("eine stornierte Rechnung ändert den Umsatz: %d -> %d", before, got)
	}
	insert("paid", 12300)
	if got := sum(); got != before+12300 {
		t.Errorf("Umsatz %d, erwartet %d", got, before+12300)
	}
	if strings.Contains(f.get(t, "/?zeitraum="+url.QueryEscape("monat")), "Noch keine bezahlten Rechnungen") {
		t.Error("die Übersicht meldet keinen Umsatz, obwohl eine bezahlte Rechnung im Zeitraum liegt")
	}
}
