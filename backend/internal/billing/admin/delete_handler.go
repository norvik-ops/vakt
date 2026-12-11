// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"
)

// Handler fürs Löschen im Panel (Story Abschnitt 11). CSRF prüft die Middleware der
// Gruppe (requireCSRF); die Bestätigung ist ein Pflicht-Häkchen im Formular, kein JS.
// Die Regeln selbst stehen in delete.go und gelten unter Zeilensperre — was die Seite
// anbietet, ist nur die Vorschau darauf.
//
// Logs nennen WER, WELCHE ID und WIE VIEL — nie Firma, Mail, Notiz- oder Titeltext.

const subDeleteRefused = "Nicht gelöscht: Ein Abo lässt sich nur löschen, wenn es keine Rechnung hat " +
	"und jeder Schlüssel gesperrt oder nie ausgestellt ist. Sonst bleibt „Kündigen“ bzw. „Sperren“."

const approvingRefused = "Nicht gelöscht: An diesem Abo läuft gerade ein Lexware-Vorgang (Freigabe, Umwandeln " +
	"oder Verlängern), oder er ist unklar ausgegangen. Erst wenn er fertig oder zurückgesetzt ist, lässt sich " +
	"entscheiden, ob gelöscht werden darf."

// DeleteSubscription löscht ein Abo ohne Rechnung, dessen Schlüssel alle gesperrt oder
// nie ausgestellt sind — Anfrage, abgelehnt, Freilizenz, Testabo.
func (h *Handler) DeleteSubscription(c echo.Context) error {
	id := c.Param("id")
	if !isUUID(id) {
		return c.String(http.StatusNotFound, "Abo nicht gefunden")
	}
	if c.FormValue("confirm") != "ja" {
		return redirect(c, id, "Nicht gelöscht: Bitte das Häkchen zur Bestätigung setzen.")
	}
	n, err := (customerStore{db: h.db}).deleteSubscription(c.Request().Context(), id)
	switch {
	case errors.Is(err, errSubNotFound):
		return c.String(http.StatusNotFound, "Abo nicht gefunden")
	case errors.Is(err, errSubApproving):
		return redirect(c, id, approvingRefused)
	case errors.Is(err, errSubNotDeletable):
		return redirect(c, id, subDeleteRefused)
	case errors.Is(err, errCustomerSwitched):
		return redirect(c, id, "Nicht gelöscht: Das Abo wurde inzwischen einem anderen Kunden zugeordnet. Bitte noch einmal prüfen.")
	case err != nil:
		return err
	}
	log.Warn().Str("subscription_id", id).Str("by", requestEmail(c)).Int64("licences_deleted", n).
		Msg("billing admin: subscription deleted")
	return c.Redirect(http.StatusSeeOther, "/subscriptions?flash="+urlq(fmt.Sprintf(
		"Abo gelöscht, samt %d gesperrten Schlüsseln. Der Kunde bleibt stehen.", n)))
}

// DeleteLicence löscht einen gesperrten Schlüssel eines Abos ohne Rechnung. back=liste
// führt zurück auf die Lizenzliste, sonst auf das Abo — nur feste Ziele.
func (h *Handler) DeleteLicence(c echo.Context) error {
	id := c.Param("id")
	if !isUUID(id) {
		return c.String(http.StatusNotFound, "Lizenz nicht gefunden")
	}
	back := func(subID, flash string) error {
		if c.FormValue("back") == "liste" || subID == "" {
			return c.Redirect(http.StatusSeeOther, "/licences?flash="+urlq(flash))
		}
		return c.Redirect(http.StatusSeeOther, "/subscriptions/"+subID+"?flash="+urlq(flash)+"#lizenzen")
	}
	if c.FormValue("confirm") != "ja" {
		var subID string
		if err := h.db.QueryRow(c.Request().Context(),
			`SELECT subscription_id::text FROM billing_licenses WHERE id = $1::uuid`, id).Scan(&subID); err != nil {
			return c.String(http.StatusNotFound, "Lizenz nicht gefunden")
		}
		return back(subID, "Nicht gelöscht: Bitte das Häkchen zur Bestätigung setzen.")
	}
	subID, err := (customerStore{db: h.db}).deleteLicence(c.Request().Context(), id)
	switch {
	case errors.Is(err, errLicenceNotFound):
		return c.String(http.StatusNotFound, "Lizenz nicht gefunden")
	case errors.Is(err, errLicenceActive):
		return back(subID, "Nicht gelöscht: Der Schlüssel ist nicht gesperrt. Eine aktive Lizenz lässt sich nur sperren.")
	case errors.Is(err, errLicenceInvoiced):
		return back(subID, "Nicht gelöscht: Zu diesem Abo gibt es eine Rechnung. Der Schlüssel bleibt als Nachweis stehen.")
	case errors.Is(err, errSubApproving):
		return back(subID, approvingRefused)
	case err != nil:
		return err
	}
	log.Warn().Str("licence_id", id).Str("subscription_id", subID).Str("by", requestEmail(c)).
		Msg("billing admin: revoked licence deleted")
	return back(subID, "Gesperrten Schlüssel gelöscht.")
}

// DeleteNote löscht eine Notiz eines Kunden.
func (h *Handler) DeleteNote(c echo.Context) error {
	id, noteID := c.Param("id"), c.Param("note")
	if !isUUID(id) || !isUUID(noteID) {
		return c.String(http.StatusNotFound, "Notiz nicht gefunden")
	}
	if c.FormValue("confirm") != "ja" {
		return c.Redirect(http.StatusSeeOther, customerURL(id, "verlauf", "Nicht gelöscht: Bitte das Häkchen zur Bestätigung setzen."))
	}
	if err := (customerStore{db: h.db}).deleteNote(c.Request().Context(), id, noteID); err != nil {
		if errors.Is(err, errNoteNotFound) {
			return c.String(http.StatusNotFound, "Notiz nicht gefunden")
		}
		return err
	}
	log.Info().Str("customer_id", id).Str("note_id", noteID).Str("by", requestEmail(c)).
		Msg("billing admin: customer note deleted")
	return c.Redirect(http.StatusSeeOther, customerURL(id, "verlauf", "Notiz gelöscht."))
}

// DeleteFollowup löscht eine Wiedervorlage und führt dorthin zurück, wo geklickt wurde.
func (h *Handler) DeleteFollowup(c echo.Context) error {
	id := c.Param("id")
	store := customerStore{db: h.db}
	cid, err := store.followupCustomer(c.Request().Context(), id)
	if errors.Is(err, errFollowupNotFound) {
		return c.String(http.StatusNotFound, "Wiedervorlage nicht gefunden")
	}
	if err != nil {
		return err
	}
	if c.FormValue("confirm") != "ja" {
		return backTo(c, cid, "Nicht gelöscht: Bitte das Häkchen zur Bestätigung setzen.")
	}
	if err := store.deleteFollowup(c.Request().Context(), id); err != nil {
		if errors.Is(err, errFollowupNotFound) {
			return c.String(http.StatusNotFound, "Wiedervorlage nicht gefunden")
		}
		return err
	}
	log.Info().Str("followup_id", id).Str("by", requestEmail(c)).Msg("billing admin: follow-up deleted")
	return backTo(c, cid, "Wiedervorlage gelöscht.")
}

// ResetClaim hebt die Sperre eines unklar ausgegangenen Lexware-Vorgangs auf (Freigabe
// → zurück auf angefragt; Umwandeln/Verlängern → Anspruch frei). Nur mit Häkchen, weil
// es einen zweiten Versuch erlaubt — und der erzeugt eine zweite Rechnung, wenn die erste
// doch in Lexware steht.
func (h *Handler) ResetClaim(c echo.Context) error {
	id := c.Param("id")
	if !isUUID(id) {
		return c.String(http.StatusNotFound, "Abo nicht gefunden")
	}
	if c.FormValue("confirm") != "ja" {
		return redirect(c, id, "Nicht zurückgesetzt: Bitte bestätigen, dass in Lexware nachgesehen wurde.")
	}
	what, err := (customerStore{db: h.db}).resetUnclear(c.Request().Context(), id)
	switch {
	case errors.Is(err, errNotUnclear):
		return redirect(c, id, "Nicht zurückgesetzt: An diesem Abo ist kein Lexware-Vorgang unklar ausgegangen.")
	case err != nil:
		return err
	}
	log.Warn().Str("subscription_id", id).Str("by", requestEmail(c)).Str("what", what).
		Msg("billing admin: unclear Lexware operation reset by hand")
	if what == "Freigabe" {
		return redirect(c, id, "Zurückgesetzt: Die Anfrage steht wieder auf „angefragt“ und kann neu freigegeben werden.")
	}
	return redirect(c, id, what+" zurückgesetzt: Das Abo ist wieder frei für Verlängern, Umwandeln und Löschen.")
}
