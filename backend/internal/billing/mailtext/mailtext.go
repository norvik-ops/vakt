// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

// Package mailtext speichert die im Billing-Panel geänderte Signatur der
// Kunden-Mails (Tabelle billing_mail_texts, Migration 281).
//
// Die Tabelle ist nur anhängend: Jede Änderung ist eine neue Zeile, die jüngste je
// kind gilt, body NULL heißt „Standard aus dem Code“. Verlauf und Zurücksetzen sind
// damit dieselbe Sache. Story: docs/stories/billing-mail-und-signatur-editor.md.
//
// Der Text der Signatur kommt in kein Log und in keine Fehlermeldung — Fehler nennen
// höchstens die Versions-ID.
package mailtext

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// KindSignature ist der einzige kind, den Slice 1 schreibt.
const KindSignature = "signature"

// Grenzen der Signatur (Story, Offene Frage 5: übernommen). Die heutige hat 4 Zeilen.
const (
	MaxSignatureRunes = 500
	MaxSignatureLines = 8
)

// ValidationError ist eine abgelehnte Eingabe. Error() ist die Meldung für das Panel
// und nennt nie den eingegebenen Text. Der Handler unterscheidet sie per errors.As
// von einem Datenbankfehler.
type ValidationError struct{ msg string }

func (e *ValidationError) Error() string { return e.msg }

func invalid(format string, args ...any) error {
	return &ValidationError{msg: fmt.Sprintf(format, args...)}
}

// NormalizeSignature prüft und bereinigt eine Signatur aus dem Formular.
//
// Bereinigt: Browser-Zeilenenden (\r\n, \r) werden zu \n, Leerraum am Zeilenende und
// Leerzeilen am Anfang und Ende fallen weg. Abgelehnt (nichts wird gespeichert):
// leer, zu lang, zu viele Zeilen, Platzhalter-Klammern, Steuerzeichen außer dem
// Zeilenumbruch, Bidi-Steuerzeichen, ungültiges UTF-8, Zeilen mit „--“ am Anfang.
// Fehler sind immer *ValidationError; die Meldungen nennen nie den Text selbst.
func NormalizeSignature(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", invalid("Die Signatur enthält ungültige Zeichen.")
	}
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRightFunc(l, unicode.IsSpace)
	}
	s = strings.Trim(strings.Join(lines, "\n"), "\n")
	s = strings.TrimLeftFunc(s, unicode.IsSpace)

	switch {
	case s == "":
		return "", invalid("Die Signatur ist leer.")
	case strings.Contains(s, "{{") || strings.Contains(s, "}}"):
		return "", invalid("Die Signatur darf keine Platzhalter ({{ oder }}) enthalten.")
	}
	for _, r := range s {
		if r == '\n' {
			continue
		}
		// Zl/Zp (U+2028, U+2029) sind Zeilenumbrüche, die die Zeilengrenze umgehen.
		if unicode.IsControl(r) || isBidiControl(r) || unicode.In(r, unicode.Zl, unicode.Zp) {
			return "", invalid("Die Signatur enthält Steuerzeichen (z. B. Tabulator oder Nullbyte). Bitte nur normalen Text und Zeilenumbrüche.")
		}
	}
	// Eine Zeile mit „--“ am Anfang sieht für ein Mailprogramm wie eine MIME-Grenze aus.
	// Die Grenze der Rechnungs-Mails ist fest (licensing.Issuer.Send); eine Signaturzeile
	// „--vakt-license-boundary-…“ könnte dort Teile beenden oder anhängen.
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimLeftFunc(l, unicode.IsSpace), "--") {
			return "", invalid("Eine Zeile der Signatur beginnt mit „--“. Das ist in Mails eine technische Trennlinie — bitte die Striche entfernen oder etwas davor schreiben.")
		}
	}
	if n := utf8.RuneCountInString(s); n > MaxSignatureRunes {
		return "", invalid("Die Signatur ist zu lang: %d Zeichen, erlaubt sind höchstens %d.", n, MaxSignatureRunes)
	}
	if n := strings.Count(s, "\n") + 1; n > MaxSignatureLines {
		return "", invalid("Die Signatur hat %d Zeilen, erlaubt sind höchstens %d.", n, MaxSignatureLines)
	}
	return s, nil
}

// isBidiControl: Zeichen, die die Leserichtung umdrehen. In einer Mail lassen sie
// einen Text anders aussehen, als er ist (z. B. eine verdrehte Adresse).
func isBidiControl(r rune) bool {
	return (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) || r == 0x200E || r == 0x200F || r == 0x061C
}

// Version ist eine Zeile des Verlaufs. Body nil = auf Standard zurückgesetzt.
type Version struct {
	ID        string
	Body      *string
	CreatedBy string
	CreatedAt time.Time
}

// Store liest und schreibt billing_mail_texts.
type Store struct{ db *pgxpool.Pool }

func NewStore(db *pgxpool.Pool) *Store { return &Store{db: db} }

var errNoDB = errors.New("mailtext: no database")

// latest ist die jüngste Zeile eines kind; nil ohne Zeile.
func (s *Store) latest(ctx context.Context, kind string) (*Version, error) {
	if s == nil || s.db == nil {
		return nil, errNoDB
	}
	var v Version
	err := s.db.QueryRow(ctx, `
		SELECT id::text, body, created_by, created_at
		  FROM billing_mail_texts
		 WHERE kind = $1
		 ORDER BY created_at DESC, id DESC
		 LIMIT 1`, kind).Scan(&v.ID, &v.Body, &v.CreatedBy, &v.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("mailtext: read %s: %w", kind, err)
	}
	return &v, nil
}

// CurrentSignature erfüllt licensing.SignatureSource.
//
// Eine gespeicherte Signatur, die die heutigen Regeln nicht mehr erfüllt (z. B. nach
// einer strengeren Grenze im Code), gilt als Fehler: Dann geht der Standard raus, und
// das Log nennt die Versions-ID, nicht den Text.
func (s *Store) CurrentSignature(ctx context.Context) (string, bool, error) {
	v, err := s.latest(ctx, KindSignature)
	if err != nil {
		return "", false, err
	}
	if v == nil || v.Body == nil {
		return "", false, nil
	}
	sig, err := NormalizeSignature(*v.Body)
	if err != nil {
		return "", false, fmt.Errorf("mailtext: stored signature %s is no longer valid", v.ID)
	}
	return sig, true, nil
}

// LatestSignature ist die jüngste Signatur-Version für die Panel-Seite; nil ohne Zeile.
func (s *Store) LatestSignature(ctx context.Context) (*Version, error) {
	return s.latest(ctx, KindSignature)
}

// SaveSignature legt eine neue Version an. body nil = auf Standard zurücksetzen;
// sonst wird body geprüft und bereinigt gespeichert. Gibt die Versions-ID und die
// gespeicherte Länge in Zeichen zurück.
func (s *Store) SaveSignature(ctx context.Context, body *string, by string) (id string, chars int, err error) {
	if s == nil || s.db == nil {
		return "", 0, errNoDB
	}
	var stored *string
	if body != nil {
		norm, err := NormalizeSignature(*body)
		if err != nil {
			return "", 0, err
		}
		stored = &norm
		chars = utf8.RuneCountInString(norm)
	}
	if strings.TrimSpace(by) == "" {
		by = "unbekannt"
	}
	// clock_timestamp statt NOW(): zwei Änderungen in derselben Transaktion bzw. in
	// schneller Folge bekommen verschiedene Zeitpunkte, die Reihenfolge bleibt eindeutig.
	if err := s.db.QueryRow(ctx, `
		INSERT INTO billing_mail_texts (kind, subject, body, created_by, created_at)
		VALUES ($1, NULL, $2, $3, clock_timestamp())
		RETURNING id::text`, KindSignature, stored, by).Scan(&id); err != nil {
		return "", 0, fmt.Errorf("mailtext: save signature: %w", err)
	}
	return id, chars, nil
}

// SignatureHistory sind die letzten Versionen, jüngste zuerst.
func (s *Store) SignatureHistory(ctx context.Context, limit int) ([]Version, error) {
	if s == nil || s.db == nil {
		return nil, errNoDB
	}
	rows, err := s.db.Query(ctx, `
		SELECT id::text, body, created_by, created_at
		  FROM billing_mail_texts
		 WHERE kind = $1
		 ORDER BY created_at DESC, id DESC
		 LIMIT $2`, KindSignature, limit)
	if err != nil {
		return nil, fmt.Errorf("mailtext: history: %w", err)
	}
	defer rows.Close()
	var out []Version
	for rows.Next() {
		var v Version
		if err := rows.Scan(&v.ID, &v.Body, &v.CreatedBy, &v.CreatedAt); err != nil {
			return nil, fmt.Errorf("mailtext: history: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
