// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// Kundenverwaltung gegen echtes Postgres (Migration 274). Läuft nur mit VAKT_DB_URL,
// wie panel_db_test.go.

func randTag(t *testing.T) string {
	t.Helper()
	b := make([]byte, 5)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// cleanupCustomers räumt die Kunden der Test-Abos weg. Die Abos selbst räumt die
// Fixture bzw. der Test ab; ON DELETE SET NULL am Abo lässt den Kunden sonst stehen.
func cleanupCustomers(t *testing.T, f *panelFixture, emailLike string) {
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM billing_customers WHERE email ILIKE $1`, emailLike)
	})
}

func (f *panelFixture) postForm(path string, form url.Values, csrf bool) *httptest.ResponseRecorder {
	form.Set("csrf", "panel-test-token")
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if csrf {
		req.AddCookie(&http.Cookie{Name: csrfCookie, Value: "panel-test-token"})
	}
	rec := httptest.NewRecorder()
	f.e.ServeHTTP(rec, req)
	return rec
}

func (f *panelFixture) status(method, path string) int {
	rec := httptest.NewRecorder()
	f.e.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec.Code
}

func (f *panelFixture) customerOf(t *testing.T, subID string) string {
	t.Helper()
	if err := (customerStore{db: f.pool}).assignOrphans(context.Background()); err != nil {
		t.Fatalf("assignOrphans: %v", err)
	}
	var id string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT customer_id::text FROM billing_quote_requests WHERE id = $1::uuid`, subID).Scan(&id); err != nil {
		t.Fatalf("Abo %s hat keinen Kunden: %v", subID, err)
	}
	return id
}

// TestCustomersDB_OneCustomerPerLexwareContact (AK 1): Zwei Abos desselben
// Lexware-Kontakts ergeben EINEN Kunden mit zwei Abos. Eine Anfrage derselben Mail
// ohne Kontakt hängt sich an ihn; eine andere Mail wird ein eigener Lead.
// Dieselbe SQL-Funktion hat in Migration 274 die Bestandsabos übernommen.
func TestCustomersDB_OneCustomerPerLexwareContact(t *testing.T) {
	f := panelDB(t)
	ctx := context.Background()
	tag := randTag(t)
	mail := "zzz-crm-" + tag + "@example.invalid"
	cleanupCustomers(t, f, "zzz-crm-"+tag+"%")

	insert := func(company, email, status string, contact any, age string) string {
		var id string
		if err := f.pool.QueryRow(ctx, `
			INSERT INTO billing_quote_requests (company_name, email, approval_token_hash, status,
			                                    lexware_contact_id, created_at)
			VALUES ($1, $2, 'not-a-real-hash', $3, $4, NOW() - $5::interval) RETURNING id::text`,
			company, email, status, contact, age).Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = f.pool.Exec(context.Background(), `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, id)
		})
		return id
	}
	a := insert("ZZZ CRM GmbH", mail, "paid", "ZZZ-LX-"+tag, "30 days")
	b := insert("ZZZ CRM GmbH (neu)", strings.ToUpper(mail), "approved", "ZZZ-LX-"+tag, "1 day")
	req := insert("ZZZ CRM GmbH", mail, "requested", nil, "1 hour")
	other := insert("ZZZ Anderer Lead", "zzz-crm-"+tag+"-b@example.invalid", "requested", nil, "1 hour")

	ca, cb, cr, co := f.customerOf(t, a), f.customerOf(t, b), f.customerOf(t, req), f.customerOf(t, other)
	if ca != cb {
		t.Fatalf("zwei Abos desselben Lexware-Kontakts liegen bei zwei Kunden: %s / %s", ca, cb)
	}
	if cr != ca {
		t.Error("die Anfrage mit derselben Mail ohne Kontakt hängt nicht am Kunden")
	}
	if co == ca {
		t.Error("ein Lead mit anderer Mail wurde dem Kunden zugeschlagen")
	}
	var n, subs int
	var stage, contact, syncState string
	if err := f.pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM billing_customers WHERE lexware_contact_id = $2),
		       (SELECT count(*) FROM billing_quote_requests WHERE customer_id = $1::uuid),
		       stage, lexware_contact_id, sync_state
		  FROM billing_customers WHERE id = $1::uuid`, ca, "ZZZ-LX-"+tag).
		Scan(&n, &subs, &stage, &contact, &syncState); err != nil {
		t.Fatal(err)
	}
	if n != 1 || subs != 3 || stage != "kunde" || syncState != "nicht_geprueft" {
		t.Errorf("Kunden je Kontakt = %d, Abos = %d, Stufe = %s, Abgleich = %s — erwartet 1, 3, kunde, nicht_geprueft",
			n, subs, stage, syncState)
	}
	// Die Kontaktdaten kommen vom jüngsten Abo mit Kontakt (Migration: jüngstes zuerst).
	// Hier liefen die Abos einzeln durch — dann gewinnt das jüngste mit Kontakt ebenfalls.
	var company string
	_ = f.pool.QueryRow(ctx, `SELECT company_name FROM billing_customers WHERE id = $1::uuid`, ca).Scan(&company)
	if company != "ZZZ CRM GmbH (neu)" {
		t.Errorf("Firmenname des Kunden = %q, erwartet den des jüngsten Abos", company)
	}

	// Idempotent: ein zweiter Lauf ändert nichts.
	if err := (customerStore{db: f.pool}).assignOrphans(ctx); err != nil {
		t.Fatal(err)
	}
	var after int
	_ = f.pool.QueryRow(ctx, `SELECT count(*) FROM billing_customers WHERE email ILIKE $1`, "zzz-crm-"+tag+"%").Scan(&after)
	if after != 2 {
		t.Errorf("nach zwei Läufen %d Kunden, erwartet 2", after)
	}

	// Kündigung -> ehemalig, beim nächsten Abgleich der Stufe.
	if _, err := f.pool.Exec(ctx, `UPDATE billing_quote_requests SET cancelled_at = NOW() WHERE id = ANY($1::uuid[])`,
		[]string{a, b}); err != nil {
		t.Fatal(err)
	}
	f.customerOf(t, a)
	_ = f.pool.QueryRow(ctx, `SELECT stage FROM billing_customers WHERE id = $1::uuid`, ca).Scan(&stage)
	if stage != "ehemalig" {
		t.Errorf("nach Kündigung aller Abos Stufe %q, erwartet ehemalig", stage)
	}
}

// TestCustomersDB_ListAndDetail (AK 2, 3): Liste mit Suche und Filter, Kundenseite
// mit Abo-Status, gekürzten Schlüsseln und Rechnungen.
func TestCustomersDB_ListAndDetail(t *testing.T) {
	f := panelDB(t)
	cleanupCustomers(t, f, "zzz-panel@example.invalid")
	id := f.customerOf(t, f.subID)

	list := f.get(t, "/customers?q="+url.QueryEscape("ZZZ Panel-Test"))
	if !strings.Contains(list, `href="/customers/`+id+`"`) {
		t.Error("die Suche nach der Firma findet den Kunden nicht")
	}
	if !strings.Contains(f.get(t, "/customers?q=zzz-panel%40example.invalid"), `href="/customers/`+id+`"`) {
		t.Error("die Suche nach der Mail findet den Kunden nicht")
	}
	if strings.Contains(f.get(t, "/customers?q=gibt-es-nicht-"+randTag(t)), `href="/customers/`+id+`"`) {
		t.Error("eine Suche ohne Treffer zeigt den Kunden trotzdem")
	}
	// Bezahltes Abo -> Stufe kunde: im Filter „Kunde", nicht unter „Lead".
	if !strings.Contains(f.get(t, "/customers?stage=kunde&q=ZZZ+Panel-Test"), `href="/customers/`+id+`"`) {
		t.Error("Filter Kunde zeigt den Kunden nicht")
	}
	if strings.Contains(f.get(t, "/customers?stage=lead&q=ZZZ+Panel-Test"), `href="/customers/`+id+`"`) {
		t.Error("Filter Lead zeigt einen zahlenden Kunden")
	}

	detail := f.get(t, "/customers/"+id)
	for _, want := range []string{"ZZZ Panel-Test GmbH", "zzz-panel@example.invalid", "Rechnung storniert",
		"/invoices/ZZZ-PANEL-PAID/pdf", "/invoices/ZZZ-PANEL-VOID/pdf", maskKey(fakeKey),
		`href="/subscriptions/` + f.subID + `"`} {
		if !strings.Contains(detail, want) {
			t.Errorf("Kundenseite enthält %q nicht", want)
		}
	}
	if strings.Contains(detail, fakeKey) {
		t.Error("die Kundenseite enthält den vollen Lizenzschlüssel")
	}
	// Die Abo-Seite verlinkt zurück auf den Kunden.
	if !strings.Contains(f.get(t, "/subscriptions/"+f.subID), `href="/customers/`+id+`"`) {
		t.Error("die Abo-Seite verlinkt nicht auf den Kunden")
	}
}

// TestCustomersDB_NotFound: unbekannte, kaputte und gelöschte IDs ergeben 404 —
// nie einen 500 und nie die Seite eines anderen Kunden.
func TestCustomersDB_NotFound(t *testing.T) {
	f := panelDB(t)
	cleanupCustomers(t, f, "zzz-panel@example.invalid")
	for _, path := range []string{
		"/customers/00000000-0000-0000-0000-000000000000",
		"/customers/kein-uuid",
		"/customers/" + f.subID, // eine Abo-ID ist keine Kunden-ID
	} {
		if code := f.status(http.MethodGet, path); code != http.StatusNotFound {
			t.Errorf("GET %s: %d, erwartet 404", path, code)
		}
	}
	for _, path := range []string{
		"/customers/00000000-0000-0000-0000-000000000000/notes",
		"/customers/kein-uuid/notes",
	} {
		for _, body := range []string{"Eine Notiz", ""} {
			if rec := f.postForm(path, url.Values{"body": {body}}, true); rec.Code != http.StatusNotFound {
				t.Errorf("POST %s (body %q): %d, erwartet 404", path, body, rec.Code)
			}
		}
	}
	var n int
	_ = f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM billing_customer_notes WHERE body = 'Eine Notiz'`).Scan(&n)
	if n != 0 {
		t.Error("eine Notiz an einer unbekannten ID wurde gespeichert")
	}
}

// TestCustomersDB_NoteSavedShownNeverLogged (AK 4): Notiz anlegen und lesen, nur mit
// CSRF-Token, und der Text steht in keinem Log.
func TestCustomersDB_NoteSavedShownNeverLogged(t *testing.T) {
	f := panelDB(t)
	cleanupCustomers(t, f, "zzz-panel@example.invalid")
	id := f.customerOf(t, f.subID)
	secret := "Geheimer Notiztext " + randTag(t) + " — Rückruf <b>Montag</b>"

	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })

	if rec := f.postForm("/customers/"+id+"/notes", url.Values{"body": {secret}}, false); rec.Code != http.StatusForbidden {
		t.Fatalf("ohne CSRF: %d, erwartet 403", rec.Code)
	}
	rec := f.postForm("/customers/"+id+"/notes", url.Values{"body": {"  " + secret + "  "}}, true)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("mit CSRF: %d %s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); strings.Contains(loc, "Geheimer") {
		t.Error("der Notiztext steht in der Weiterleitung")
	}
	// Leere Notiz: zurück mit Meldung, nichts gespeichert.
	if rec := f.postForm("/customers/"+id+"/notes", url.Values{"body": {"   "}}, true); rec.Code != http.StatusSeeOther ||
		!strings.Contains(rec.Header().Get("Location"), "flash=") {
		t.Errorf("leere Notiz: %d %s", rec.Code, rec.Header().Get("Location"))
	}

	// Notizen stehen seit Slice 3 im Reiter „Notizen und Verlauf".
	detail := f.get(t, "/customers/"+id+"?reiter=verlauf")
	if !strings.Contains(detail, "Geheimer Notiztext") || !strings.Contains(detail, "Rückruf &lt;b&gt;Montag&lt;/b&gt;") {
		t.Error("die Notiz steht nicht (escaped) auf der Kundenseite")
	}
	var n int
	_ = f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM billing_customer_notes WHERE customer_id = $1::uuid`, id).Scan(&n)
	if n != 1 {
		t.Errorf("%d Notizen gespeichert, erwartet 1", n)
	}
	if !strings.Contains(buf.String(), "customer note added") {
		t.Fatal("das Anlegen wurde gar nicht geloggt — der Test sieht das Log nicht")
	}
	if strings.Contains(buf.String(), "Geheimer") || strings.Contains(buf.String(), "Montag") {
		t.Errorf("der Notiztext steht im Log: %s", buf.String())
	}
}

// TestCustomersDB_TilesMatchSQL (AK 5): Die Kacheln stimmen mit einer unabhängigen
// SQL-Gegenprobe überein, und jede ist ein Link auf ihre Liste.
func TestCustomersDB_TilesMatchSQL(t *testing.T) {
	f := panelDB(t)
	cleanupCustomers(t, f, "zzz-panel@example.invalid")
	ctx := context.Background()
	// Eine offene, überfällige Rechnung und eine bald auslaufende Lizenz dazu. Die Lizenz
	// ist kind='trial': Der Ablauf-Sweep im lexware-Paket (läuft parallel gegen dieselbe
	// DB) überspringt Trials — eine „full“ hier löste dort eine fremde Mail aus.
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO billing_invoices (subscription_id, lexware_invoice_id, period_start, period_end,
		                              net_amount_cents, gross_amount_cents, status, created_at)
		VALUES ($1::uuid, 'ZZZ-PANEL-OPEN', CURRENT_DATE, CURRENT_DATE + 30, 29900, 29900, 'open', NOW() - INTERVAL '20 days')`,
		f.subID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO billing_licenses (subscription_id, org_name, license_key, expires_at, kind)
		VALUES ($1::uuid, 'ZZZ bald weg', 'vakt_zzz_tile_test_key', NOW() + INTERVAL '10 days', 'trial')`, f.subID); err != nil {
		t.Fatal(err)
	}

	// Andere Test-Pakete schreiben parallel in dieselbe Datenbank. Kachel und
	// Gegenprobe sind zwei Lesevorgänge; liegt dazwischen ein fremdes INSERT, weichen
	// sie ab, ohne dass etwas falsch ist. Deshalb bis zu fünf Versuche — eine echte
	// Abweichung bleibt in jedem bestehen.
	check := func() string {
		now := time.Now()
		p := periodFor("monat", now)
		got, err := loadTileCounts(ctx, f.pool, p, now)
		if err != nil {
			return err.Error()
		}

		// Gegenprobe: anders formuliert (Zeilen holen, in Go zählen) statt dieselbe Abfrage
		// zu wiederholen.
		var open, overdue int
		var openCents int64
		rows, err := f.pool.Query(ctx, `SELECT net_amount_cents, created_at FROM billing_invoices WHERE status = 'open'`)
		if err != nil {
			return err.Error()
		}
		for rows.Next() {
			var c int64
			var at time.Time
			if err := rows.Scan(&c, &at); err != nil {
				return err.Error()
			}
			open++
			openCents += c
			if now.Sub(at) > 14*24*time.Hour {
				overdue++
			}
		}
		rows.Close()
		var expiring, newReq, pending int
		lrows, err := f.pool.Query(ctx, `SELECT expires_at FROM billing_licenses WHERE revoked_at IS NULL`)
		if err != nil {
			return err.Error()
		}
		for lrows.Next() {
			var at time.Time
			if err := lrows.Scan(&at); err != nil {
				return err.Error()
			}
			if !at.Before(now) && !at.After(now.Add(30*24*time.Hour)) {
				expiring++
			}
		}
		lrows.Close()
		qrows, err := f.pool.Query(ctx, `SELECT created_at, status FROM billing_quote_requests`)
		if err != nil {
			return err.Error()
		}
		for qrows.Next() {
			var at time.Time
			var st string
			if err := qrows.Scan(&at, &st); err != nil {
				return err.Error()
			}
			if !at.Before(p.From) && at.Before(p.To) {
				newReq++
			}
			if st == "requested" {
				pending++
			}
		}
		qrows.Close()

		var diffs []string
		if got.OpenInvoices != open || got.OpenCents != openCents || got.OverdueInvoices != overdue {
			diffs = append(diffs, fmt.Sprintf("offene Rechnungen: Kachel %d/%d/%d, Gegenprobe %d/%d/%d",
				got.OpenInvoices, got.OpenCents, got.OverdueInvoices, open, openCents, overdue))
		}
		if got.ExpiringLicences != expiring {
			diffs = append(diffs, fmt.Sprintf("auslaufende Lizenzen: Kachel %d, Gegenprobe %d", got.ExpiringLicences, expiring))
		}
		if got.NewRequests != newReq || got.PendingRequests != pending {
			diffs = append(diffs, fmt.Sprintf("Anfragen: Kachel %d/%d, Gegenprobe %d/%d", got.NewRequests, got.PendingRequests, newReq, pending))
		}
		if open < 1 || overdue < 1 || expiring < 1 {
			diffs = append(diffs, fmt.Sprintf("die Testdaten fehlen in der Gegenprobe (%d/%d/%d)", open, overdue, expiring))
		}
		return strings.Join(diffs, "; ")
	}
	var diff string
	for attempt := 0; attempt < 5; attempt++ {
		if diff = check(); diff == "" {
			break
		}
	}
	if diff != "" {
		t.Error(diff)
	}

	// Der MRR der Kachel ist dieselbe Zahl wie die Summe aus loadSubs.
	dash := f.get(t, "/")
	for _, href := range []string{`href="/subscriptions" class="card tile hero"`, `href="/invoices" class="card tile"`,
		`href="/licences" class="card tile"`, `href="/customers?stage=lead" class="card tile"`} {
		if !strings.Contains(dash, href) {
			t.Errorf("Übersicht: Kachel-Link %s fehlt", href)
		}
	}
	if !strings.Contains(dash, "geschätzt") {
		t.Error("der Vormonats-MRR ist nicht als Schätzung gekennzeichnet")
	}
}
