// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/billing/licensing"
	"github.com/matharnica/vakt/internal/billing/mailtext"
)

// Signatur-Editor, Slice 1 der Story docs/stories/billing-mail-und-signatur-editor.md.
//
// Eine Seite, ein Formular, drei Knöpfe (Vorschau, Speichern, Zurücksetzen) — alles
// per POST mit CSRF in der Gruppe g, kein JavaScript. Der Signaturtext erscheint in
// keinem Log und in keiner Weiterleitungs-URL; die Vorschau nutzt nur Beispielwerte.

// signatureHistoryLimit: so viele Änderungen zeigt der Verlauf.
const signatureHistoryLimit = 20

type signatureHistoryRow struct {
	When  string
	By    string
	Label string // „eigener Text“ | „auf Standard zurückgesetzt“
}

type signatureData struct {
	page
	Text           string // im Textfeld
	IsDefault      bool   // es gilt der Standard aus dem Code
	Error          string // Eingabefehler, Text bleibt im Feld
	Draft          bool   // Vorschau eines nicht gespeicherten Entwurfs
	MaxRunes       int
	MaxLines       int
	PreviewSubject string
	PreviewBody    string
	History        []signatureHistoryRow
}

func (h *Handler) signatureStore() *mailtext.Store { return mailtext.NewStore(h.db) }

// signaturePage baut das Modell aus dem gespeicherten Stand. text != nil zeigt einen
// Entwurf (Vorschau oder abgelehnte Eingabe) statt des gespeicherten Texts.
func (h *Handler) signaturePage(c echo.Context, draft *string, preview string, errMsg string) (signatureData, error) {
	ctx := c.Request().Context()
	st := h.signatureStore()
	d := signatureData{
		page:     h.chrome(c, "Signatur der Kunden-Mails", "mails"),
		Error:    errMsg,
		MaxRunes: mailtext.MaxSignatureRunes,
		MaxLines: mailtext.MaxSignatureLines,
	}
	latest, err := st.LatestSignature(ctx)
	if err != nil {
		return d, err
	}
	current := licensing.DefaultSignature
	d.IsDefault = true
	if latest != nil && latest.Body != nil {
		current, d.IsDefault = *latest.Body, false
	}
	d.Text = current
	if draft != nil {
		d.Text, d.Draft = *draft, true
	}
	if preview == "" {
		preview = current
	}
	d.PreviewSubject, d.PreviewBody = licensing.PreviewFullKeyMail(preview)

	hist, err := st.SignatureHistory(ctx, signatureHistoryLimit)
	if err != nil {
		return d, err
	}
	for _, v := range hist {
		label := "eigener Text"
		if v.Body == nil {
			label = "auf Standard zurückgesetzt"
		}
		d.History = append(d.History, signatureHistoryRow{
			When: v.CreatedAt.In(berlin).Format("02.01.2006 15:04"), By: v.CreatedBy, Label: label,
		})
	}
	return d, nil
}

// SignatureEdit: GET /mails/signatur.
func (h *Handler) SignatureEdit(c echo.Context) error {
	d, err := h.signaturePage(c, nil, "", "")
	if err != nil {
		return err
	}
	return c.Render(http.StatusOK, "signature.html", d)
}

// SignatureSave: POST /mails/signatur mit action = preview | save | reset.
func (h *Handler) SignatureSave(c echo.Context) error {
	ctx := c.Request().Context()
	raw := c.FormValue("signature")
	by := requestEmail(c)

	switch c.FormValue("action") {
	case "preview":
		norm, verr := mailtext.NormalizeSignature(raw)
		msg, preview := "", norm
		if verr != nil {
			msg, preview = verr.Error(), ""
		}
		d, err := h.signaturePage(c, &raw, preview, msg)
		if err != nil {
			return err
		}
		return c.Render(http.StatusOK, "signature.html", d)

	case "save":
		id, chars, err := h.signatureStore().SaveSignature(ctx, &raw, by)
		if err != nil {
			if verr := (*mailtext.ValidationError)(nil); errors.As(err, &verr) {
				d, perr := h.signaturePage(c, &raw, "", verr.Error())
				if perr != nil {
					return perr
				}
				return c.Render(http.StatusUnprocessableEntity, "signature.html", d)
			}
			return err
		}
		logSignatureChange(id, by, chars, false)
		return c.Redirect(http.StatusSeeOther, "/mails/signatur?flash="+urlq("Gespeichert. Die nächste Mail trägt die neue Signatur."))

	case "reset":
		if c.FormValue("confirm") != "ja" {
			return c.Redirect(http.StatusSeeOther, "/mails/signatur?flash="+urlq("Nicht zurückgesetzt: Bitte das Häkchen zur Bestätigung setzen."))
		}
		id, _, err := h.signatureStore().SaveSignature(ctx, nil, by)
		if err != nil {
			return err
		}
		logSignatureChange(id, by, 0, true)
		return c.Redirect(http.StatusSeeOther, "/mails/signatur?flash="+urlq("Auf Standard zurückgesetzt."))
	}
	return c.String(http.StatusBadRequest, "Unbekannte Aktion.")
}

// logSignatureChange schreibt genau eine Zeile je Änderung: wer, welche Version, wie
// lang — nie den Text (AK 14).
func logSignatureChange(id, by string, chars int, reset bool) {
	log.Info().Str("kind", mailtext.KindSignature).Str("by", by).Str("version_id", id).
		Int("chars", chars).Bool("reset", reset).Msg("billing admin: mail signature changed")
}
