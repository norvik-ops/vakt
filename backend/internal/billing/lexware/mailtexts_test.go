// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"strings"
	"testing"
	"time"

	"github.com/matharnica/vakt/internal/billing/licensing"
)

// AK 3 und 4 für die Mails 4–9 (Mails 1–3: licensing/signature_test.go): Ohne
// gespeicherte Signatur endet jede mit dem Standard, mit gespeicherter genau mit
// dieser — und Schlüssel, Token, Datum und Portal-Link stehen unverändert darin.
func TestCustomerMailsEndWithTheSignature(t *testing.T) {
	d1 := time.Date(2027, 5, 6, 10, 0, 0, 0, time.UTC)
	d2 := time.Date(2028, 5, 6, 10, 0, 0, 0, time.UTC)
	const (
		key   = "vakt_KEY987"
		token = "aa2e9d02-0000-4000-8000-00000000beef"
		link  = "https://portal.test/p/LINK-SECRET"
	)
	for _, sig := range []string{licensing.DefaultSignature, "Beste Grüße\nTest"} {
		for name, tc := range map[string]struct {
			body string
			must []string
		}{
			"4 renewal_invoice": {renewalInvoiceMail(d1, d2, sig), []string{"06.05.2027", "06.05.2028"}},
			"5 reminder":        {reminderMail(d1, 299000, sig), []string{"06.05.2027", "2.990,00"}},
			"6 resend_key":      {resendKeyMail("Beispiel GmbH", key, d2, sig), []string{"Beispiel GmbH", key, "06.05.2028"}},
			"7 free_key":        {freeKeyMail(key, d2, token, sig), []string{key, token, "06.05.2028"}},
			"8 expiring_key":    {expiringKeyMail("Beispiel GmbH", key, d2, token, sig), []string{"Beispiel GmbH", key, token, "06.05.2028"}},
			"9 portal_link":     {portalLinkMail(3, link, sig), []string{"3 Vakt-Pro-Lizenzen", link}},
		} {
			if !strings.HasSuffix(tc.body, "\n\n"+sig+"\n") {
				t.Errorf("%s: endet nicht mit der Signatur %q:\n%s", name, sig, tc.body)
			}
			if strings.Count(tc.body, "Viele Grüße") > strings.Count(sig, "Viele Grüße") {
				t.Errorf("%s: zweite Grußformel neben der Signatur:\n%s", name, tc.body)
			}
			if strings.Contains(tc.body, "\n\n\n") {
				t.Errorf("%s: doppelte Leerzeile:\n%s", name, tc.body)
			}
			for _, m := range tc.must {
				if !strings.Contains(tc.body, m) {
					t.Errorf("%s: %q fehlt:\n%s", name, m, tc.body)
				}
			}
		}
	}
}
