// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Löschen im Panel (Story billing-crm-und-panel-design, Abschnitt 11).
//
// Entscheid Stefan, 2026-12-08: Gelöscht wird nur, was es steuerlich nie gab — keine
// Rechnung UND jeder Schlüssel gesperrt oder nie ausgestellt. Das sind Anfragen,
// abgelehnte Abos, Freilizenzen und Testabos. Alles andere bekommt nur „Kündigen" bzw.
// „Sperren": Rechnungen liegen in Lexware (GoBD, § 147 AO), der Nachweis für Lizenz und
// Zahlung bleibt im Panel.
//
// Jede Prüfung läuft unter Zeilensperre in derselben Transaktion wie das Löschen —
// zwischen Anzeige und Klick kann eine Freigabe, ein Schlüssel oder eine Rechnung
// dazugekommen sein.

var (
	errSubNotFound      = errors.New("billing admin: Abo nicht gefunden")
	errSubNotDeletable  = errors.New("billing admin: Abo hat eine Rechnung oder einen nicht gesperrten Schlüssel")
	errSubApproving     = errors.New("billing admin: an dem Abo läuft ein Lexware-Vorgang oder er ist unklar ausgegangen")
	errNotUnclear       = errors.New("billing admin: kein unklarer Lexware-Vorgang an diesem Abo")
	errLicenceNotFound  = errors.New("billing admin: Lizenz nicht gefunden")
	errLicenceActive    = errors.New("billing admin: Lizenz ist nicht gesperrt")
	errLicenceInvoiced  = errors.New("billing admin: am Abo hängt eine Rechnung")
	errNoteNotFound     = errors.New("billing admin: Notiz nicht gefunden")
	errCustomerSwitched = errors.New("billing admin: Abo hat inzwischen einen anderen Kunden")
)

// realInvoiceSQL: Am Abo s hängt eine echte Rechnung. Eine Freilizenz trägt je Periode
// eine 0-€-Zeile mit `free:<abo-id>:<periodenstart>` (Migration 241) — die gibt es in
// Lexware nicht, sie ist keine Rechnung. Die Rechnungsnummer am Abo selbst zählt mit:
// Steht dort eine, gibt es sie in Lexware, auch wenn die Zeile in billing_invoices fehlte.
const realInvoiceSQL = `(EXISTS (SELECT 1 FROM billing_invoices i
	                     WHERE i.subscription_id = s.id AND i.lexware_invoice_id NOT LIKE 'free:%')
	 OR COALESCE(s.lexware_invoice_id, '') <> '')`

// lexwareIdleSQL: Am Abo s läuft kein Lexware-Schreibvorgang und keiner ist unklar
// ausgegangen — weder Freigabe (Status) noch Umwandeln/Verlängern (lexware_claim).
// Migration 276; die Vorgänge beanspruchen das Abo, BEVOR sie Lexware rufen.
const lexwareIdleSQL = `(s.status NOT IN ('approving', 'approval_unclear') AND s.lexware_claim IS NULL)`

// claimStaleAfter: So lange darf ein Lexware-Vorgang laufen, bevor das Panel ihn als
// unklar zeigt (Absturz mitten im Vorgang). Ein Lexware-Aufruf hat 20 s Zeitlimit, eine
// Freigabe braucht wenige davon — zehn Minuten sind weit darüber.
const claimStaleAfter = "10 minutes"

// unclearSQL: welcher Lexware-Vorgang am Abo s unklar ausgegangen ist („" = keiner).
// Eine Quelle für Anzeige (loadSubs) und Zurücksetzen (resetUnclear).
const unclearSQL = `(CASE
	WHEN s.status = 'approval_unclear'
	  OR (s.status = 'approving' AND s.claimed_at < NOW() - INTERVAL '` + claimStaleAfter + `') THEN 'Freigabe'
	WHEN s.lexware_claim = 'convert_unclear'
	  OR (s.lexware_claim = 'converting' AND s.claimed_at < NOW() - INTERVAL '` + claimStaleAfter + `') THEN 'Umwandlung'
	WHEN s.lexware_claim = 'renew_unclear'
	  OR (s.lexware_claim = 'renewing' AND s.claimed_at < NOW() - INTERVAL '` + claimStaleAfter + `') THEN 'Verlängerung'
	ELSE '' END)`

// resetUnclear hebt die Sperre eines unklar ausgegangenen Lexware-Vorgangs auf — erst,
// nachdem ein Mensch in Lexware nachgesehen hat (die Seite sagt das). Eine Freigabe geht
// zurück auf „requested", Umwandeln/Verlängern geben nur den Anspruch frei. Ein Vorgang,
// der gerade regulär läuft (jünger als claimStaleAfter), bleibt unberührt.
func (s customerStore) resetUnclear(ctx context.Context, subID string) (string, error) {
	if !isUUID(subID) {
		return "", errSubNotFound
	}
	var what string
	err := s.db.QueryRow(ctx, `
		UPDATE billing_quote_requests s
		   SET status = CASE WHEN s.status IN ('approving', 'approval_unclear') THEN 'requested' ELSE s.status END,
		       lexware_claim = NULL, claimed_at = NULL
		  FROM (SELECT id, `+unclearSQL+` AS what FROM billing_quote_requests s WHERE s.id = $1::uuid FOR UPDATE) u
		 WHERE s.id = u.id AND u.what <> ''
		RETURNING u.what`, subID).Scan(&what)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errNotUnclear
	}
	return what, err
}

// subDeletableSQL: Abo s ist löschbar — keine echte Rechnung, kein nicht gesperrter
// Schlüssel, kein Lexware-Vorgang. Eine Quelle für Anzeige (loadSubs) und Prüfung
// (deleteSubscription).
//
// JEDE nicht gesperrte Lizenzzeile blockiert, auch eine ohne gespeicherten Schlüssel:
// Freigabe und Platzvergabe signieren und mailen den Schlüssel, BEVOR sie ihn in der
// Zeile speichern (licensing.IssueUntil). Scheitert das Speichern danach, hat der Kunde
// einen gültigen Schlüssel und die Zeile ist trotzdem leer. „Leer" heißt also nicht
// „nie verschickt". Eine solche Zeile wird im Panel erst gesperrt, dann ist das Abo
// löschbar. Die Freilizenz legt ihre Zeile in derselben Transaktion an wie den
// Schlüssel und mailt erst nach dem Commit — von ihr bleibt keine leere Zeile zurück.
const subDeletableSQL = `(` + lexwareIdleSQL + ` AND NOT ` + realInvoiceSQL + `
	 AND NOT EXISTS (SELECT 1 FROM billing_licenses l WHERE l.subscription_id = s.id AND l.revoked_at IS NULL))`

// deleteSubscription löscht ein Abo in EINER Transaktion. Mit ihm gehen per Fremdschlüssel
// (ON DELETE CASCADE): seine Schlüssel (alle gesperrt), die 0-€-Zeilen einer Freilizenz
// und die USt-Prüfungen. Der Kunde bleibt stehen (ON DELETE SET NULL); seine Stufe folgt
// danach der Ableitung (billing_derive_stage) — ohne weiteres Abo ist er wieder Lead.
//
// Sperrreihenfolge wie deleteLead: erst der Kunde, dann das Abo. Sonst warten ein
// Abo-Löschen und ein gleichzeitiges Lead-Löschen desselben Kunden aufeinander.
func (s customerStore) deleteSubscription(ctx context.Context, subID string) (licences int64, err error) {
	if !isUUID(subID) {
		return 0, errSubNotFound
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var customerID *string
	err = tx.QueryRow(ctx, `SELECT customer_id::text FROM billing_quote_requests WHERE id = $1::uuid`, subID).Scan(&customerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errSubNotFound
	}
	if err != nil {
		return 0, err
	}
	if customerID != nil {
		var ignored string
		if err := tx.QueryRow(ctx, `SELECT id::text FROM billing_customers WHERE id = $1::uuid FOR UPDATE`, *customerID).
			Scan(&ignored); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
	}

	// Die Abo-Zeile sperren. Eine Freigabe (UPDATE … SET status = 'approving'), ein neuer
	// Schlüssel oder eine neue Rechnung (Fremdschlüssel) warten jetzt bis zum Commit — und
	// finden danach kein Abo mehr.
	var status string
	var lockedCustomer *string
	err = tx.QueryRow(ctx, `
		SELECT status, customer_id::text FROM billing_quote_requests WHERE id = $1::uuid FOR UPDATE`, subID).
		Scan(&status, &lockedCustomer)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errSubNotFound
	}
	if err != nil {
		return 0, err
	}
	if !sameCustomer(customerID, lockedCustomer) {
		return 0, errCustomerSwitched
	}
	// Eigene Abfrage NACH der Sperre: Sie sieht, was eine Transaktion, auf die die Sperre
	// gewartet hat, inzwischen geschrieben hat.
	var ok, idle bool
	if err := tx.QueryRow(ctx, `
		SELECT `+subDeletableSQL+`, `+lexwareIdleSQL+`, (SELECT count(*) FROM billing_licenses l WHERE l.subscription_id = s.id)
		  FROM billing_quote_requests s WHERE s.id = $1::uuid`, subID).Scan(&ok, &idle, &licences); err != nil {
		return 0, err
	}
	if !idle {
		return 0, errSubApproving
	}
	if !ok {
		return 0, errSubNotDeletable
	}

	tag, err := tx.Exec(ctx, `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, subID)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() != 1 {
		return 0, errSubNotFound
	}
	if customerID != nil {
		//idempotent: 0 Zeilen, wenn die Stufe schon stimmt (oder der Kunde fehlt)
		if _, err := tx.Exec(ctx, `
			UPDATE billing_customers
			   SET stage = billing_derive_stage(id), updated_at = NOW()
			 WHERE id = $1::uuid AND stage IS DISTINCT FROM billing_derive_stage(id)`, *customerID); err != nil {
			return 0, err
		}
	}
	return licences, tx.Commit(ctx)
}

func sameCustomer(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// deleteLicence löscht EINEN gesperrten Schlüssel eines Abos ohne Rechnung — etwa einen
// versehentlich ausgestellten Platz einer Freilizenz. Eine aktive Lizenz bekommt nur
// „Sperren". Das Abo selbst bleibt. Gibt die Abo-ID zurück (für die Weiterleitung).
func (s customerStore) deleteLicence(ctx context.Context, licenceID string) (subID string, err error) {
	if !isUUID(licenceID) {
		return "", errLicenceNotFound
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	err = tx.QueryRow(ctx, `SELECT subscription_id::text FROM billing_licenses WHERE id = $1::uuid`, licenceID).Scan(&subID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errLicenceNotFound
	}
	if err != nil {
		return "", err
	}
	// Erst das Abo sperren (dieselbe Zeile wie Freigabe und Abo-Löschen), dann die Lizenz.
	var idle bool
	if err := tx.QueryRow(ctx, `SELECT `+lexwareIdleSQL+` FROM billing_quote_requests s WHERE s.id = $1::uuid FOR UPDATE`, subID).
		Scan(&idle); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", errLicenceNotFound
		}
		return "", err
	}
	var revoked bool
	err = tx.QueryRow(ctx, `
		SELECT revoked_at IS NOT NULL FROM billing_licenses
		 WHERE id = $1::uuid AND subscription_id = $2::uuid FOR UPDATE`, licenceID, subID).Scan(&revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errLicenceNotFound
	}
	if err != nil {
		return subID, err
	}
	if !revoked {
		return subID, errLicenceActive
	}
	if !idle {
		return subID, errSubApproving
	}
	var invoiced bool
	if err := tx.QueryRow(ctx, `SELECT `+realInvoiceSQL+` FROM billing_quote_requests s WHERE s.id = $1::uuid`, subID).
		Scan(&invoiced); err != nil {
		return subID, err
	}
	if invoiced {
		return subID, errLicenceInvoiced
	}
	tag, err := tx.Exec(ctx, `DELETE FROM billing_licenses WHERE id = $1::uuid`, licenceID)
	if err != nil {
		return subID, err
	}
	if tag.RowsAffected() != 1 {
		return subID, errLicenceNotFound
	}
	return subID, tx.Commit(ctx)
}

// deleteNote löscht eine Notiz des Kunden. Notizen sind interne Gesprächsnotizen, kein
// Buchungsbeleg — sie zu löschen ist Datensparsamkeit, keine Lücke in der Aufbewahrung.
// Nur innerhalb des Kunden: Eine Notiz-ID eines anderen Kunden ergibt „nicht gefunden".
func (s customerStore) deleteNote(ctx context.Context, customerID, noteID string) error {
	if !isUUID(customerID) || !isUUID(noteID) {
		return errNoteNotFound
	}
	tag, err := s.db.Exec(ctx, `
		DELETE FROM billing_customer_notes WHERE id = $1::uuid AND customer_id = $2::uuid`, noteID, customerID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errNoteNotFound
	}
	return nil
}

// deleteFollowup löscht eine Wiedervorlage — etwa eine doppelt angelegte. Erledigen
// bleibt der Normalfall; Löschen entfernt sie auch aus dem Verlauf.
func (s customerStore) deleteFollowup(ctx context.Context, id string) error {
	if !isUUID(id) {
		return errFollowupNotFound
	}
	tag, err := s.db.Exec(ctx, `DELETE FROM billing_followups WHERE id = $1::uuid`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errFollowupNotFound
	}
	return nil
}

// subDeleteFacts sind die Zahlen, die der Bestätigungstext nennt: was mitgelöscht wird.
type subDeleteFacts struct {
	Licences  int // Schlüssel, alle gesperrt
	FreeRows  int // 0-€-Zeilen einer Freilizenz
	VATChecks int // USt-Prüfungen
}

func (s customerStore) subDeleteFacts(ctx context.Context, subID string) (subDeleteFacts, error) {
	var f subDeleteFacts
	if !isUUID(subID) {
		return f, errSubNotFound
	}
	err := s.db.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM billing_licenses WHERE subscription_id = $1::uuid),
		       (SELECT count(*) FROM billing_invoices WHERE subscription_id = $1::uuid),
		       (SELECT count(*) FROM billing_vat_checks WHERE subscription_id = $1::uuid)`, subID).
		Scan(&f.Licences, &f.FreeRows, &f.VATChecks)
	return f, err
}
