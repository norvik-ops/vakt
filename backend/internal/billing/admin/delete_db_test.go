// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Löschen im Panel (Story Abschnitt 11) gegen echtes Postgres mit Migration 276. Läuft
// nur mit VAKT_DB_URL, wie panel_db_test.go. Die Fixture (panelDB) bringt ein bezahltes
// Abo mit echter Rechnung und nicht gesperrtem Schlüssel mit — der Fall, der NIE
// gelöscht werden darf.

// newDelSub legt ein Abo an, ordnet es einem Kunden zu und räumt beides am Ende ab.
func newDelSub(t *testing.T, f *panelFixture, mail, status string, free bool) (subID, customerID string) {
	t.Helper()
	ctx := context.Background()
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO billing_quote_requests (company_name, email, approval_token_hash, status, product, interval, is_free)
		VALUES ('ZZZ Löschtest', $1, 'not-a-real-hash', $2, 'pro', 'year', $3) RETURNING id::text`,
		mail, status, free).Scan(&subID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, subID)
	})
	return subID, f.customerOf(t, subID)
}

func (f *panelFixture) addLicence(t *testing.T, subID string, revoked bool) string {
	t.Helper()
	var id string
	if err := f.pool.QueryRow(context.Background(), `
		INSERT INTO billing_licenses (subscription_id, org_name, license_key, expires_at, kind, revoked_at)
		VALUES ($1::uuid, 'ZZZ Löschtest', 'vakt_zzz_test', NOW() + INTERVAL '30 days', 'full',
		        CASE WHEN $2 THEN NOW() END)
		RETURNING id::text`, subID, revoked).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *panelFixture) addInvoice(t *testing.T, subID, lexwareID string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `
		INSERT INTO billing_invoices (subscription_id, lexware_invoice_id, period_start, period_end,
		                              net_amount_cents, status, paid_at)
		VALUES ($1::uuid, $2, CURRENT_DATE, CURRENT_DATE + 365, 0, 'paid', NOW())`, subID, lexwareID); err != nil {
		t.Fatal(err)
	}
}

func (f *panelFixture) exists(t *testing.T, table, id string) bool {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM `+table+` WHERE id = $1::uuid`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

func confirmed() url.Values { return url.Values{"confirm": {"ja"}} }

// TestDeleteDB_FreeLicenceWithRevokedKey: Eine Freilizenz mit gesperrtem Schlüssel und
// 0-€-Zeile verschwindet samt Schlüssel und Zeile. Der Kunde bleibt und ist wieder Lead.
func TestDeleteDB_FreeLicenceWithRevokedKey(t *testing.T) {
	f := panelDB(t)
	ctx := context.Background()
	tag := randTag(t)
	mail := "zzz-del-" + tag + "@example.invalid"
	cleanupCustomers(t, f, "zzz-del-"+tag+"%")
	buf := captureLog(t)

	sub, cust := newDelSub(t, f, mail, "paid", true)
	lic := f.addLicence(t, sub, true)
	f.addInvoice(t, sub, "free:"+sub+":2026-12-01")
	if _, err := f.pool.Exec(ctx, `UPDATE billing_customers SET stage = billing_derive_stage(id) WHERE id = $1::uuid`, cust); err != nil {
		t.Fatal(err)
	}

	page := f.get(t, "/subscriptions/"+sub)
	for _, want := range []string{`id="loeschen"`, `action="/subscriptions/` + sub + `/delete"`, "<strong>1</strong> gesperrter Schlüssel",
		"Freilizenz-Zeitraum", "bis zu 30 Tage"} {
		if !strings.Contains(page, want) {
			t.Errorf("Abo-Seite: %q fehlt", want)
		}
	}

	// Ohne Häkchen: nichts gelöscht.
	if rec := f.postForm("/subscriptions/"+sub+"/delete", url.Values{}, true); rec.Code != http.StatusSeeOther || !f.exists(t, "billing_quote_requests", sub) {
		t.Fatalf("ohne Bestätigung: %d, Abo noch da: %v", rec.Code, f.exists(t, "billing_quote_requests", sub))
	}
	rec := f.postForm("/subscriptions/"+sub+"/delete", confirmed(), true)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/subscriptions?flash=") {
		t.Fatalf("löschen: %d → %s", rec.Code, rec.Header().Get("Location"))
	}
	if f.exists(t, "billing_quote_requests", sub) || f.exists(t, "billing_licenses", lic) {
		t.Error("Abo oder Schlüssel stehen noch da")
	}
	var invoices int
	_ = f.pool.QueryRow(ctx, `SELECT count(*) FROM billing_invoices WHERE subscription_id = $1::uuid`, sub).Scan(&invoices)
	if invoices != 0 {
		t.Errorf("%d 0-€-Zeilen stehen noch da", invoices)
	}
	var stage string
	if err := f.pool.QueryRow(ctx, `SELECT stage FROM billing_customers WHERE id = $1::uuid`, cust).Scan(&stage); err != nil {
		t.Fatalf("der Kunde ist mitgelöscht worden: %v", err)
	}
	if stage != "lead" {
		t.Errorf("Stufe nach dem Löschen: %s, erwartet lead", stage)
	}
	if strings.Contains(buf.String(), mail) || strings.Contains(buf.String(), "ZZZ Löschtest") {
		t.Errorf("Kundendaten im Log: %s", buf.String())
	}
}

// TestDeleteDB_Refusals: Löschen mit Rechnung, mit aktiver Lizenz, während der Freigabe
// und ohne CSRF wird abgelehnt — und es bleibt alles stehen.
func TestDeleteDB_Refusals(t *testing.T) {
	f := panelDB(t)
	ctx := context.Background()
	tag := randTag(t)
	cleanupCustomers(t, f, "zzz-del-"+tag+"%")
	store := customerStore{db: f.pool}

	// Die Fixture: bezahlt, echte Rechnung, aktiver Schlüssel.
	if _, err := store.deleteSubscription(ctx, f.subID); !errors.Is(err, errSubNotDeletable) {
		t.Errorf("Abo mit Rechnung: %v, erwartet errSubNotDeletable", err)
	}
	rec := f.postForm("/subscriptions/"+f.subID+"/delete", confirmed(), true)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), urlq("Nicht gelöscht")) {
		t.Errorf("Abo mit Rechnung per Formular: %d → %s", rec.Code, rec.Header().Get("Location"))
	}
	if !f.exists(t, "billing_quote_requests", f.subID) {
		t.Fatal("das Abo mit Rechnung ist gelöscht worden")
	}
	if page := f.get(t, "/subscriptions/"+f.subID); strings.Contains(page, "/delete\"") || !strings.Contains(page, "Löschen geht nicht") {
		t.Error("die Abo-Seite bietet Löschen für ein Abo mit Rechnung an oder sagt nicht, warum nicht")
	}

	// Nur eine Rechnungsnummer am Abo selbst (die Zeile in billing_invoices fehlt) reicht.
	numbered, _ := newDelSub(t, f, "zzz-del-"+tag+"-nr@example.invalid", "requested", false)
	if _, err := f.pool.Exec(ctx, `UPDATE billing_quote_requests SET lexware_invoice_id = 'ZZZ-RE-1' WHERE id = $1::uuid`, numbered); err != nil {
		t.Fatal(err)
	}
	if _, err := store.deleteSubscription(ctx, numbered); !errors.Is(err, errSubNotDeletable) {
		t.Errorf("Rechnungsnummer am Abo: %v, erwartet errSubNotDeletable", err)
	}

	// Keine Rechnung, aber ein aktiver Schlüssel.
	active, _ := newDelSub(t, f, "zzz-del-"+tag+"-a@example.invalid", "paid", true)
	activeLic := f.addLicence(t, active, false)
	if _, err := store.deleteSubscription(ctx, active); !errors.Is(err, errSubNotDeletable) {
		t.Errorf("Abo mit aktivem Schlüssel: %v, erwartet errSubNotDeletable", err)
	}
	if _, err := store.deleteLicence(ctx, activeLic); !errors.Is(err, errLicenceActive) {
		t.Errorf("aktive Lizenz löschen: %v, erwartet errLicenceActive", err)
	}

	// Gesperrter Schlüssel an einem Abo MIT Rechnung: bleibt als Nachweis.
	if _, err := f.pool.Exec(ctx, `UPDATE billing_licenses SET revoked_at = NOW() WHERE id = $1::uuid`, f.licID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.deleteLicence(ctx, f.licID); !errors.Is(err, errLicenceInvoiced) {
		t.Errorf("gesperrte Lizenz am Abo mit Rechnung: %v, erwartet errLicenceInvoiced", err)
	}
	if !f.exists(t, "billing_licenses", f.licID) {
		t.Fatal("der Schlüssel am Abo mit Rechnung ist gelöscht worden")
	}

	// Mitten in der Freigabe: weder Abo noch Lead lässt sich löschen.
	approving, cust := newDelSub(t, f, "zzz-del-"+tag+"-f@example.invalid", "requested", false)
	if _, err := f.pool.Exec(ctx, `UPDATE billing_quote_requests SET status = 'approving' WHERE id = $1::uuid`, approving); err != nil {
		t.Fatal(err)
	}
	if _, err := store.deleteSubscription(ctx, approving); !errors.Is(err, errSubApproving) {
		t.Errorf("Abo in der Freigabe: %v, erwartet errSubApproving", err)
	}
	if _, err := store.deleteLead(ctx, cust); !errors.Is(err, errSubApproving) {
		t.Errorf("Lead mit Anfrage in der Freigabe: %v, erwartet errSubApproving", err)
	}
	if page := f.get(t, "/subscriptions/"+approving); !strings.Contains(page, "wird gerade freigegeben") {
		t.Error("die Abo-Seite zeigt die laufende Freigabe nicht")
	}

	// Ohne CSRF: 403, nichts gelöscht — auch für ein löschbares Abo.
	plain, _ := newDelSub(t, f, "zzz-del-"+tag+"-c@example.invalid", "requested", false)
	revokedLic := f.addLicence(t, plain, true)
	for _, path := range []string{"/subscriptions/" + plain + "/delete", "/licences/" + revokedLic + "/delete"} {
		if rec := f.postForm(path, confirmed(), false); rec.Code != http.StatusForbidden {
			t.Errorf("%s ohne CSRF: %d, erwartet 403", path, rec.Code)
		}
	}
	if !f.exists(t, "billing_quote_requests", plain) || !f.exists(t, "billing_licenses", revokedLic) {
		t.Error("ohne CSRF wurde etwas gelöscht")
	}

	// Kaputte IDs: 404, kein Postgres-Fehler.
	for _, path := range []string{"/subscriptions/keine-uuid/delete", "/licences/keine-uuid/delete",
		"/customers/keine-uuid/notes/keine-uuid/delete", "/followups/keine-uuid/delete"} {
		if rec := f.postForm(path, confirmed(), true); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d, erwartet 404", path, rec.Code)
		}
	}
}

// TestDeleteDB_RevokedLicenceAndRequest: Ein gesperrter Schlüssel an einem Abo ohne
// Rechnung lässt sich einzeln löschen (aus der Lizenzliste zurück dorthin); danach
// die Anfrage selbst, deren Kunde als Lead stehen bleibt.
func TestDeleteDB_RevokedLicenceAndRequest(t *testing.T) {
	f := panelDB(t)
	tag := randTag(t)
	cleanupCustomers(t, f, "zzz-del-"+tag+"%")

	sub, cust := newDelSub(t, f, "zzz-del-"+tag+"@example.invalid", "requested", false)
	lic := f.addLicence(t, sub, true)
	if page := f.get(t, "/licences"); !strings.Contains(page, `action="/licences/`+lic+`/delete"`) {
		t.Error("die Lizenzliste bietet Löschen für den gesperrten Schlüssel nicht an")
	}
	if page := f.get(t, "/licences"); strings.Contains(page, `action="/licences/`+f.licID+`/delete"`) {
		t.Error("die Lizenzliste bietet Löschen für einen aktiven Schlüssel an")
	}
	rec := f.postForm("/licences/"+lic+"/delete", url.Values{"confirm": {"ja"}, "back": {"liste"}}, true)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/licences?flash=") {
		t.Fatalf("Lizenz löschen: %d → %s", rec.Code, rec.Header().Get("Location"))
	}
	if f.exists(t, "billing_licenses", lic) || !f.exists(t, "billing_quote_requests", sub) {
		t.Fatal("Schlüssel nicht gelöscht oder Abo mitgelöscht")
	}

	if rec := f.postForm("/subscriptions/"+sub+"/delete", confirmed(), true); rec.Code != http.StatusSeeOther {
		t.Fatalf("Anfrage löschen: %d", rec.Code)
	}
	if f.exists(t, "billing_quote_requests", sub) || !f.exists(t, "billing_customers", cust) {
		t.Error("Anfrage noch da oder Kunde mitgelöscht")
	}
}

// TestDeleteDB_NoteAndFollowup: Notiz und Wiedervorlage lassen sich löschen — nur mit
// Häkchen und nur die eigene Notiz des Kunden; Texte stehen in keinem Log.
func TestDeleteDB_NoteAndFollowup(t *testing.T) {
	f := panelDB(t)
	ctx := context.Background()
	tag := randTag(t)
	cleanupCustomers(t, f, "zzz-del-"+tag+"%")
	buf := captureLog(t)

	a := f.createLeadViaForm(t, url.Values{"company_name": {"ZZZ Notiz A " + tag}, "email": {"zzz-del-" + tag + "-a@example.invalid"},
		"note": {"Geheimer Notiztext " + tag}})
	b := f.createLeadViaForm(t, url.Values{"company_name": {"ZZZ Notiz B " + tag}, "email": {"zzz-del-" + tag + "-b@example.invalid"}})
	var note string
	if err := f.pool.QueryRow(ctx, `SELECT id::text FROM billing_customer_notes WHERE customer_id = $1::uuid`, a).Scan(&note); err != nil {
		t.Fatal(err)
	}
	if page := f.get(t, "/customers/"+a+"?reiter=verlauf"); !strings.Contains(page, `action="/customers/`+a+`/notes/`+note+`/delete"`) {
		t.Error("der Verlauf bietet Notiz löschen nicht an")
	}
	// Über den falschen Kunden: nicht gefunden, Notiz bleibt.
	if rec := f.postForm("/customers/"+b+"/notes/"+note+"/delete", confirmed(), true); rec.Code != http.StatusNotFound {
		t.Errorf("Notiz über fremden Kunden: %d, erwartet 404", rec.Code)
	}
	if rec := f.postForm("/customers/"+a+"/notes/"+note+"/delete", url.Values{}, true); rec.Code != http.StatusSeeOther || !f.exists(t, "billing_customer_notes", note) {
		t.Error("ohne Häkchen gelöscht oder falsche Antwort")
	}
	if rec := f.postForm("/customers/"+a+"/notes/"+note+"/delete", confirmed(), false); rec.Code != http.StatusForbidden {
		t.Errorf("Notiz ohne CSRF: %d, erwartet 403", rec.Code)
	}
	if rec := f.postForm("/customers/"+a+"/notes/"+note+"/delete", confirmed(), true); rec.Code != http.StatusSeeOther || f.exists(t, "billing_customer_notes", note) {
		t.Errorf("Notiz löschen: %d, noch da: %v", rec.Code, f.exists(t, "billing_customer_notes", note))
	}

	if rec := f.postForm("/customers/"+a+"/followups", url.Values{"title": {"Nachfassen " + tag}, "due_on": {"2027-01-15"}}, true); rec.Code != http.StatusSeeOther {
		t.Fatalf("Wiedervorlage anlegen: %d", rec.Code)
	}
	var fu string
	if err := f.pool.QueryRow(ctx, `SELECT id::text FROM billing_followups WHERE customer_id = $1::uuid`, a).Scan(&fu); err != nil {
		t.Fatal(err)
	}
	if page := f.get(t, "/customers/"+a+"?reiter=wiedervorlagen"); !strings.Contains(page, `action="/followups/`+fu+`/delete"`) {
		t.Error("die Wiedervorlagen bieten Löschen nicht an")
	}
	if rec := f.postForm("/followups/"+fu+"/delete", confirmed(), false); rec.Code != http.StatusForbidden || !f.exists(t, "billing_followups", fu) {
		t.Errorf("Wiedervorlage ohne CSRF: %d", rec.Code)
	}
	rec := f.postForm("/followups/"+fu+"/delete", url.Values{"confirm": {"ja"}, "back": {"liste"}}, true)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/followups?flash=") || f.exists(t, "billing_followups", fu) {
		t.Errorf("Wiedervorlage löschen: %d → %s", rec.Code, rec.Header().Get("Location"))
	}
	if strings.Contains(buf.String(), "Geheimer Notiztext") || strings.Contains(buf.String(), "Nachfassen "+tag) {
		t.Errorf("Notiz- oder Titeltext im Log: %s", buf.String())
	}
}

// TestDeleteDB_CancelledHiddenByDefault: Gekündigte Abos stehen nicht in der Liste,
// bis „Gekündigte zeigen" gewählt ist — gelöscht wird dabei nichts.
func TestDeleteDB_CancelledHiddenByDefault(t *testing.T) {
	f := panelDB(t)
	tag := randTag(t)
	cleanupCustomers(t, f, "zzz-del-"+tag+"%")
	mail := "zzz-del-" + tag + "@example.invalid"
	sub, _ := newDelSub(t, f, mail, "paid", true)
	if _, err := f.pool.Exec(context.Background(), `UPDATE billing_quote_requests SET cancelled_at = NOW() WHERE id = $1::uuid`, sub); err != nil {
		t.Fatal(err)
	}
	if page := f.get(t, "/subscriptions?q="+url.QueryEscape(mail)); strings.Contains(page, "/subscriptions/"+sub+"\"") ||
		!strings.Contains(page, "Gekündigte zeigen (1)") {
		t.Error("ein gekündigtes Abo steht ohne Filter in der Liste, oder der Filter nennt es nicht")
	}
	if page := f.get(t, "/subscriptions?gekuendigte=1&q="+url.QueryEscape(mail)); !strings.Contains(page, "/subscriptions/"+sub+"\"") {
		t.Error("mit „Gekündigte zeigen“ fehlt das gekündigte Abo")
	}
	if !f.exists(t, "billing_quote_requests", sub) {
		t.Error("Ausblenden hat gelöscht")
	}
}

// TestDeleteDB_LexwareClaimBlocksDelete: Läuft am Abo ein Umwandeln oder Verlängern
// (lexware_claim) oder ist es unklar ausgegangen, lassen sich weder Abo noch Schlüssel
// löschen — sonst bliebe eine Rechnung in Lexware ohne Abo.
func TestDeleteDB_LexwareClaimBlocksDelete(t *testing.T) {
	f := panelDB(t)
	ctx := context.Background()
	tag := randTag(t)
	cleanupCustomers(t, f, "zzz-del-"+tag+"%")
	store := customerStore{db: f.pool}
	for _, claim := range []string{"converting", "renewing", "convert_unclear", "renew_unclear"} {
		sub, _ := newDelSub(t, f, "zzz-del-"+tag+"-"+claim+"@example.invalid", "paid", true)
		lic := f.addLicence(t, sub, true)
		if _, err := f.pool.Exec(ctx, `UPDATE billing_quote_requests SET lexware_claim = $2, claimed_at = NOW() WHERE id = $1::uuid`, sub, claim); err != nil {
			t.Fatal(err)
		}
		if _, err := store.deleteSubscription(ctx, sub); !errors.Is(err, errSubApproving) {
			t.Errorf("%s: Abo löschen: %v, erwartet errSubApproving", claim, err)
		}
		if _, err := store.deleteLicence(ctx, lic); !errors.Is(err, errSubApproving) {
			t.Errorf("%s: Lizenz löschen: %v, erwartet errSubApproving", claim, err)
		}
		if !f.exists(t, "billing_quote_requests", sub) || !f.exists(t, "billing_licenses", lic) {
			t.Fatalf("%s: trotz Anspruch gelöscht", claim)
		}
	}
}

// TestDeleteDB_ResetUnclear: „Zurück auf angefragt" bzw. „Sperre aufheben" nur bei
// unklarem Ausgang (oder einem Anspruch älter als zehn Minuten), mit Häkchen und CSRF.
// Ein regulär laufender Vorgang bleibt unberührt.
func TestDeleteDB_ResetUnclear(t *testing.T) {
	f := panelDB(t)
	ctx := context.Background()
	tag := randTag(t)
	cleanupCustomers(t, f, "zzz-del-"+tag+"%")
	set := func(sub, sql string) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, `UPDATE billing_quote_requests SET `+sql+` WHERE id = $1::uuid`, sub); err != nil {
			t.Fatal(err)
		}
	}
	state := func(sub string) (status string, claim *string) {
		t.Helper()
		if err := f.pool.QueryRow(ctx, `SELECT status, lexware_claim FROM billing_quote_requests WHERE id = $1::uuid`, sub).
			Scan(&status, &claim); err != nil {
			t.Fatal(err)
		}
		return
	}

	unclear, _ := newDelSub(t, f, "zzz-del-"+tag+"-u@example.invalid", "requested", false)
	set(unclear, `status = 'approval_unclear', claimed_at = NOW()`)
	page := f.get(t, "/subscriptions/"+unclear)
	if !strings.Contains(page, "Freigabe unklar — in Lexware prüfen") || !strings.Contains(page, `action="/subscriptions/`+unclear+`/claim-reset"`) {
		t.Error("die Abo-Seite zeigt „Freigabe unklar“ oder den Zurück-Knopf nicht")
	}
	if rec := f.postForm("/subscriptions/"+unclear+"/claim-reset", confirmed(), false); rec.Code != http.StatusForbidden {
		t.Errorf("ohne CSRF: %d, erwartet 403", rec.Code)
	}
	if rec := f.postForm("/subscriptions/"+unclear+"/claim-reset", url.Values{}, true); rec.Code != http.StatusSeeOther {
		t.Errorf("ohne Häkchen: %d", rec.Code)
	}
	if st, _ := state(unclear); st != "approval_unclear" {
		t.Fatalf("ohne CSRF/Häkchen zurückgesetzt: %s", st)
	}
	if rec := f.postForm("/subscriptions/"+unclear+"/claim-reset", confirmed(), true); rec.Code != http.StatusSeeOther {
		t.Fatalf("zurücksetzen: %d", rec.Code)
	}
	if st, _ := state(unclear); st != "requested" {
		t.Errorf("nach dem Zurücksetzen: %s, erwartet requested", st)
	}

	// Eine gerade laufende Freigabe (frisch beansprucht) bleibt unberührt …
	running, _ := newDelSub(t, f, "zzz-del-"+tag+"-r@example.invalid", "requested", false)
	set(running, `status = 'approving', claimed_at = NOW()`)
	if _, err := (customerStore{db: f.pool}).resetUnclear(ctx, running); !errors.Is(err, errNotUnclear) {
		t.Errorf("laufende Freigabe zurückgesetzt: %v", err)
	}
	if st, _ := state(running); st != "approving" {
		t.Errorf("laufende Freigabe: %s", st)
	}
	// … eine seit über zehn Minuten hängende gilt als unklar.
	set(running, `claimed_at = NOW() - INTERVAL '11 minutes'`)
	if what, err := (customerStore{db: f.pool}).resetUnclear(ctx, running); err != nil || what != "Freigabe" {
		t.Errorf("hängende Freigabe: %q, %v", what, err)
	}

	// Umwandeln unklar: nur der Anspruch wird frei, der Status bleibt paid.
	conv, _ := newDelSub(t, f, "zzz-del-"+tag+"-c@example.invalid", "paid", true)
	set(conv, `lexware_claim = 'convert_unclear', claimed_at = NOW()`)
	if page := f.get(t, "/subscriptions/"+conv); !strings.Contains(page, "Umwandlung unklar") {
		t.Error("die Abo-Seite zeigt „Umwandlung unklar“ nicht")
	}
	if rec := f.postForm("/subscriptions/"+conv+"/claim-reset", confirmed(), true); rec.Code != http.StatusSeeOther {
		t.Fatalf("Umwandlung zurücksetzen: %d", rec.Code)
	}
	if st, claim := state(conv); st != "paid" || claim != nil {
		t.Errorf("nach dem Zurücksetzen: %s, Anspruch %v", st, claim)
	}
	// Kein unklarer Vorgang: abgelehnt.
	if _, err := (customerStore{db: f.pool}).resetUnclear(ctx, conv); !errors.Is(err, errNotUnclear) {
		t.Errorf("ohne unklaren Vorgang: %v", err)
	}
}

// TestDeleteDB_EmptyKeyPlaceholder: Eine nicht gesperrte Lizenzzeile ohne gespeicherten
// Schlüssel blockiert das Löschen — egal wie alt. Freigabe und Platzvergabe mailen den
// Schlüssel, bevor sie ihn speichern; scheitert das Speichern, ist die Zeile leer und der
// Schlüssel trotzdem beim Kunden. Erst nach dem Sperren ist das Abo löschbar.
func TestDeleteDB_EmptyKeyPlaceholder(t *testing.T) {
	f := panelDB(t)
	ctx := context.Background()
	tag := randTag(t)
	cleanupCustomers(t, f, "zzz-del-"+tag+"%")
	store := customerStore{db: f.pool}
	for _, age := range []string{"1 minute", "30 days"} {
		sub, _ := newDelSub(t, f, "zzz-del-"+tag+"-"+strings.ReplaceAll(age, " ", "")+"@example.invalid", "paid", true)
		var lic string
		if err := f.pool.QueryRow(ctx, `
			INSERT INTO billing_licenses (subscription_id, org_name, license_key, expires_at, kind, created_at)
			VALUES ($1::uuid, 'ZZZ', '', NOW() + INTERVAL '30 days', 'full', NOW() - $2::interval)
			RETURNING id::text`, sub, age).Scan(&lic); err != nil {
			t.Fatal(err)
		}
		if _, err := store.deleteSubscription(ctx, sub); !errors.Is(err, errSubNotDeletable) {
			t.Errorf("leere Zeile, %s alt: %v, erwartet errSubNotDeletable", age, err)
		}
		if _, err := f.pool.Exec(ctx, `UPDATE billing_licenses SET revoked_at = NOW() WHERE id = $1::uuid`, lic); err != nil {
			t.Fatal(err)
		}
		if _, err := store.deleteSubscription(ctx, sub); err != nil {
			t.Errorf("nach dem Sperren, %s alt: %v, erwartet gelöscht", age, err)
		}
	}
}
