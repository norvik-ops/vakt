// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
)

// Kundenverwaltung Slice 3 ohne Datenbank: Eingabeprüfung, Beschriftungen, was die
// Seiten zeigen, und dass jede neue Aktion hinter Access und CSRF hängt.

func berlinDay(y int, m time.Month, d, h int) time.Time {
	return time.Date(y, m, d, h, 0, 0, 0, berlin)
}

func TestDueChip(t *testing.T) {
	// 00:30 Uhr in Berlin ist in UTC noch der Vortag — „heute" muss trotzdem stimmen.
	now := berlinDay(2026, 12, 8, 0).Add(30 * time.Minute)
	for _, tc := range []struct {
		due        time.Time
		text, tone string
	}{
		{time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC), "heute", "warn"},
		{time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC), "morgen", "neutral"},
		{time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), "seit gestern", "bad"},
		{time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), "seit 3 Tagen", "bad"},
		{time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC), "in 7 Tagen", "neutral"},
	} {
		text, tone := dueChip(tc.due, now)
		if text != tc.text || tone != tc.tone {
			t.Errorf("dueChip(%s) = %q/%q, erwartet %q/%q", tc.due.Format("2006-01-02"), text, tone, tc.text, tc.tone)
		}
	}
}

func TestValidateFollowup(t *testing.T) {
	now := berlinDay(2026, 12, 8, 10)
	title, due, err := validateFollowup("  Angebot nachfassen  ", "2026-12-15", now)
	if err != nil || title != "Angebot nachfassen" || due.Format("2006-01-02") != "2026-12-15" {
		t.Fatalf("gültige Eingabe: %q %v %v", title, due, err)
	}
	for name, tc := range map[string][2]string{
		"leerer Titel":      {"   ", "2026-12-15"},
		"zu langer Titel":   {strings.Repeat("x", maxFollowupTitle+1), "2026-12-15"},
		"kein Datum":        {"x", ""},
		"kaputtes Datum":    {"x", "15.12.2026"},
		"zu weit voraus":    {"x", "2030-01-01"},
		"zu weit zurück":    {"x", "2024-01-01"},
		"Datum mit Uhrzeit": {"x", "2026-12-15T10:00"},
	} {
		if _, _, err := validateFollowup(tc[0], tc[1], now); err == nil {
			t.Errorf("%s: angenommen", name)
		} else if strings.Contains(err.Error(), tc[0]) && strings.TrimSpace(tc[0]) != "" && tc[0] != "x" {
			t.Errorf("%s: die Meldung wiederholt den Titel", name)
		}
	}
}

func TestNewCustomerValidate(t *testing.T) {
	ok := newCustomer{Company: "  Müller GmbH ", Email: " anna@mueller.example ", Phone: "+49 30 1"}
	if err := ok.validate(); err != nil {
		t.Fatalf("gültig abgelehnt: %v", err)
	}
	if ok.Company != "Müller GmbH" || ok.Email != "anna@mueller.example" {
		t.Errorf("nicht getrimmt: %+v", ok)
	}
	if err := (&newCustomer{Company: "Nur Firma"}).validate(); err != nil {
		t.Errorf("nur die Firma ist Pflicht, abgelehnt: %v", err)
	}
	for name, n := range map[string]newCustomer{
		"ohne Firma":           {Company: "  ", Email: "a@b.example"},
		"Mail ohne @":          {Company: "X", Email: "keine-mail"},
		"Mail mit Namen":       {Company: "X", Email: "Anna <anna@b.example>"},
		"Firma zu lang":        {Company: strings.Repeat("x", 201)},
		"Telefon zu lang":      {Company: "X", Phone: strings.Repeat("1", 51)},
		"Notiz zu lang":        {Company: "X", Note: strings.Repeat("x", maxNoteLen+1)},
		"Ansprechpartner lang": {Company: "X", ContactName: strings.Repeat("x", 121)},
	} {
		if err := n.validate(); err == nil {
			t.Errorf("%s: angenommen", name)
		}
	}
}

// TestSlice3RoutesNeedAuthAndCSRF: Alle neuen Routen hängen hinter Cloudflare Access,
// und jeder neue POST verlangt den CSRF-Token — 403, bevor ein Handler läuft.
func TestSlice3RoutesNeedAuthAndCSRF(t *testing.T) {
	const id = "55555555-5555-5555-5555-555555555555"
	posts := []string{"/customers/new", "/customers/" + id + "/followups", "/customers/" + id + "/delete",
		"/followups/" + id + "/done", "/followups/" + id + "/postpone"}

	e := echo.New()
	Register(e, NewHandler(nil, nil, nil, "https://billing.test"),
		Config{Mode: ModeCloudflareAccess, CFTeamDomain: "team.example.invalid", CFAudience: "aud"})
	for _, path := range []string{"/customers/new", "/followups"} {
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusForbidden {
			t.Errorf("GET %s ohne Access-Token: %d, erwartet 403", path, rec.Code)
		}
	}
	for _, path := range posts {
		form := url.Values{"csrf": {"t"}, "confirm": {"ja"}}
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: csrfCookie, Value: "t"})
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s ohne Access-Token: %d, erwartet 403", path, rec.Code)
		}
	}

	// Lokaler Modus (kein Access), aber falscher bzw. fehlender CSRF-Token.
	local := echo.New()
	Register(local, NewHandler(nil, nil, nil, "https://billing.test"), Config{Mode: ModeLocal})
	for _, path := range posts {
		for name, cookie := range map[string]string{"ohne Cookie": "", "falscher Token": "anders"} {
			form := url.Values{"csrf": {"t"}, "confirm": {"ja"}, "company_name": {"X"}}
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if cookie != "" {
				req.AddCookie(&http.Cookie{Name: csrfCookie, Value: cookie})
			}
			rec := httptest.NewRecorder()
			local.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("POST %s %s: %d, erwartet 403", path, name, rec.Code)
			}
		}
	}
}

func renderPage(t *testing.T, name string, data any) string {
	t.Helper()
	r, err := NewRenderer()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := r.Render(&buf, name, data, nil); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return buf.String()
}

// TestCustomerTabs: Jeder Reiter zeigt seinen Inhalt und nur seinen — Notizformular
// und Verlauf unter „Verlauf", Wiedervorlagen mit ihren drei Aktionen unter
// „Wiedervorlagen", und der Notiztext kommt escaped an.
func TestCustomerTabs(t *testing.T) {
	cust := sampleCustomer()
	const cid = "66666666-6666-6666-6666-666666666666"

	verlauf := renderPage(t, "customer.html", customerDetail{page: page{CSRF: "tok"}, Tab: "verlauf", Customer: cust, MaxNote: maxNoteLen,
		History: []historyRow{
			{At: "08.12.2026, 10:00", Kind: "note", Text: "Notiz", Body: "Rückruf <b>Montag</b>", By: "admin@example.test"},
			{At: "07.12.2026, 09:00", Kind: "invoice", Text: "Rechnung RE-1 erstellt", Href: "/invoices/RE-1/pdf"},
		}})
	for _, want := range []string{`action="/customers/` + cid + `/notes"`, "Rückruf &lt;b&gt;Montag&lt;/b&gt;",
		`href="/invoices/RE-1/pdf"`, "keine Gesundheitsdaten", `aria-current="page">` + iconHTML(t, "history") + ` Notizen und Verlauf`} {
		if !strings.Contains(verlauf, want) {
			t.Errorf("Reiter Verlauf enthält %q nicht", want)
		}
	}
	if strings.Contains(verlauf, "/followups\"") && strings.Contains(verlauf, `action="/customers/`+cid+`/followups"`) {
		t.Error("Reiter Verlauf zeigt das Wiedervorlagen-Formular")
	}

	wv := renderPage(t, "customer.html", customerDetail{page: page{CSRF: "tok"}, Tab: "wiedervorlagen", Customer: cust,
		MaxTitle: maxFollowupTitle, DueISO: "2026-12-15", Followups: []followupRow{sampleFollowup(),
			{ID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", Title: "Alt", Done: true, DoneOn: "01.12.2026", DueOn: "30.11.2026"}}})
	for _, want := range []string{`action="/customers/` + cid + `/followups"`, `value="2026-12-15"`,
		`action="/followups/99999999-9999-9999-9999-999999999999/done"`, `action="/followups/99999999-9999-9999-9999-999999999999/postpone"`,
		`name="days" value="7"`, "seit 3 Tagen", "erledigt am 01.12.2026"} {
		if !strings.Contains(wv, want) {
			t.Errorf("Reiter Wiedervorlagen enthält %q nicht", want)
		}
	}
	if strings.Contains(wv, `/followups/aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa/done`) {
		t.Error("eine erledigte Wiedervorlage hat noch den Knopf „Erledigt“")
	}

	// Überblick eines Leads: „Neues Abo" vorbefüllt; eines Kunden: nicht. Ohne
	// Löschbarkeit kein Löschknopf.
	lead := cust
	lead.Stage, lead.Subs = "lead", nil
	over := renderPage(t, "customer.html", customerDetail{page: page{CSRF: "tok"}, Customer: lead})
	if !strings.Contains(over, `href="/new?customer=`+cid+`"`) {
		t.Error("Überblick eines Leads ohne „Neues Abo“ mit Kundendaten")
	}
	if strings.Contains(over, "/delete") {
		t.Error("Löschknopf ohne Lead.Deletable")
	}
	kunde := renderPage(t, "customer.html", customerDetail{page: page{CSRF: "tok"}, Customer: cust})
	if strings.Contains(kunde, "/new?customer=") {
		t.Error("„Neues Abo“ am Lead erscheint auch bei einem Kunden")
	}
}

func iconHTML(t *testing.T, name string) string {
	t.Helper()
	h, err := icon(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

// TestNewSubscriptionPrefilled: „Neues Abo" vom Lead aus trägt seine Daten und seine
// ID ins Formular — escaped.
func TestNewSubscriptionPrefilled(t *testing.T) {
	cust := sampleCustomer()
	cust.Company = `O'Brien "Test" GmbH`
	html := renderPage(t, "new.html", newSubData{page: page{CSRF: "tok"}, Customer: &cust})
	for _, want := range []string{`name="customer_id" value="` + cust.ID + `"`, `value="O&#39;Brien &#34;Test&#34; GmbH"`,
		`value="eva@mueller.example"`, `value="Eva Müller"`, `value="Hauptstr. 1"`, `value="12345"`, `value="DE"`} {
		if !strings.Contains(html, want) {
			t.Errorf("vorbefülltes Formular enthält %q nicht", want)
		}
	}
	plain := renderPage(t, "new.html", newSubData{page: page{CSRF: "tok"}})
	if strings.Contains(plain, "customer_id") || !strings.Contains(plain, `value="DE"`) {
		t.Error("das Formular ohne Kunde ist nicht mehr das alte")
	}
}

// TestActionCardsSlice3: Die Karte „Wiedervorlagen" gibt es immer (0 = „Nichts
// offen"), die Karte „Löschen prüfen" nur, wenn es etwas zu prüfen gibt.
func TestActionCardsSlice3(t *testing.T) {
	cards := buildActionCards(tileCounts{})
	if len(cards) != 3 || cards[2].Href != "/followups" || cards[2].Count != 0 {
		t.Fatalf("ohne Daten: %+v", cards)
	}
	cards = buildActionCards(tileCounts{DueFollowups: 1, StaleLeads: 2})
	if len(cards) != 4 {
		t.Fatalf("mit veralteten Leads: %d Karten, erwartet 4", len(cards))
	}
	if cards[2].Noun != "Wiedervorlage" || cards[3].Noun != "Leads" ||
		cards[3].Href != "/customers?stage=lead&pruefen=1" || !strings.Contains(cards[3].Rest, "Löschen prüfen") {
		t.Errorf("Karten: %+v / %+v", cards[2], cards[3])
	}
	html := renderPage(t, "dashboard.html", dashboardData{page: page{CSRF: "tok", N: counts{Followups: 3}},
		Periods: periodKeys, Period: "monat", Cards: cards, Today: []followupRow{sampleFollowup()}, OpenFU: 12})
	for _, want := range []string{"Alle Wiedervorlagen (12)", `name="back" value="uebersicht"`,
		`href="/customers?stage=lead&amp;pruefen=1"`, `aria-label="Wiedervorlagen, 3 fällig"`} {
		if !strings.Contains(html, want) {
			t.Errorf("Übersicht enthält %q nicht", want)
		}
	}
}
