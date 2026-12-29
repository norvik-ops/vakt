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

// previewVariants: Zahl der Varianten in der Lese-Vorschau, fest genannt (AK 31).
// Mails 1 und 2 je 4 (Jahr/Monat × mit/ohne Token), Mail 3 zwei (mit/ohne Token),
// Mails 4–9 je eine. Ändert sich ein Versandzweig, ändert sich diese Zahl bewusst.
const previewVariants = 16

// AK 31: alle neun Mails, in der Reihenfolge der Story-Tabelle, 16 Varianten.
func TestPreviewMailsCoverAllNine(t *testing.T) {
	got := PreviewMails(licensing.DefaultSignature)
	if len(got) != previewVariants {
		t.Fatalf("%d Varianten, erwartet %d", len(got), previewVariants)
	}
	perKind := map[string]int{}
	seen := map[int]bool{}
	for _, m := range got {
		perKind[m.Kind]++
		seen[m.No] = true
		if m.Subject == "" || m.Title == "" || m.Body == "" {
			t.Errorf("Mail %d (%s) unvollständig: %+v", m.No, m.Kind, m)
		}
	}
	for kind, n := range map[string]int{"first_invoice": 4, "full_key": 4, "seat_key": 2, "renewal_invoice": 1,
		"reminder": 1, "resend_key": 1, "free_key": 1, "expiring_key": 1, "portal_link": 1} {
		if perKind[kind] != n {
			t.Errorf("%s: %d Varianten, erwartet %d", kind, perKind[kind], n)
		}
	}
	for no := 1; no <= 9; no++ {
		if !seen[no] {
			t.Errorf("Mail %d fehlt", no)
		}
	}
}

// AK 32 (Mails 4–9): Betreff und Text Byte für Byte gleich dem Versand — dieselben
// Funktionen und Betreff-Konstanten, mit hier unabhängig genannten Beispielwerten.
// AK 33: Die Werte sind erkennbar Beispielwerte.
func TestPreviewMailsEqualSendFunctions(t *testing.T) {
	const sig = "Beste Grüße\nVorschau"
	jan := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	dec := time.Date(2027, 12, 31, 12, 0, 0, 0, time.UTC)
	const (
		org   = "Beispiel GmbH"
		key   = "BEISPIEL-SCHLUESSEL"
		token = "BEISPIEL-TOKEN"
		link  = "https://billing.example.invalid/portal/BEISPIEL-LINK"
	)
	want := map[string][2]string{
		"renewal_invoice": {subjectRenewalInvoice, renewalInvoiceMail(jan, dec, sig)},
		"reminder":        {reminderSubject(org), reminderMail(jan, 123456, sig)},
		"resend_key":      {subjectResendKey, resendKeyMail(org, key, dec, sig)},
		"free_key":        {subjectFreeKey, freeKeyMail(key, dec, token, sig)},
		"expiring_key":    {subjectExpiringKey, expiringKeyMail(org, key, dec, token, sig)},
		"portal_link":     {subjectPortalLink, portalLinkMail(5, link, sig)},
	}
	got := PreviewMails(sig)
	n := 0
	for _, m := range got {
		w, ok := want[m.Kind]
		if !ok {
			continue // Mails 1–3: licensing/preview_test.go
		}
		n++
		if m.Subject != w[0] || m.Body != w[1] {
			t.Errorf("%s weicht vom Versandtext ab:\n%q\n%q", m.Kind, m.Body, w[1])
		}
	}
	if n != len(want) {
		t.Fatalf("%d der Mails 4–9 gefunden", n)
	}
	// Mails 1–3 kommen unverändert aus licensing — keine eigene Kopie hier.
	lic := licensing.PreviewLicenceMails(sig)
	for i := range lic {
		if got[i] != lic[i] {
			t.Errorf("Mail %d (%s) nicht aus licensing.PreviewLicenceMails", got[i].No, got[i].Kind)
		}
	}

	// AK 33: Beispielwerte erkennbar, wo die Mail sie trägt.
	all := ""
	for _, m := range got {
		all += m.Subject + "\n" + m.Body
	}
	for _, must := range []string{key, token, link, org, "1.234,56", "31.12.2027"} {
		if !strings.Contains(all, must) {
			t.Errorf("Beispielwert %q fehlt in der Vorschau", must)
		}
	}
}

// Die Betreffzeilen bleiben, was der Versand bisher schickte (Konstanten statt
// Literale im Aufruf, Story-Tabelle „Heutige Kunden-Mails“).
func TestMailSubjectsUnchanged(t *testing.T) {
	for got, want := range map[string]string{
		subjectRenewalInvoice:            "Deine Vakt-Rechnung für den nächsten Zeitraum",
		subjectResendKey:                 "Dein Vakt-Lizenzschlüssel",
		subjectFreeKey:                   "Euer Vakt-Lizenzschlüssel",
		subjectExpiringKey:               "Dein neuer Vakt-Lizenzschlüssel",
		subjectPortalLink:                "Eure Vakt-Lizenzverwaltung",
		reminderSubject("Beispiel GmbH"): "Erinnerung: offene Rechnung für Beispiel GmbH",
	} {
		if got != want {
			t.Errorf("Betreff %q, erwartet %q", got, want)
		}
	}
}
