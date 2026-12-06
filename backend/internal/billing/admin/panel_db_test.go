// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/matharnica/vakt/internal/billing/lexware"
)

// Diese Tests laufen die echten Handler gegen echtes Postgres: Was die Seite
// rendert, kommt aus derselben Query wie in Produktion.
//
//	VAKT_DB_URL=postgres://vakt:vakt@127.0.0.1:15432/vakt_test?sslmode=disable \
//	  go test -run TestPanelDB ./internal/billing/admin/

type panelFixture struct {
	e        *echo.Echo
	h        *Handler
	pool     *pgxpool.Pool
	subID    string
	licID    string
	invoices []string
}

func panelDB(t *testing.T) *panelFixture {
	t.Helper()
	dbURL := os.Getenv("VAKT_DB_URL")
	if dbURL == "" {
		t.Skip("VAKT_DB_URL not set — needs a migrated Postgres (set in CI)")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	f := &panelFixture{pool: pool}
	if err := pool.QueryRow(ctx, `
		INSERT INTO billing_quote_requests (company_name, email, approval_token_hash, status, product, interval,
		                                    next_invoice_at)
		VALUES ('ZZZ Panel-Test GmbH', 'zzz-panel@example.invalid', 'not-a-real-hash', 'paid', 'pro', 'year',
		        NOW() + INTERVAL '200 days')
		RETURNING id::text`).Scan(&f.subID); err != nil {
		t.Fatal(err)
	}
	// Gleich nach dem Anlegen registriert: Auch ein Fehlschlag weiter unten räumt auf.
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM billing_invoices WHERE subscription_id = $1::uuid`, f.subID)
		_, _ = pool.Exec(ctx, `DELETE FROM billing_licenses WHERE subscription_id = $1::uuid`, f.subID)
		_, _ = pool.Exec(ctx, `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, f.subID)
	})
	if err := pool.QueryRow(ctx, `
		INSERT INTO billing_licenses (subscription_id, org_name, license_key, expires_at, kind)
		VALUES ($1::uuid, 'ZZZ Panel-Test GmbH', $2, NOW() + INTERVAL '300 days', 'full')
		RETURNING id::text`, f.subID, fakeKey).Scan(&f.licID); err != nil {
		t.Fatal(err)
	}
	// Eine bezahlte Rechnung, danach eine stornierte — die jüngste ist der Storno.
	for _, inv := range []struct{ id, status, age string }{
		{"ZZZ-PANEL-PAID", "paid", "60 days"},
		{"ZZZ-PANEL-VOID", "voided", "1 day"},
	} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO billing_invoices (subscription_id, lexware_invoice_id, period_start, period_end,
			                              net_amount_cents, gross_amount_cents, status, created_at)
			VALUES ($1::uuid, $2, CURRENT_DATE, CURRENT_DATE + 365, 299000, 299000, $3, NOW() - $4::interval)`,
			f.subID, inv.id, inv.status, inv.age); err != nil {
			t.Fatal(err)
		}
		f.invoices = append(f.invoices, inv.id)
	}

	r, err := NewRenderer()
	if err != nil {
		t.Fatal(err)
	}
	f.e = echo.New()
	f.e.Renderer = r
	f.h = NewHandler(pool, lexware.NewSeats(pool, nil), nil, "https://billing.test")
	Register(f.e, f.h, Config{Mode: ModeLocal})
	return f
}

func (f *panelFixture) get(t *testing.T, path string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	f.e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func (f *panelFixture) post(path string, csrf bool) *httptest.ResponseRecorder {
	form := url.Values{"csrf": {"panel-test-token"}}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if csrf {
		req.AddCookie(&http.Cookie{Name: csrfCookie, Value: "panel-test-token"})
	}
	rec := httptest.NewRecorder()
	f.e.ServeHTTP(rec, req)
	return rec
}

func TestPanelDB_NoFullKeyInAnyPage(t *testing.T) {
	f := panelDB(t)
	for _, path := range []string{"/", "/subscriptions", "/subscriptions/" + f.subID, "/licences", "/invoices"} {
		if html := f.get(t, path); strings.Contains(html, fakeKey) {
			t.Errorf("%s enthält den vollen Lizenzschlüssel", path)
		}
	}
	html := f.get(t, "/licences")
	if !strings.Contains(html, maskKey(fakeKey)) || !strings.Contains(html, `data-copy-licence="`+f.licID+`"`) {
		t.Error("/licences zeigt nicht die gekürzte Form mit Kopieren-Knopf")
	}
	// Renewal-Token steht ebenfalls nirgends: Mit ihm holt man sich den Schlüssel.
	var token string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT renewal_token::text FROM billing_licenses WHERE id = $1::uuid`, f.licID).Scan(&token); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.get(t, "/subscriptions/"+f.subID), token) {
		t.Error("die Abo-Seite enthält den Renewal-Token")
	}
}

func TestPanelDB_SearchByKeyPrefixOnly(t *testing.T) {
	f := panelDB(t)
	if html := f.get(t, "/licences?q="+url.QueryEscape(fakeKey[:12])); !strings.Contains(html, "ZZZ Panel-Test GmbH") {
		t.Error("die Suche nach dem Schlüsselanfang findet die Lizenz nicht")
	}
	// Der ganze Schlüssel wird NICHT gesucht (er stünde in URL und Logs) und nie
	// vollständig ins Suchfeld zurückgeschrieben.
	html := f.get(t, "/licences?q="+url.QueryEscape(fakeKey))
	if strings.Contains(html, "ZZZ Panel-Test GmbH") {
		t.Error("die Suche nach dem ganzen Schlüssel trifft noch — sie soll nur den Anfang akzeptieren")
	}
	if strings.Contains(html, fakeKey) {
		t.Error("der gesuchte ganze Schlüssel steht wieder im HTML")
	}
}

func TestPanelDB_RevealKeyOnlyWithCSRF(t *testing.T) {
	f := panelDB(t)
	if rec := f.post("/licences/"+f.licID+"/key", false); rec.Code != http.StatusForbidden {
		t.Fatalf("ohne CSRF: %d, erwartet 403", rec.Code)
	}
	rec := f.post("/licences/"+f.licID+"/key", true)
	if rec.Code != http.StatusOK || rec.Body.String() != fakeKey {
		t.Fatalf("mit CSRF: %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("der Schlüssel kommt ohne Cache-Control: no-store")
	}
	if rec := f.post("/licences/00000000-0000-0000-0000-000000000000/key", true); rec.Code != http.StatusNotFound {
		t.Errorf("unbekannte Lizenz: %d, erwartet 404", rec.Code)
	}
}

func TestPanelDB_VoidedInvoiceVisibleAndStateHonest(t *testing.T) {
	f := panelDB(t)
	detail := f.get(t, "/subscriptions/"+f.subID)
	if !strings.Contains(detail, "/invoices/ZZZ-PANEL-VOID/pdf") || !strings.Contains(detail, ">storniert</span>") {
		t.Error("die Abo-Seite zeigt die stornierte Rechnung nicht als storniert")
	}
	if !strings.Contains(detail, "Rechnung storniert") {
		t.Error("der Status sagt nicht „Rechnung storniert“, obwohl die jüngste Rechnung storniert ist")
	}
	if !strings.Contains(f.get(t, "/invoices"), "ZZZ-PANEL-VOID") {
		t.Error("/invoices zeigt die stornierte Rechnung nicht")
	}
	// Storniert zählt nicht als aktiv: nicht in „Aktive Abos" auf der Übersicht.
	dash := f.get(t, "/")
	active := dash[strings.Index(dash, "<h2>Aktive Abos</h2>"):]
	if strings.Contains(active, "ZZZ Panel-Test GmbH") {
		t.Error("ein Abo mit stornierter Rechnung steht unter „Aktive Abos“")
	}
}

func TestPanelDB_RevokeAllThenHint(t *testing.T) {
	f := panelDB(t)
	rec := f.post("/subscriptions/"+f.subID+"/revoke-all", true)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("revoke-all: %d", rec.Code)
	}
	loc, _ := url.QueryUnescape(rec.Header().Get("Location"))
	if !strings.Contains(loc, "Abo auch kündigen? Sonst kommt am") {
		t.Errorf("nach dem Sperren fehlt die Rückfrage zur Kündigung: %s", loc)
	}
	detail := f.get(t, "/subscriptions/"+f.subID)
	if !strings.Contains(detail, ">gesperrt</span></div>") {
		t.Error("nach dem Sperren aller Schlüssel sagt der Status nicht „gesperrt“")
	}
}

func TestPanelDB_CancelStillNeedsCSRF(t *testing.T) {
	f := panelDB(t)
	if rec := f.post("/subscriptions/"+f.subID+"/cancel", false); rec.Code != http.StatusForbidden {
		t.Fatalf("Kündigen ohne CSRF: %d, erwartet 403", rec.Code)
	}
	var cancelled bool
	_ = f.pool.QueryRow(context.Background(),
		`SELECT cancelled_at IS NOT NULL FROM billing_quote_requests WHERE id = $1::uuid`, f.subID).Scan(&cancelled)
	if cancelled {
		t.Fatal("das Abo wurde OHNE CSRF-Token gekündigt")
	}
	if rec := f.post("/subscriptions/"+f.subID+"/cancel", true); rec.Code != http.StatusSeeOther {
		t.Fatalf("Kündigen mit CSRF: %d", rec.Code)
	}
	detail := f.get(t, "/subscriptions/"+f.subID)
	if !strings.Contains(detail, "gekündigt (läuft bis") {
		t.Error("ein gekündigtes Abo nennt nicht, bis wann der Schlüssel läuft")
	}
}

// TestPanelDB_SidebarCountMatchesLive: Die Seitenleiste zählt mit derselben Regel wie
// deriveState(...).Live. chrome() verschluckt Fehler der Zähl-Query (dann stehen
// überall Nullen) — deshalb wird sie hier direkt aufgerufen.
func TestPanelDB_SidebarCountMatchesLive(t *testing.T) {
	f := panelDB(t)
	ctx := context.Background()
	before, err := f.h.counts(ctx)
	if err != nil {
		t.Fatalf("Zähl-Query der Seitenleiste schlägt fehl: %v", err)
	}
	// Storno zurücknehmen: Jetzt ist das Abo aktiv und muss mitzählen.
	if _, err := f.pool.Exec(ctx, `DELETE FROM billing_invoices WHERE lexware_invoice_id = 'ZZZ-PANEL-VOID'`); err != nil {
		t.Fatal(err)
	}
	live, err := f.h.counts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if live.Subs != before.Subs+1 {
		t.Errorf("aktives Abo nicht gezählt: vorher %d, jetzt %d", before.Subs, live.Subs)
	}
	// Alle Schlüssel gesperrt: zählt nicht mehr.
	if rec := f.post("/subscriptions/"+f.subID+"/revoke-all", true); rec.Code != http.StatusSeeOther {
		t.Fatalf("revoke-all: %d", rec.Code)
	}
	revoked, err := f.h.counts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if revoked.Subs != before.Subs {
		t.Errorf("gesperrtes Abo zählt noch als aktiv: %d, erwartet %d", revoked.Subs, before.Subs)
	}
}

// TestPanelDB_PortalLinkNeverInARedirect: Der einmalige Portal-Link stand früher in
// ?flash= des Redirects — damit in Adresszeile, Verlauf und Logs.
func TestPanelDB_PortalLinkNeverInARedirect(t *testing.T) {
	f := panelDB(t)
	rec := f.post("/subscriptions/"+f.subID+"/portal", true)
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Fatalf("Portal-Link per Redirect: Location = %q", loc)
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "https://billing.test/") {
		t.Fatalf("der neue Link wird nicht angezeigt: %d", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("die Seite mit dem Link kommt ohne Cache-Control: no-store")
	}
}
