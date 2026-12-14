// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/matharnica/vakt/internal/billing/licensing"
)

// Die Freigabe beansprucht die Anfrage, bevor sie Lexware ruft (Migration 276). Gegen
// echtes Postgres, Lexware als blockierbarer Transport — deterministisch, ohne Sleep-
// Wettläufe: Der Test hält die erste Freigabe IN Lexware fest und prüft dann, was eine
// zweite Freigabe bzw. ein Löschen in genau diesem Fenster tun.

// blockingLexware hält den ERSTEN Aufruf fest, bis release geschlossen wird, und
// antwortet dann (wie jeder weitere Aufruf) mit 503 — Lexware nicht erreichbar.
type blockingLexware struct {
	calls   atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func (b *blockingLexware) RoundTrip(r *http.Request) (*http.Response, error) {
	if b.calls.Add(1) == 1 {
		close(b.entered)
		<-b.release
	}
	return &http.Response{StatusCode: http.StatusServiceUnavailable, Status: "503 Service Unavailable",
		Body: io.NopCloser(strings.NewReader(`{"message":"test"}`)), Header: http.Header{}, Request: r}, nil
}

func claimHandler(t *testing.T, db *pgxpool.Pool) (*Handler, *blockingLexware) {
	t.Helper()
	lx := &blockingLexware{entered: make(chan struct{}), release: make(chan struct{})}
	c := New("test-key")
	c.http.Transport = lx
	h := &Handler{db: db, client: c, issuer: licensing.NewIssuer("not-a-real-pem-but-non-empty", licensing.SMTPConfig{})}
	return h, lx
}

func newClaimRequest(t *testing.T, db *pgxpool.Pool) string {
	t.Helper()
	tag := linkTag(t)
	var id string
	if err := db.QueryRow(context.Background(), `
		INSERT INTO billing_quote_requests (company_name, email, approval_token_hash, country_code, product, interval,
		                                    street, zip, city)
		VALUES ('ZZZ Claim', $1, 'not-a-real-hash', 'DE', 'pro', 'year', 'Teststr. 1', '12345', 'Teststadt') RETURNING id::text`,
		"zzz-claim-"+tag+"@example.invalid").Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, id)
	})
	return id
}

func claimStatus(t *testing.T, db *pgxpool.Pool, id string) string {
	t.Helper()
	var st string
	if err := db.QueryRow(context.Background(), `SELECT status FROM billing_quote_requests WHERE id = $1::uuid`, id).Scan(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

// TestClaimDB_DoubleApprovalAndDeleteDuringApproval: Während die erste Freigabe in
// Lexware hängt, steht die Anfrage auf „approving". Eine zweite Freigabe erstellt nichts
// und ruft Lexware nicht; das Löschen (Lead und Abo prüfen beide auf „requested") greift
// nicht. Scheitert Lexware, geht die Anfrage zurück auf „requested" — ohne Rechnung,
// ohne Lizenz.
func TestClaimDB_DoubleApprovalAndDeleteDuringApproval(t *testing.T) {
	db := linkDB(t)
	id := newClaimRequest(t, db)
	h, lx := claimHandler(t, db)

	first := make(chan ApproveResult, 1)
	go func() { first <- h.ApproveRequest(context.Background(), id, "test-a", "") }()

	select {
	case <-lx.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("die erste Freigabe hat Lexware nie erreicht")
	}
	if st := claimStatus(t, db, id); st != "approving" {
		t.Fatalf("während der Freigabe: Status %s, erwartet approving", st)
	}

	before := lx.calls.Load()
	second := h.ApproveRequest(context.Background(), id, "test-b", "")
	if second.OK || !second.Already || !strings.Contains(second.Message, "gerade freigegeben") {
		t.Errorf("zweite Freigabe: %+v", second)
	}
	if lx.calls.Load() != before {
		t.Error("die zweite Freigabe hat Lexware gerufen")
	}
	// Was deleteLead/deleteSubscription unter Sperre lesen: kein „requested" mehr.
	var deletable bool
	if err := db.QueryRow(context.Background(),
		`SELECT status = 'requested' FROM billing_quote_requests WHERE id = $1::uuid`, id).Scan(&deletable); err != nil || deletable {
		t.Errorf("die Anfrage sieht während der Freigabe löschbar aus (%v)", err)
	}

	close(lx.release)
	var res ApproveResult
	select {
	case res = <-first:
	case <-time.After(30 * time.Second):
		t.Fatal("die erste Freigabe kommt nicht zurück")
	}
	if res.OK {
		t.Fatalf("Freigabe gegen ein Lexware mit 503 meldet Erfolg: %+v", res)
	}
	if st := claimStatus(t, db, id); st != "requested" {
		t.Errorf("nach dem Lexware-Fehler: Status %s, erwartet requested", st)
	}
	var invoices, licences int
	_ = db.QueryRow(context.Background(), `
		SELECT (SELECT count(*) FROM billing_invoices WHERE subscription_id = $1::uuid),
		       (SELECT count(*) FROM billing_licenses WHERE subscription_id = $1::uuid)`, id).Scan(&invoices, &licences)
	if invoices != 0 || licences != 0 {
		t.Errorf("nach dem Abbruch: %d Rechnungen, %d Lizenzen", invoices, licences)
	}
}

// TestClaimDB_ApprovalWaitsForDelete: Hält ein Löschen die Abo-Zeile gesperrt, wartet
// die Freigabe am Beanspruchen. Nach dem Commit des Löschens findet sie keine Anfrage
// mehr — und ruft Lexware gar nicht erst. Genau das war der Fall „Rechnung in Lexware
// ohne Anfrage".
func TestClaimDB_ApprovalWaitsForDelete(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	id := newClaimRequest(t, db)
	h, lx := claimHandler(t, db)
	close(lx.release) // nichts festhalten — Lexware darf hier gar nicht gerufen werden

	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var st string
	if err := tx.QueryRow(ctx, `SELECT status FROM billing_quote_requests WHERE id = $1::uuid FOR UPDATE`, id).Scan(&st); err != nil {
		t.Fatal(err)
	}

	done := make(chan ApproveResult, 1)
	go func() { done <- h.ApproveRequest(context.Background(), id, "test", "") }()

	// Warten, bis die Freigabe nachweislich an der Zeilensperre hängt.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		if err := db.QueryRow(ctx, `
			SELECT count(*) FROM pg_stat_activity
			 WHERE wait_event_type = 'Lock' AND query LIKE '%SET status = ''approving''%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("die Freigabe wartet nicht auf die Sperre des Löschens")
		}
		time.Sleep(20 * time.Millisecond)
	}

	tag, err := tx.Exec(ctx, `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("löschen: %v, %d Zeilen", err, tag.RowsAffected())
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	select {
	case res := <-done:
		if res.OK || res.Message != "Anfrage nicht gefunden." {
			t.Errorf("Freigabe nach dem Löschen: %+v", res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("die Freigabe kommt nicht zurück")
	}
	if n := lx.calls.Load(); n != 0 {
		t.Errorf("Lexware wurde %d-mal gerufen, obwohl die Anfrage gelöscht war", n)
	}
}
