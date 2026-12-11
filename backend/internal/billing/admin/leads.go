// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Leads von Hand anlegen und Leads löschen, Slice 3 (Story Abschnitt 5 und 10).
//
// Ein Lead ist ein Kunde der Stufe „lead": noch kein freigegebenes Abo, kein
// Lexware-Kontakt. Er liegt nur im Panel — Lexware sieht ihn erst beim Kauf
// (Story Abschnitt 2, „Lexware nicht mit Interessenten füllen").

var (
	// errLeadNotDeletable: Stufe ist nicht lead, oder an einem Abo hängt schon eine
	// Rechnung oder ein Schlüssel. Solche Kunden löscht das Panel nicht (Löschkonzept).
	errLeadNotDeletable = errors.New("billing admin: Kunde ist kein löschbarer Lead")
)

// staleLeadMonths: Leads ohne Kontakt seit so vielen Monaten erscheinen unter
// „Löschen prüfen". Kein automatisches Löschen — ein Mensch entscheidet.
const staleLeadMonths = 12

// lastContactSQL ist „letzter Kontakt" eines Kunden c: das späteste von Anlage,
// Notiz, Wiedervorlage (angelegt, erledigt oder geplant) und Abo-Anlage. Eine
// geplante Wiedervorlage in der Zukunft zählt mit — wer einen Termin gesetzt hat,
// hat den Lead nicht vergessen.
const lastContactSQL = `GREATEST(
	c.created_at,
	(SELECT max(n.created_at) FROM billing_customer_notes n WHERE n.customer_id = c.id),
	(SELECT max(GREATEST(f.created_at, f.done_at, f.due_on::timestamptz)) FROM billing_followups f WHERE f.customer_id = c.id),
	(SELECT max(s.created_at) FROM billing_quote_requests s WHERE s.customer_id = c.id))`

// staleLeadSQL wählt die Leads ohne Kontakt seit staleLeadMonths ($1 = jetzt).
var staleLeadSQL = fmt.Sprintf(`c.stage = 'lead' AND %s < $1::timestamptz - INTERVAL '%d months'`,
	lastContactSQL, staleLeadMonths)

// deletableSQL: Lead ohne Rechnung und ohne Schlüssel an irgendeinem seiner Abos.
const deletableSQL = `c.stage = 'lead'
	AND NOT EXISTS (SELECT 1 FROM billing_invoices i JOIN billing_quote_requests s ON s.id = i.subscription_id
	                 WHERE s.customer_id = c.id)
	AND NOT EXISTS (SELECT 1 FROM billing_licenses l JOIN billing_quote_requests s ON s.id = l.subscription_id
	                 WHERE s.customer_id = c.id)`

// newCustomer ist das Formular „Kunde anlegen".
type newCustomer struct {
	Company     string
	ContactName string
	Email       string
	Phone       string
	Note        string
}

// validate prüft an der Eingangsschicht und normalisiert. Die Meldungen nennen nie
// einen Feldinhalt — sie landen in der Seite, nicht im Log, aber Formularinhalte
// gehören nicht in Fehlermeldungen.
func (n *newCustomer) validate() error {
	n.Company = strings.TrimSpace(n.Company)
	n.ContactName = strings.TrimSpace(n.ContactName)
	n.Email = strings.TrimSpace(n.Email)
	n.Phone = strings.TrimSpace(n.Phone)
	n.Note = strings.TrimSpace(n.Note)
	switch {
	case n.Company == "":
		return errors.New("Die Firma fehlt.")
	case utf8.RuneCountInString(n.Company) > 200:
		return errors.New("Der Firmenname ist zu lang (höchstens 200 Zeichen).")
	case utf8.RuneCountInString(n.ContactName) > 120:
		return errors.New("Der Ansprechpartner ist zu lang (höchstens 120 Zeichen).")
	case utf8.RuneCountInString(n.Email) > 200:
		return errors.New("Die E-Mail-Adresse ist zu lang.")
	case utf8.RuneCountInString(n.Phone) > 50:
		return errors.New("Die Telefonnummer ist zu lang (höchstens 50 Zeichen).")
	case utf8.RuneCountInString(n.Note) > maxNoteLen:
		return fmt.Errorf("Die Notiz ist zu lang (höchstens %d Zeichen).", maxNoteLen)
	}
	if n.Email != "" {
		// Nur eine nackte Adresse: „Name <a@b>" würde mail.ParseAddress annehmen,
		// gehört aber nicht in ein Mail-Feld.
		a, err := mail.ParseAddress(n.Email)
		if err != nil || a.Address != n.Email {
			return errors.New("Die E-Mail-Adresse ist ungültig.")
		}
	}
	return nil
}

// createLead legt einen Kunden der Stufe lead an, Quelle manuell, ohne Lexware-Kontakt,
// und optional seine erste Notiz — beides in einer Transaktion.
func (s customerStore) createLead(ctx context.Context, n newCustomer, by string) (string, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var id string
	if err := tx.QueryRow(ctx, `
		INSERT INTO billing_customers (stage, source, company_name, contact_name, email, phone, sync_state)
		VALUES ('lead', 'manuell', $1, $2, $3, $4, 'nicht_verknuepft')
		RETURNING id::text`, n.Company, n.ContactName, n.Email, n.Phone).Scan(&id); err != nil {
		return "", err
	}
	if n.Note != "" {
		tag, err := tx.Exec(ctx, `
			INSERT INTO billing_customer_notes (customer_id, body, created_by) VALUES ($1::uuid, $2, $3)`,
			id, n.Note, by)
		if err != nil {
			return "", err
		}
		if tag.RowsAffected() != 1 {
			return "", errors.New("billing admin: erste Notiz nicht gespeichert")
		}
	}
	return id, tx.Commit(ctx)
}

// dupRow ist ein anderer Kunde mit derselben Mail — für den Dubletten-Hinweis.
type dupRow struct {
	ID      string
	Company string
	Stage   string
}

// duplicates liefert die ANDEREN Kunden mit derselben Mail (ohne Groß-/Klein-
// schreibung). Ein Hinweis, keine Sperre: Zwei Firmen können sich eine
// Buchhaltungsadresse teilen.
func (s customerStore) duplicates(ctx context.Context, customerID, email string) ([]dupRow, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return nil, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT id::text, company_name, stage FROM billing_customers
		 WHERE lower(email) = lower($1) AND id::text <> $2
		 ORDER BY created_at`, email, customerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (dupRow, error) {
		var d dupRow
		err := r.Scan(&d.ID, &d.Company, &d.Stage)
		return d, err
	})
}

// leadFacts sind die Zahlen, die die Kundenseite zum Löschen braucht.
type leadFacts struct {
	Deletable bool // Stufe lead, keine Rechnung, kein Schlüssel
	Stale     bool // seit staleLeadMonths ohne Kontakt
	Requests  int  // Anfragen (Abos), die mitgelöscht würden
}

func (s customerStore) leadFacts(ctx context.Context, customerID string) (leadFacts, error) {
	var f leadFacts
	err := s.db.QueryRow(ctx, `
		SELECT `+deletableSQL+`, `+staleLeadSQL+`,
		       (SELECT count(*) FROM billing_quote_requests s WHERE s.customer_id = c.id)
		  FROM billing_customers c WHERE c.id = $2::uuid`, nowFunc(), customerID).
		Scan(&f.Deletable, &f.Stale, &f.Requests)
	return f, err
}

// staleLeadIDs liefert die IDs aller Leads unter „Löschen prüfen".
func (s customerStore) staleLeadIDs(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.Query(ctx, `SELECT c.id::text FROM billing_customers c WHERE `+staleLeadSQL, nowFunc())
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, err
}

// deleteLead entfernt einen Lead mit allem, was an ihm hängt: Notizen und
// Wiedervorlagen (ON DELETE CASCADE), seine Anfragen (billing_quote_requests samt
// USt-Prüfungen, CASCADE) und den Kunden selbst — in EINER Transaktion.
//
// Geprüft wird unter Zeilensperre, nicht vorher: Zwischen Anzeige und Klick kann
// eine Anfrage freigegeben worden sein. Dann ist der Kunde kein Lead mehr, und es wird
// nichts gelöscht. Gelöscht werden nur Anfragen im Status „requested" — alles andere
// hätte eine Rechnung oder einen Schlüssel und fiele schon unter deletableSQL, oder es
// läuft gerade eine Freigabe („approving"), die die Zeile beansprucht hat.
func (s customerStore) deleteLead(ctx context.Context, customerID string) (requests int64, err error) {
	if !isUUID(customerID) {
		return 0, errCustomerNotFound
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var stage string
	err = tx.QueryRow(ctx, `SELECT stage FROM billing_customers WHERE id = $1::uuid FOR UPDATE`, customerID).Scan(&stage)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errCustomerNotFound
	}
	if err != nil {
		return 0, err
	}
	// Die Abos sperren, damit keine Freigabe sie zwischen Prüfung und Löschen ändert.
	rows, err := tx.Query(ctx, `SELECT status FROM billing_quote_requests WHERE customer_id = $1::uuid FOR UPDATE`, customerID)
	if err != nil {
		return 0, err
	}
	statuses, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	for _, st := range statuses {
		// „approving" heißt: Eine Freigabe ruft gerade Lexware. Löschen jetzt hinterließe
		// dort eine Rechnung ohne Anfrage (Migration 276).
		if st == "approving" || st == "approval_unclear" {
			return 0, errSubApproving
		}
		if st != "requested" {
			return 0, errLeadNotDeletable
		}
	}
	var ok bool
	if err := tx.QueryRow(ctx, `
		SELECT `+deletableSQL+` AND billing_derive_stage(c.id) = 'lead'
		  FROM billing_customers c WHERE c.id = $1::uuid`, customerID).Scan(&ok); err != nil {
		return 0, err
	}
	if !ok {
		return 0, errLeadNotDeletable
	}

	tag, err := tx.Exec(ctx, `DELETE FROM billing_quote_requests WHERE customer_id = $1::uuid`, customerID)
	if err != nil {
		return 0, err
	}
	requests = tag.RowsAffected()
	if requests != int64(len(statuses)) {
		return 0, fmt.Errorf("billing admin: %d von %d Anfragen gelöscht", requests, len(statuses))
	}
	tag, err = tx.Exec(ctx, `DELETE FROM billing_customers WHERE id = $1::uuid`, customerID)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() != 1 {
		return 0, errCustomerNotFound
	}
	return requests, tx.Commit(ctx)
}

// attachSubscription hängt ein gerade von Hand angelegtes Abo an den Kunden, von
// dessen Seite aus es angelegt wurde („Neues Abo" am Lead). Ausdrücklich gewählt
// schlägt die Mail-Regel von billing_assign_customer — der Mensch weiß, wessen Abo es ist.
func (s customerStore) attachSubscription(ctx context.Context, subID, customerID string) error {
	if !isUUID(subID) || !isUUID(customerID) {
		return errCustomerNotFound
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE billing_quote_requests SET customer_id = c.id
		  FROM billing_customers c
		 WHERE billing_quote_requests.id = $1::uuid AND c.id = $2::uuid`, subID, customerID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errCustomerNotFound
	}
	return nil
}
