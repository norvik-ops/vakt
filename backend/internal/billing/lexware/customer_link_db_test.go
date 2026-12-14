// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/billing/licensing"
)

// Lead bei Anfrage, Kunde bei Freigabe (Kundenverwaltung Slice 3, AK 5) gegen echtes
// Postgres mit Migration 275. Läuft nur mit VAKT_DB_URL (im CI-Testjob gesetzt).

func linkDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("VAKT_DB_URL")
	if url == "" {
		t.Skip("VAKT_DB_URL not set — needs a migrated Postgres (set in CI)")
	}
	db, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

func linkTag(t *testing.T) string {
	t.Helper()
	b := make([]byte, 5)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// TestLinkDB_QuoteRequestBecomesLead: Das öffentliche Formular legt die Anfrage an UND
// einen Kunden der Stufe lead, Quelle formular, ohne Lexware-Kontakt. Eine zweite
// Anfrage derselben Mail hängt sich an denselben Lead.
func TestLinkDB_QuoteRequestBecomesLead(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	tag := linkTag(t)
	mail := "zzz-link-" + tag + "@example.invalid"
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM billing_quote_requests WHERE email = $1`, mail)
		_, _ = db.Exec(context.Background(), `DELETE FROM billing_customers WHERE email = $1`, mail)
	})
	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })

	// SMTP zeigt ins Leere: Die Mail an den Verkäufer scheitert sofort, die Anfrage
	// muss trotzdem stehen — wie in Produktion bei einem Mail-Ausfall.
	h := NewHandler(db, nil, nil, licensing.SMTPConfig{Host: "127.0.0.1", Port: "1"}, "https://billing.test", "x@example.invalid")
	post := func() {
		t.Helper()
		e := echo.New()
		body := `{"company_name":"ZZZ Link ` + tag + `","email":"` + mail + `","country_code":"DE","street":"Teststr. 1","zip":"12345","city":"Teststadt"}`
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		if err := h.RequestQuote(e.NewContext(req, rec)); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("Anfrage: %v %d %s", err, rec.Code, rec.Body.String())
		}
	}
	post()
	post()

	var customers, subs, unassigned int
	var stage, source, syncState string
	var contact *string
	if err := db.QueryRow(ctx, `
		SELECT count(DISTINCT c.id), count(s.id), count(*) FILTER (WHERE s.customer_id IS NULL),
		       min(c.stage), min(c.source), min(c.sync_state), min(c.lexware_contact_id)
		  FROM billing_quote_requests s LEFT JOIN billing_customers c ON c.id = s.customer_id
		 WHERE s.email = $1`, mail).
		Scan(&customers, &subs, &unassigned, &stage, &source, &syncState, &contact); err != nil {
		t.Fatal(err)
	}
	if subs != 2 || unassigned != 0 || customers != 1 {
		t.Fatalf("%d Anfragen, %d ohne Kunde, %d Kunden — erwartet 2, 0, 1", subs, unassigned, customers)
	}
	if stage != "lead" || source != "formular" || syncState != "nicht_verknuepft" || contact != nil {
		t.Errorf("Lead: Stufe %s, Quelle %s, Abgleich %s, Kontakt %v", stage, source, syncState, contact)
	}
	if strings.Contains(buf.String(), mail) || strings.Contains(buf.String(), "ZZZ Link") {
		t.Errorf("Kontaktfelder im Log: %s", buf.String())
	}
}

// TestLinkDB_ApprovalMakesCustomer: Nach der Freigabe ist der Lead Kunde und trägt den
// Lexware-Kontakt. Hat schon ein anderer Kunde diesen Kontakt, bleibt alles stehen —
// kein Fehler, kein stilles Zusammenlegen.
func TestLinkDB_ApprovalMakesCustomer(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	tag := linkTag(t)
	mail := "zzz-link-" + tag + "@example.invalid"
	contactID := "ZZZ-LINK-" + tag
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM billing_quote_requests WHERE email LIKE $1`, "zzz-link-"+tag+"%")
		_, _ = db.Exec(context.Background(), `DELETE FROM billing_customers WHERE email LIKE $1`, "zzz-link-"+tag+"%")
	})
	h := &Handler{db: db}

	newRequest := func(email string) string {
		var id string
		if err := db.QueryRow(ctx, `
			INSERT INTO billing_quote_requests (company_name, email, approval_token_hash)
			VALUES ('ZZZ Link', $1, 'not-a-real-hash') RETURNING id::text`, email).Scan(&id); err != nil {
			t.Fatal(err)
		}
		h.attachLead(id)
		return id
	}
	approve := func(id string) {
		// Was ApproveRequest am Abo schreibt — der Lexware-Teil ist hier nicht Thema.
		if _, err := db.Exec(ctx, `UPDATE billing_quote_requests SET status = 'approved', approved_at = NOW(),
		                              lexware_contact_id = $2 WHERE id = $1::uuid`, id, contactID); err != nil {
			t.Fatal(err)
		}
		h.customerAfterApproval(id)
	}
	customer := func(subID string) (id, stage string, contact *string) {
		if err := db.QueryRow(ctx, `
			SELECT c.id::text, c.stage, c.lexware_contact_id FROM billing_customers c
			  JOIN billing_quote_requests s ON s.customer_id = c.id WHERE s.id = $1::uuid`, subID).Scan(&id, &stage, &contact); err != nil {
			t.Fatal(err)
		}
		return id, stage, contact
	}

	a := newRequest(mail)
	if _, stage, _ := customer(a); stage != "lead" {
		t.Fatalf("vor der Freigabe: Stufe %s, erwartet lead", stage)
	}
	approve(a)
	cid, stage, contact := customer(a)
	if stage != "kunde" || contact == nil || *contact != contactID {
		t.Errorf("nach der Freigabe: Stufe %s, Kontakt %v — erwartet kunde, %s", stage, contact, contactID)
	}
	h.customerAfterApproval(a) // idempotent
	if again, _, _ := customer(a); again != cid {
		t.Error("ein zweiter Aufruf hat den Kunden gewechselt")
	}

	// Ein anderer Lead (andere Mail), dessen Freigabe auf DENSELBEN Lexware-Kontakt
	// gebucht wird (im Panel ausgewählt): Er wird Kunde, bekommt den Kontakt aber
	// nicht — der gehört schon dem ersten (UNIQUE). Kein Fehler.
	b := newRequest("zzz-link-" + tag + "-b@example.invalid")
	approve(b)
	bid, bstage, bcontact := customer(b)
	if bid == cid || bstage != "kunde" || bcontact != nil {
		t.Errorf("zweiter Lead: Kunde %s (erster %s), Stufe %s, Kontakt %v", bid, cid, bstage, bcontact)
	}
}

// TestLinkDB_FailureIsSwallowed: Scheitert die Zuordnung, passiert nichts weiter als
// eine Logzeile mit der ID — kein Panic, kein Fehler nach oben.
func TestLinkDB_FailureIsSwallowed(t *testing.T) {
	db := linkDB(t)
	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })

	h := &Handler{db: db}
	h.attachLead("keine-uuid")
	h.customerAfterApproval("keine-uuid")
	if strings.Count(buf.String(), `"request_id":"keine-uuid"`) != 2 {
		t.Errorf("Fehlschlag nicht geloggt: %s", buf.String())
	}
	(&Handler{}).attachLead("egal") // ohne DB: still nichts
}
