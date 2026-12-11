// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"
)

// Handler der Kundenverwaltung, Slice 3: Kunde anlegen, Wiedervorlagen, Lead löschen.
// CSRF prüft die Middleware der Gruppe (requireCSRF); hier steht nur Eingabeprüfung
// und der Aufruf der Datenschicht.
//
// Logs nennen WER, WELCHE ID und WIE VIEL — nie Firma, Mail, Telefon, Notiz- oder
// Titeltext (Story, Risiko 4).

// ── Kunde anlegen ────────────────────────────────────────────────────────────

type newCustomerData struct {
	page
	Err     string
	Form    newCustomer
	MaxNote int
}

func (h *Handler) NewCustomerForm(c echo.Context) error {
	return c.Render(http.StatusOK, "customer_new.html",
		newCustomerData{page: h.chrome(c, "Kunde anlegen", "customers"), MaxNote: maxNoteLen})
}

// CreateCustomer legt einen Lead von Hand an (Anruf, Messe, Empfehlung) und führt auf
// seine Seite. Ein Fehler zeigt das Formular mit den Eingaben wieder — nicht über
// die URL, Formularinhalte gehören nicht in einen Link.
func (h *Handler) CreateCustomer(c echo.Context) error {
	n := newCustomer{
		Company:     c.FormValue("company_name"),
		ContactName: c.FormValue("contact_name"),
		Email:       c.FormValue("email"),
		Phone:       c.FormValue("phone"),
		Note:        c.FormValue("note"),
	}
	if err := n.validate(); err != nil {
		return c.Render(http.StatusUnprocessableEntity, "customer_new.html", newCustomerData{
			page: h.chrome(c, "Kunde anlegen", "customers"), Err: err.Error(), Form: n, MaxNote: maxNoteLen})
	}
	store := customerStore{db: h.db}
	id, err := store.createLead(c.Request().Context(), n, requestEmail(c))
	if err != nil {
		return err
	}
	log.Info().Str("customer_id", id).Str("by", requestEmail(c)).Bool("with_note", n.Note != "").
		Msg("billing admin: lead created by hand")
	flash := "Lead angelegt."
	if dups, err := store.duplicates(c.Request().Context(), id, n.Email); err == nil && len(dups) > 0 {
		flash += " Achtung: Diese E-Mail-Adresse gibt es schon bei einem anderen Kunden — siehe Hinweis unten."
	}
	return c.Redirect(http.StatusSeeOther, customerURL(id, "", flash))
}

// DeleteLead löscht einen Lead mit Notizen, Wiedervorlagen und Anfragen. Nur mit
// ausdrücklicher Bestätigung (Häkchen im Formular, kein JS) und nur für Leads ohne
// Rechnung und Schlüssel — alles andere lehnt die Datenschicht ab.
func (h *Handler) DeleteLead(c echo.Context) error {
	id := c.Param("id")
	if c.FormValue("confirm") != "ja" {
		if _, err := (customerStore{db: h.db}).get(c.Request().Context(), id); errors.Is(err, errCustomerNotFound) {
			return c.String(http.StatusNotFound, "Kunde nicht gefunden")
		}
		return c.Redirect(http.StatusSeeOther, customerURL(id, "", "Nicht gelöscht: Bitte das Häkchen zur Bestätigung setzen."))
	}
	n, err := (customerStore{db: h.db}).deleteLead(c.Request().Context(), id)
	switch {
	case errors.Is(err, errCustomerNotFound):
		return c.String(http.StatusNotFound, "Kunde nicht gefunden")
	case errors.Is(err, errSubApproving):
		return c.Redirect(http.StatusSeeOther, customerURL(id, "",
			"Nicht gelöscht: Eine Anfrage dieses Leads wird gerade freigegeben."))
	case errors.Is(err, errLeadNotDeletable):
		return c.Redirect(http.StatusSeeOther, customerURL(id, "",
			"Nicht gelöscht: Nur Leads ohne Rechnung und ohne Schlüssel lassen sich im Panel löschen."))
	case err != nil:
		return err
	}
	log.Warn().Str("customer_id", id).Str("by", requestEmail(c)).Int64("requests_deleted", n).
		Msg("billing admin: lead deleted")
	return c.Redirect(http.StatusSeeOther, "/customers?flash="+urlq("Lead gelöscht, samt Notizen, Wiedervorlagen und Anfragen."))
}

// ── Wiedervorlagen ───────────────────────────────────────────────────────────

type followupsData struct {
	page
	Open []followupRow
	Due  int
}

// Followups ist die Liste aller offenen Wiedervorlagen — Ziel des Navigationszählers
// und der Handlungskarte „Wiedervorlagen heute".
func (h *Handler) Followups(c echo.Context) error {
	list, err := (customerStore{db: h.db}).followups(c.Request().Context(), "", true, nowFunc())
	if err != nil {
		return err
	}
	d := followupsData{page: h.chrome(c, "Wiedervorlagen", "followups"), Open: list}
	for _, f := range list {
		if f.Due {
			d.Due++
		}
	}
	return c.Render(http.StatusOK, "followups.html", d)
}

// backTo ist die Weiterleitung nach einer Wiedervorlagen-Aktion: zurück dorthin, wo
// geklickt wurde. Nur feste Ziele — kein freier Rücksprung-Parameter (offene
// Weiterleitung).
func backTo(c echo.Context, customerID, flash string) error {
	switch c.FormValue("back") {
	case "uebersicht":
		return c.Redirect(http.StatusSeeOther, "/?flash="+urlq(flash))
	case "liste":
		return c.Redirect(http.StatusSeeOther, "/followups?flash="+urlq(flash))
	default:
		return c.Redirect(http.StatusSeeOther, customerURL(customerID, "wiedervorlagen", flash))
	}
}

func (h *Handler) AddFollowup(c echo.Context) error {
	id := c.Param("id")
	store := customerStore{db: h.db}
	title, due, err := validateFollowup(c.FormValue("title"), c.FormValue("due_on"), nowFunc())
	if err != nil {
		if _, getErr := store.get(c.Request().Context(), id); errors.Is(getErr, errCustomerNotFound) {
			return c.String(http.StatusNotFound, "Kunde nicht gefunden")
		}
		return c.Redirect(http.StatusSeeOther, customerURL(id, "wiedervorlagen", err.Error()))
	}
	if err := store.addFollowup(c.Request().Context(), id, title, due, requestEmail(c)); err != nil {
		if errors.Is(err, errCustomerNotFound) {
			return c.String(http.StatusNotFound, "Kunde nicht gefunden")
		}
		return err
	}
	log.Info().Str("customer_id", id).Str("by", requestEmail(c)).Str("due_on", due.Format("2006-01-02")).
		Msg("billing admin: follow-up added")
	return c.Redirect(http.StatusSeeOther, customerURL(id, "wiedervorlagen", "Wiedervorlage für den "+day(due)+" angelegt."))
}

func (h *Handler) DoneFollowup(c echo.Context) error {
	id := c.Param("id")
	store := customerStore{db: h.db}
	cid, err := store.followupCustomer(c.Request().Context(), id)
	if errors.Is(err, errFollowupNotFound) {
		return c.String(http.StatusNotFound, "Wiedervorlage nicht gefunden")
	}
	if err != nil {
		return err
	}
	if err := store.doneFollowup(c.Request().Context(), id); err != nil {
		if errors.Is(err, errFollowupNotFound) {
			return c.String(http.StatusNotFound, "Wiedervorlage nicht gefunden")
		}
		return err
	}
	log.Info().Str("followup_id", id).Str("by", requestEmail(c)).Msg("billing admin: follow-up done")
	return backTo(c, cid, "Wiedervorlage erledigt.")
}

// PostponeFollowup verschiebt um „days" Tage ab heute (Knopf „+1 Woche") oder auf ein
// gewähltes Datum (due_on). Ab heute, nicht ab dem alten Datum: Eine seit drei Wochen
// überfällige Wiedervorlage „+1 Woche" wäre sonst immer noch überfällig.
func (h *Handler) PostponeFollowup(c echo.Context) error {
	id := c.Param("id")
	store := customerStore{db: h.db}
	cid, err := store.followupCustomer(c.Request().Context(), id)
	if errors.Is(err, errFollowupNotFound) {
		return c.String(http.StatusNotFound, "Wiedervorlage nicht gefunden")
	}
	if err != nil {
		return err
	}
	var due time.Time
	if raw := c.FormValue("days"); raw != "" {
		days, convErr := strconv.Atoi(raw)
		if convErr != nil || days < 1 || days > maxPostponeDays {
			return backTo(c, cid, "Verschieben geht um 1 bis 366 Tage.")
		}
		due = today(nowFunc()).AddDate(0, 0, days)
	} else if due, err = parseDue(c.FormValue("due_on"), nowFunc()); err != nil {
		return backTo(c, cid, err.Error())
	}
	if err := store.postponeFollowup(c.Request().Context(), id, due); err != nil {
		if errors.Is(err, errFollowupNotFound) {
			return c.String(http.StatusNotFound, "Wiedervorlage nicht gefunden")
		}
		return err
	}
	log.Info().Str("followup_id", id).Str("by", requestEmail(c)).Str("due_on", due.Format("2006-01-02")).
		Msg("billing admin: follow-up postponed")
	return backTo(c, cid, "Wiedervorlage auf den "+day(due)+" verschoben.")
}
