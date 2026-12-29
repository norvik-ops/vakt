// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/billing/licensing"
	"github.com/matharnica/vakt/internal/billing/mailtext"
)

// Signatur-Editor gegen echtes Postgres (Story billing-mail-und-signatur-editor.md,
// Slice 1).
//
//	VAKT_DB_URL=postgres://vakt:vakt@127.0.0.1:15432/vakt_test?sslmode=disable \
//	  go test -run TestSignatureDB ./internal/billing/admin/

// lockSignatureForTest: wie in mailtext/mailtext_db_test.go, gleicher Lock-Schlüssel —
// die jüngste Zeile gilt, und beide Pakete schreiben dieselbe Tabelle.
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

func signatureRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM billing_mail_texts WHERE kind = 'signature'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSignatureDB_EditSaveReset(t *testing.T) {
	f := panelDB(t)
	lockSignatureForTest(t, f.pool)
	iss := licensing.NewIssuer("", licensing.SMTPConfig{})
	iss.SetSignatureSource(mailtext.NewStore(f.pool))

	var logBuf bytes.Buffer
	oldLog := log.Logger
	log.Logger = zerolog.New(&logBuf)
	t.Cleanup(func() { log.Logger = oldLog })

	// Ausgangslage: Standard (eigene Zurücksetzen-Zeile, unabhängig von Altbestand).
	if rec := f.postForm("/mails/signatur", url.Values{"action": {"reset"}, "confirm": {"ja"}}, true); rec.Code != http.StatusSeeOther {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body.String())
	}

	// AK 6 und 7: Seite mit Standard, Vorschau mit Beispielwerten, kein echter Schlüssel.
	html := f.get(t, "/mails/signatur")
	for _, must := range []string{"Zurzeit gilt der <strong>Standard</strong>", "NorvikOps", licensing.PreviewKey,
		licensing.PreviewToken, "Zahlung eingegangen", "auf Standard zurückgesetzt", "local (ssh tunnel)"} {
		if !strings.Contains(html, must) {
			t.Errorf("GET: %q fehlt", must)
		}
	}
	if strings.Contains(html, fakeKey) {
		t.Fatal("Vorschau zeigt einen echten Schlüssel aus billing_licenses")
	}

	// AK 9: abgelehnte Eingaben schreiben nichts und sagen, warum.
	before := signatureRows(t, f.pool)
	for name, in := range map[string]string{
		"leer": "   ", "zu lang": strings.Repeat("x", 501), "zu viele Zeilen": strings.Repeat("a\n", 9),
		"Platzhalter": "Gruß {{schluessel}}", "Nullbyte": "Gruß\x00", "MIME-Grenze": "Gruß\n--vakt-license-boundary-8f3a1c",
	} {
		rec := f.postForm("/mails/signatur", url.Values{"action": {"save"}, "signature": {in}}, true)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Nichts gespeichert") {
			t.Errorf("%s: %d, erwartet 422 mit Meldung", name, rec.Code)
		}
	}
	if signatureRows(t, f.pool) != before {
		t.Fatal("abgelehnte Eingabe hat eine Zeile angelegt")
	}

	// AK 13 mit echter Datenbank: ohne CSRF-Cookie 403, nichts geschrieben.
	for _, action := range []string{"save", "reset"} {
		rec := f.postForm("/mails/signatur", url.Values{"action": {action}, "signature": {"Ohne CSRF"}, "confirm": {"ja"}}, false)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s ohne CSRF: %d", action, rec.Code)
		}
	}
	if signatureRows(t, f.pool) != before {
		t.Fatal("Request ohne CSRF hat geschrieben")
	}

	// Vorschau eines Entwurfs speichert nichts.
	rec := f.postForm("/mails/signatur", url.Values{"action": {"preview"}, "signature": {"Entwurf\nNur Vorschau"}}, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Entwurf\nNur Vorschau\n</pre>") {
		t.Errorf("Vorschau: %d", rec.Code)
	}
	if signatureRows(t, f.pool) != before {
		t.Fatal("Vorschau hat gespeichert")
	}

	// AK 8 und 10: Speichern mit \r\n — neue Zeile, \n gespeichert, nächste Mail trägt sie.
	logBuf.Reset()
	rec = f.postForm("/mails/signatur", url.Values{"action": {"save"}, "signature": {"Beste Grüße\r\nGEHEIMTEST"}}, true)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "Gespeichert") {
		t.Fatalf("save: %d %v", rec.Code, rec.Header())
	}
	if signatureRows(t, f.pool) != before+1 {
		t.Fatal("Speichern hat keine neue Zeile angelegt")
	}
	var body, by string
	if err := f.pool.QueryRow(context.Background(), `SELECT body, created_by FROM billing_mail_texts
		WHERE kind = 'signature' ORDER BY created_at DESC LIMIT 1`).Scan(&body, &by); err != nil {
		t.Fatal(err)
	}
	if body != "Beste Grüße\nGEHEIMTEST" || by != "local (ssh tunnel)" {
		t.Errorf("gespeichert %q von %q", body, by)
	}
	if got := iss.Signature(); got != body {
		t.Errorf("nächste Mail trägt %q", got)
	}
	// AK 14: genau eine Logzeile, mit kind, by, Version, Länge — ohne Text.
	logs := logBuf.String()
	if strings.Count(logs, "mail signature changed") != 1 || !strings.Contains(logs, `"kind":"signature"`) ||
		!strings.Contains(logs, `"version_id":"`) || !strings.Contains(logs, `"chars":22`) || !strings.Contains(logs, `"by":"local (ssh tunnel)"`) {
		t.Errorf("Logzeile falsch: %s", logs)
	}
	if strings.Contains(logs, "GEHEIMTEST") {
		t.Fatalf("Signaturtext im Log: %s", logs)
	}
	html = f.get(t, "/mails/signatur?flash=Gespeichert.")
	if !strings.Contains(html, "eigener Text") || !strings.Contains(html, "Gespeichert.") || !strings.Contains(html, "GEHEIMTEST\n</pre>") {
		t.Error("Seite zeigt die gespeicherte Signatur nicht")
	}

	// AK 12: Zurücksetzen nur mit Häkchen, dann Zeile mit body NULL und Standard.
	n := signatureRows(t, f.pool)
	if rec := f.postForm("/mails/signatur", url.Values{"action": {"reset"}}, true); rec.Code != http.StatusSeeOther || signatureRows(t, f.pool) != n {
		t.Fatal("Zurücksetzen ohne Bestätigung hat geschrieben")
	}
	logBuf.Reset()
	if rec := f.postForm("/mails/signatur", url.Values{"action": {"reset"}, "confirm": {"ja"}}, true); rec.Code != http.StatusSeeOther {
		t.Fatalf("reset: %d", rec.Code)
	}
	var isNull bool
	if err := f.pool.QueryRow(context.Background(), `SELECT body IS NULL FROM billing_mail_texts
		WHERE kind = 'signature' ORDER BY created_at DESC LIMIT 1`).Scan(&isNull); err != nil || !isNull {
		t.Fatalf("Zurücksetzen: body IS NULL = %v, %v", isNull, err)
	}
	if got := iss.Signature(); got != licensing.DefaultSignature {
		t.Errorf("nach Zurücksetzen: %q", got)
	}
	if !strings.Contains(logBuf.String(), `"reset":true`) {
		t.Errorf("Zurücksetzen nicht geloggt: %s", logBuf.String())
	}

	if rec := f.postForm("/mails/signatur", url.Values{"action": {"unbekannt"}}, true); rec.Code != http.StatusBadRequest {
		t.Errorf("unbekannte Aktion: %d", rec.Code)
	}
}
