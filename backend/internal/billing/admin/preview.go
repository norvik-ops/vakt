// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"net/http"

	"github.com/labstack/echo/v4"

	"github.com/matharnica/vakt/internal/billing/lexware"
	"github.com/matharnica/vakt/internal/billing/licensing"
)

// Lese-Vorschau aller Kunden-Mails, Slice 2 (neu) der Story
// docs/stories/billing-mail-und-signatur-editor.md (AK 31–36).
//
// Nur lesen: kein Formular, keine POST-Route, kein Versand. Die Texte kommen aus
// lexware.PreviewMails — denselben Funktionen wie beim Versand, mit Beispielwerten.
// Gelesen wird nur die gespeicherte Signatur (billing_mail_texts), keine Kundentabelle.

type mailPreviewData struct {
	page
	IsDefault bool // es gilt die Standard-Signatur
	Mails     []licensing.PreviewMail
}

// MailPreview: GET /mails.
func (h *Handler) MailPreview(c echo.Context) error {
	sig := licensing.SignatureFrom(h.signatureStore())
	d := mailPreviewData{
		page:      h.chrome(c, "Kunden-Mails", "mails"),
		IsDefault: sig == licensing.DefaultSignature,
		Mails:     lexware.PreviewMails(sig),
	}
	return c.Render(http.StatusOK, "mails.html", d)
}
