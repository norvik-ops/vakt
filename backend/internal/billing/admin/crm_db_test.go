// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// Kundenverwaltung Slice 3 gegen echtes Postgres (Migration 275). Läuft nur mit
// VAKT_DB_URL, wie panel_db_test.go.

// captureLog leitet das globale Log für die Dauer des Tests in einen Puffer.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })
	return &buf
}

// createLeadViaForm legt über das echte Formular einen Lead an und gibt seine ID zurück.
func (f *panelFixture) createLeadViaForm(t *testing.T, form url.Values) string {
	t.Helper()
	rec := f.postForm("/customers/new", form, true)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("Kunde anlegen: %d %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	id := strings.TrimPrefix(strings.SplitN(loc, "?", 2)[0], "/customers/")
	if !isUUID(id) {
		t.Fatalf("Weiterleitung nach dem Anlegen führt nicht auf eine Kundenseite: %s", loc)
	}
	return id
}

// TestCRMDB_CreateCustomerByHand: „Kunde anlegen" legt einen Lead mit Quelle manuell
// ohne Lexware-Kontakt an, samt erster Notiz, und führt auf seine Seite. Fehlende
// Firma, ungültige Mail und fehlender CSRF-Token legen nichts an. Eine zweite Anlage
// mit derselben Mail geht durch, zeigt aber den Hinweis mit Link auf die erste.
func TestCRMDB_CreateCustomerByHand(t *testing.T) {
	f := panelDB(t)
	ctx := context.Background()
	tag := randTag(t)
	mail := "zzz-crm3-" + tag + "@example.invalid"
	cleanupCustomers(t, f, "zzz-crm3-"+tag+"%")
	buf := captureLog(t)

	count := func() int {
		var n int
		_ = f.pool.QueryRow(ctx, `SELECT count(*) FROM billing_customers WHERE email ILIKE $1 OR company_name LIKE $2`,
			"zzz-crm3-"+tag+"%", "ZZZ Hand "+tag+"%").Scan(&n)
		return n
	}

	// Negativfälle zuerst: nichts darf entstehen.
	if rec := f.postForm("/customers/new", url.Values{"company_name": {"ZZZ Hand " + tag}, "email": {mail}}, false); rec.Code != http.StatusForbidden {
		t.Errorf("ohne CSRF: %d, erwartet 403", rec.Code)
	}
	for name, form := range map[string]url.Values{
		"ohne Firma":     {"company_name": {"  "}, "email": {mail}},
		"ungültige Mail": {"company_name": {"ZZZ Hand " + tag}, "email": {"keine-mail"}},
	} {
		rec := f.postForm("/customers/new", form, true)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d, erwartet 422", name, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `role="alert"`) {
			t.Errorf("%s: das Formular zeigt keine Meldung", name)
		}
	}
	if n := count(); n != 0 {
		t.Fatalf("abgelehnte Eingaben haben %d Kunden angelegt", n)
	}

	note := "Messe-Kontakt " + tag + ", will Demo"
	id := f.createLeadViaForm(t, url.Values{"company_name": {"ZZZ Hand " + tag}, "contact_name": {"Anna Test"},
		"email": {mail}, "phone": {"+49 30 1234"}, "note": {note}})
	var stage, source, syncState, phone string
	var contact *string
	var notes int
	if err := f.pool.QueryRow(ctx, `
		SELECT stage, source, sync_state, phone, lexware_contact_id,
		       (SELECT count(*) FROM billing_customer_notes n WHERE n.customer_id = c.id AND n.body = $2)
		  FROM billing_customers c WHERE id = $1::uuid`, id, note).
		Scan(&stage, &source, &syncState, &phone, &contact, &notes); err != nil {
		t.Fatal(err)
	}
	if stage != "lead" || source != "manuell" || syncState != "nicht_verknuepft" || contact != nil || phone != "+49 30 1234" || notes != 1 {
		t.Errorf("angelegt: Stufe %s, Quelle %s, Abgleich %s, Kontakt %v, Telefon %q, Notizen %d", stage, source, syncState, contact, phone, notes)
	}
	page := f.get(t, "/customers/"+id)
	if !strings.Contains(page, "ZZZ Hand "+tag) || !strings.Contains(page, `href="/new?customer=`+id+`"`) {
		t.Error("die Kundenseite des Leads zeigt Firma oder „Neues Abo“ nicht")
	}

	// Stufe bleibt lead, solange kein Abo existiert — auch nach dem Zuordnungslauf,
	// der alle Stufen neu ableitet (AK 8).
	if err := (customerStore{db: f.pool}).assignOrphans(ctx); err != nil {
		t.Fatal(err)
	}
	_ = f.pool.QueryRow(ctx, `SELECT stage FROM billing_customers WHERE id = $1::uuid`, id).Scan(&stage)
	if stage != "lead" {
		t.Errorf("Stufe nach assignOrphans = %s, erwartet lead", stage)
	}

	// Dublette: wird angelegt, Hinweis mit Link auf den ersten.
	rec := f.postForm("/customers/new", url.Values{"company_name": {"ZZZ Hand " + tag + " B"}, "email": {strings.ToUpper(mail)}}, true)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "flash=") {
		t.Fatalf("Dublette: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if n := count(); n != 2 {
		t.Errorf("%d Kunden, erwartet 2 — eine Dublette darf nicht blockieren", n)
	}
	dupID := strings.TrimPrefix(strings.SplitN(rec.Header().Get("Location"), "?", 2)[0], "/customers/")
	if !strings.Contains(f.get(t, "/customers/"+dupID), `href="/customers/`+id+`"`) {
		t.Error("die Dublette verlinkt nicht auf den Kunden mit derselben Mail")
	}

	if strings.Contains(buf.String(), note) || strings.Contains(buf.String(), mail) || strings.Contains(buf.String(), "Anna Test") {
		t.Errorf("Kontaktfelder oder Notiz im Log: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "lead created by hand") {
		t.Error("das Anlegen wurde gar nicht geloggt — der Test sieht das Log nicht")
	}
}

// TestCRMDB_Followups (Story-AK 1): anlegen, in Übersicht, Liste und Navigation
// sehen, erledigen, verschieben. Der Titel steht in keinem Log.
func TestCRMDB_Followups(t *testing.T) {
	f := panelDB(t)
	ctx := context.Background()
	tag := randTag(t)
	cleanupCustomers(t, f, "zzz-crm3-"+tag+"%")
	buf := captureLog(t)
	id := f.createLeadViaForm(t, url.Values{"company_name": {"ZZZ FU " + tag}, "email": {"zzz-crm3-" + tag + "@example.invalid"}})

	navBefore := f.navFollowups(t)
	title := "Nachfassen " + tag
	yesterday := today(time.Now()).AddDate(0, 0, -1).Format("2006-01-02")
	if rec := f.postForm("/customers/"+id+"/followups", url.Values{"title": {title}, "due_on": {yesterday}}, true); rec.Code != http.StatusSeeOther {
		t.Fatalf("anlegen: %d %s", rec.Code, rec.Body.String())
	}
	// Negativ: ohne Titel / kaputtes Datum -> nichts angelegt; unbekannter Kunde -> 404.
	for _, form := range []url.Values{{"title": {" "}, "due_on": {yesterday}}, {"title": {"x"}, "due_on": {"morgen"}}} {
		if rec := f.postForm("/customers/"+id+"/followups", form, true); rec.Code != http.StatusSeeOther ||
			!strings.Contains(rec.Header().Get("Location"), "reiter=wiedervorlagen") {
			t.Errorf("ungültige Wiedervorlage: %d %s", rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec := f.postForm("/customers/00000000-0000-0000-0000-000000000000/followups",
		url.Values{"title": {"x"}, "due_on": {yesterday}}, true); rec.Code != http.StatusNotFound {
		t.Errorf("unbekannter Kunde: %d, erwartet 404", rec.Code)
	}
	var fid string
	var n int
	if err := f.pool.QueryRow(ctx, `SELECT min(id::text), count(*) FROM billing_followups WHERE customer_id = $1::uuid`, id).Scan(&fid, &n); err != nil || n != 1 {
		t.Fatalf("%d Wiedervorlagen gespeichert (err %v), erwartet 1", n, err)
	}

	if got := f.navFollowups(t); got != navBefore+1 {
		t.Errorf("Navigationszähler %d -> %d, erwartet +1", navBefore, got)
	}
	for path, want := range map[string]string{
		"/":          title,
		"/followups": title,
		"/customers/" + id + "?reiter=wiedervorlagen": "seit gestern",
	} {
		if !strings.Contains(f.get(t, path), want) {
			t.Errorf("%s zeigt %q nicht", path, want)
		}
	}

	// +1 Woche: ab heute, nicht ab dem alten Datum; zurück auf die Liste.
	rec := f.postForm("/followups/"+fid+"/postpone", url.Values{"days": {"7"}, "back": {"liste"}}, true)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/followups?") {
		t.Fatalf("+1 Woche: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	var due time.Time
	_ = f.pool.QueryRow(ctx, `SELECT due_on FROM billing_followups WHERE id = $1::uuid`, fid).Scan(&due)
	if want := today(time.Now()).AddDate(0, 0, 7); due.Format("2006-01-02") != want.Format("2006-01-02") {
		t.Errorf("verschoben auf %s, erwartet %s", due.Format("2006-01-02"), want.Format("2006-01-02"))
	}
	if got := f.navFollowups(t); got != navBefore {
		t.Errorf("nach dem Verschieben zählt die Navigation %d, erwartet %d", got, navBefore)
	}
	// Auf ein Datum verschieben, ungültige Tage ablehnen.
	target := today(time.Now()).AddDate(0, 1, 0).Format("2006-01-02")
	f.postForm("/followups/"+fid+"/postpone", url.Values{"due_on": {target}}, true)
	_ = f.pool.QueryRow(ctx, `SELECT due_on FROM billing_followups WHERE id = $1::uuid`, fid).Scan(&due)
	if due.Format("2006-01-02") != target {
		t.Errorf("auf Datum verschoben: %s, erwartet %s", due.Format("2006-01-02"), target)
	}
	f.postForm("/followups/"+fid+"/postpone", url.Values{"days": {"0"}}, true)
	_ = f.pool.QueryRow(ctx, `SELECT due_on FROM billing_followups WHERE id = $1::uuid`, fid).Scan(&due)
	if due.Format("2006-01-02") != target {
		t.Error("„0 Tage“ hat das Datum geändert")
	}

	// Erledigen, zurück zur Übersicht.
	rec = f.postForm("/followups/"+fid+"/done", url.Values{"back": {"uebersicht"}}, true)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/?") {
		t.Fatalf("erledigen: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	var done *time.Time
	_ = f.pool.QueryRow(ctx, `SELECT done_at FROM billing_followups WHERE id = $1::uuid`, fid).Scan(&done)
	if done == nil {
		t.Error("nicht als erledigt gespeichert")
	}
	if strings.Contains(f.get(t, "/followups"), title) {
		t.Error("eine erledigte Wiedervorlage steht noch in der Liste der offenen")
	}
	// Offene Weiterleitung: back ist eine feste Liste.
	if loc := f.postForm("/followups/"+fid+"/done", url.Values{"back": {"https://evil.example"}}, true).Header().Get("Location"); !strings.HasPrefix(loc, "/customers/"+id) {
		t.Errorf("unbekanntes back führt nach %s", loc)
	}
	for _, path := range []string{"/followups/00000000-0000-0000-0000-000000000000/done", "/followups/kein-uuid/postpone"} {
		if rec := f.postForm(path, url.Values{"days": {"7"}}, true); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s: %d, erwartet 404", path, rec.Code)
		}
	}
	if strings.Contains(buf.String(), title) {
		t.Errorf("der Titel steht im Log: %s", buf.String())
	}
}

// navFollowups liest den Zähler der Navigation aus der gerenderten Seite.
func (f *panelFixture) navFollowups(t *testing.T) int {
	t.Helper()
	n, err := f.h.counts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n.Followups
}

// TestCRMDB_History (Story-AK 2): Notiz, Anfrage, Rechnung und Schlüssel erscheinen
// im Verlauf, neueste zuerst.
func TestCRMDB_History(t *testing.T) {
	f := panelDB(t)
	ctx := context.Background()
	cleanupCustomers(t, f, "zzz-panel@example.invalid")
	id := f.customerOf(t, f.subID)
	if rec := f.postForm("/customers/"+id+"/notes", url.Values{"body": {"Neueste Notiz"}}, true); rec.Code != http.StatusSeeOther {
		t.Fatal(rec.Code)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE billing_quote_requests SET approved_at = NOW() - INTERVAL '61 days',
	                                    paid_at = NOW() - INTERVAL '50 days' WHERE id = $1::uuid`, f.subID); err != nil {
		t.Fatal(err)
	}
	page := f.get(t, "/customers/"+id+"?reiter=verlauf")
	order := []string{"Neueste Notiz", "Rechnung ZZZ-PANEL-VOID erstellt", "Abo bezahlt", "Rechnung ZZZ-PANEL-PAID erstellt", "Freigegeben, Rechnung erstellt"}
	last := -1
	for _, want := range order {
		i := strings.Index(page, want)
		if i < 0 {
			t.Errorf("Verlauf enthält %q nicht", want)
			continue
		}
		if i < last {
			t.Errorf("%q steht nicht in zeitlicher Reihenfolge (neueste zuerst)", want)
		}
		last = i
	}
	if !strings.Contains(page, "Schlüssel ausgestellt für ZZZ Panel-Test GmbH") {
		t.Error("die Schlüssel-Ausgabe fehlt im Verlauf")
	}
}

// TestCRMDB_DeleteLead (Story-AK 6 und Löschkonzept 7.4): Ein Lead geht samt Notizen,
// Wiedervorlagen und Anfrage — nur mit Bestätigung. Ein Kunde mit Rechnung nie.
func TestCRMDB_DeleteLead(t *testing.T) {
	f := panelDB(t)
	ctx := context.Background()
	tag := randTag(t)
	mail := "zzz-crm3-" + tag + "@example.invalid"
	cleanupCustomers(t, f, "zzz-crm3-"+tag+"%")
	cleanupCustomers(t, f, "zzz-panel@example.invalid")
	buf := captureLog(t)

	id := f.createLeadViaForm(t, url.Values{"company_name": {"ZZZ Del " + tag}, "email": {mail}, "note": {"Notiz " + tag}})
	var reqID string
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO billing_quote_requests (company_name, email, approval_token_hash, customer_id)
		VALUES ($1, $2, 'not-a-real-hash', $3::uuid) RETURNING id::text`, "ZZZ Del "+tag, mail, id).Scan(&reqID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, reqID)
	})
	f.postForm("/customers/"+id+"/followups", url.Values{"title": {"x"}, "due_on": {today(time.Now()).Format("2006-01-02")}}, true)

	if !strings.Contains(f.get(t, "/customers/"+id), `action="/customers/`+id+`/delete"`) {
		t.Fatal("die Seite des Leads zeigt keinen Löschknopf")
	}
	// Ohne Häkchen und ohne CSRF: nichts gelöscht.
	if rec := f.postForm("/customers/"+id+"/delete", url.Values{}, true); rec.Code != http.StatusSeeOther {
		t.Errorf("ohne Bestätigung: %d", rec.Code)
	}
	if rec := f.postForm("/customers/"+id+"/delete", url.Values{"confirm": {"ja"}}, false); rec.Code != http.StatusForbidden {
		t.Errorf("ohne CSRF: %d, erwartet 403", rec.Code)
	}
	exists := func(q string, arg string) bool {
		var ok bool
		_ = f.pool.QueryRow(ctx, `SELECT EXISTS (`+q+`)`, arg).Scan(&ok)
		return ok
	}
	if !exists(`SELECT 1 FROM billing_customers WHERE id = $1::uuid`, id) {
		t.Fatal("ohne Bestätigung gelöscht")
	}

	rec := f.postForm("/customers/"+id+"/delete", url.Values{"confirm": {"ja"}}, true)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/customers?") {
		t.Fatalf("löschen: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	for q, arg := range map[string]string{
		`SELECT 1 FROM billing_customers WHERE id = $1::uuid`:               id,
		`SELECT 1 FROM billing_customer_notes WHERE customer_id = $1::uuid`: id,
		`SELECT 1 FROM billing_followups WHERE customer_id = $1::uuid`:      id,
		`SELECT 1 FROM billing_quote_requests WHERE id = $1::uuid`:          reqID,
	} {
		if exists(q, arg) {
			t.Errorf("nach dem Löschen noch vorhanden: %s", q)
		}
	}
	if code := f.status(http.MethodGet, "/customers/"+id); code != http.StatusNotFound {
		t.Errorf("Seite des gelöschten Leads: %d, erwartet 404", code)
	}
	if !strings.Contains(buf.String(), "lead deleted") || strings.Contains(buf.String(), mail) {
		t.Errorf("Löschung nicht oder mit Mail geloggt: %s", buf.String())
	}

	// Kunde mit Rechnung (Fixture): kein Knopf, und der POST löscht nichts.
	kid := f.customerOf(t, f.subID)
	if strings.Contains(f.get(t, "/customers/"+kid), "/delete") {
		t.Error("ein Kunde mit Rechnung hat einen Löschknopf")
	}
	if loc := f.postForm("/customers/"+kid+"/delete", url.Values{"confirm": {"ja"}}, true).Header().Get("Location"); !strings.Contains(loc, "flash=") {
		t.Errorf("Löschen eines Kunden: %s", loc)
	}
	// Auch als „lead" markiert (z. B. von Hand in der DB) schützt die Rechnung.
	if _, err := f.pool.Exec(ctx, `UPDATE billing_customers SET stage = 'lead' WHERE id = $1::uuid`, kid); err != nil {
		t.Fatal(err)
	}
	if _, err := (customerStore{db: f.pool}).deleteLead(ctx, kid); err != errLeadNotDeletable {
		t.Errorf("Lead mit Rechnung löschen: %v, erwartet errLeadNotDeletable", err)
	}
	if !exists(`SELECT 1 FROM billing_quote_requests WHERE id = $1::uuid`, f.subID) {
		t.Fatal("das Abo mit Rechnung wurde gelöscht")
	}
}

// TestCRMDB_StaleLeads (Löschkonzept): Ein Lead ohne Kontakt seit 12 Monaten steht
// unter „Löschen prüfen"; eine neue Notiz nimmt ihn wieder heraus. Gelöscht wird
// dabei nichts.
func TestCRMDB_StaleLeads(t *testing.T) {
	f := panelDB(t)
	ctx := context.Background()
	tag := randTag(t)
	cleanupCustomers(t, f, "zzz-crm3-"+tag+"%")

	id := f.createLeadViaForm(t, url.Values{"company_name": {"ZZZ Alt " + tag}, "email": {"zzz-crm3-" + tag + "@example.invalid"}})
	if _, err := f.pool.Exec(ctx, `UPDATE billing_customers SET created_at = NOW() - INTERVAL '13 months' WHERE id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	stale := func() bool {
		ids, err := (customerStore{db: f.pool}).staleLeadIDs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return ids[id]
	}
	if !stale() {
		t.Fatal("13 Monate ohne Kontakt, aber nicht unter „Löschen prüfen“")
	}
	if !strings.Contains(f.get(t, "/customers?stage=lead&pruefen=1"), `href="/customers/`+id+`"`) {
		t.Error("der Filter „Löschen prüfen“ zeigt den Lead nicht")
	}
	n, err := loadTileCounts(ctx, f.pool, periodFor("", time.Now()), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if n.StaleLeads < 1 {
		t.Error("die Übersicht zählt den alten Lead nicht")
	}
	if !strings.Contains(f.get(t, "/"), "Löschen prüfen") {
		t.Error("die Übersicht zeigt keine Karte „Löschen prüfen“")
	}
	f.postForm("/customers/"+id+"/notes", url.Values{"body": {"wieder angerufen"}}, true)
	if stale() {
		t.Error("nach einer neuen Notiz steht der Lead noch unter „Löschen prüfen“")
	}
	var still bool
	_ = f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM billing_customers WHERE id = $1::uuid)`, id).Scan(&still)
	if !still {
		t.Error("der alte Lead wurde automatisch gelöscht")
	}
}

// TestCRMDB_NewSubscriptionFromLead: „Neues Abo" am Lead ist vorbefüllt, und das neue
// Abo hängt an genau diesem Kunden — auch wenn die Mail-Regel anders zuordnen würde.
func TestCRMDB_NewSubscriptionFromLead(t *testing.T) {
	f := panelDB(t)
	ctx := context.Background()
	tag := randTag(t)
	mail := "zzz-crm3-" + tag + "@example.invalid"
	cleanupCustomers(t, f, "zzz-crm3-"+tag+"%")
	id := f.createLeadViaForm(t, url.Values{"company_name": {"ZZZ Neu " + tag}, "email": {mail}, "contact_name": {"Eva Neu"}})

	form := f.get(t, "/new?customer="+id)
	for _, want := range []string{`name="customer_id" value="` + id + `"`, `value="ZZZ Neu ` + tag + `"`, `value="` + mail + `"`, `value="Eva Neu"`} {
		if !strings.Contains(form, want) {
			t.Errorf("Formular enthält %q nicht", want)
		}
	}
	if code := f.status(http.MethodGet, "/new?customer=00000000-0000-0000-0000-000000000000"); code != http.StatusNotFound {
		t.Errorf("unbekannter Kunde im Formular: %d, erwartet 404", code)
	}

	// Ein zweiter Lead mit derselben Mail macht die Mail-Regel mehrdeutig — die
	// ausdrückliche Wahl muss trotzdem gewinnen.
	f.createLeadViaForm(t, url.Values{"company_name": {"ZZZ Neu " + tag + " B"}, "email": {mail}})
	var subID string
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO billing_quote_requests (company_name, email, approval_token_hash)
		VALUES ($1, $2, 'not-a-real-hash') RETURNING id::text`, "ZZZ Neu "+tag, mail).Scan(&subID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, subID)
	})
	if err := (customerStore{db: f.pool}).attachSubscription(ctx, subID, id); err != nil {
		t.Fatal(err)
	}
	var got, stage string
	_ = f.pool.QueryRow(ctx, `SELECT customer_id::text FROM billing_quote_requests WHERE id = $1::uuid`, subID).Scan(&got)
	if got != id {
		t.Errorf("Abo hängt an %s, erwartet %s", got, id)
	}
	if err := (customerStore{db: f.pool}).assignOrphans(ctx); err != nil {
		t.Fatal(err)
	}
	_ = f.pool.QueryRow(ctx, `SELECT stage FROM billing_customers WHERE id = $1::uuid`, id).Scan(&stage)
	if stage != "lead" {
		t.Errorf("mit angefragtem Abo ist die Stufe %s, erwartet lead (erst die Freigabe macht den Kunden)", stage)
	}
	if err := (customerStore{db: f.pool}).attachSubscription(ctx, subID, "00000000-0000-0000-0000-000000000000"); err != errCustomerNotFound {
		t.Errorf("an unbekannten Kunden hängen: %v", err)
	}
}

// TestCRMDB_OverviewSurvivesFollowupFailure: Scheitert die Wiedervorlagen-Abfrage,
// rendert die Übersicht trotzdem (200) — dort sitzt der Freigabe-Knopf. Der Fehler
// steht im Log, die Liste ist leer.
func TestCRMDB_OverviewSurvivesFollowupFailure(t *testing.T) {
	f := panelDB(t)
	buf := captureLog(t)
	old := loadOpenFollowups
	loadOpenFollowups = func(context.Context, customerStore, time.Time) ([]followupRow, error) {
		return nil, errors.New("simulierter DB-Fehler")
	}
	t.Cleanup(func() { loadOpenFollowups = old })

	page := f.get(t, "/") // f.get bricht bei != 200 ab
	if !strings.Contains(page, "Warten auf Freigabe") || !strings.Contains(page, "Alle Wiedervorlagen (0)") {
		t.Error("die Übersicht ist unvollständig")
	}
	if !strings.Contains(buf.String(), "loading follow-ups for the overview failed") {
		t.Error("der Fehler wurde nicht geloggt")
	}
}

// TestCountsFailureKeepsChrome: Scheitert die Zählabfrage der Navigation, rendert die
// Seite trotzdem — ohne Zähler. Ohne DB ist jede Abfrage ein Fehler.
func TestCountsFailureKeepsChrome(t *testing.T) {
	f := panelDB(t)
	broken := *f.h
	pool, err := pgxpool.New(context.Background(), "postgres://nobody:x@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	broken.db = pool
	e := echo.New()
	r, _ := NewRenderer()
	e.Renderer = r
	e.GET("/x", func(c echo.Context) error {
		return c.Render(http.StatusOK, "followups.html", followupsData{page: broken.chrome(c, "x", "followups")})
	})
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `class="count warn"`) {
		t.Errorf("Navigation bei DB-Fehler: %d", rec.Code)
	}
}
