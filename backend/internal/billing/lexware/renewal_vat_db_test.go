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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/billing/licensing"
)

// Folgerechnung für einen EU-Auslandskunden (AT) unter Regelbesteuerung: Die USt-IdNr.
// wird bei der Verlängerung erneut über VIES geprüft, und die Rechnung geht mit Reverse
// Charge raus. Vorher übergab renewInvoice fest „ungeprüft" — jede solche Folgerechnung
// warf ErrVATIDRequired, und der Schlüssel des Kunden lief nach dem ersten Jahr still aus.

// renewalLexware nimmt die Rechnung an und merkt sich den Body.
type renewalLexware struct {
	mu       sync.Mutex
	invoices []string
}

func (f *renewalLexware) RoundTrip(r *http.Request) (*http.Response, error) {
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/contacts"):
		return resp(r, http.StatusOK, `{"content":[]}`), nil
	case r.Method == http.MethodPost && r.URL.Path == "/v1/contacts":
		return resp(r, http.StatusOK, `{"id":"zzz-contact"}`), nil
	}
	if r.Method == http.MethodPost && r.URL.Path == "/v1/invoices" {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.invoices = append(f.invoices, string(b))
		f.mu.Unlock()
		return resp(r, http.StatusOK, `{"id":"zzz-renewal-invoice"}`), nil
	}
	return resp(r, http.StatusNotFound, `{}`), nil
}

func (f *renewalLexware) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.invoices)
}

// fakeVIES antwortet wie der VIES-REST-Dienst, ohne die EU-Kommission zu fragen.
type fakeVIES struct {
	valid bool
	down  bool // Verbindung scheitert: ErrVIESUnavailable
	calls atomic.Int32
}

func (f *fakeVIES) RoundTrip(r *http.Request) (*http.Response, error) {
	f.calls.Add(1)
	if f.down {
		return nil, errors.New("connection refused")
	}
	if f.valid {
		return resp(r, http.StatusOK, `{"isValid":true,"requestDate":"2026-12-13T10:00:00.000Z","userError":"VALID",
			"name":"ZZZ Wien GmbH","address":"Teststr. 1, Wien","requestIdentifier":"",
			"originalVatNumber":"U12345678","vatNumber":"U12345678"}`), nil
	}
	return resp(r, http.StatusOK, `{"isValid":false,"requestDate":"2026-12-13T10:00:00.000Z","userError":"INVALID",
		"name":"","address":"","requestIdentifier":"","originalVatNumber":"U12345678","vatNumber":"U12345678"}`), nil
}

func TestRenewalDB_EUCustomerWithValidVATIDGetsReverseCharge(t *testing.T) {
	for _, tc := range []struct {
		name        string
		valid       bool
		wantInvoice bool
	}{
		{"gueltige USt-IdNr.", true, true},
		{"ungueltige USt-IdNr.", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := linkDB(t)
			ctx := context.Background()
			tag := linkTag(t)

			var subID string
			require.NoError(t, db.QueryRow(ctx, `
				INSERT INTO billing_quote_requests
					(company_name, email, approval_token_hash, status, product, interval, paid_at,
					 country_code, vat_id, lexware_contact_id, next_invoice_at)
				VALUES ('ZZZ Wien GmbH', $1, 'not-a-real-hash', 'paid', 'pro', 'year', NOW(),
				        'AT', 'ATU12345678', 'zzz-contact', NOW() - INTERVAL '1 hour')
				RETURNING id::text`, "zzz-renew-at-"+tag+"@example.invalid").Scan(&subID))
			t.Cleanup(func() {
				c := context.Background()
				_, _ = db.Exec(c, `DELETE FROM billing_vat_checks WHERE subscription_id = $1::uuid`, subID)
				_, _ = db.Exec(c, `DELETE FROM billing_invoices WHERE subscription_id = $1::uuid`, subID)
				_, _ = db.Exec(c, `DELETE FROM billing_licenses WHERE subscription_id = $1::uuid`, subID)
				_, _ = db.Exec(c, `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, subID)
			})
			periodEnd := time.Now().AddDate(0, 0, 10)
			addPaidInvoice(t, db, subID, periodEnd)

			lx := &renewalLexware{}
			c := New("test-key").WithSmallBusiness(false) // Regelbesteuerung, wie produktiv
			c.http.Transport = lx
			vies := &fakeVIES{valid: tc.valid}
			h := &Handler{db: db, client: c,
				issuer: licensing.NewIssuer("not-a-real-pem-but-non-empty", licensing.SMTPConfig{}),
				vies:   &VIESClient{http: &http.Client{Transport: vies}}}

			err := h.renewOne(ctx, dueSubscription{id: subID, company: "ZZZ Wien GmbH",
				email: "zzz-renew-at-" + tag + "@example.invalid", product: "pro", interval: "year",
				quantity: 1, contactID: "zzz-contact", country: "AT", vatID: "ATU12345678",
				periodEnd: periodEnd})

			require.Equal(t, int32(1), vies.calls.Load(), "die Verlängerung muss VIES erneut fragen")
			var checks int
			require.NoError(t, db.QueryRow(ctx,
				`SELECT count(*) FROM billing_vat_checks WHERE subscription_id = $1::uuid`, subID).Scan(&checks))
			require.Equal(t, 1, checks, "VIES-Nachweis gespeichert")

			if !tc.wantInvoice {
				require.Error(t, err)
				require.True(t, NotCreated(err), "ungültige Nummer: sicher nichts erstellt, %v", err)
				require.Zero(t, lx.count(), "ohne gültige USt-IdNr. darf keine Rechnung entstehen")
				return
			}

			require.NoError(t, err)
			require.Equal(t, 1, lx.count(), "genau eine Folgerechnung")
			require.Contains(t, lx.invoices[0], `"taxType":"`+taxTypeEUReverseCharge+`"`)

			var taxType string
			var taxCents int64
			require.NoError(t, db.QueryRow(ctx, `
				SELECT tax_type, tax_amount_cents FROM billing_invoices
				 WHERE subscription_id = $1::uuid AND status = 'open'`, subID).Scan(&taxType, &taxCents))
			require.Equal(t, taxTypeEUReverseCharge, taxType)
			require.Zero(t, taxCents, "Reverse Charge: keine USt. auf der Rechnung")
			require.False(t, strings.Contains(lx.invoices[0], `"taxType":"net"`))
		})
	}
}

// Umwandeln Frei → Bezahlt mit sofortiger Rechnung: dieselbe Steuerlogik wie die
// Verlängerung. Vorher gab ConvertToPaid weder Land noch USt-IdNr. an renewInvoice
// weiter — ein AT-Kunde wäre als Inland mit deutscher USt. abgerechnet worden.
func TestConvertDB_EUCustomerWithValidVATIDGetsReverseCharge(t *testing.T) {
	for _, tc := range []struct {
		name        string
		valid       bool
		wantInvoice bool
	}{
		{"gueltige USt-IdNr.", true, true},
		{"ungueltige USt-IdNr.", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := linkDB(t)
			ctx := context.Background()
			tag := linkTag(t)

			lx := &renewalLexware{}
			c := New("test-key").WithSmallBusiness(false)
			c.http.Transport = lx
			vies := &fakeVIES{valid: tc.valid}
			h := &Handler{db: db, client: c,
				issuer: licensing.NewIssuer("not-a-real-pem-but-non-empty", licensing.SMTPConfig{}),
				vies:   &VIESClient{http: &http.Client{Transport: vies}}}

			subID, err := h.CreateSubscription(ctx, NewSubscription{
				CompanyName: "ZZZ Wien Frei " + tag, Email: "zzz-convert-at-" + tag + "@example.invalid",
				Product: "pro", Interval: "year", Quantity: 1, IsFree: true,
			}, "test")
			require.NoError(t, err)
			t.Cleanup(func() {
				c := context.Background()
				_, _ = db.Exec(c, `DELETE FROM billing_vat_checks WHERE subscription_id = $1::uuid`, subID)
				_, _ = db.Exec(c, `DELETE FROM billing_invoices WHERE subscription_id = $1::uuid`, subID)
				_, _ = db.Exec(c, `DELETE FROM billing_licenses WHERE subscription_id = $1::uuid`, subID)
				_, _ = db.Exec(c, `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, subID)
			})
			_, err = db.Exec(ctx, `UPDATE billing_quote_requests SET status = 'paid', approved_at = NOW(), paid_at = NOW()
				WHERE id = $1::uuid`, subID)
			require.NoError(t, err)
			addPaidInvoice(t, db, subID, time.Now().AddDate(0, 6, 0))

			_, err = h.ConvertToPaid(ctx, subID, ConvertInput{
				ContactName: "Frau Test", VATID: "ATU12345678", Street: "Teststr. 1", Zip: "1010",
				City: "Wien", CountryCode: "AT", InvoiceNow: true,
			}, "test")

			require.Equal(t, int32(1), vies.calls.Load(), "die Umwandlung muss die USt-IdNr. über VIES prüfen")
			if !tc.wantInvoice {
				require.Error(t, err, "ungültige Nummer muss sichtbar fehlschlagen")
				require.Zero(t, lx.count(), "ohne gültige USt-IdNr. darf keine Rechnung entstehen")
				return
			}
			require.NoError(t, err)
			require.Equal(t, 1, lx.count(), "genau eine Rechnung")
			require.Contains(t, lx.invoices[0], `"taxType":"`+taxTypeEUReverseCharge+`"`)

			var taxType string
			var taxCents int64
			require.NoError(t, db.QueryRow(ctx, `
				SELECT tax_type, tax_amount_cents FROM billing_invoices
				 WHERE subscription_id = $1::uuid AND status = 'open'`, subID).Scan(&taxType, &taxCents))
			require.Equal(t, taxTypeEUReverseCharge, taxType)
			require.Zero(t, taxCents)
		})
	}
}

// renewalFixture legt ein fälliges, bezahltes Abo eines AT-Kunden an.
func renewalFixture(t *testing.T, vatID string) (subID string, d dueSubscription) {
	t.Helper()
	db := linkDB(t)
	ctx := context.Background()
	tag := linkTag(t)
	email := "zzz-renew-fx-" + tag + "@example.invalid"
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO billing_quote_requests
			(company_name, email, approval_token_hash, status, product, interval, paid_at,
			 country_code, vat_id, lexware_contact_id, next_invoice_at)
		VALUES ('ZZZ Wien GmbH', $1, 'not-a-real-hash', 'paid', 'pro', 'year', NOW(),
		        'AT', $2, 'zzz-contact', NOW() - INTERVAL '1 hour')
		RETURNING id::text`, email, vatID).Scan(&subID))
	t.Cleanup(func() {
		c := context.Background()
		_, _ = db.Exec(c, `DELETE FROM billing_vat_checks WHERE subscription_id = $1::uuid`, subID)
		_, _ = db.Exec(c, `DELETE FROM billing_invoices WHERE subscription_id = $1::uuid`, subID)
		_, _ = db.Exec(c, `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, subID)
	})
	periodEnd := time.Now().AddDate(0, 0, 10)
	addPaidInvoice(t, db, subID, periodEnd)
	return subID, dueSubscription{id: subID, company: "ZZZ Wien GmbH", email: email,
		product: "pro", interval: "year", quantity: 1, contactID: "zzz-contact",
		country: "AT", vatID: vatID, periodEnd: periodEnd}
}

// Unter § 19 UStG hängt die Steuer nicht an der USt-IdNr. Ein EU-Kunde ohne Nummer
// wird normal ("vatfree") abgerechnet, VIES wird nicht gefragt. Eine Prüfung hier ließe
// die Verlängerung an einer fehlenden Nummer oder einem VIES-Ausfall scheitern.
func TestRenewalDB_SmallBusinessRenewsEUCustomerWithoutVATCheck(t *testing.T) {
	db := linkDB(t)
	_, d := renewalFixture(t, "")

	lx := &renewalLexware{}
	c := New("test-key") // Default: § 19 UStG
	c.http.Transport = lx
	vies := &fakeVIES{down: true}
	h := &Handler{db: db, client: c,
		issuer: licensing.NewIssuer("not-a-real-pem-but-non-empty", licensing.SMTPConfig{}),
		vies:   &VIESClient{http: &http.Client{Transport: vies}}}

	require.NoError(t, h.renewOne(context.Background(), d))
	require.Zero(t, vies.calls.Load(), "unter § 19 darf die Verlängerung VIES nicht fragen")
	require.Equal(t, 1, lx.count(), "die Folgerechnung muss entstehen")
	require.Contains(t, lx.invoices[0], `"taxType":"`+taxTypeSmallBusiness+`"`)
}

// VIES nicht erreichbar (Regelbesteuerung): keine Rechnung, der Anspruch wird
// freigegeben und das Abo bleibt fällig — der nächste Sweep versucht es erneut.
func TestRenewalDB_VIESDownDefersRenewal(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	subID, d := renewalFixture(t, "ATU12345678")

	lx := &renewalLexware{}
	c := New("test-key").WithSmallBusiness(false)
	c.http.Transport = lx
	vies := &fakeVIES{down: true}
	h := &Handler{db: db, client: c,
		issuer: licensing.NewIssuer("not-a-real-pem-but-non-empty", licensing.SMTPConfig{}),
		vies:   &VIESClient{http: &http.Client{Transport: vies}}}

	err := h.renewOne(ctx, d)
	require.Error(t, err)
	require.True(t, NotCreated(err), "VIES-Ausfall: sicher nichts erstellt, %v", err)
	require.Contains(t, err.Error(), "nicht")
	require.Zero(t, lx.count(), "ohne VIES-Bestätigung keine Rechnung")

	status, claim, _ := subState(t, db, subID)
	require.Equal(t, "paid", status)
	require.Nil(t, claim, "Anspruch muss freigegeben sein, sonst versucht es niemand erneut")
	var due bool
	require.NoError(t, db.QueryRow(ctx,
		`SELECT next_invoice_at IS NOT NULL AND next_invoice_at <= NOW() FROM billing_quote_requests WHERE id = $1::uuid`,
		subID).Scan(&due))
	require.True(t, due, "das Abo bleibt fällig für den nächsten Sweep")

	// Nächster Lauf mit erreichbarem VIES: die Rechnung entsteht.
	vies.down, vies.valid = false, true
	require.NoError(t, h.renewOne(ctx, d))
	require.Equal(t, 1, lx.count())
}
