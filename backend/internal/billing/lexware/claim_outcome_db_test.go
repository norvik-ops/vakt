// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/matharnica/vakt/internal/billing/licensing"
)

// Unklarer Ausgang in Lexware (Migration 276): Nur wenn SICHER keine Rechnung entstanden
// ist, wird ein Anspruch freigegeben. Zeitlimit, Transportfehler, 5xx oder eine unlesbare
// Antwort lassen Anfrage bzw. Abo gesperrt — sonst erzeugt der nächste Versuch eine
// doppelte finalisierte Rechnung. Gilt für Freigabe, Umwandeln und Verlängern.

// invoiceOutcome ist, was die Fake-Lexware auf POST /v1/invoices antwortet.
type invoiceOutcome int

const (
	invoiceRejected  invoiceOutcome = iota // 422: sicher nicht angelegt
	invoiceDown                            // 503: unklar
	invoiceTransport                       // Verbindung reißt ab: unklar
	invoiceGarbage                         // 200, aber unlesbar: unklar (sie IST angelegt)
)

// fakeLexware beantwortet Kontaktsuche (leer) und Kontaktanlage (ok) und bei der
// Rechnung, was outcome sagt. block hält den ERSTEN Aufruf fest (nil = nicht).
type fakeLexware struct {
	outcome  invoiceOutcome
	calls    atomic.Int32
	invoices atomic.Int32
	entered  chan struct{}
	block    chan struct{}

	// invEntered/invBlock halten den Rechnungsaufruf fest (nil = nicht).
	invEntered chan struct{}
	invBlock   chan struct{}
}

func resp(r *http.Request, code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Status: http.StatusText(code), Header: http.Header{},
		Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

func (f *fakeLexware) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.calls.Add(1) == 1 && f.block != nil {
		close(f.entered)
		<-f.block
		return resp(r, http.StatusServiceUnavailable, `{}`), nil
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/contacts"):
		return resp(r, http.StatusOK, `{"content":[]}`), nil
	case r.Method == http.MethodPost && r.URL.Path == "/v1/contacts":
		return resp(r, http.StatusOK, `{"id":"zzz-contact"}`), nil
	case r.Method == http.MethodPost && r.URL.Path == "/v1/invoices":
		f.invoices.Add(1)
		if f.invBlock != nil {
			close(f.invEntered)
			<-f.invBlock
		}
		switch f.outcome {
		case invoiceRejected:
			return resp(r, http.StatusUnprocessableEntity, `{"message":"validation failed"}`), nil
		case invoiceDown:
			return resp(r, http.StatusServiceUnavailable, `{}`), nil
		case invoiceTransport:
			return nil, errors.New("connection reset by peer")
		default:
			return resp(r, http.StatusOK, `<html>kein JSON</html>`), nil
		}
	}
	return resp(r, http.StatusNotFound, `{}`), nil
}

func outcomeHandler(db *pgxpool.Pool, f *fakeLexware) *Handler {
	c := New("test-key")
	c.http.Transport = f
	return &Handler{db: db, client: c, issuer: licensing.NewIssuer("not-a-real-pem-but-non-empty", licensing.SMTPConfig{})}
}

func subState(t *testing.T, db *pgxpool.Pool, id string) (status string, claim *string, claimed bool) {
	t.Helper()
	if err := db.QueryRow(context.Background(), `
		SELECT status, lexware_claim, claimed_at IS NOT NULL FROM billing_quote_requests WHERE id = $1::uuid`, id).
		Scan(&status, &claim, &claimed); err != nil {
		t.Fatal(err)
	}
	return
}

func TestNotCreatedClassification(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome invoiceOutcome
		want    bool
	}{
		{"422 abgelehnt", invoiceRejected, true},
		{"503", invoiceDown, false},
		{"Transportfehler", invoiceTransport, false},
		{"unlesbare Antwort", invoiceGarbage, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := New("k")
			c.http.Transport = &fakeLexware{outcome: tc.outcome}
			_, err := c.CreateInvoice(context.Background(), InvoiceInput{ContactID: "x", Title: "t", CountryCode: "DE"})
			if err == nil {
				t.Fatal("kein Fehler")
			}
			if got := NotCreated(err); got != tc.want {
				t.Errorf("NotCreated(%v) = %v, erwartet %v", err, got, tc.want)
			}
		})
	}
	if !NotCreated(func() error { _, err := New("").CreateInvoice(context.Background(), InvoiceInput{}); return err }()) {
		t.Error("ohne API-Schlüssel geht nichts raus — muss als sicher nicht angelegt gelten")
	}
}

// TestClaimDB_ApprovalInvoiceOutcome: 422 gibt die Anfrage frei; 503, Transportfehler und
// eine unlesbare Antwort sperren sie als approval_unclear. Eine zweite Freigabe danach
// ruft Lexware nicht mehr.
func TestClaimDB_ApprovalInvoiceOutcome(t *testing.T) {
	db := linkDB(t)
	for _, tc := range []struct {
		name    string
		outcome invoiceOutcome
		want    string
	}{
		{"abgelehnt", invoiceRejected, "requested"},
		{"503", invoiceDown, StatusApprovalUnclear},
		{"Transport", invoiceTransport, StatusApprovalUnclear},
		{"unlesbar", invoiceGarbage, StatusApprovalUnclear},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := newClaimRequest(t, db)
			f := &fakeLexware{outcome: tc.outcome}
			h := outcomeHandler(db, f)
			res := h.ApproveRequest(context.Background(), id, "test", "")
			if res.OK {
				t.Fatalf("Erfolg gemeldet: %+v", res)
			}
			st, _, claimed := subState(t, db, id)
			if st != tc.want {
				t.Fatalf("Status %s, erwartet %s (%s)", st, tc.want, res.Message)
			}
			if st == "requested" && claimed {
				t.Error("claimed_at nach der Freigabe nicht zurückgesetzt")
			}
			if st == StatusApprovalUnclear && !strings.Contains(res.Message, "UNKLAR") {
				t.Errorf("Meldung sagt nicht, dass der Ausgang unklar ist: %s", res.Message)
			}
			before := f.invoices.Load()
			again := h.ApproveRequest(context.Background(), id, "test", "")
			if st == StatusApprovalUnclear && (again.OK || !again.Already || f.invoices.Load() != before) {
				t.Errorf("zweite Freigabe nach unklarem Ausgang: %+v, Rechnungsaufrufe %d → %d", again, before, f.invoices.Load())
			}
		})
	}
}

// newPayingSub legt ein bezahltes Abo an: Freilizenz (zum Umwandeln) oder bereits
// zahlend mit Lexware-Kontakt und fälliger Verlängerung.
func newPayingSub(t *testing.T, db *pgxpool.Pool, free bool) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := db.QueryRow(ctx, `
		INSERT INTO billing_quote_requests (company_name, email, approval_token_hash, status, product, interval,
		                                    is_free, lexware_contact_id, approved_at, paid_at, next_invoice_at)
		VALUES ('ZZZ Claim', $1, 'not-a-real-hash', 'paid', 'pro', 'year', $2,
		        CASE WHEN $2 THEN NULL ELSE 'zzz-contact' END, NOW(), NOW(), NOW() - INTERVAL '1 day')
		RETURNING id::text`, "zzz-claim-"+linkTag(t)+"@example.invalid", free).Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, id)
	})
	if _, err := db.Exec(ctx, `
		INSERT INTO billing_invoices (subscription_id, lexware_invoice_id, period_start, period_end,
		                              net_amount_cents, status, paid_at)
		VALUES ($1::uuid, $2, CURRENT_DATE - 360, CURRENT_DATE + 5, 0, 'paid', NOW())`,
		id, "free:"+id+":zzz"); err != nil {
		t.Fatal(err)
	}
	return id
}

var convertForm = ConvertInput{Street: "Teststr. 1", Zip: "12345", City: "Teststadt", CountryCode: "DE"}

// TestClaimDB_ConvertIsClaimed: Während „In zahlendes Abo umwandeln" in Lexware hängt,
// steht das Abo auf converting; eine zweite Umwandlung ruft Lexware nicht. Scheitert
// Lexware vor der Rechnung, ist der Anspruch wieder frei und nichts umgestellt.
func TestClaimDB_ConvertIsClaimed(t *testing.T) {
	db := linkDB(t)
	id := newPayingSub(t, db, true)
	f := &fakeLexware{entered: make(chan struct{}), block: make(chan struct{})}
	h := outcomeHandler(db, f)

	done := make(chan error, 1)
	go func() { _, err := h.ConvertToPaid(context.Background(), id, convertForm, "test-a"); done <- err }()
	select {
	case <-f.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("die Umwandlung hat Lexware nie erreicht")
	}
	if _, claim, _ := subState(t, db, id); claim == nil || *claim != claimConverting {
		t.Fatalf("während der Umwandlung: Anspruch %v, erwartet converting", claim)
	}
	before := f.calls.Load()
	if _, err := h.ConvertToPaid(context.Background(), id, convertForm, "test-b"); err == nil || f.calls.Load() != before {
		t.Errorf("zweite Umwandlung: %v, Lexware-Aufrufe %d → %d", err, before, f.calls.Load())
	}
	close(f.block)
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("die Umwandlung kommt nicht zurück")
	}
	var isFree bool
	_ = db.QueryRow(context.Background(), `SELECT is_free FROM billing_quote_requests WHERE id = $1::uuid`, id).Scan(&isFree)
	// Der erste Aufruf (Kontaktsuche) bekam 503 — danach legt LookupOrCreateContact den
	// Kontakt trotzdem an und die Umwandlung läuft ohne „sofort abrechnen" durch.
	if _, claim, _ := subState(t, db, id); claim != nil {
		t.Errorf("nach der Umwandlung: Anspruch %v, erwartet frei", *claim)
	}
	if isFree {
		t.Error("die Umwandlung hat das Abo nicht umgestellt")
	}
}

// TestClaimDB_ConvertAndRenewUnclear: Umwandeln mit „sofort abrechnen" und Verlängern
// sperren das Abo bei unklarem Ausgang (convert_unclear/renew_unclear); der nächste
// Sweep stellt dann KEINE zweite Rechnung. Ein 422 gibt die Verlängerung frei.
func TestClaimDB_ConvertAndRenewUnclear(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()

	t.Run("Umwandeln unklar", func(t *testing.T) {
		id := newPayingSub(t, db, true)
		f := &fakeLexware{outcome: invoiceDown}
		h := outcomeHandler(db, f)
		form := convertForm
		form.InvoiceNow = true
		if _, err := h.ConvertToPaid(ctx, id, form, "test"); err == nil || !strings.Contains(err.Error(), "UNKLAR") {
			t.Fatalf("Umwandlung mit 503 auf der Rechnung: %v", err)
		}
		if _, claim, _ := subState(t, db, id); claim == nil || *claim != "convert_unclear" {
			t.Fatalf("Anspruch %v, erwartet convert_unclear", claim)
		}
		// Die Verlängerung darf jetzt nichts stellen, auch wenn das Abo fällig ist.
		if _, err := db.Exec(ctx, `UPDATE billing_quote_requests SET next_invoice_at = NOW() - INTERVAL '1 day' WHERE id = $1::uuid`, id); err != nil {
			t.Fatal(err)
		}
		before := f.invoices.Load()
		if err := h.renewOne(ctx, dueSubscription{id: id, product: "pro", interval: "year", quantity: 1,
			contactID: "zzz-contact", country: "DE", periodEnd: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if f.invoices.Load() != before {
			t.Error("die Verlängerung hat trotz unklarer Umwandlung eine Rechnung gestellt")
		}
	})

	for _, tc := range []struct {
		name      string
		outcome   invoiceOutcome
		wantClaim string // "" = frei
	}{
		{"Verlängern abgelehnt", invoiceRejected, ""},
		{"Verlängern unklar (503)", invoiceDown, "renew_unclear"},
		{"Verlängern unklar (Transport)", invoiceTransport, "renew_unclear"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := newPayingSub(t, db, false)
			f := &fakeLexware{outcome: tc.outcome}
			h := outcomeHandler(db, f)
			d := dueSubscription{id: id, product: "pro", interval: "year", quantity: 1,
				contactID: "zzz-contact", country: "DE", periodEnd: time.Now()}
			if err := h.renewOne(ctx, d); err == nil {
				t.Fatal("Verlängerung gegen eine scheiternde Lexware meldet Erfolg")
			}
			_, claim, _ := subState(t, db, id)
			got := ""
			if claim != nil {
				got = *claim
			}
			if got != tc.wantClaim {
				t.Fatalf("Anspruch %q, erwartet %q", got, tc.wantClaim)
			}
			before := f.invoices.Load()
			_ = h.renewOne(ctx, d)
			calledAgain := f.invoices.Load() != before
			if tc.wantClaim != "" && calledAgain {
				t.Error("nach unklarem Ausgang stellt der nächste Sweep eine zweite Rechnung")
			}
			if tc.wantClaim == "" && !calledAgain {
				t.Error("nach sicher abgelehnter Rechnung versucht der nächste Sweep es nicht erneut")
			}
		})
	}
}

// TestClaimDB_StaleRunWritesNothing: Hängt eine Freigabe in Lexware, setzt ein Mensch
// die Anfrage zurück und eine neue Freigabe beansprucht sie, darf der ALTE Lauf danach
// nichts mehr schreiben — weder „unklar" noch „requested". Die Kennung ist claimed_at.
func TestClaimDB_StaleRunWritesNothing(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	id := newClaimRequest(t, db)
	f := &fakeLexware{outcome: invoiceDown, invEntered: make(chan struct{}), invBlock: make(chan struct{})}
	h := outcomeHandler(db, f)

	done := make(chan ApproveResult, 1)
	go func() { done <- h.ApproveRequest(ctx, id, "alt", "") }()
	select {
	case <-f.invEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("die Freigabe hat die Rechnung nie erreicht")
	}
	// Zurücksetzen und neu beanspruchen, wie es Panel und eine zweite Freigabe täten.
	var fresh time.Time
	if err := db.QueryRow(ctx, `
		UPDATE billing_quote_requests SET status = 'approving', claimed_at = clock_timestamp() + INTERVAL '1 second'
		 WHERE id = $1::uuid RETURNING claimed_at`, id).Scan(&fresh); err != nil {
		t.Fatal(err)
	}
	close(f.invBlock)
	<-done
	var st string
	var at time.Time
	if err := db.QueryRow(ctx, `SELECT status, claimed_at FROM billing_quote_requests WHERE id = $1::uuid`, id).Scan(&st, &at); err != nil {
		t.Fatal(err)
	}
	if st != "approving" || !at.Equal(fresh) {
		t.Errorf("der alte Lauf hat auf den neuen Anspruch geschrieben: Status %s, claimed_at %v (neu %v)", st, at, fresh)
	}

	// Dasselbe für Umwandeln/Verlängern: endClaim mit veralteter Kennung ändert nichts.
	sub := newPayingSub(t, db, false)
	old, ok, err := h.claimSub(ctx, sub, claimRenewing, "true")
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if _, err := db.Exec(ctx, `UPDATE billing_quote_requests SET claimed_at = clock_timestamp() + INTERVAL '1 second' WHERE id = $1::uuid`, sub); err != nil {
		t.Fatal(err)
	}
	h.endClaim(sub, claimRenewing, old, true)
	h.endClaim(sub, claimRenewing, old, false)
	if _, claim, _ := subState(t, db, sub); claim == nil || *claim != claimRenewing {
		t.Errorf("endClaim mit veralteter Kennung hat den Anspruch geändert: %v", claim)
	}
}

// TestNotCreatedWhenCancelledBeforeSend: Ein Kontext, der schon vor dem Senden
// abgebrochen ist, heißt „nie gesendet" — die Freigabe darf freigeben.
func TestNotCreatedWhenCancelledBeforeSend(t *testing.T) {
	c := New("k")
	f := &fakeLexware{outcome: invoiceDown}
	c.http.Transport = f
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.CreateInvoice(ctx, InvoiceInput{ContactID: "x", Title: "t", CountryCode: "DE"})
	if !NotCreated(err) || f.calls.Load() != 0 {
		t.Errorf("abgebrochen vor dem Senden: NotCreated=%v, Aufrufe %d", NotCreated(err), f.calls.Load())
	}
}

// TestClaimDB_FreeLicenceSignFailureLeavesNoRow: Scheitert das Signieren einer
// Freilizenz, bleibt keine Lizenzzeile ohne Schlüssel zurück (sie entsteht in derselben
// Transaktion) und die Anfrage ist wieder frei. Verschickt wird erst nach dem Commit.
func TestClaimDB_FreeLicenceSignFailureLeavesNoRow(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	id := newClaimRequest(t, db)
	if _, err := db.Exec(ctx, `UPDATE billing_quote_requests SET is_free = true WHERE id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	h := outcomeHandler(db, &fakeLexware{}) // Signierschlüssel ist kein gültiges PEM
	res := h.ApproveRequest(ctx, id, "test", "")
	if res.OK {
		t.Fatalf("Freilizenz mit kaputtem Signierschlüssel meldet Erfolg: %+v", res)
	}
	var rows int
	var status string
	if err := db.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM billing_licenses WHERE subscription_id = s.id), s.status
		  FROM billing_quote_requests s WHERE s.id = $1::uuid`, id).Scan(&rows, &status); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || status != "requested" {
		t.Errorf("nach dem Signierfehler: %d Lizenzzeilen, Status %s — erwartet 0, requested", rows, status)
	}
}
