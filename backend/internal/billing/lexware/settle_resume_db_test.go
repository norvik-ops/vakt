// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/billing/licensing"
)

// Bricht settle nach dem Zahlungseingang ab, bevor der Vollschlüssel steht, bleibt die
// Rechnung offen — und der nächste Abgleich holt nach. Vorher wurde die Rechnung zuerst
// auf „paid" gesetzt und der Schlüssel danach ausgestellt: Ein Abbruch dazwischen ließ
// eine bezahlte Rechnung ohne Vollschlüssel zurück, und der Poller (fragt nur offene
// Rechnungen) sah sie nie wieder.
//
// Der Abbruch wird über einen Signierschlüssel simuliert, der nicht signieren kann:
// genau der Schritt zwischen „Rechnung beansprucht" und „Schlüssel gespeichert".

// paidByTransfer: vollständig per Überweisung bezahlt — so meldet Lexware echtes Geld.
// Ein Ausgleich ohne Zahlungsposten gilt nicht als bezahlt (settlement_test.go).
const paidByTransfer = `{"openAmount":0,"currency":"EUR","paymentStatus":"balanced","voucherStatus":"paid",` +
	`"paymentItems":[{"paymentItemType":"partPaymentFinancialTransaction","amount":355.81,"currency":"EUR"}]}`

// paidLexware meldet jede Rechnung als vollständig bezahlt.
type paidLexware struct{}

func (paidLexware) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/payments/") {
		return resp(r, http.StatusOK, paidByTransfer), nil
	}
	return resp(r, http.StatusNotFound, `{}`), nil
}

func TestSettleDB_AbortAfterPaymentIsRetriedByNextPoll(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	tag := linkTag(t)
	company := "ZZZ Settle " + tag
	invoiceID := "zzz-settle-" + tag

	var subID string
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO billing_quote_requests (company_name, email, approval_token_hash, status, product, interval, approved_at)
		VALUES ($1, $2, 'not-a-real-hash', 'approved', 'pro', 'year', NOW())
		RETURNING id::text`, company, "zzz-settle-"+tag+"@example.invalid").Scan(&subID))
	t.Cleanup(func() {
		c := context.Background()
		_, _ = db.Exec(c, `DELETE FROM billing_invoices WHERE subscription_id = $1::uuid`, subID)
		_, _ = db.Exec(c, `DELETE FROM billing_licenses WHERE subscription_id = $1::uuid`, subID)
		_, _ = db.Exec(c, `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, subID)
	})
	periodEnd := time.Now().AddDate(1, 0, 0)
	_, err := db.Exec(ctx, `
		INSERT INTO billing_invoices (subscription_id, lexware_invoice_id, status,
		                              net_amount_cents, gross_amount_cents, tax_amount_cents,
		                              period_start, period_end)
		VALUES ($1::uuid, $2, 'open', 29900, 35581, 5681, CURRENT_DATE, $3::timestamptz::date)`,
		subID, invoiceID, periodEnd)
	require.NoError(t, err)
	var token string
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO billing_licenses (subscription_id, org_name, license_key, expires_at, kind)
		VALUES ($1::uuid, $2, 'vakt_trialkey', NOW() + INTERVAL '45 days', 'trial')
		RETURNING renewal_token::text`, subID, company).Scan(&token))

	state := func() (invoice, sub, kind, key string) {
		t.Helper()
		require.NoError(t, db.QueryRow(ctx, `
			SELECT bi.status, s.status, l.kind, l.license_key
			  FROM billing_invoices bi
			  JOIN billing_quote_requests s ON s.id = bi.subscription_id
			  JOIN billing_licenses l ON l.renewal_token = $2::uuid
			 WHERE bi.lexware_invoice_id = $1`, invoiceID, token).Scan(&invoice, &sub, &kind, &key))
		return
	}

	lx := New("test-key")
	lx.http.Transport = paidLexware{}

	// Lauf 1 (Webhook): Signieren scheitert nach dem Beanspruchen der Rechnung.
	broken := &Handler{db: db, client: lx,
		issuer: licensing.NewIssuer("not-a-real-pem-but-non-empty", licensing.SMTPConfig{})}
	broken.settle(ctx, invoiceID)

	inv, sub, kind, key := state()
	require.Equal(t, "open", inv, "nach dem Abbruch muss die Rechnung offen bleiben, sonst holt niemand nach")
	require.Equal(t, "approved", sub)
	require.Equal(t, "trial", kind)
	require.Equal(t, "vakt_trialkey", key)

	// Lauf 2 (nächster Abgleich, PollPayments): holt nach.
	sink := newSMTPSink(t)
	host, port, err := net.SplitHostPort(sink.addr)
	require.NoError(t, err)
	cfg := licensing.SMTPConfig{Host: host, Port: port, From: "billing@example.invalid"}
	fixed := &Handler{db: db, client: lx, issuer: licensing.NewIssuer(testSigningKey(t), cfg)}
	fixed.pollOnce(ctx)

	inv, sub, kind, key = state()
	require.Equal(t, "paid", inv)
	require.Equal(t, "paid", sub)
	require.Equal(t, "full", kind)
	require.Equal(t, token, tokenInKey(t, key), "Vollschlüssel trägt denselben Renewal-Token")

	var nextInvoice *time.Time
	require.NoError(t, db.QueryRow(ctx,
		`SELECT next_invoice_at FROM billing_quote_requests WHERE id = $1::uuid`, subID).Scan(&nextInvoice))
	require.NotNil(t, nextInvoice, "der Abrechnungszyklus ist fortgeschrieben")

	require.Equal(t, 1, sink.count(), "der Vollschlüssel wurde genau einmal gemailt")

	// Lauf 3: nichts mehr zu tun, kein zweiter Schlüssel.
	before := sink.count()
	fixed.settle(ctx, invoiceID)
	_, _, _, again := state()
	require.Equal(t, key, again)
	require.Equal(t, before, sink.count(), "ein zweiter Lauf darf keinen zweiten Schlüssel mailen")
}
