// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"time"

	"github.com/matharnica/vakt/internal/billing/licensing"
)

// Beispielwerte der Mails 4–9 in der Lese-Vorschau (GET /mails im Panel). Erkennbar
// keine echten Werte; Schlüssel, Token, Firma und Portal-Link kommen aus licensing.
var (
	previewPeriodStart = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	previewPeriodEnd   = time.Date(2027, 12, 31, 12, 0, 0, 0, time.UTC)
	previewInvoiceDate = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
)

const (
	previewCents    int64 = 123456 // 1.234,56 €
	previewQuantity int   = 5
)

// PreviewMails liefert alle neun Kunden-Mails in allen Varianten mit Beispielwerten
// und der übergebenen Signatur, in der Reihenfolge der Story-Tabelle. Jeder Text
// kommt aus derselben Funktion wie beim Versand (Story billing-mail-und-signatur-
// editor.md, AK 32): Mails 1–3 aus licensing, Mails 4–9 aus mailtexts.go/mailout.go.
// Liest nichts aus der Datenbank, signiert nichts, verschickt nichts.
func PreviewMails(sig string) []licensing.PreviewMail {
	org := licensing.PreviewOrg
	key := licensing.PreviewKey
	token := licensing.PreviewToken
	exp := licensing.PreviewExpires()
	out := licensing.PreviewLicenceMails(sig)
	return append(out,
		licensing.PreviewMail{No: 4, Kind: "renewal_invoice", Title: "Folgerechnung",
			Subject: subjectRenewalInvoice, Body: renewalInvoiceMail(previewPeriodStart, previewPeriodEnd, sig),
			Attachment: licensing.PreviewAttachmentInvoice},
		licensing.PreviewMail{No: 5, Kind: "reminder", Title: "Zahlungserinnerung",
			Subject: reminderSubject(org), Body: reminderMail(previewInvoiceDate, previewCents, sig),
			Attachment: licensing.PreviewAttachmentInvoice},
		licensing.PreviewMail{No: 6, Kind: "resend_key", Title: "Schlüssel erneut senden",
			Subject: subjectResendKey, Body: resendKeyMail(org, key, exp, sig)},
		licensing.PreviewMail{No: 7, Kind: "free_key", Title: "Freilizenz",
			Subject: subjectFreeKey, Body: freeKeyMail(key, exp, token, sig)},
		licensing.PreviewMail{No: 8, Kind: "expiring_key", Title: "Neuer Schlüssel vor Ablauf",
			Subject: subjectExpiringKey, Body: expiringKeyMail(org, key, exp, token, sig)},
		licensing.PreviewMail{No: 9, Kind: "portal_link", Title: "Link zur MSP-Lizenzverwaltung",
			Subject: subjectPortalLink, Body: portalLinkMail(previewQuantity, licensing.PreviewPortalLink, sig)},
	)
}
