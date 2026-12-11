// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"bytes"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestInlineJavaScriptParses kompiliert jedes onsubmit/onclick und jedes <script>
// aller gerenderten Panel-Seiten mit Node.
//
// Warum: Ein echter Zeilenumbruch in confirm('…') ist ein SyntaxError. Der Browser
// führt den Handler dann gar nicht aus — und schickt das Formular OHNE Rückfrage ab.
// „Sperren" und „Kündigen" waren so ein Klick ohne Bestätigung. html/template merkt
// davon nichts, kein Go-Test sieht es; nur ein JS-Parser.
//
// Was er NICHT prüft: Laufzeitfehler (undefinierte Namen, falsche DOM-IDs) — nur,
// ob der Code sich übersetzen lässt. Ohne Node wird übersprungen (lokal ohne Node;
// die GitHub-Runner haben Node vorinstalliert).
func TestInlineJavaScriptParses(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node nicht gefunden — JS-Syntaxprüfung übersprungen")
	}
	r, err := NewRenderer()
	if err != nil {
		t.Fatal(err)
	}

	// Ein Name mit Apostroph und Anführungszeichen: Er landet in confirm('…') und muss
	// dort escaped ankommen, sonst bricht er den String genauso wie ein Zeilenumbruch.
	company := `O'Brien "Test" GmbH`
	lic := licenceRow{ID: "33333333-3333-3333-3333-333333333333", OrgName: company, Status: "bezahlt", KeyShort: "vakt…", Expires: "01.01.2027"}
	paid := subRow{ID: "p", Company: company, Email: "a@example.test", Plan: "pro/year", Quantity: 3, SeatsUsed: 1,
		Status: "bezahlt", State: "gesperrt", Tone: "bad", Live: true, LiveKeys: 2, NextInvoice: "01.01.2027"}
	free := paid
	free.IsFree, free.ID = true, "f"
	asked := subRow{ID: "a", Company: company, Plan: "pro/year", Quantity: 1, Status: "angefragt", State: "angefragt", Tone: "neutral"}
	deletable := free
	deletable.ID, deletable.Deletable, deletable.LiveKeys, deletable.Keys, deletable.Cancelled = "d", true, 0, 1, true
	revoked := lic
	revoked.Revoked, revoked.Deletable = true, true
	inv := []invoiceRow{
		{SubID: "p", Company: company, LexwareID: "o", Amount: "1,00 €"},
		{SubID: "p", Company: company, LexwareID: "v", Amount: "1,00 €", Voided: true},
		{SubID: "p", Company: company, LexwareID: "b", Amount: "1,00 €", Paid: true},
	}
	pg := page{CSRF: "tok"}

	renders := []struct {
		name string
		data any
	}{
		{"dashboard.html", dashboardData{page: pg, Active: []subRow{paid}, Pending: []subRow{asked}, Warnings: []string{company}}},
		{"subscriptions.html", listData{page: pg, Subs: []subRow{paid, asked, free}}},
		{"invoices.html", invoicesData{page: pg, Open: inv[:1], Voided: inv[1:2], Paid: inv[2:]}},
		{"licences.html", licencesData{page: pg, Licences: []licenceRow{lic}}},
		{"lexware.html", lexwareData{page: pg}},
		{"new.html", newSubData{page: pg}},
		{"tax.html", taxData{page: pg}},
		{"subscription.html", subDetail{page: pg, Sub: paid, Invoices: inv, Licences: []licenceRow{lic}, PrimaryLicence: lic.ID, NextGross: "1,00 €"}},
		{"subscription.html", subDetail{page: pg, Sub: asked, NextGross: "1,00 €"}},
		{"subscription.html", subDetail{page: pg, Sub: free}},
		{"subscription.html", subDetail{page: pg, Sub: deletable, Licences: []licenceRow{revoked}, DeleteFacts: subDeleteFacts{Licences: 1, FreeRows: 2}}},
		{"subscriptions.html", listData{page: pg, Subs: []subRow{deletable}, ShowCancelled: true}},
		{"licences.html", licencesData{page: pg, Licences: []licenceRow{revoked}}},
		{"subscription.html", subDetail{page: pg, Sub: func() subRow { u := asked; u.Unclear, u.Busy = "Freigabe", true; return u }()}},
		{"customers.html", customersData{page: pg, Stages: customerStages, Customers: []customerRow{{ID: "c", Company: company, Subs: []subRow{paid}}}}},
		{"customer.html", customerDetail{page: pg, Customer: customerRow{ID: "c", Company: company, Subs: []subRow{paid, asked}},
			Licences: []licenceRow{lic}, Invoices: inv, Lead: leadFacts{Deletable: true}}},
		{"customer.html", customerDetail{page: pg, Tab: "verlauf", Customer: customerRow{ID: "c", Company: company},
			History: []historyRow{{Kind: "note", Text: "Notiz", Body: company}}}},
		{"customer.html", customerDetail{page: pg, Tab: "wiedervorlagen", Customer: customerRow{ID: "c", Company: company},
			Followups: []followupRow{{ID: "f", Company: company, Title: company, Due: true}}}},
		{"customer_new.html", newCustomerData{page: pg, Form: newCustomer{Company: company}}},
		{"followups.html", followupsData{page: pg, Open: []followupRow{{ID: "f", Company: company, Title: company}}}},
		{"dashboard.html", dashboardData{page: pg, Periods: periodKeys, Period: "monat", Tiles: buildTiles(tileCounts{}, periodFor("", time.Now()))}},
	}

	attr := regexp.MustCompile(`\son(?:submit|click)="([^"]*)"`)
	script := regexp.MustCompile(`(?s)<script>(.*?)</script>`)

	var js strings.Builder
	n := 0
	for i, rd := range renders {
		var buf bytes.Buffer
		if err := r.Render(&buf, rd.name, rd.data, nil); err != nil {
			t.Fatalf("%s: %v", rd.name, err)
		}
		for _, m := range attr.FindAllStringSubmatch(buf.String(), -1) {
			// Wie der Browser: Attributwert entschlüsseln, dann als Funktionsrumpf lesen.
			fmt.Fprintf(&js, "// %s #%d\nfunction h%d(event) {\n%s\n}\n", rd.name, i, n, html.UnescapeString(m[1]))
			n++
		}
		for _, m := range script.FindAllStringSubmatch(buf.String(), -1) {
			fmt.Fprintf(&js, "// %s #%d <script>\nfunction s%d() {\n%s\n}\n", rd.name, i, n, m[1])
			n++
		}
	}
	if n < 10 {
		t.Fatalf("nur %d Handler gefunden — der Test sieht die Seiten nicht mehr", n)
	}

	file := filepath.Join(t.TempDir(), "panel.js")
	if err := os.WriteFile(file, []byte(js.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "--check", file).CombinedOutput()
	if err != nil {
		t.Fatalf("Inline-JavaScript lässt sich nicht übersetzen (geprüft: %d Stellen):\n%s", n, out)
	}
	t.Logf("geprüft: %d Inline-Handler/Skripte", n)
}
