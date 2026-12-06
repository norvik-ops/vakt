// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
)

func renderForTest(t *testing.T, status int, p approvePage) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	rec := httptest.NewRecorder()
	c := e.NewContext(httptest.NewRequest(http.MethodGet, "/", nil), rec)
	if err := renderApprovePage(c, status, p); err != nil {
		t.Fatal(err)
	}
	return rec
}

// Firmenname und E-Mail kommen aus dem öffentlichen Bestellformular. Landen sie
// unescaped in der Seite, führt der Klick auf den Freigabe-Link fremdes Skript im
// Browser des Verkäufers aus.
func TestApprovePageEscapesFormInput(t *testing.T) {
	res := ApproveResult{OK: true, InvoiceID: "inv-1",
		Company: `<script>alert(1)</script> GmbH`, Email: `a"><img src=x>@example.com`,
		Amounts: InvoiceAmounts{NetCents: 29900, TaxCents: 5681, GrossCents: 35581,
			TaxType: taxTypeDomestic, TaxRatePct: 19},
		TrialUntil: time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)}
	rec := renderForTest(t, http.StatusOK, approvePageFor(res))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(strings.ToLower(ct), "text/html; charset=utf-8") {
		t.Errorf("Content-Type = %q", ct)
	}
	body := rec.Body.String()
	for _, bad := range []string{"<script>alert", "<img src=x>"} {
		if strings.Contains(body, bad) {
			t.Errorf("unescaped input %q in page", bad)
		}
	}
	for _, want := range []string{"&lt;script&gt;alert(1)&lt;/script&gt; GmbH", "Bestellung freigegeben",
		"299,00 € netto", "355,81 € inkl. 19 % USt.", `<dd class="mono" title="inv-1">inv-1</dd>`, "Schlüssel an", "Gültig bis", "20.12.2026 (vorläufig)",
		"Zahlung in Lexware zuordnen"} {
		if !strings.Contains(body, want) {
			t.Errorf("Seite enthält %q nicht:\n%s", want, body)
		}
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Error("Seite mit Token-URL muss no-store und no-referrer setzen")
	}
}

// Message darf interne Details tragen (Lexware-Antwort, DB-Fehler) — das Admin-Panel
// zeigt sie. Auf die Seite gehören sie nicht.
func TestApprovePageHidesErrorDetails(t *testing.T) {
	secret := "lexware: 500 upstream secret-detail pq: relation"
	for name, res := range map[string]ApproveResult{
		"fehler":    {Company: "ACME", Message: "FEHLER: " + secret},
		"teilweise": {InvoiceID: "inv-2", Company: "ACME", Message: "FEHLER: " + secret},
		"bereits":   {Already: true, Company: "ACME", Message: "Status: approved " + secret},
	} {
		t.Run(name, func(t *testing.T) {
			body := renderForTest(t, http.StatusOK, approvePageFor(res)).Body.String()
			if strings.Contains(body, "secret-detail") || strings.Contains(body, "FEHLER") {
				t.Errorf("interne Details auf der Seite:\n%s", body)
			}
			if !strings.Contains(body, "ACME") {
				t.Error("Firma fehlt")
			}
		})
	}
}

func TestApprovePageKinds(t *testing.T) {
	for _, tc := range []struct {
		res   ApproveResult
		title string
	}{
		{ApproveResult{OK: true, InvoiceID: "x"}, "Bestellung freigegeben"},
		{ApproveResult{OK: true, Free: true}, "Freilizenz ausgestellt"},
		{ApproveResult{Already: true}, "Bereits freigegeben"},
		{ApproveResult{InvoiceID: "x"}, "nur teilweise"},
		{ApproveResult{Free: true, Partial: true}, "nur teilweise"},
		{ApproveResult{}, "Freigabe fehlgeschlagen"},
	} {
		if got := approvePageFor(tc.res).Title; !strings.Contains(got, tc.title) {
			t.Errorf("%+v: Titel %q, erwartet %q", tc.res, got, tc.title)
		}
	}
}

func TestGrossLineNamesTaxReasonInsteadOfInventingAmount(t *testing.T) {
	if got := grossLine(InvoiceAmounts{NetCents: 29900, GrossCents: 29900, TaxType: taxTypeSmallBusiness}); !strings.Contains(got, "§ 19 UStG") {
		t.Errorf("vatfree: %q", got)
	}
	if got := grossLine(InvoiceAmounts{NetCents: 29900, GrossCents: 29900, TaxType: taxTypeEUReverseCharge}); strings.Contains(got, "€") {
		t.Errorf("reverse charge darf keinen Bruttobetrag nennen: %q", got)
	}
}

// Ein kaputter Link braucht keine Datenbank: Die Seite kommt, bevor gesucht wird —
// und sie sagt nicht, WAS am Link falsch ist.
func TestApproveHandlerMissingTokenRendersPage(t *testing.T) {
	e := echo.New()
	rec := httptest.NewRecorder()
	c := e.NewContext(httptest.NewRequest(http.MethodGet, "/api/v1/billing/quote-request/abc/approve", nil), rec)
	c.SetParamNames("id")
	c.SetParamValues("abc")
	if err := (&Handler{}).Approve(c); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q", ct)
	}
	if !strings.Contains(rec.Body.String(), "Link ungültig") {
		t.Errorf("body:\n%s", rec.Body.String())
	}
}

// Die Verkäufer-Mail: eine Bestellung, keine Angebotsanfrage; keine Rohwerte aus der
// DB; keine feste Schlüssellaufzeit.
func TestSellerNotificationText(t *testing.T) {
	for _, interval := range []string{"month", "year"} {
		subject, body := sellerNotification("https://billing.example/approve?token=t",
			quoteRequestInput{CompanyName: "ACME GmbH", Email: "a@example.com", Interval: interval})
		if subject != "[Vakt] Neue Bestellung: ACME GmbH" {
			t.Errorf("subject = %q", subject)
		}
		for _, bad := range []string{"Angebotsanfrage", "month", "year", "395", "35 Tage", "45-Tage"} {
			if strings.Contains(subject+body, bad) {
				t.Errorf("%s: Mail enthält %q:\n%s", interval, bad, body)
			}
		}
		trial := map[string]string{"month": "14 Tage gültig", "year": "45 Tage gültig"}[interval]
		if !strings.Contains(body, "vorläufigen Lizenzschlüssel ("+trial+")") {
			t.Errorf("%s: Laufzeit des vorläufigen Schlüssels nicht %q:\n%s", interval, trial, body)
		}
		want := map[string]string{"month": "Monatslizenz", "year": "Jahreslizenz"}[interval]
		if !strings.Contains(body, "Laufzeit       : "+want) {
			t.Errorf("%s: Laufzeit nicht %q:\n%s", interval, want, body)
		}
	}
}
