// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"bytes"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
)

// TestCustomerRoutesNeedAdminAuth: Die neuen Routen hängen in derselben Gruppe wie
// alle anderen — hinter Cloudflare Access. Ohne Token oder mit kaputtem Token: 403,
// bevor ein Handler läuft (deshalb genügt ein Handler ohne Datenbank).
func TestCustomerRoutesNeedAdminAuth(t *testing.T) {
	e := echo.New()
	Register(e, NewHandler(nil, nil, nil, "https://billing.test"),
		Config{Mode: ModeCloudflareAccess, CFTeamDomain: "team.example.invalid", CFAudience: "aud"})

	const id = "55555555-5555-5555-5555-555555555555"
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/customers"},
		{http.MethodGet, "/customers?q=a"},
		{http.MethodGet, "/customers/" + id},
		{http.MethodPost, "/customers/" + id + "/notes"},
		{http.MethodGet, "/"},
	} {
		for name, setup := range map[string]func(*http.Request){
			"ohne Token": func(*http.Request) {},
			"kaputter Token": func(r *http.Request) {
				r.Header.Set("Cf-Access-Jwt-Assertion", "kein.echtes.token")
			},
		} {
			form := url.Values{"csrf": {"t"}, "body": {"x"}}
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.AddCookie(&http.Cookie{Name: csrfCookie, Value: "t"})
			setup(req)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s %s: Status %d, erwartet 403", tc.method, tc.path, name, rec.Code)
			}
		}
	}
}

// TestCustomerNoteNeedsCSRF: Notiz anlegen ist ein POST — ohne passenden Token 403.
func TestCustomerNoteNeedsCSRF(t *testing.T) {
	e := echo.New()
	Register(e, NewHandler(nil, nil, nil, "https://billing.test"), Config{Mode: ModeLocal})
	for name, setup := range map[string]func(*http.Request){
		"ohne Token":     func(*http.Request) {},
		"falscher Token": func(r *http.Request) { r.AddCookie(&http.Cookie{Name: csrfCookie, Value: "richtig"}) },
	} {
		form := url.Values{"csrf": {"falsch"}, "body": {"Hallo"}}
		req := httptest.NewRequest(http.MethodPost, "/customers/55555555-5555-5555-5555-555555555555/notes", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		setup(req)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: Status %d, erwartet 403", name, rec.Code)
		}
	}
}

func TestValidateNote(t *testing.T) {
	if _, err := validateNote("   \n "); err == nil {
		t.Error("eine leere Notiz wird angenommen")
	}
	if got, err := validateNote("  Rückruf am Montag  "); err != nil || got != "Rückruf am Montag" {
		t.Errorf("validateNote = %q, %v", got, err)
	}
	// 4000 Zeichen, nicht Bytes: Umlaute zählen einfach.
	if _, err := validateNote(strings.Repeat("ä", maxNoteLen)); err != nil {
		t.Errorf("4000 Umlaute abgelehnt: %v", err)
	}
	_, err := validateNote(strings.Repeat("a", maxNoteLen+1))
	if err == nil {
		t.Fatal("4001 Zeichen werden angenommen")
	}
	if strings.Contains(err.Error(), "aaaa") {
		t.Error("die Fehlermeldung enthält den Notiztext")
	}
}

func TestMakeTrend(t *testing.T) {
	tests := []struct {
		name            string
		cur, prev       int64
		goodUp, money   bool
		dir, text, tone string
	}{
		{"MRR steigt", 11200, 10000, true, true, "up", "+12 %", "ok"},
		{"MRR fällt", 9000, 10000, true, true, "down", "−10 %", "bad"},
		{"offene Rechnungen steigen = schlecht", 5, 3, false, false, "up", "+2", "bad"},
		{"offene Rechnungen fallen = gut", 1, 3, false, false, "down", "−2", "ok"},
		{"unverändert", 4, 4, true, false, "flat", "unverändert", "neutral"},
		{"von null", 3, 0, true, false, "up", "neu", "ok"},
		{"Lizenzen von null = schlecht", 2, 0, false, false, "up", "neu", "bad"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := makeTrend(tc.cur, tc.prev, tc.goodUp, tc.money)
			if got.Dir != tc.dir || got.Text != tc.text || got.Tone != tc.tone {
				t.Errorf("makeTrend = %+v, erwartet {%s %s %s}", got, tc.dir, tc.text, tc.tone)
			}
		})
	}
}

func TestMRRAt(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, berlin)
	before := at.AddDate(0, -2, 0)
	after := at.AddDate(0, 0, 3)
	facts := []mrrFact{
		{Product: "pro", Interval: "month", Quantity: 1, PaidAt: &before},                       // zählt: 299 €
		{Product: "pro", Interval: "year", Quantity: 1, PaidAt: &before},                        // zählt: 2.990 € / 12
		{Product: "pro", Interval: "month", Quantity: 1, PaidAt: &after},                        // erst danach bezahlt
		{Product: "pro", Interval: "month", Quantity: 1, PaidAt: &before, CancelledAt: &before}, // vorher gekündigt
		{Product: "pro", Interval: "month", Quantity: 1, PaidAt: &before, CancelledAt: &after},  // danach gekündigt: zählt
		{Product: "pro", Interval: "month", Quantity: 1, PaidAt: &before, IsFree: true},         // Freilizenz
		{Product: "pro", Interval: "month", Quantity: 1},                                        // nie bezahlt
	}
	want := int64(29900 + 299000/12 + 29900)
	if got := mrrAt(facts, at); got != want {
		t.Errorf("mrrAt = %d, erwartet %d", got, want)
	}
}

func TestPeriodFor(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 30, 0, 0, berlin)
	p := periodFor("", now)
	if p.Key != "monat" || !p.From.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, berlin)) ||
		!p.PrevFrom.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, berlin)) || !p.PrevTo.Equal(p.From) {
		t.Errorf("Dieser Monat: %+v", p)
	}
	v := periodFor("vormonat", now)
	if !v.From.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, berlin)) || !v.To.Equal(p.From) {
		t.Errorf("Letzter Monat: %+v", v)
	}
	y := periodFor("12m", now)
	if !y.From.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, berlin)) || !y.PrevFrom.Equal(time.Date(2025, 1, 1, 0, 0, 0, 0, berlin)) {
		t.Errorf("12 Monate: %+v", y)
	}
	if periodFor("<script>", now).Key != "monat" {
		t.Error("ein unbekannter Zeitraum fällt nicht auf „Dieser Monat“ zurück")
	}
}

func TestGreeting(t *testing.T) {
	hello, date := greeting("Stefan", time.Date(2026, 12, 8, 8, 0, 0, 0, berlin))
	if hello != "Guten Morgen, Stefan" || date != "Dienstag, 8. Dezember" {
		t.Errorf("greeting = %q, %q", hello, date)
	}
	if h, _ := greeting("", time.Date(2026, 12, 8, 20, 0, 0, 0, berlin)); h != "Guten Abend" {
		t.Errorf("ohne Namen: %q", h)
	}
	for in, want := range map[string]string{
		"stefan@example.test": "Stefan", "stefan.x@example.test": "Stefan",
		"local (ssh tunnel)": "", "@example.test": "", "ülf+billing@example.test": "Ülf",
	} {
		if got := greetingName(in); got != want {
			t.Errorf("greetingName(%q) = %q, erwartet %q", in, got, want)
		}
	}
}

// TestNoExternalRequests (AK 6): Das Panel lädt nichts von außen — keine Schrift,
// kein Skript, kein Icon von einem CDN. Geprüft an den Template-Quellen (kein
// http(s)-Verweis außer dem SVG-Namensraum, der nie geladen wird) und an jeder
// gerenderten Seite (kein src/href/action/url() auf einen fremden Host).
func TestNoExternalRequests(t *testing.T) {
	err := fs.WalkDir(files, "templates", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := fs.ReadFile(files, path)
		src := strings.ReplaceAll(string(b), "http://www.w3.org/2000/svg", "")
		if strings.Contains(src, "http://") || strings.Contains(src, "https://") || strings.Contains(src, "@import") {
			t.Errorf("%s verweist auf eine externe Adresse", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ReplaceAll(lucideSprite, "http://www.w3.org/2000/svg", ""), "http") {
		t.Error("static/lucide.svg verweist auf eine externe Adresse")
	}

	ext := regexp.MustCompile(`(?i)(?:src|href|action|srcset)\s*=\s*"(?:https?:)?//|url\(\s*['"]?(?:https?:)?//`)
	for name, html := range renderAll(t) {
		if m := ext.FindString(html); m != "" {
			t.Errorf("%s lädt etwas von außen: %s", name, m)
		}
	}
}

// renderAll rendert jede registrierte Seite mit befülltem Modell.
func renderAll(t *testing.T) map[string]string {
	t.Helper()
	r, err := NewRenderer()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for name, data := range samplePages() {
		var buf bytes.Buffer
		if err := r.Render(&buf, name, data, nil); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out[name] = buf.String()
	}
	return out
}

func sampleCustomer() customerRow {
	return customerRow{
		ID: "66666666-6666-6666-6666-666666666666", Stage: "kunde", Source: "formular",
		Company: "Müller Maschinenbau GmbH", ContactName: "Eva Müller", Email: "eva@mueller.example",
		Street: "Hauptstr. 1", Zip: "12345", City: "Berlin", CountryCode: "DE",
		LexwareID: "lx-1", SyncState: "nicht_geprueft", Created: "01.12.2026",
		Subs: []subRow{{ID: "s1", Plan: "pro/year", Quantity: 2, SeatsUsed: 1, State: "aktiv", Tone: "ok"}},
	}
}

// TestCustomerPagesShowWhatTheyPromise: Kundenliste und Kundenseite zeigen Stufe,
// Abo-Status, Abgleich-Zustand, Notizen — und den Schlüssel nur gekürzt.
func TestCustomerPagesShowWhatTheyPromise(t *testing.T) {
	pages := renderAll(t)
	list := pages["customers.html"]
	for _, want := range []string{"Müller Maschinenbau GmbH", `href="/customers/66666666-6666-6666-6666-666666666666"`,
		">Kunde</span>", ">aktiv</span>", "noch nicht geprüft", `href="/customers?stage=lead"`} {
		if !strings.Contains(list, want) {
			t.Errorf("Kundenliste enthält %q nicht", want)
		}
	}
	detail := pages["customer.html"]
	for _, want := range []string{"Eva Müller", "Hauptstr. 1", ">aktiv</span>", `name="csrf" value="tok"`,
		maskKey(fakeKey), "/invoices/RE-1/pdf", `href="/customers/66666666-6666-6666-6666-666666666666?reiter=verlauf"`,
		`href="/customers/88888888-8888-8888-8888-888888888888"`, `action="/customers/66666666-6666-6666-6666-666666666666/delete"`,
		`name="confirm" value="ja" required`, "seit 12 Monaten ohne Kontakt", "bis zu 30 Tage"} {
		if !strings.Contains(detail, want) {
			t.Errorf("Kundenseite enthält %q nicht", want)
		}
	}
	if strings.Contains(detail, fakeKey) {
		t.Error("die Kundenseite enthält den vollen Schlüssel")
	}
}

// ── Kontrast (AK 7) ──────────────────────────────────────────────────────────

// TestColorContrast rechnet nach, dass jede Textfarbe des Panels auf jeder Fläche,
// auf der sie steht, WCAG AA erreicht (≥ 4,5:1). Die Farben kommen aus dem
// :root-Block von layout.html — eine geänderte Farbe fällt hier auf, nicht erst
// im Browser. Halbtransparente Flächen werden über dem Seitenhintergrund
// verrechnet. Was der Test NICHT sieht: Farben in style="…"-Attributen einzelner
// Seiten und Text auf den weichen Lichtflecken des Hintergrunds (dort stehen nur
// Überschriften in --text, Abstand > 10:1).
func TestColorContrast(t *testing.T) {
	b, err := fs.ReadFile(files, "templates/layout.html")
	if err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{}
	root := regexp.MustCompile(`(?s):root\s*\{(.*?)\}`).FindStringSubmatch(string(b))
	if root == nil {
		t.Fatal(":root-Block nicht gefunden")
	}
	for _, m := range regexp.MustCompile(`--([a-z0-9-]+)\s*:\s*([^;]+);`).FindAllStringSubmatch(root[1], -1) {
		vars[m[1]] = strings.TrimSpace(m[2])
	}
	col := func(name string) [3]float64 {
		t.Helper()
		v, ok := vars[name]
		if !ok {
			// Direkte Farbangabe statt Token.
			v = name
		}
		c, ok := parseColor(v)
		if !ok {
			t.Fatalf("Farbe %s = %q nicht lesbar", name, v)
		}
		return c
	}
	for _, assumed := range []string{"rgba(99,102,241,.24)", "rgba(99,102,241,.85),rgba(168,85,247,.45)", "--glass:rgba(255,255,255,.055)", "--glass-2:rgba(255,255,255,.08)"} {
		if !strings.Contains(string(b), assumed) {
			t.Errorf("layout.html enthält %q nicht mehr — die Flächen unten rechnen damit; Test nachziehen", assumed)
		}
	}
	bg := col("bg")
	over := func(fg string, alpha float64, base [3]float64) [3]float64 {
		c := col(fg)
		return [3]float64{c[0]*alpha + base[0]*(1-alpha), c[1]*alpha + base[1]*(1-alpha), c[2]*alpha + base[2]*(1-alpha)}
	}
	// Flächen, auf denen Text steht. Die hellste deckende ist --surface-max.
	surfaces := map[string][3]float64{
		"bg": bg, "panel": col("panel"), "panel-2": col("panel-2"), "surface-max": col("surface-max"),
		"glass über bg":         over("#ffffff", 0.045, bg),
		"glass-2 über panel":    over("#ffffff", 0.07, col("panel")),
		"Hero hell (Verlauf)":   over("#a855f7", 0.45, col("panel")),
		"Hero dunkel (Verlauf)": over("#6366f1", 0.85, col("panel")),
		// Glas über dem hellsten Lichtfleck des Hintergrunds (Indigo .24 über --bg).
		"glass über Lichtfleck":   over("#ffffff", 0.055, over("#6366f1", 0.24, bg)),
		"glass-2 über Lichtfleck": over("#ffffff", 0.08, over("#6366f1", 0.24, bg)),
	}
	for _, fg := range []string{"text", "text-2", "muted", "brand-text", "ok-text", "warn-text", "bad-text"} {
		for sname, s := range surfaces {
			if strings.HasPrefix(sname, "Hero") {
				continue
			}
			if r := contrast(col(fg), s); r < 4.5 {
				t.Errorf("--%s auf %s: %.2f:1, braucht ≥ 4,5:1", fg, sname, r)
			}
		}
	}
	// Auf der MRR-Kachel steht nur Weiß und #f1f2ff.
	for _, fg := range []string{"#ffffff", "#f1f2ff"} {
		for _, sname := range []string{"Hero hell (Verlauf)", "Hero dunkel (Verlauf)"} {
			if r := contrast(col(fg), surfaces[sname]); r < 4.5 {
				t.Errorf("%s auf %s: %.2f:1, braucht ≥ 4,5:1", fg, sname, r)
			}
		}
	}
	// Pillen und Trend-Badges: Textfarbe auf ihrer eigenen getönten Fläche.
	for _, p := range []struct{ fg, bg string }{
		{"ok-text", "#0f2a19"}, {"bad-text", "#2f1414"}, {"text-2", "panel-2"}, {"warn-text", "#3a2a0b"},
		{"text", "surface-max"}, {"#ffffff", "brand-deep"},
	} {
		if r := contrast(col(p.fg), col(p.bg)); r < 4.5 {
			t.Errorf("%s auf %s: %.2f:1, braucht ≥ 4,5:1", p.fg, p.bg, r)
		}
	}
	// Platzhalter in Formularen: auf dem Eingabefeld lesbar (≥ 4,5:1), aber deutlich
	// dunkler als eine echte Eingabe (--text) — sonst wirkt ein leeres Formular schon
	// ausgefüllt (Stefan, 2026-12-08). „Deutlich" = mindestens 3:1 Abstand zu --text und
	// dunkler als --muted.
	field := col("field")
	if r := contrast(col("placeholder"), field); r < 4.5 {
		t.Errorf("--placeholder auf --field: %.2f:1, braucht ≥ 4,5:1", r)
	}
	if r := contrast(col("text"), col("placeholder")); r < 3 {
		t.Errorf("--placeholder ist zu nah an --text (%.2f:1, braucht ≥ 3:1) — sieht aus wie eine Eingabe", r)
	}
	if contrast(col("placeholder"), field) >= contrast(col("muted"), field) {
		t.Error("--placeholder ist nicht dunkler als --muted")
	}
	if !strings.Contains(string(b), "::placeholder{color:var(--placeholder)") {
		t.Error("::placeholder nutzt nicht --placeholder")
	}

	// Der alte Wert war der Anlass: #6f6f88 auf #14141f = 3,74:1.
	if r := contrast(col("#6f6f88"), col("#14141f")); math.Abs(r-3.74) > 0.02 {
		t.Errorf("Kontrastformel stimmt nicht: alter --muted ergibt %.2f, gemessen waren 3,74", r)
	}
	t.Logf("--muted %s auf --surface-max: %.2f:1", vars["muted"], contrast(col("muted"), col("surface-max")))
}

func parseColor(s string) ([3]float64, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if len(s) != 6 {
		return [3]float64{}, false
	}
	var c [3]float64
	for i := 0; i < 3; i++ {
		v, err := strconv.ParseUint(s[i*2:i*2+2], 16, 8)
		if err != nil {
			return c, false
		}
		c[i] = float64(v)
	}
	return c, true
}

// contrast ist das WCAG-2-Kontrastverhältnis.
func contrast(a, b [3]float64) float64 {
	lum := func(c [3]float64) float64 {
		var l [3]float64
		for i, v := range c {
			v /= 255
			if v <= 0.03928 {
				l[i] = v / 12.92
			} else {
				l[i] = math.Pow((v+0.055)/1.055, 2.4)
			}
		}
		return 0.2126*l[0] + 0.7152*l[1] + 0.0722*l[2]
	}
	la, lb := lum(a), lum(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}
