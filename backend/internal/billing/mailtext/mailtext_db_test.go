// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package mailtext

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/billing/licensing"
)

//	VAKT_DB_URL=postgres://vakt:vakt@127.0.0.1:15432/vakt_test?sslmode=disable \
//	  go test ./internal/billing/mailtext/

// signatureDB gibt eine Verbindung zur migrierten Test-Datenbank und sperrt die
// Signatur für die Dauer des Tests: Die jüngste Zeile gilt, und die Tests im Paket
// admin schreiben dieselbe Tabelle (go test läuft Pakete parallel). Die eigenen Zeilen
// werden danach entfernt.
func signatureDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dbURL := os.Getenv("VAKT_DB_URL")
	if dbURL == "" {
		t.Skip("VAKT_DB_URL not set — needs a migrated Postgres (set in CI)")
	}
	pool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	lockSignatureForTest(t, pool)
	return pool
}

// lockSignatureForTest: Advisory-Lock auf einer eigenen Verbindung, beim Aufräumen
// werden die Signatur-Zeilen ab Teststart entfernt (unter dem Lock schreibt niemand
// sonst). Gleiche Funktion in admin/signature_db_test.go — gleicher Lock-Schlüssel.
func lockSignatureForTest(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtext('billing_mail_texts_test'))`); err != nil {
		conn.Release()
		t.Fatal(err)
	}
	var start string
	if err := conn.QueryRow(ctx, `SELECT clock_timestamp()::text`).Scan(&start); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(ctx, `DELETE FROM billing_mail_texts WHERE kind = 'signature' AND created_at >= $1::timestamptz`, start)
		_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(hashtext('billing_mail_texts_test'))`)
		conn.Release()
	})
}

func TestSignatureDB_SaveCurrentHistoryReset(t *testing.T) {
	pool := signatureDB(t)
	ctx := context.Background()
	st := NewStore(pool)

	// Zurückgesetzt = Standard.
	if _, _, err := st.SaveSignature(ctx, nil, "test@example.invalid"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.CurrentSignature(ctx); err != nil || ok {
		t.Fatalf("nach Zurücksetzen: ok=%v err=%v, erwartet Standard", ok, err)
	}

	raw := "Beste Grüße\r\nTest\r\n"
	id, chars, err := st.SaveSignature(ctx, &raw, "test@example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	if chars != len([]rune("Beste Grüße\nTest")) {
		t.Errorf("Länge %d", chars)
	}
	var stored string
	if err := pool.QueryRow(ctx, `SELECT body FROM billing_mail_texts WHERE id = $1::uuid`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "Beste Grüße\nTest" {
		t.Errorf("gespeichert %q, erwartet \\n statt \\r\\n", stored)
	}
	sig, ok, err := st.CurrentSignature(ctx)
	if err != nil || !ok || sig != "Beste Grüße\nTest" {
		t.Fatalf("CurrentSignature = %q, %v, %v", sig, ok, err)
	}

	// Die nächste Mail trägt den neuen Text: derselbe Weg wie beim Versand.
	iss := licensing.NewIssuer("", licensing.SMTPConfig{})
	iss.SetSignatureSource(st)
	if got := iss.Signature(); got != "Beste Grüße\nTest" {
		t.Errorf("Issuer.Signature() = %q", got)
	}

	if _, _, err := st.SaveSignature(ctx, nil, "zweite@example.invalid"); err != nil {
		t.Fatal(err)
	}
	if got := iss.Signature(); got != licensing.DefaultSignature {
		t.Errorf("nach Zurücksetzen: %q", got)
	}
	hist, err := st.SignatureHistory(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 3 || hist[0].Body != nil || hist[0].CreatedBy != "zweite@example.invalid" ||
		hist[1].Body == nil || hist[1].ID != id {
		t.Fatalf("Verlauf falsch (jüngste zuerst erwartet): %+v", hist)
	}

	// Eine abgelehnte Eingabe schreibt nichts.
	before := countSignatureRows(t, pool)
	bad := "Gruß\x00"
	if _, _, err := st.SaveSignature(ctx, &bad, "x"); err == nil {
		t.Fatal("Nullbyte gespeichert")
	}
	if countSignatureRows(t, pool) != before {
		t.Fatal("abgelehnte Signatur hat eine Zeile angelegt")
	}
}

// Eine gespeicherte Signatur, die heute ungültig wäre (an der Prüfung vorbei in die
// Tabelle gekommen), wirkt nicht: Standard, Warnung mit ID, ohne Text.
func TestSignatureDB_InvalidStoredFallsBack(t *testing.T) {
	pool := signatureDB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO billing_mail_texts (kind, body, created_by, created_at)
		VALUES ('signature', 'GEHEIM {{schluessel}}', 'test', clock_timestamp())`); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })

	iss := licensing.NewIssuer("", licensing.SMTPConfig{})
	iss.SetSignatureSource(NewStore(pool))
	if got := iss.Signature(); got != licensing.DefaultSignature {
		t.Fatalf("ungültige Signatur gilt: %q", got)
	}
	if !strings.Contains(buf.String(), "no longer valid") || strings.Contains(buf.String(), "GEHEIM") {
		t.Fatalf("Log falsch: %s", buf.String())
	}
}

// AK 5: Datenbank weg — die Mail geht mit der Standardsignatur raus.
func TestSignatureDB_ClosedPoolFallsBack(t *testing.T) {
	dbURL := os.Getenv("VAKT_DB_URL")
	if dbURL == "" {
		t.Skip("VAKT_DB_URL not set — needs a migrated Postgres (set in CI)")
	}
	pool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()

	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })

	iss := licensing.NewIssuer("", licensing.SMTPConfig{})
	iss.SetSignatureSource(NewStore(pool))
	if got := iss.Signature(); got != licensing.DefaultSignature {
		t.Fatalf("geschlossene Verbindung: %q", got)
	}
	if !strings.Contains(buf.String(), `"level":"warn"`) {
		t.Fatalf("keine Warnung: %s", buf.String())
	}
}

func countSignatureRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM billing_mail_texts WHERE kind = 'signature'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
