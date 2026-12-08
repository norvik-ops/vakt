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
)

// Wiedervorlagen, Slice 3 (Story docs/stories/billing-crm-und-panel-design.md, AK 1):
// anlegen, erledigen, verschieben. Fällig ist, was heute oder früher dran war und
// nicht erledigt ist — „heute" in Berlin, nicht in UTC.
//
// Der Titel ist Freitext wie eine Notiz: Er erscheint in keinem Log und in keiner
// Weiterleitungs-URL.

var errFollowupNotFound = errors.New("billing admin: Wiedervorlage nicht gefunden")

// nowFunc ist die Uhr der Kundenverwaltung — im Test verstellbar (12-Monats-Regel).
var nowFunc = time.Now

// maxFollowupTitle ist gleich dem CHECK in Migration 275.
const maxFollowupTitle = 200

// maxPostponeDays begrenzt „verschieben um n Tage" — ein Jahr reicht, alles darüber
// ist ein Tippfehler.
const maxPostponeDays = 366

// followupRow ist eine Wiedervorlage samt Firma (für Übersicht und Liste).
type followupRow struct {
	ID         string
	CustomerID string
	Company    string
	Title      string
	DueOn      string // 02.01.2006
	DueISO     string // 2006-01-02, für <input type=date>
	Done       bool
	DoneOn     string
	Chip       string // „heute", „morgen", „seit 3 Tagen", „in 5 Tagen"
	ChipTone   string // bad = überfällig, warn = heute, neutral = später
	Due        bool   // heute oder überfällig
}

// today ist das heutige Datum in Berlin als Mitternacht UTC — so vergleicht es sich
// mit einer DATE-Spalte ohne Zeitzonen-Verschiebung.
func today(now time.Time) time.Time {
	n := now.In(berlin)
	return time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)
}

// dueChip beschriftet die Fälligkeit relativ zu heute. Überfällig ist rot und sagt
// „seit", damit es auch ohne Farbe gelesen wird.
func dueChip(due, now time.Time) (text, tone string) {
	days := int(due.Sub(today(now)).Hours() / 24)
	switch {
	case days < -1:
		return fmt.Sprintf("seit %d Tagen", -days), "bad"
	case days == -1:
		return "seit gestern", "bad"
	case days == 0:
		return "heute", "warn"
	case days == 1:
		return "morgen", "neutral"
	default:
		return fmt.Sprintf("in %d Tagen", days), "neutral"
	}
}

// validateFollowup prüft Titel und Datum an der Eingangsschicht. Die Meldungen nennen
// nie den Titel — sie landen in einer URL (?flash=).
func validateFollowup(title, due string, now time.Time) (string, time.Time, error) {
	title = strings.TrimSpace(title)
	switch {
	case title == "":
		return "", time.Time{}, errors.New("Die Wiedervorlage braucht einen Titel.")
	case utf8.RuneCountInString(title) > maxFollowupTitle:
		return "", time.Time{}, fmt.Errorf("Der Titel ist zu lang (höchstens %d Zeichen).", maxFollowupTitle)
	}
	d, err := parseDue(due, now)
	return title, d, err
}

// parseDue liest ein Datum aus <input type=date>. Vergangene Tage sind erlaubt (eine
// nachgetragene Wiedervorlage ist sofort fällig); mehr als zwei Jahre in der Zukunft
// nicht — das ist ein Tippfehler im Jahr.
func parseDue(s string, now time.Time) (time.Time, error) {
	d, err := time.Parse("2006-01-02", strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, errors.New("Bitte ein gültiges Datum wählen.")
	}
	t := today(now)
	if d.Before(t.AddDate(-1, 0, 0)) || d.After(t.AddDate(2, 0, 0)) {
		return time.Time{}, errors.New("Das Datum liegt zu weit weg (höchstens ein Jahr zurück, zwei Jahre voraus).")
	}
	return d, nil
}

func (s customerStore) addFollowup(ctx context.Context, customerID, title string, due time.Time, by string) error {
	if !isUUID(customerID) {
		return errCustomerNotFound
	}
	tag, err := s.db.Exec(ctx, `
		INSERT INTO billing_followups (customer_id, due_on, title, created_by)
		SELECT id, $2::date, $3, $4 FROM billing_customers WHERE id = $1::uuid`,
		customerID, due.Format("2006-01-02"), title, by)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errCustomerNotFound
	}
	return nil
}

// followupCustomer liefert den Kunden einer Wiedervorlage — für die Weiterleitung
// nach einer Aktion.
func (s customerStore) followupCustomer(ctx context.Context, id string) (string, error) {
	if !isUUID(id) {
		return "", errFollowupNotFound
	}
	var cid string
	err := s.db.QueryRow(ctx, `SELECT customer_id::text FROM billing_followups WHERE id = $1::uuid`, id).Scan(&cid)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errFollowupNotFound
	}
	return cid, err
}

// doneFollowup hakt eine Wiedervorlage ab. Zweimal erledigen ist kein Fehler, ändert
// aber das Erledigt-Datum nicht.
func (s customerStore) doneFollowup(ctx context.Context, id string) error {
	if !isUUID(id) {
		return errFollowupNotFound
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE billing_followups SET done_at = COALESCE(done_at, NOW()) WHERE id = $1::uuid`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errFollowupNotFound
	}
	return nil
}

// postponeFollowup setzt das neue Datum. Verschieben öffnet eine erledigte
// Wiedervorlage wieder — wer sie verschiebt, will sie wiedersehen.
func (s customerStore) postponeFollowup(ctx context.Context, id string, due time.Time) error {
	if !isUUID(id) {
		return errFollowupNotFound
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE billing_followups SET due_on = $2::date, done_at = NULL WHERE id = $1::uuid`,
		id, due.Format("2006-01-02"))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errFollowupNotFound
	}
	return nil
}

// followups liest Wiedervorlagen. customerID leer = alle Kunden; openOnly = nur nicht
// erledigte. Offene zuerst nach Fälligkeit, erledigte danach, jüngste zuerst.
func (s customerStore) followups(ctx context.Context, customerID string, openOnly bool, now time.Time) ([]followupRow, error) {
	rows, err := s.db.Query(ctx, `
		SELECT f.id::text, f.customer_id::text, c.company_name, f.title, f.due_on, f.done_at
		  FROM billing_followups f
		  JOIN billing_customers c ON c.id = f.customer_id
		 WHERE ($1 = '' OR f.customer_id = NULLIF($1, '')::uuid)
		   AND (NOT $2 OR f.done_at IS NULL)
		 ORDER BY (f.done_at IS NOT NULL), f.due_on, f.created_at DESC NULLS LAST, f.id`,
		customerID, openOnly)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []followupRow
	for rows.Next() {
		var r followupRow
		var due time.Time
		var done *time.Time
		if err := rows.Scan(&r.ID, &r.CustomerID, &r.Company, &r.Title, &due, &done); err != nil {
			return nil, err
		}
		due = time.Date(due.Year(), due.Month(), due.Day(), 0, 0, 0, 0, time.UTC)
		r.DueOn, r.DueISO = day(due), due.Format("2006-01-02")
		r.Done, r.DoneOn = done != nil, dayp(done)
		if !r.Done {
			r.Chip, r.ChipTone = dueChip(due, now)
			r.Due = !due.After(today(now))
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// loadOpenFollowups liest die offenen Wiedervorlagen aller Kunden für die Übersicht.
// Eine Variable, damit ein Test den Fehlerfall erzwingen kann.
var loadOpenFollowups = func(ctx context.Context, s customerStore, now time.Time) ([]followupRow, error) {
	return s.followups(ctx, "", true, now)
}

// dueFollowups zählt die fälligen (heute oder überfällig, nicht erledigt) — dieselbe
// Regel wie followupRow.Due, für Navigation und Handlungskarte.
const dueFollowupsSQL = `(SELECT count(*) FROM billing_followups WHERE done_at IS NULL AND due_on <= $1::date)`
