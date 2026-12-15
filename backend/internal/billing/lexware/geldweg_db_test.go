// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/billing/licensing"
)

// Härtung des Geldwegs vor dem Marketing-Start (2026-12-14): Pflicht-Anschrift,
// Leistungszeitraum, Mailstatus mit Nachholen, Alarm, Zuordnen einer Korrekturrechnung.
// Jeder Test hier ist gegen den Code davor rot.

// recordingLexware nimmt Kontakt- und Rechnungsanlage an, merkt sich die Rechnungs-
// Bodies, meldet Zahlungen als „balanced", wenn paid gesetzt ist, und liefert eine
// frei belegbare Rechnungsliste.
type recordingLexware struct {
	mu     sync.Mutex
	bodies []map[string]json.RawMessage
	calls  atomic.Int32
	// payments: feste Zahlungsantwort je Rechnungs-ID; paymentCalls zählt, wie oft
	// danach gefragt wurde — der Poller darf eine ausgeglichene, aber nicht bezahlte
	// Rechnung nicht endlos neu abfragen. Nur die eigenen IDs: Die Test-DB ist geteilt,
	// fremde offene Rechnungen sehen weiter „offen".
	payments     map[string]string
	paymentCalls atomic.Int32
	paid         bool
	vouchers     string // JSON-Array für /v1/voucherlist
	pdf          bool   // liefert /v1/invoices/{id}/file ein PDF (sonst 404)
}

func (f *recordingLexware) RoundTrip(r *http.Request) (*http.Response, error) {
	f.calls.Add(1)
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/contacts"):
		return resp(r, http.StatusOK, `{"content":[]}`), nil
	case r.Method == http.MethodPost && r.URL.Path == "/v1/contacts":
		return resp(r, http.StatusOK, `{"id":"zzz-contact"}`), nil
	case r.Method == http.MethodPost && r.URL.Path == "/v1/invoices":
		raw, _ := io.ReadAll(r.Body)
		var m map[string]json.RawMessage
		_ = json.Unmarshal(raw, &m)
		f.mu.Lock()
		f.bodies = append(f.bodies, m)
		f.mu.Unlock()
		return resp(r, http.StatusOK, fmt.Sprintf(`{"id":"zzz-geldweg-inv-%d"}`, time.Now().UnixNano())), nil
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/payments/"):
		if body, ok := f.payments[strings.TrimPrefix(r.URL.Path, "/v1/payments/")]; ok {
			f.paymentCalls.Add(1)
			return resp(r, http.StatusOK, body), nil
		}
		if f.paid {
			return resp(r, http.StatusOK, paidByTransfer), nil
		}
		return resp(r, http.StatusOK, `{"openAmount":1,"currency":"EUR","paymentStatus":"openRevenue","voucherStatus":"open"}`), nil
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/invoices/") &&
		strings.HasSuffix(r.URL.Path, "/file"):
		if f.pdf {
			return resp(r, http.StatusOK, "%PDF-1.4 test"), nil
		}
		return resp(r, http.StatusNotFound, `{"message":"kein PDF"}`), nil
	case r.Method == http.MethodGet && r.URL.Path == "/v1/voucherlist":
		v := f.vouchers
		if v == "" {
			v = "[]"
		}
		return resp(r, http.StatusOK, `{"content":`+v+`,"last":true}`), nil
	}
	return resp(r, http.StatusNotFound, `{}`), nil
}

func (f *recordingLexware) shipping(t *testing.T, i int) shippingConditions {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Greater(t, len(f.bodies), i, "keine Rechnung an Lexware geschickt")
	var s shippingConditions
	require.NoError(t, json.Unmarshal(f.bodies[i]["shippingConditions"], &s))
	return s
}

// geldwegHandler: echter Signierschlüssel, SMTP an addr ("" = nicht erreichbar).
func geldwegHandler(t *testing.T, db *pgxpool.Pool, lx *recordingLexware, smtpAddr string) *Handler {
	t.Helper()
	c := New("test-key")
	c.http.Transport = lx
	cfg := licensing.SMTPConfig{Host: "127.0.0.1", Port: "1", From: "billing@example.invalid"}
	if smtpAddr != "" {
		host, port, err := net.SplitHostPort(smtpAddr)
		require.NoError(t, err)
		cfg.Host, cfg.Port = host, port
	}
	return &Handler{db: db, client: c, issuer: licensing.NewIssuer(testSigningKey(t), cfg),
		smtp: cfg, notifyTo: "seller@example.invalid"}
}

func cleanupSub(t *testing.T, db *pgxpool.Pool, id string) {
	t.Cleanup(func() {
		c := context.Background()
		_, _ = db.Exec(c, `DELETE FROM billing_invoices WHERE subscription_id = $1::uuid`, id)
		_, _ = db.Exec(c, `DELETE FROM billing_licenses WHERE subscription_id = $1::uuid`, id)
		_, _ = db.Exec(c, `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, id)
	})
}

// ── 1. Anschrift ─────────────────────────────────────────────────────────────

func TestGeldwegDB_QuoteRequestNeedsAddress(t *testing.T) {
	db := linkDB(t)
	tag := linkTag(t)
	mail := "zzz-addr-" + tag + "@example.invalid"
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM billing_quote_requests WHERE email = $1`, mail)
		_, _ = db.Exec(context.Background(), `DELETE FROM billing_customers WHERE email = $1`, mail)
	})
	h := NewHandler(db, nil, nil, licensing.SMTPConfig{Host: "127.0.0.1", Port: "1"}, "https://billing.test", "x@example.invalid")

	for _, body := range []string{
		`{"company_name":"ZZZ","email":"` + mail + `","country_code":"DE"}`,
		`{"company_name":"ZZZ","email":"` + mail + `","country_code":"DE","street":"Teststr. 1","zip":"12345","city":"  "}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		require.NoError(t, h.RequestQuote(echo.New().NewContext(req, rec)))
		require.Equal(t, http.StatusBadRequest, rec.Code, body)
		require.Contains(t, rec.Body.String(), "address_required")
	}
	var n int
	require.NoError(t, db.QueryRow(context.Background(),
		`SELECT count(*) FROM billing_quote_requests WHERE email = $1`, mail).Scan(&n))
	require.Zero(t, n, "eine Bestellung ohne Anschrift darf nicht gespeichert werden")
}

func TestGeldwegDB_ApprovalRefusesIncompleteAddress(t *testing.T) {
	db := linkDB(t)
	var id string
	require.NoError(t, db.QueryRow(context.Background(), `
		INSERT INTO billing_quote_requests (company_name, email, approval_token_hash, country_code, product, interval, street)
		VALUES ('ZZZ Ohne Adresse', $1, 'not-a-real-hash', 'DE', 'pro', 'year', 'Teststr. 1') RETURNING id::text`,
		"zzz-noaddr-"+linkTag(t)+"@example.invalid").Scan(&id))
	cleanupSub(t, db, id)

	lx := &recordingLexware{}
	res := geldwegHandler(t, db, lx, "").ApproveRequest(context.Background(), id, "test", "")
	require.False(t, res.OK)
	require.Contains(t, res.Message, "Anschrift")
	require.Contains(t, res.Message, "PLZ")
	require.Zero(t, lx.calls.Load(), "ohne Anschrift darf Lexware nicht gerufen werden")
	require.Equal(t, "requested", claimStatus(t, db, id), "die Anfrage bleibt frei, nichts ist entstanden")
}

// ── 5. Leistungszeitraum ─────────────────────────────────────────────────────

func TestGeldwegDB_InvoicesCarryServicePeriod(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	sink := newSMTPSink(t)
	lx := &recordingLexware{pdf: true} // die Erstrechnungs-Mail geht nur mit PDF raus
	h := geldwegHandler(t, db, lx, sink.addr)

	// Erstrechnung
	id := newClaimRequest(t, db)
	cleanupSub(t, db, id)
	res := h.ApproveRequest(ctx, id, "test", "")
	require.True(t, res.OK, res.Message)

	s := lx.shipping(t, 0)
	require.Equal(t, "serviceperiod", s.ShippingType)
	from, err := time.Parse(lexwareTime, s.ShippingDate)
	require.NoError(t, err)
	end, err := time.Parse(lexwareTime, s.ShippingEndDate)
	require.NoError(t, err)
	require.Equal(t, time.Now().Format("2006-01-02"), from.Format("2006-01-02"))
	plan, _ := PlanFor("pro", "year")
	_, to := plan.Period(from)
	require.Equal(t, to.AddDate(0, 0, -1).Format("2006-01-02"), end.Format("2006-01-02"),
		"Ende = letzter Tag des Jahres, nicht der erste des nächsten")

	// Folgerechnung: Zeitraum beginnt mit dem Ende des bezahlten, nicht am Rechnungsdatum.
	sub := newPayingSub(t, db, false)
	cleanupSub(t, db, sub)
	var periodEnd time.Time
	require.NoError(t, db.QueryRow(ctx,
		`SELECT MAX(period_end) FROM billing_invoices WHERE subscription_id = $1::uuid`, sub).Scan(&periodEnd))
	h.renewOnce(ctx)
	var found bool
	lx.mu.Lock()
	n := len(lx.bodies)
	lx.mu.Unlock()
	for i := 1; i < n; i++ {
		s := lx.shipping(t, i)
		if s.ShippingType == "serviceperiod" && strings.HasPrefix(s.ShippingDate, periodEnd.Format("2006-01-02")) {
			found = true
			require.NotEmpty(t, s.ShippingEndDate)
		}
	}
	require.True(t, found, "Folgerechnung ohne Leistungszeitraum ab Periodenende")
}

// ── 3. Mailstatus ────────────────────────────────────────────────────────────

func TestGeldwegDB_KeyMailIsRetriedOnceAndNeverTwice(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	tag := linkTag(t)
	company := "ZZZ Mail " + tag
	invoiceID := "zzz-mail-" + tag

	var subID string
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO billing_quote_requests (company_name, email, approval_token_hash, status, product, interval, approved_at)
		VALUES ($1, $2, 'not-a-real-hash', 'approved', 'pro', 'year', NOW()) RETURNING id::text`,
		company, "zzz-mail-"+tag+"@example.invalid").Scan(&subID))
	cleanupSub(t, db, subID)
	_, err := db.Exec(ctx, `
		INSERT INTO billing_invoices (subscription_id, lexware_invoice_id, status, net_amount_cents,
		                              gross_amount_cents, period_start, period_end)
		VALUES ($1::uuid, $2, 'open', 29900, 29900, CURRENT_DATE, CURRENT_DATE + 365)`, subID, invoiceID)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `
		INSERT INTO billing_licenses (subscription_id, org_name, license_key, expires_at, kind)
		VALUES ($1::uuid, $2, 'vakt_trialkey', NOW() + INTERVAL '45 days', 'trial')`, subID, company)
	require.NoError(t, err)

	mailRow := func() (status string, attempts int) {
		t.Helper()
		require.NoError(t, db.QueryRow(ctx, `
			SELECT o.status, o.attempts FROM billing_mail_outbox o
			  JOIN billing_invoices i ON i.id = o.invoice_id
			 WHERE i.lexware_invoice_id = $1 AND o.kind = 'full_key'`, invoiceID).Scan(&status, &attempts))
		return
	}

	// Lauf 1: Zahlung da, SMTP weg. Schlüssel gespeichert, Mail steht aus.
	lx := &recordingLexware{paid: true}
	geldwegHandler(t, db, lx, "").settle(ctx, invoiceID)
	st, n := mailRow()
	require.Equal(t, "pending", st, "eine gescheiterte Mail muss als ausstehend markiert sein")
	require.Equal(t, 1, n)

	// Lauf 2: nächster Abgleich mit funktionierendem SMTP holt sie nach — genau einmal.
	sink := newSMTPSink(t)
	ok := geldwegHandler(t, db, lx, sink.addr)
	ok.pollOnce(ctx)
	st, _ = mailRow()
	require.Equal(t, "sent", st)
	require.Equal(t, 1, sink.count())

	// Lauf 3: nichts mehr zu tun.
	ok.pollOnce(ctx)
	require.Equal(t, 1, sink.count(), "eine verschickte Mail darf nie ein zweites Mal rausgehen")

	// Hängt eine Mail auf „sending" (Absturz mitten im Versand), wird sie nie
	// automatisch wiederholt — sie kann schon draußen sein.
	_, err = db.Exec(ctx, `
		UPDATE billing_mail_outbox SET status = 'sending'
		 WHERE invoice_id = (SELECT id FROM billing_invoices WHERE lexware_invoice_id = $1)`, invoiceID)
	require.NoError(t, err)
	ok.retryPendingMails(ctx)
	require.Equal(t, 1, sink.count())

	// Nach maxMailAttempts Fehlversuchen: failed (Alarm), kein weiterer Versuch.
	_, err = db.Exec(ctx, `
		UPDATE billing_mail_outbox SET status = 'pending', attempts = $2
		 WHERE invoice_id = (SELECT id FROM billing_invoices WHERE lexware_invoice_id = $1)`,
		invoiceID, maxMailAttempts-1)
	require.NoError(t, err)
	geldwegHandler(t, db, lx, "").retryPendingMails(ctx)
	st, n = mailRow()
	require.Equal(t, "failed", st)
	require.Equal(t, maxMailAttempts, n)
}

// ── 2. Alarm ─────────────────────────────────────────────────────────────────

func TestGeldwegDB_AlertMailIsThrottled(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()

	unclear := newClaimRequest(t, db)
	_, err := db.Exec(ctx, `UPDATE billing_quote_requests SET status = 'approval_unclear' WHERE id = $1::uuid`, unclear)
	require.NoError(t, err)
	overdue := newPayingSub(t, db, false)
	cleanupSub(t, db, overdue)
	_, err = db.Exec(ctx, `UPDATE billing_quote_requests SET next_invoice_at = NOW() - INTERVAL '3 days' WHERE id = $1::uuid`, overdue)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM billing_alerts WHERE alert_key LIKE '%' || $1 || '%' OR alert_key LIKE '%' || $2 || '%'`, unclear, overdue)
	})

	sink := newSMTPSink(t)
	h := geldwegHandler(t, db, &recordingLexware{}, sink.addr)

	h.checkAlerts(ctx)
	require.Equal(t, 1, sink.count(), "neue Befunde gehen sofort raus")
	mail := sink.last()
	require.Contains(t, mail, unclear)
	require.Contains(t, mail, overdue)
	require.GreaterOrEqual(t, billingMetrics.claimsUnclear.Load(), int64(1))
	require.GreaterOrEqual(t, billingMetrics.renewalsOverdue.Load(), int64(1))

	h.checkAlerts(ctx)
	require.Equal(t, 1, sink.count(), "derselbe Befund darf nicht bei jedem Lauf erneut gemailt werden")

	// Einen Tag später: Erinnerung.
	_, err = db.Exec(ctx, `UPDATE billing_alerts SET last_mailed_at = NOW() - INTERVAL '25 hours'`)
	require.NoError(t, err)
	h.checkAlerts(ctx)
	require.Equal(t, 2, sink.count(), "offene Befunde werden einmal am Tag erinnert")

	// Erledigt: Der Befund verschwindet aus der Buchführung.
	_, err = db.Exec(ctx, `UPDATE billing_quote_requests SET status = 'requested' WHERE id = $1::uuid`, unclear)
	require.NoError(t, err)
	h.checkAlerts(ctx)
	var left int
	require.NoError(t, db.QueryRow(ctx,
		`SELECT count(*) FROM billing_alerts WHERE alert_key LIKE 'unclear:' || $1 || '%'`, unclear).Scan(&left))
	require.Zero(t, left)
}

// ── 4. Storno mit Neuausstellung ─────────────────────────────────────────────

func TestGeldwegDB_ReissuedInvoiceCanBeAssigned(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	tag := linkTag(t)
	company := "ZZZ Storno " + tag
	voided := "zzz-voided-" + tag
	newID := "zzz-reissued-" + tag
	number := "RE9" + tag[:5]

	var subID string
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO billing_quote_requests (company_name, email, approval_token_hash, status, product, interval,
		                                    approved_at, lexware_contact_id)
		VALUES ($1, $2, 'not-a-real-hash', 'approved', 'pro', 'year', NOW(), 'zzz-contact') RETURNING id::text`,
		company, "zzz-storno-"+tag+"@example.invalid").Scan(&subID))
	cleanupSub(t, db, subID)
	_, err := db.Exec(ctx, `
		INSERT INTO billing_invoices (subscription_id, lexware_invoice_id, status, net_amount_cents,
		                              gross_amount_cents, tax_amount_cents, period_start, period_end)
		VALUES ($1::uuid, $2, 'voided', 299000, 355810, 56810, CURRENT_DATE, CURRENT_DATE + 365)`, subID, voided)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `
		INSERT INTO billing_licenses (subscription_id, org_name, license_key, expires_at, kind)
		VALUES ($1::uuid, $2, 'vakt_trialkey', NOW() + INTERVAL '45 days', 'trial')`, subID, company)
	require.NoError(t, err)

	third := "zzz-third-" + tag
	thirdNumber := "RE7" + tag[:5]
	list := func(amount, contact string) string {
		return `[{"id":"` + voided + `","voucherNumber":"RE8` + tag[:5] + `","voucherStatus":"voided","totalAmount":3558.1,"contactId":"zzz-contact"},` +
			`{"id":"` + newID + `","voucherNumber":"` + number + `","voucherStatus":"open","totalAmount":` + amount + `,"contactId":"` + contact + `"},` +
			`{"id":"` + third + `","voucherNumber":"` + thirdNumber + `","voucherStatus":"open","totalAmount":3558.1,"contactId":"zzz-contact"}]`
	}
	sink := newSMTPSink(t)

	// Abweichender Betrag oder fremder Kontakt: nicht zuordnen.
	for _, bad := range []*recordingLexware{
		{paid: true, vouchers: list("3000", "zzz-contact")},
		{paid: true, vouchers: list("3558.1", "someone-else")},
	} {
		_, err := geldwegHandler(t, db, bad, sink.addr).AssignReissuedInvoice(ctx, voided, number, "test")
		require.Error(t, err)
	}

	lx := &recordingLexware{paid: true, vouchers: list("3558.1", "zzz-contact")}
	h := geldwegHandler(t, db, lx, sink.addr)
	msg, err := h.AssignReissuedInvoice(ctx, voided, number, "test")
	require.NoError(t, err)
	require.Contains(t, msg, "zugeordnet")

	var status, kind string
	require.NoError(t, db.QueryRow(ctx,
		`SELECT status FROM billing_invoices WHERE lexware_invoice_id = $1`, newID).Scan(&status))
	require.Equal(t, "paid", status, "die bezahlte Korrekturrechnung wird sofort abgerechnet")
	require.NoError(t, db.QueryRow(ctx,
		`SELECT kind FROM billing_licenses WHERE subscription_id = $1::uuid`, subID).Scan(&kind))
	require.Equal(t, "full", kind)
	require.Equal(t, 1, sink.count(), "Vollschlüssel genau einmal gemailt")

	// Der Abgleich meldet den Storno danach nicht mehr als schweren Fall.
	drifts, err := h.Reconcile(ctx)
	require.NoError(t, err)
	for _, d := range drifts {
		require.False(t, d.InvoiceID == voided && d.Kind == "storniert-mit-key",
			"nach der Zuordnung darf der Storno nicht mehr als Storno mit Key stehen")
	}

	// Ein zweites Zuordnen legt nichts an — weder dieselbe Rechnung noch eine weitere
	// für dieselbe stornierte (sie hat schon eine Nachfolgerin).
	_, err = h.AssignReissuedInvoice(ctx, voided, number, "test")
	require.Error(t, err)
	_, err = h.AssignReissuedInvoice(ctx, voided, thirdNumber, "test")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Nachfolgerin")
	var n int
	require.NoError(t, db.QueryRow(ctx,
		`SELECT count(*) FROM billing_invoices WHERE lexware_invoice_id = $1`, third).Scan(&n))
	require.Zero(t, n, "eine zweite Nachfolgerin darf nicht gebucht werden")
}

// ── Nachbesserung Review: hängende/gescheiterte Mails, „Neues Abo" ───────────

// newMailedSub legt Abo, bezahlte Rechnung, Vollschlüssel und eine Outbox-Zeile im
// gegebenen Status an.
func newMailedSub(t *testing.T, db *pgxpool.Pool, status string, age time.Duration, attempts int) (subID, token, outboxID string) {
	t.Helper()
	ctx := context.Background()
	tag := linkTag(t)
	company := "ZZZ Outbox " + tag
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO billing_quote_requests (company_name, email, approval_token_hash, status, product, interval, approved_at, paid_at)
		VALUES ($1, $2, 'not-a-real-hash', 'paid', 'pro', 'year', NOW(), NOW()) RETURNING id::text`,
		company, "zzz-outbox-"+tag+"@example.invalid").Scan(&subID))
	cleanupSub(t, db, subID)
	var invRow string
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO billing_invoices (subscription_id, lexware_invoice_id, status, net_amount_cents,
		                              gross_amount_cents, period_start, period_end, paid_at)
		VALUES ($1::uuid, $2, 'paid', 29900, 29900, CURRENT_DATE, CURRENT_DATE + 365, NOW()) RETURNING id::text`,
		subID, "zzz-outbox-"+tag).Scan(&invRow))
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO billing_licenses (subscription_id, org_name, license_key, expires_at, kind)
		VALUES ($1::uuid, $2, 'vakt_fullkey', NOW() + INTERVAL '395 days', 'full') RETURNING renewal_token::text`,
		subID, company).Scan(&token))
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO billing_mail_outbox (invoice_id, kind, status, attempts, updated_at)
		VALUES ($1::uuid, 'full_key', $2, $3, $4) RETURNING id::text`,
		invRow, status, attempts, time.Now().Add(-age)).Scan(&outboxID))
	return
}

func outboxStatus(t *testing.T, db *pgxpool.Pool, id string) string {
	t.Helper()
	var st string
	require.NoError(t, db.QueryRow(context.Background(),
		`SELECT status FROM billing_mail_outbox WHERE id = $1::uuid`, id).Scan(&st))
	return st
}

// Ein Versand, der seit über einer Stunde auf „sending" hängt, gilt als abgebrochen und
// wird wiederholt — der Kunde bleibt nicht ohne Schlüssel. Ein frischer bleibt liegen.
func TestGeldwegDB_AbandonedSendingIsRetried(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	_, _, stale := newMailedSub(t, db, "sending", 2*time.Hour, 1)
	_, _, fresh := newMailedSub(t, db, "sending", 20*time.Minute, 1)
	_, _, spent := newMailedSub(t, db, "sending", 2*time.Hour, maxMailAttempts)

	sink := newSMTPSink(t)
	geldwegHandler(t, db, &recordingLexware{}, sink.addr).retryPendingMails(ctx)

	require.Equal(t, "sent", outboxStatus(t, db, stale), "abgebrochener Versand wird wiederholt")
	require.Equal(t, "sending", outboxStatus(t, db, fresh), "ein laufender Versand wird nicht angefasst")
	require.Equal(t, "failed", outboxStatus(t, db, spent), "aufgebrauchte Versuche gehen an einen Menschen")
	require.Equal(t, 1, sink.count())
}

// „Schlüssel erneut schicken" erledigt eine gescheiterte Schlüssel-Mail: Der Alarm hört
// auf, und der Abgleich schickt nicht hinterher.
func TestGeldwegDB_ResendKeyResolvesFailedMail(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	_, token, failed := newMailedSub(t, db, "failed", time.Hour, maxMailAttempts)
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM billing_alerts WHERE alert_key = $1`, "mail:"+failed)
	})

	sink := newSMTPSink(t)
	h := geldwegHandler(t, db, &recordingLexware{}, sink.addr)
	h.checkAlerts(ctx)
	require.Contains(t, sink.last(), "nicht zugestellt", "gescheiterte Mail löst den Alarm aus")

	require.NoError(t, h.ResendKey(ctx, token, "", "test"))
	require.Equal(t, "sent", outboxStatus(t, db, failed))

	_, err := db.Exec(ctx, `UPDATE billing_alerts SET last_mailed_at = NOW() - INTERVAL '25 hours'`)
	require.NoError(t, err)
	before := sink.count()
	h.checkAlerts(ctx)
	var left int
	require.NoError(t, db.QueryRow(ctx, `SELECT count(*) FROM billing_alerts WHERE alert_key = $1`, "mail:"+failed).Scan(&left))
	require.Zero(t, left, "der erledigte Fall verschwindet aus dem Alarm")
	if sink.count() > before {
		require.NotContains(t, sink.last(), failed)
	}
}

// „Neues Abo" im Panel verlangt die Anschrift — außer bei einer Freilizenz.
func TestGeldwegDB_CreateSubscriptionNeedsAddress(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	h := geldwegHandler(t, db, &recordingLexware{}, "")
	mail := "zzz-newsub-" + linkTag(t) + "@example.invalid"
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM billing_quote_requests WHERE email = $1`, mail)
	})

	_, err := h.CreateSubscription(ctx, NewSubscription{CompanyName: "ZZZ", Email: mail, Interval: "year", Street: "Teststr. 1"}, "test")
	require.Error(t, err)
	require.Contains(t, err.Error(), "PLZ")

	_, err = h.CreateSubscription(ctx, NewSubscription{CompanyName: "ZZZ", Email: mail, Interval: "year",
		Street: "Teststr. 1", Zip: "12345", City: "Teststadt"}, "test")
	require.NoError(t, err)
	_, err = h.CreateSubscription(ctx, NewSubscription{CompanyName: "ZZZ", Email: mail, Interval: "year", IsFree: true}, "test")
	require.NoError(t, err, "eine Freilizenz hat keine Rechnung und braucht keine Anschrift")
}

// (a) „Schlüssel erneut schicken" trägt keine Rechnung: Eine offene Erstrechnungs-Mail
// bleibt offen, solange die Rechnung nicht per Zahlungserinnerung nachging.
func TestGeldwegDB_ResendKeyKeepsFirstInvoiceMailOpen(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	_, token, outboxID := newMailedSub(t, db, "failed", time.Hour, maxMailAttempts)
	_, err := db.Exec(ctx, `UPDATE billing_mail_outbox SET kind = 'first_invoice' WHERE id = $1::uuid`, outboxID)
	require.NoError(t, err)

	sink := newSMTPSink(t)
	h := geldwegHandler(t, db, &recordingLexware{}, sink.addr)
	require.NoError(t, h.ResendKey(ctx, token, "", "test"))
	require.Equal(t, "failed", outboxStatus(t, db, outboxID),
		"ohne nachgesendete Rechnung darf die Erstrechnungs-Mail nicht als zugestellt gelten")

	// Ging die Rechnung danach per Erinnerung nach, schließt das nächste Nachsenden sie.
	_, err = db.Exec(ctx, `
		UPDATE billing_invoices SET reminded_at = NOW()
		 WHERE id = (SELECT invoice_id FROM billing_mail_outbox WHERE id = $1::uuid)`, outboxID)
	require.NoError(t, err)
	require.NoError(t, h.ResendKey(ctx, token, "", "test"))
	require.Equal(t, "sent", outboxStatus(t, db, outboxID))
}

// (b) Ein nachgesendeter MSP-Platzschlüssel (gleiches Abo, andere Organisation, andere
// Adresse) schließt die Vollschlüssel-Mail des Abos nicht.
func TestGeldwegDB_ResendSeatKeyKeepsOwnKeyMailOpen(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	subID, ownToken, outboxID := newMailedSub(t, db, "failed", time.Hour, maxMailAttempts)
	var seatToken string
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO billing_licenses (subscription_id, org_name, license_key, expires_at, kind)
		VALUES ($1::uuid, 'ZZZ Endkunde', 'vakt_seatkey', NOW() + INTERVAL '395 days', 'full')
		RETURNING renewal_token::text`, subID).Scan(&seatToken))

	sink := newSMTPSink(t)
	h := geldwegHandler(t, db, &recordingLexware{}, sink.addr)
	require.NoError(t, h.ResendKey(ctx, seatToken, "", "test"))
	require.Equal(t, "failed", outboxStatus(t, db, outboxID), "ein Platzschlüssel ist nicht der Schlüssel des Abos")
	require.NoError(t, h.ResendKey(ctx, seatToken, "endkunde@example.invalid", "test"))
	require.Equal(t, "failed", outboxStatus(t, db, outboxID))

	// Der eigene Schlüssel an eine andere Adresse schließt ebenfalls nichts.
	require.NoError(t, h.ResendKey(ctx, ownToken, "jemand-anders@example.invalid", "test"))
	require.Equal(t, "failed", outboxStatus(t, db, outboxID))
}

// ── Rechnungs-Mail nur mit Rechnung ──────────────────────────────────────────

// (a) Eine Zahlungserinnerung ohne PDF trägt keine Rechnung: Sie geht nicht raus, setzt
// kein reminded_at, und ein späteres „Schlüssel erneut schicken" lässt die
// Erstrechnungs-Mail offen. Mit PDF schließt dieselbe Folge sie.
func TestGeldwegDB_ReminderWithoutPDFKeepsFirstInvoiceMailOpen(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	_, token, outboxID := newMailedSub(t, db, "failed", time.Hour, maxMailAttempts)
	var lexID string
	require.NoError(t, db.QueryRow(ctx, `
		UPDATE billing_invoices SET status = 'open', paid_at = NULL
		 WHERE id = (SELECT invoice_id FROM billing_mail_outbox WHERE id = $1::uuid)
		RETURNING lexware_invoice_id`, outboxID).Scan(&lexID))
	_, err := db.Exec(ctx, `UPDATE billing_mail_outbox SET kind = 'first_invoice' WHERE id = $1::uuid`, outboxID)
	require.NoError(t, err)

	sink := newSMTPSink(t)
	h := geldwegHandler(t, db, &recordingLexware{}, sink.addr)
	require.Error(t, h.SendReminder(ctx, lexID, "test"), "ohne PDF keine Erinnerung mit „Anbei die Rechnung“")
	require.Zero(t, sink.count(), "die Erinnerung darf ohne Rechnung nicht rausgehen")
	var reminded *time.Time
	require.NoError(t, db.QueryRow(ctx,
		`SELECT reminded_at FROM billing_invoices WHERE lexware_invoice_id = $1`, lexID).Scan(&reminded))
	require.Nil(t, reminded, "ohne PDF ist die Rechnung nicht nachgegangen")

	require.NoError(t, h.ResendKey(ctx, token, "", "test"))
	require.Equal(t, "failed", outboxStatus(t, db, outboxID),
		"Schlüssel nachgesendet, Rechnung nicht — die Erstrechnungs-Mail bleibt offen")

	withPDF := geldwegHandler(t, db, &recordingLexware{pdf: true}, sink.addr)
	require.NoError(t, withPDF.SendReminder(ctx, lexID, "test"))
	require.NoError(t, withPDF.ResendKey(ctx, token, "", "test"))
	require.Equal(t, "sent", outboxStatus(t, db, outboxID))
}

// (b) deliverMail ohne PDF verschickt keine Rechnungs-Mail: Sie bleibt offen, der
// Versuchszähler steigt, und nach maxMailAttempts geht sie auf failed (Alarm). Kommt
// das PDF wieder, geht sie mit Anhang raus.
func TestGeldwegDB_InvoiceMailWithoutPDFIsNotSent(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	for _, kind := range []string{mailFirstInvoice, mailRenewalInvoice} {
		t.Run(kind, func(t *testing.T) {
			_, _, outboxID := newMailedSub(t, db, "pending", 0, 0)
			_, err := db.Exec(ctx, `UPDATE billing_mail_outbox SET kind = $2 WHERE id = $1::uuid`, outboxID, kind)
			require.NoError(t, err)
			attempts := func() int {
				t.Helper()
				var n int
				require.NoError(t, db.QueryRow(ctx,
					`SELECT attempts FROM billing_mail_outbox WHERE id = $1::uuid`, outboxID).Scan(&n))
				return n
			}

			sink := newSMTPSink(t)
			noPDF := geldwegHandler(t, db, &recordingLexware{}, sink.addr)
			require.Error(t, noPDF.deliverMail(ctx, outboxID))
			require.Equal(t, "pending", outboxStatus(t, db, outboxID), "ohne Rechnung nicht zugestellt")
			require.Equal(t, 1, attempts())
			require.Zero(t, sink.count(), "keine Mail mit „anbei die Rechnung“ ohne Rechnung")

			_, err = db.Exec(ctx, `UPDATE billing_mail_outbox SET attempts = $2 WHERE id = $1::uuid`,
				outboxID, maxMailAttempts-1)
			require.NoError(t, err)
			require.Error(t, noPDF.deliverMail(ctx, outboxID))
			require.Equal(t, "failed", outboxStatus(t, db, outboxID))
			require.Equal(t, maxMailAttempts, attempts())

			_, err = db.Exec(ctx, `UPDATE billing_mail_outbox SET status = 'pending', attempts = 0 WHERE id = $1::uuid`, outboxID)
			require.NoError(t, err)
			require.NoError(t, geldwegHandler(t, db, &recordingLexware{pdf: true}, sink.addr).deliverMail(ctx, outboxID))
			require.Equal(t, "sent", outboxStatus(t, db, outboxID))
			require.Equal(t, 1, sink.count())
			require.Contains(t, sink.last(), "Rechnung-Vakt", "die Rechnung hängt an")
		})
	}
}
