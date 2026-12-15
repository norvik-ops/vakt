// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// Gutschrift ist keine Zahlung (live belegt 2026-12-15, Rechnung RE2026-0012).
//
// Lexware meldet eine per Gutschrift stornierte Rechnung als "balanced" — settle hat
// daraufhin den Vollschlüssel ausgestellt, gemailt und next_invoice_at vorgerückt, ohne
// dass Geld geflossen war. Gegen den Code davor sind die ersten beiden Fälle rot.

const (
	creditOnly = `{"openAmount":0,"currency":"EUR","paymentStatus":"balanced","voucherStatus":"paid",` +
		`"paymentItems":[{"paymentItemType":"partPaymentCreditNote","amount":355.81,"currency":"EUR"}]}`
	creditAndTransfer = `{"openAmount":0,"currency":"EUR","paymentStatus":"balanced","voucherStatus":"paid",` +
		`"paymentItems":[{"paymentItemType":"partPaymentFinancialTransaction","amount":300,"currency":"EUR"},` +
		`{"paymentItemType":"partPaymentCreditNote","amount":55.81,"currency":"EUR"}]}`
)

// newOpenFirstInvoice: freigegebenes Abo mit offener Erstrechnung und vorläufigem Schlüssel.
func newOpenFirstInvoice(t *testing.T, db *pgxpool.Pool, prefix string) (subID, invoiceID string) {
	t.Helper()
	ctx := context.Background()
	tag := linkTag(t)
	company := "ZZZ Gutschrift " + tag
	invoiceID = "zzz-" + prefix + "-" + tag
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO billing_quote_requests (company_name, email, approval_token_hash, status, product, interval, approved_at)
		VALUES ($1, $2, 'not-a-real-hash', 'approved', 'pro', 'year', NOW()) RETURNING id::text`,
		company, "zzz-credit-"+tag+"@example.invalid").Scan(&subID))
	cleanupSub(t, db, subID)
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM billing_alerts WHERE alert_key LIKE '%' || $1 || '%'`, invoiceID)
	})
	_, err := db.Exec(ctx, `
		INSERT INTO billing_invoices (subscription_id, lexware_invoice_id, status, net_amount_cents,
		                              gross_amount_cents, tax_amount_cents, period_start, period_end)
		VALUES ($1::uuid, $2, 'open', 29900, 35581, 5681, CURRENT_DATE, CURRENT_DATE + 365)`, subID, invoiceID)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `
		INSERT INTO billing_licenses (subscription_id, org_name, license_key, expires_at, kind)
		VALUES ($1::uuid, $2, 'vakt_trialkey', NOW() + INTERVAL '45 days', 'trial')`, subID, company)
	require.NoError(t, err)
	return subID, invoiceID
}

type settleState struct {
	invoice, sub, kind, key string
	next                    *time.Time
}

func readSettleState(t *testing.T, db *pgxpool.Pool, invoiceID string) settleState {
	t.Helper()
	var s settleState
	require.NoError(t, db.QueryRow(context.Background(), `
		SELECT bi.status, q.status, l.kind, l.license_key, q.next_invoice_at
		  FROM billing_invoices bi
		  JOIN billing_quote_requests q ON q.id = bi.subscription_id
		  JOIN billing_licenses l ON l.subscription_id = bi.subscription_id
		 WHERE bi.lexware_invoice_id = $1`, invoiceID).Scan(&s.invoice, &s.sub, &s.kind, &s.key, &s.next))
	return s
}

// Vollständig per Gutschrift ausgeglichen: storniert, kein Schlüssel, kein neuer Zyklus,
// keine Kundenmail — aber ein Alarm, der genau einmal kommt und mit der Kündigung geht.
func TestCreditNoteDB_CreditOnlyIsAStornoNotAPayment(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	subID, invoiceID := newOpenFirstInvoice(t, db, "credit")

	sink := newSMTPSink(t)
	lx := &recordingLexware{payments: map[string]string{invoiceID: creditOnly}}
	h := geldwegHandler(t, db, lx, sink.addr)

	h.settle(ctx, invoiceID)
	st := readSettleState(t, db, invoiceID)
	require.Equal(t, "voided", st.invoice, "eine Gutschrift storniert die Rechnung, sie bezahlt sie nicht")
	require.Equal(t, "approved", st.sub, "das Abo darf nicht als bezahlt gelten")
	require.Equal(t, "trial", st.kind, "kein Vollschlüssel ohne Geld")
	require.Equal(t, "vakt_trialkey", st.key)
	require.Nil(t, st.next, "der Abrechnungszyklus darf nicht vorrücken")
	require.Zero(t, sink.count(), "keine Schlüssel-Mail an den Kunden")
	var outbox int
	require.NoError(t, db.QueryRow(ctx, `
		SELECT count(*) FROM billing_mail_outbox o JOIN billing_invoices i ON i.id = o.invoice_id
		 WHERE i.lexware_invoice_id = $1`, invoiceID).Scan(&outbox))
	require.Zero(t, outbox)

	// Der Poller fragt die Rechnung danach nicht mehr ab.
	calls := lx.paymentCalls.Load()
	h.pollOnce(ctx)
	h.pollOnce(ctx)
	require.Equal(t, calls, lx.paymentCalls.Load(), "eine stornierte Rechnung wird nicht endlos neu abgefragt")

	// Alarm: sofort einmal, danach gedrosselt.
	h.checkAlerts(ctx)
	require.Equal(t, 1, sink.count())
	mail := sink.last()
	require.Contains(t, mail, invoiceID)
	require.Contains(t, mail, "Gutschrift")
	require.Contains(t, mail, "kündigen")
	h.checkAlerts(ctx)
	require.Equal(t, 1, sink.count(), "derselbe Befund darf nicht bei jedem Lauf erneut gemailt werden")

	// Erledigt durch Kündigung im Panel.
	require.NoError(t, Cancel(ctx, db, subID))
	alerts, _, err := h.collectAlerts(ctx)
	require.NoError(t, err)
	for _, a := range alerts {
		require.NotContains(t, a.Text, invoiceID, "nach der Kündigung ist nichts mehr zu entscheiden")
	}
}

// Teils Geld, teils Gutschrift: nicht bezahlt, Alarm zur Entscheidung von Hand.
func TestCreditNoteDB_MixedNeedsAHuman(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	_, invoiceID := newOpenFirstInvoice(t, db, "mixed")

	sink := newSMTPSink(t)
	lx := &recordingLexware{payments: map[string]string{invoiceID: creditAndTransfer}}
	h := geldwegHandler(t, db, lx, sink.addr)

	h.settle(ctx, invoiceID)
	st := readSettleState(t, db, invoiceID)
	require.Equal(t, invoicePaymentUnclear, st.invoice)
	require.Equal(t, "approved", st.sub)
	require.Equal(t, "trial", st.kind)
	require.Nil(t, st.next)
	require.Zero(t, sink.count())

	calls := lx.paymentCalls.Load()
	h.pollOnce(ctx)
	require.Equal(t, calls, lx.paymentCalls.Load(), "eine unklare Rechnung wird nicht endlos neu abgefragt")

	h.checkAlerts(ctx)
	require.Equal(t, 1, sink.count())
	require.Contains(t, sink.last(), invoiceID)
	h.checkAlerts(ctx)
	require.Equal(t, 1, sink.count())
}

// Echtes Geld verhält sich wie bisher: Vollschlüssel, Zyklus rückt vor, kein Alarm.
func TestCreditNoteDB_RealPaymentStillSettles(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	_, invoiceID := newOpenFirstInvoice(t, db, "paid")

	sink := newSMTPSink(t)
	lx := &recordingLexware{payments: map[string]string{invoiceID: paidByTransfer}}
	h := geldwegHandler(t, db, lx, sink.addr)

	h.settle(ctx, invoiceID)
	st := readSettleState(t, db, invoiceID)
	require.Equal(t, "paid", st.invoice)
	require.Equal(t, "paid", st.sub)
	require.Equal(t, "full", st.kind)
	require.NotEqual(t, "vakt_trialkey", st.key)
	require.NotNil(t, st.next)
	require.Equal(t, 1, sink.count(), "Vollschlüssel genau einmal gemailt")

	alerts, _, err := h.collectAlerts(ctx)
	require.NoError(t, err)
	for _, a := range alerts {
		require.NotContains(t, a.Text, invoiceID)
	}
}

// Bezahlt und danach storniert: Der Schlüssel liegt beim Kunden, das meldet der Abgleich
// (storniert-mit-key). Der Alarm „kein Vollschlüssel ausgestellt" wäre falsch — und
// Altbestand würde beim Deploy sofort Mails auslösen.
func TestCreditNoteDB_PaidThenVoidedRaisesNoUnpaidAlert(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	_, invoiceID := newOpenFirstInvoice(t, db, "paidvoid")
	_, err := db.Exec(ctx, `
		UPDATE billing_invoices SET status = 'voided', paid_at = NOW() - INTERVAL '3 days'
		 WHERE lexware_invoice_id = $1`, invoiceID)
	require.NoError(t, err)

	h := geldwegHandler(t, db, &recordingLexware{}, "")
	alerts, _, err := h.collectAlerts(ctx)
	require.NoError(t, err)
	for _, a := range alerts {
		require.NotContains(t, a.Text, invoiceID, "eine bezahlte, dann stornierte Rechnung ist kein „ohne Geld ausgeglichen“")
	}
}

// „Zahlung erneut prüfen": nur von payment_unclear zurück auf open, und sofort derselbe
// settle-Lauf. Ist die Buchung in Lexware korrigiert (jetzt nur echtes Geld), kommt der
// Vollschlüssel; eine bezahlte oder stornierte Rechnung bleibt unberührt.
func TestCreditNoteDB_RecheckOnlyFromUnclear(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	_, invoiceID := newOpenFirstInvoice(t, db, "recheck")

	sink := newSMTPSink(t)
	lx := &recordingLexware{payments: map[string]string{invoiceID: creditAndTransfer}}
	h := geldwegHandler(t, db, lx, sink.addr)
	h.settle(ctx, invoiceID)
	require.Equal(t, invoicePaymentUnclear, readSettleState(t, db, invoiceID).invoice)

	// Noch unklar in Lexware: erneut prüfen landet wieder bei unklar, kein Schlüssel.
	msg, err := h.RecheckPayment(ctx, invoiceID, "test")
	require.NoError(t, err)
	require.Contains(t, msg, "unklar")
	require.Equal(t, invoicePaymentUnclear, readSettleState(t, db, invoiceID).invoice)
	require.Zero(t, sink.count())

	// Buchung in Lexware korrigiert: echtes Geld.
	lx.payments[invoiceID] = paidByTransfer
	msg, err = h.RecheckPayment(ctx, invoiceID, "test")
	require.NoError(t, err)
	require.Contains(t, msg, "Vollschlüssel")
	st := readSettleState(t, db, invoiceID)
	require.Equal(t, "paid", st.invoice)
	require.Equal(t, "full", st.kind)
	require.Equal(t, 1, sink.count())

	// Von paid aus: nichts.
	_, err = h.RecheckPayment(ctx, invoiceID, "test")
	require.Error(t, err)
	require.Equal(t, "paid", readSettleState(t, db, invoiceID).invoice)

	// Von voided aus: nichts.
	_, voided := newOpenFirstInvoice(t, db, "recheckvoid")
	_, err = db.Exec(ctx, `UPDATE billing_invoices SET status = 'voided' WHERE lexware_invoice_id = $1`, voided)
	require.NoError(t, err)
	_, err = h.RecheckPayment(ctx, voided, "test")
	require.Error(t, err)
	require.Equal(t, "voided", readSettleState(t, db, voided).invoice)
}
