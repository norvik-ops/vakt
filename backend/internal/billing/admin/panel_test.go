// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
)

// fakeKey sieht aus wie ein Lizenzschlüssel, ist aber keiner (nicht signiert).
const fakeKey = "vakt_v4.public.TESTDATEN-kein-echter-Schluessel-0123456789abcdefghijklmnopqrstuvwxyzENDE42"

// TestDeriveState legt die Statuslogik als Tabelle fest. Jeder Fall ist einer, in dem
// das Panel vorher „bezahlt" gesagt hätte — oder gar nichts.
func TestDeriveState(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	later := now.AddDate(0, 3, 0)
	earlier := now.AddDate(0, -1, 0)

	tests := []struct {
		name      string
		f         subFacts
		wantLabel string
		wantTone  string
		wantLive  bool
	}{
		{"Anfrage", subFacts{Raw: "requested"}, "angefragt", "neutral", false},
		{"Freigabe läuft", subFacts{Raw: "approving"}, "wird freigegeben", "warn", false},
		{"abgelehnt", subFacts{Raw: "rejected"}, "abgelehnt", "neutral", false},
		{"Freigabe unklar", subFacts{Raw: "approval_unclear", Unclear: "Freigabe"}, "Freigabe unklar — in Lexware prüfen", "bad", false},
		{"Verlängerung unklar zählt weiter", subFacts{Raw: "paid", Unclear: "Verlängerung"}, "Verlängerung unklar — in Lexware prüfen", "bad", true},
		{"bezahlt, alles gut", subFacts{Raw: "paid", Licences: 2, LiveLicences: 2}, "aktiv", "ok", true},
		{"Freilizenz ohne Rechnung", subFacts{Raw: "paid", IsFree: true, Licences: 1, LiveLicences: 1}, "aktiv", "ok", true},
		{"Verlängerung offen", subFacts{Raw: "paid", Licences: 1, LiveLicences: 1, Open: 1}, "Zahlung offen", "warn", true},
		{"Verlängerung überfällig", subFacts{Raw: "paid", Licences: 1, LiveLicences: 1, Open: 1, Overdue: 1}, "überfällig", "bad", true},
		{"erste Rechnung offen", subFacts{Raw: "approved", Licences: 1, LiveLicences: 1, Open: 1}, "Zahlung offen", "warn", false},
		{"erste Rechnung überfällig", subFacts{Raw: "approved", Licences: 1, LiveLicences: 1, Open: 1, Overdue: 1}, "überfällig", "bad", false},
		{"freigegeben, Rechnung noch nicht gebucht", subFacts{Raw: "approved"}, "Rechnung raus", "neutral", false},
		{"gekündigt, Schlüssel läuft noch", subFacts{Raw: "paid", Cancelled: true, Licences: 1, LiveLicences: 1, RunsUntil: &later},
			"gekündigt (läuft bis " + day(later) + ")", "warn", false},
		{"gekündigt, Schlüssel abgelaufen", subFacts{Raw: "paid", Cancelled: true, Licences: 1, LiveLicences: 1, RunsUntil: &earlier},
			"gekündigt", "bad", false},
		{"gekündigt schlägt gesperrt", subFacts{Raw: "paid", Cancelled: true, Licences: 1, LiveLicences: 0}, "gekündigt", "bad", false},
		{"alle Schlüssel gesperrt", subFacts{Raw: "paid", Licences: 2, LiveLicences: 0}, "gesperrt", "bad", false},
		{"gesperrt schlägt überfällig", subFacts{Raw: "paid", Licences: 1, LiveLicences: 0, Open: 1, Overdue: 1}, "gesperrt", "bad", false},
		{"ein Schlüssel von zweien gesperrt", subFacts{Raw: "paid", Licences: 2, LiveLicences: 1}, "aktiv", "ok", true},
		{"jüngste Rechnung storniert", subFacts{Raw: "paid", Licences: 1, LiveLicences: 1, LatestVoided: true}, "Rechnung storniert", "bad", false},
		{"erste Rechnung storniert", subFacts{Raw: "approved", Licences: 1, LiveLicences: 1, LatestVoided: true}, "Rechnung storniert", "bad", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := deriveState(tc.f, now)
			if got.Label != tc.wantLabel || got.Tone != tc.wantTone || got.Live != tc.wantLive {
				t.Errorf("deriveState = %+v, erwartet {%s %s %v}", got, tc.wantLabel, tc.wantTone, tc.wantLive)
			}
		})
	}
}

func TestMaskKey(t *testing.T) {
	got := maskKey(fakeKey)
	if got != fakeKey[:12]+"…"+fakeKey[len(fakeKey)-6:] {
		t.Errorf("maskKey = %q", got)
	}
	if strings.Contains(got, fakeKey[12:len(fakeKey)-6]) {
		t.Error("die Mitte des Schlüssels steht in der gekürzten Form")
	}
	for in, want := range map[string]string{"": "—", "kurz": "…", "vakt_0123456789abcdef": "vakt…"} {
		if g := maskKey(in); g != want {
			t.Errorf("maskKey(%q) = %q, erwartet %q", in, g, want)
		}
	}
}

// TestLicenceRowCannotCarryTheKey hält die strukturelle Garantie fest: Was nicht im
// Seitenmodell steht, kann kein Template ausgeben — auch kein künftiges. Der
// Renewal-Token zählt mit: Mit ihm holt sich jeder den Schlüssel bei der API.
func TestLicenceRowCannotCarryTheKey(t *testing.T) {
	rt := reflect.TypeOf(licenceRow{})
	for _, banned := range []string{"Key", "Token", "LicenseKey", "RenewalToken"} {
		if _, ok := rt.FieldByName(banned); ok {
			t.Errorf("licenceRow hat ein Feld %q — dann steht der volle Schlüssel/Token im HTML", banned)
		}
	}
}

// TestRenderedPagesShowOnlyTheMaskedKey prüft, was im HTML ankommt: die gekürzte
// Form, ein Kopieren-Knopf mit der Zeilen-ID — und nirgends der volle Schlüssel.
func TestRenderedPagesShowOnlyTheMaskedKey(t *testing.T) {
	r, err := NewRenderer()
	if err != nil {
		t.Fatal(err)
	}
	lic := licenceRow{ID: "33333333-3333-3333-3333-333333333333", SubID: "s", Company: "Test GmbH",
		OrgName: "Test GmbH", Kind: "full", Status: "bezahlt", Expires: "01.09.2027", KeyShort: maskKey(fakeKey)}

	pages := map[string]any{
		"licences.html": licencesData{page: page{CSRF: "c"}, Licences: []licenceRow{lic}},
		"subscription.html": subDetail{page: page{CSRF: "c"},
			Sub:      subRow{ID: "s", Company: "Test GmbH", Plan: "pro/year", Quantity: 1, Status: "bezahlt", State: "aktiv", Tone: "ok", LiveKeys: 1},
			Licences: []licenceRow{lic}, PrimaryLicence: lic.ID},
	}
	for name, data := range pages {
		var buf bytes.Buffer
		if err := r.Render(&buf, name, data, nil); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		html := buf.String()
		if strings.Contains(html, fakeKey) {
			t.Errorf("%s enthält den vollen Lizenzschlüssel", name)
		}
		if !strings.Contains(html, fakeKey[:12]+"…"+fakeKey[len(fakeKey)-6:]) {
			t.Errorf("%s zeigt die gekürzte Form nicht", name)
		}
		if !strings.Contains(html, `data-copy-licence="`+lic.ID+`"`) {
			t.Errorf("%s hat keinen Kopieren-Knopf", name)
		}
	}
}

// TestVoidedInvoiceIsVisible: Ein Storno stand vorher nirgends — die Abo-Seite sagte
// „Noch keine Rechnung gestellt", als hätte es sie nie gegeben.
func TestVoidedInvoiceIsVisible(t *testing.T) {
	r, err := NewRenderer()
	if err != nil {
		t.Fatal(err)
	}
	voided := invoiceRow{SubID: "s", Company: "Storno GmbH", LexwareID: "inv-storno", Period: "01.08.2026 – 01.08.2027",
		Amount: "2.990,00 €", Voided: true}

	var buf bytes.Buffer
	if err := r.Render(&buf, "subscription.html", subDetail{
		Sub:      subRow{ID: "s", Company: "Storno GmbH", Plan: "pro/year", Quantity: 1, Status: "bezahlt", State: "Rechnung storniert", Tone: "bad"},
		Invoices: []invoiceRow{voided},
	}, nil); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	if strings.Contains(html, "Noch keine Rechnung gestellt") {
		t.Error("die Abo-Seite verschweigt die stornierte Rechnung")
	}
	if !strings.Contains(html, ">storniert</span>") {
		t.Error("die stornierte Rechnung ist nicht als „storniert“ markiert")
	}
	if strings.Contains(html, `/invoices/inv-storno/remind`) {
		t.Error("für eine stornierte Rechnung wird „Erinnern“ angeboten")
	}

	buf.Reset()
	if err := r.Render(&buf, "invoices.html", invoicesData{Voided: []invoiceRow{voided}, OpenSum: "0,00 €", PaidSum: "0,00 €"}, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "<h2>Storniert</h2>") || !strings.Contains(buf.String(), "Storno GmbH") {
		t.Error("die Rechnungsseite zeigt die stornierte Rechnung nicht")
	}
}

// TestActionBarAndRevokeHint: Kündigen und Sperren stehen oben, und ein komplett
// gesperrtes Abo fragt nach der Kündigung — mit dem Datum der nächsten Rechnung.
func TestActionBarAndRevokeHint(t *testing.T) {
	r, err := NewRenderer()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := r.Render(&buf, "subscription.html", subDetail{page: page{CSRF: "tok"},
		Sub: subRow{ID: "s", Company: "Gesperrt GmbH", Plan: "pro/year", Quantity: 1, Status: "bezahlt",
			State: "gesperrt", Tone: "bad", NextInvoice: "01.08.2027"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	bar := html[strings.Index(html, `class="actions"`):]
	bar = bar[:strings.Index(bar, "</div>")]
	if !strings.Contains(bar, `action="/subscriptions/s/cancel"`) {
		t.Error("die Aktionsleiste hat kein Kündigen")
	}
	if !strings.Contains(bar, `name="csrf" value="tok"`) {
		t.Error("das Kündigen-Formular in der Aktionsleiste trägt keinen CSRF-Token")
	}
	if !strings.Contains(html, "Sonst kommt am <strong>01.08.2027</strong> eine neue Rechnung") {
		t.Error("das gesperrte Abo nennt nicht, wann die nächste Rechnung kommt")
	}
	if strings.Contains(html, "Phone-Home") {
		t.Error("die Abo-Seite behauptet wieder, Vakt habe kein Phone-Home — Pro-Instanzen fragen kurz vor Ablauf nach")
	}

	// Gekündigt: kein zweites Kündigen, weder oben noch unten.
	buf.Reset()
	if err := r.Render(&buf, "subscription.html", subDetail{page: page{CSRF: "tok"},
		Sub: subRow{ID: "s", Company: "Weg GmbH", Plan: "pro/year", Quantity: 1, Status: "gekündigt",
			State: "gekündigt", Tone: "bad", Cancelled: true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), `action="/subscriptions/s/cancel"`) {
		t.Error("ein gekündigtes Abo bietet erneut „Kündigen“ an")
	}
}

// TestRowMenuInLists: Übersicht und Abo-Liste haben je Zeile ein Aktionsmenü.
func TestRowMenuInLists(t *testing.T) {
	r, err := NewRenderer()
	if err != nil {
		t.Fatal(err)
	}
	sub := subRow{ID: "m", Company: "Menü GmbH", Plan: "pro/year", Quantity: 1, Status: "bezahlt",
		State: "aktiv", Tone: "ok", Live: true, LiveKeys: 2}
	for name, data := range map[string]any{
		"subscriptions.html": listData{page: page{CSRF: "tok"}, Subs: []subRow{sub}},
		"dashboard.html":     dashboardData{page: page{CSRF: "tok"}, Active: []subRow{sub}},
	} {
		var buf bytes.Buffer
		if err := r.Render(&buf, name, data, nil); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		html := buf.String()
		for _, want := range []string{`class="rowmenu"`, `action="/subscriptions/m/cancel"`,
			`action="/subscriptions/m/revoke-all"`, `name="csrf" value="tok"`, "Alle 2 nicht gesperrten Schlüssel"} {
			if !strings.Contains(html, want) {
				t.Errorf("%s: Zeilenmenü ohne %q", name, want)
			}
		}
	}
}

// TestPanelActionsStillRequireCSRF: Die neuen und die verschobenen Aktionen laufen
// durch dieselbe Middleware. Ohne Token oder mit falschem Token: 403, bevor der
// Handler überhaupt läuft (deshalb reicht hier ein Handler ohne Datenbank).
func TestPanelActionsStillRequireCSRF(t *testing.T) {
	e := echo.New()
	Register(e, NewHandler(nil, nil, nil, "https://billing.test"), Config{Mode: ModeLocal})

	const id = "44444444-4444-4444-4444-444444444444"
	for _, path := range []string{
		"/subscriptions/" + id + "/cancel",
		"/subscriptions/" + id + "/revoke",
		"/subscriptions/" + id + "/revoke-all",
		"/subscriptions/" + id + "/resend",
		"/licences/" + id + "/key",
	} {
		for name, setup := range map[string]func(*http.Request){
			"ohne Token": func(*http.Request) {},
			"falscher Token": func(r *http.Request) {
				r.AddCookie(&http.Cookie{Name: csrfCookie, Value: "richtig"})
			},
		} {
			form := url.Values{"csrf": {"falsch"}}
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			setup(req)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s: Status %d, erwartet 403", path, name, rec.Code)
			}
		}
	}
}
