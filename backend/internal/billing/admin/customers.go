// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/matharnica/vakt/internal/billing/lexware"
)

// Kundenverwaltung, Slice 1 (Story docs/stories/billing-crm-und-panel-design.md):
// Kunden sehen, Notizen schreiben. Diese Datei ist die Datenschicht dafür; die
// Handler in customers_handler.go rufen nur sie auf.
//
// Was hier bewusst NICHT passiert: kein Lexware-Aufruf. Der Abgleich an der
// Kundenseite ist Slice 2. sync_state wird gelesen und angezeigt, nie geschrieben.

// errCustomerNotFound ist das einzige „gibt es nicht", das die Handler kennen —
// unbekannte ID, kaputte ID und fremde ID enden alle im selben 404.
var errCustomerNotFound = errors.New("billing admin: Kunde nicht gefunden")

// maxNoteLen ist die Obergrenze aus der Story (4000 Zeichen) — gleich dem CHECK in
// Migration 274, damit die Eingabeprüfung eine lesbare Meldung gibt statt eines
// Constraint-Fehlers.
const maxNoteLen = 4000

// customerStages sind die Filter der Kundenliste, in Anzeige-Reihenfolge.
var customerStages = []string{"lead", "kunde", "ehemalig"}

type customerStore struct {
	db *pgxpool.Pool
}

// customerRow ist eine Zeile der Kundenliste und der Kopf der Kundenseite.
type customerRow struct {
	ID          string
	Stage       string // lead | kunde | ehemalig
	Source      string // formular | manuell | lexware
	Company     string
	ContactName string
	Email       string
	Phone       string
	VATID       string
	Street      string
	Zip         string
	City        string
	CountryCode string
	LexwareID   string // leer = nicht verknüpft
	SyncState   string // abgeglichen | abweichung | nicht_verknuepft | nicht_geprueft
	SyncChecked string
	Created     string

	// Aus den Abos, nicht gespeichert.
	Subs []subRow
}

// SyncLabel und SyncTone: was im Abgleich-Feld steht. Status nie nur über Farbe —
// der Text steht in der Pille.
func (c customerRow) SyncLabel() string {
	switch c.SyncState {
	case "abgeglichen":
		return "abgeglichen"
	case "abweichung":
		return "Abweichung"
	case "nicht_geprueft":
		return "noch nicht geprüft"
	default:
		return "nicht verknüpft"
	}
}

func (c customerRow) SyncTone() string {
	switch c.SyncState {
	case "abgeglichen":
		return "ok"
	case "abweichung":
		return "warn"
	default:
		return "neutral"
	}
}

func (c customerRow) StageTone() string {
	switch c.Stage {
	case "kunde":
		return "ok"
	case "ehemalig":
		return "neutral"
	default:
		return "brand"
	}
}

type noteRow struct {
	Body    string
	Created string
	By      string
}

// assignOrphans ordnet Abos, die nach Migration 274 entstanden sind (Formular,
// „+ Neues Abo", Freilizenz), einem Kunden zu und zieht die Stufe nach.
//
// Warum hier und nicht beim Anlegen des Abos: Das Anlegen ist Kernweg 1 („Kauf &
// Lizenz"), und Slice 1 fasst den Kaufweg nicht an. Die Regel selbst steht EINMAL in
// SQL (billing_assign_customer, Migration 274) — dieselbe, mit der die Migration die
// Bestandsabos übernommen hat. Der Advisory-Lock verhindert, dass zwei gleichzeitige
// Seitenaufrufe für dieselbe Mail zwei Kunden anlegen.
func (s customerStore) assignOrphans(ctx context.Context) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	//idempotent: Transaktionssperre, schreibt keine Zeile
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('billing_assign_customer'))`); err != nil {
		return err
	}
	// Erst die mit Lexware-Kontakt, wie in der Migration: Sie legen die Kunden an, an
	// die sich Anfragen mit derselben Mail hängen.
	rows, err := tx.Query(ctx, `
		SELECT id::text FROM billing_quote_requests
		 WHERE customer_id IS NULL
		 ORDER BY (NULLIF(btrim(COALESCE(lexware_contact_id, '')), '') IS NULL), created_at DESC, id`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		//idempotent: ein Abo mit Kunde bleibt unverändert, ein zweiter Lauf ändert nichts
		if _, err := tx.Exec(ctx, `SELECT billing_assign_customer($1::uuid)`, id); err != nil {
			return fmt.Errorf("Abo %s zuordnen: %w", id, err)
		}
	}
	// Die Stufe folgt in Slice 1 den Abos (Freigabe -> kunde, Kündigung -> ehemalig).
	//idempotent: 0 Zeilen, wenn jede Stufe schon stimmt
	if _, err := tx.Exec(ctx, `
		UPDATE billing_customers c
		   SET stage = billing_derive_stage(c.id), updated_at = NOW()
		 WHERE c.stage IS DISTINCT FROM billing_derive_stage(c.id)`); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const customerCols = `
	c.id::text, c.stage, c.source, c.company_name, c.contact_name, c.email, c.phone,
	c.vat_id, c.street, c.zip, c.city, c.country_code, COALESCE(c.lexware_contact_id, ''),
	c.sync_state, c.sync_checked_at, c.created_at`

func scanCustomer(row pgx.Row) (customerRow, error) {
	var r customerRow
	var checked *time.Time
	var created time.Time
	err := row.Scan(&r.ID, &r.Stage, &r.Source, &r.Company, &r.ContactName, &r.Email, &r.Phone,
		&r.VATID, &r.Street, &r.Zip, &r.City, &r.CountryCode, &r.LexwareID,
		&r.SyncState, &checked, &created)
	r.SyncChecked, r.Created = dayp(checked), day(created)
	return r, err
}

// list liefert alle Kunden, gefiltert nach Suchtext (Firma, Ansprechpartner, Mail)
// und Stufe. Gesucht wird in Go, nicht per ILIKE: dieselbe matches()-Regel wie in
// den übrigen Listen des Panels, und bei der Kundenzahl eines Ein-Personen-Betriebs
// kostet das nichts.
func (s customerStore) list(ctx context.Context, q, stage string) ([]customerRow, error) {
	rows, err := s.db.Query(ctx, `SELECT `+customerCols+` FROM billing_customers c ORDER BY lower(c.company_name), c.created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []customerRow
	for rows.Next() {
		r, err := scanCustomer(rows)
		if err != nil {
			return nil, err
		}
		if stage != "" && r.Stage != stage {
			continue
		}
		if q != "" && !matches(q, r.Company, r.ContactName, r.Email) {
			continue
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// get liefert einen Kunden. Eine ID, die keine UUID ist, fragt die DB gar nicht erst
// (sonst stünde ein Postgres-Fehler im Log, wo ein 404 hingehört).
func (s customerStore) get(ctx context.Context, id string) (customerRow, error) {
	if !isUUID(id) {
		return customerRow{}, errCustomerNotFound
	}
	r, err := scanCustomer(s.db.QueryRow(ctx, `SELECT `+customerCols+` FROM billing_customers c WHERE c.id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return customerRow{}, errCustomerNotFound
	}
	return r, err
}

func (s customerStore) notes(ctx context.Context, customerID string) ([]noteRow, error) {
	rows, err := s.db.Query(ctx, `
		SELECT body, created_at, created_by FROM billing_customer_notes
		 WHERE customer_id = $1::uuid ORDER BY created_at DESC, id`, customerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []noteRow
	for rows.Next() {
		var n noteRow
		var at time.Time
		if err := rows.Scan(&n.Body, &at, &n.By); err != nil {
			return nil, err
		}
		n.Created = at.In(berlin).Format("02.01.2006, 15:04")
		out = append(out, n)
	}
	return out, rows.Err()
}

// validateNote prüft den Notiztext an der Eingangsschicht. Die Meldung nennt nie
// den Text selbst — sie landet in einer URL (?flash=).
func validateNote(body string) (string, error) {
	body = strings.TrimSpace(body)
	switch {
	case body == "":
		return "", errors.New("Die Notiz ist leer.")
	case utf8.RuneCountInString(body) > maxNoteLen:
		return "", fmt.Errorf("Die Notiz ist zu lang (höchstens %d Zeichen).", maxNoteLen)
	}
	return body, nil
}

// addNote legt eine Notiz an. Der Kunde muss existieren — sonst errCustomerNotFound,
// keine Notiz an einer fremden oder erfundenen ID.
func (s customerStore) addNote(ctx context.Context, customerID, body, by string) error {
	if !isUUID(customerID) {
		return errCustomerNotFound
	}
	tag, err := s.db.Exec(ctx, `
		INSERT INTO billing_customer_notes (customer_id, body, created_by)
		SELECT id, $2, $3 FROM billing_customers WHERE id = $1::uuid`, customerID, body, by)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errCustomerNotFound
	}
	return nil
}

// invoices liefert die Rechnungen aller Abos eines Kunden, neueste zuerst.
func (s customerStore) invoices(ctx context.Context, customerID string) ([]invoiceRow, error) {
	rows, err := s.db.Query(ctx, `
		SELECT i.subscription_id::text, i.lexware_invoice_id, i.period_start, i.period_end,
		       i.net_amount_cents, i.status, i.paid_at, i.created_at, i.reminded_at
		  FROM billing_invoices i
		  JOIN billing_quote_requests s ON s.id = i.subscription_id
		 WHERE s.customer_id = $1::uuid
		 ORDER BY i.created_at DESC`, customerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []invoiceRow
	for rows.Next() {
		var r invoiceRow
		var from, to, created time.Time
		var cents int64
		var status string
		var paid, reminded *time.Time
		if err := rows.Scan(&r.SubID, &r.LexwareID, &from, &to, &cents, &status, &paid, &created, &reminded); err != nil {
			return nil, err
		}
		r.Period, r.Amount = day(from)+" – "+day(to), eur(cents)
		r.Paid, r.PaidOn = status == "paid", dayp(paid)
		r.Voided = status == "voided"
		r.Reminded = dayp(reminded)
		r.Overdue = !r.Paid && !r.Voided && time.Since(created) > 14*24*time.Hour
		out = append(out, r)
	}
	return out, rows.Err()
}

// licences liefert die Schlüssel aller Abos eines Kunden — gekürzt wie überall im
// Panel. licenceRow kann den vollen Schlüssel gar nicht tragen; er wird hier nur
// zum Kürzen gelesen.
func (s customerStore) licences(ctx context.Context, customerID string) ([]licenceRow, error) {
	rows, err := s.db.Query(ctx, `
		SELECT l.id::text, l.subscription_id::text, l.org_name, l.kind, l.license_key,
		       l.expires_at, l.last_seen_at, l.revoked_at, l.renewal_token::text, l.note
		  FROM billing_licenses l
		  JOIN billing_quote_requests s ON s.id = l.subscription_id
		 WHERE s.customer_id = $1::uuid
		 ORDER BY l.created_at DESC`, customerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type raw struct {
		r     licenceRow
		token string
	}
	var all []raw
	for rows.Next() {
		var x raw
		var key string
		var expires time.Time
		var lastSeen, revoked *time.Time
		if err := rows.Scan(&x.r.ID, &x.r.SubID, &x.r.OrgName, &x.r.Kind, &key,
			&expires, &lastSeen, &revoked, &x.token, &x.r.Note); err != nil {
			return nil, err
		}
		x.r.KeyShort = maskKey(key)
		x.r.Expires, x.r.Expired = day(expires), expires.Before(time.Now())
		x.r.Revoked = revoked != nil
		x.r.LastSeen = dayp(lastSeen)
		all = append(all, x)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	// Status erst nach dem Schließen der Zeilen: LicenceStatus fragt selbst die DB.
	out := make([]licenceRow, 0, len(all))
	for _, x := range all {
		if st, through, err := lexware.LicenceStatus(ctx, s.db, x.token); err == nil {
			x.r.Status, x.r.PaidThrough = string(st), dayOrEmpty(through)
		}
		out = append(out, x.r)
	}
	return out, nil
}
