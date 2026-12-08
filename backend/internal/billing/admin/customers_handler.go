// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"
)

// ── Kunden ───────────────────────────────────────────────────────────────────

type customersData struct {
	page
	Q         string
	Stage     string
	Stages    []string
	Customers []customerRow
	Total     int
	Review    bool // Filter „Löschen prüfen": Leads ohne Kontakt seit 12 Monaten
}

// Customers ist die Kundenliste. Sie liest nur die eigene Datenbank — nie Lexware
// (Story 3.4: ein Abruf je Zeile wäre die Dauersperre wegen Rate-Limit).
func (h *Handler) Customers(c echo.Context) error {
	ctx := c.Request().Context()
	store := customerStore{db: h.db}
	if err := store.assignOrphans(ctx); err != nil {
		// Die Liste ist trotzdem brauchbar — nur neue Abos fehlen noch. Kein Abbruch.
		log.Error().Err(err).Msg("billing admin: assigning subscriptions to customers failed")
	}

	d := customersData{
		page:   h.chrome(c, "Kunden", "customers"),
		Q:      clipQuery(c.QueryParam("q")),
		Stages: customerStages,
	}
	if st := c.QueryParam("stage"); slices.Contains(customerStages, st) {
		d.Stage = st
	}
	list, err := store.list(ctx, d.Q, d.Stage)
	if err != nil {
		return err
	}
	if c.QueryParam("pruefen") == "1" {
		d.Review = true
		stale, err := store.staleLeadIDs(ctx)
		if err != nil {
			return err
		}
		kept := list[:0]
		for _, r := range list {
			if stale[r.ID] {
				kept = append(kept, r)
			}
		}
		list = kept
	}
	subs, err := h.loadSubs(c)
	if err != nil {
		return err
	}
	bySub := map[string][]subRow{}
	for _, s := range subs {
		bySub[s.CustomerID] = append(bySub[s.CustomerID], s)
	}
	for i := range list {
		list[i].Subs = bySub[list[i].ID]
	}
	d.Customers, d.Total = list, len(list)
	return c.Render(http.StatusOK, "customers.html", d)
}

type customerDetail struct {
	page
	Customer  customerRow
	Tab       string // "" = Überblick | verlauf | wiedervorlagen
	Invoices  []invoiceRow
	Licences  []licenceRow
	MaxNote   int
	History   []historyRow
	Followups []followupRow
	OpenFU    int // offene Wiedervorlagen — Zähler am Reiter
	DueISO    string
	MaxTitle  int
	Dups      []dupRow
	Lead      leadFacts
}

// customerTabs sind die Reiter der Kundenseite (GET ?reiter=). Serverseitig statt
// per JS: kein neues Skript im Prozess, der Lizenzen signiert (Story 4.2).
var customerTabs = []string{"", "verlauf", "wiedervorlagen"}

func customerURL(id, tab, flash string) string {
	u := "/customers/" + id
	sep := "?"
	if tab != "" {
		u += "?reiter=" + tab
		sep = "&"
	}
	if flash != "" {
		u += sep + "flash=" + urlq(flash)
	}
	return u
}

// Customer ist die Kundenseite: Kontakt, Abos mit abgeleitetem Status, Lizenzen,
// Rechnungen und Notizen. Unbekannte oder kaputte ID -> 404.
func (h *Handler) Customer(c echo.Context) error {
	ctx := c.Request().Context()
	store := customerStore{db: h.db}
	cust, err := store.get(ctx, c.Param("id"))
	if errors.Is(err, errCustomerNotFound) {
		return c.String(http.StatusNotFound, "Kunde nicht gefunden")
	}
	if err != nil {
		return err
	}

	d := customerDetail{page: h.chrome(c, cust.Company, "customers"), MaxNote: maxNoteLen,
		MaxTitle: maxFollowupTitle, DueISO: today(nowFunc()).AddDate(0, 0, 7).Format("2006-01-02")}
	if t := c.QueryParam("reiter"); slices.Contains(customerTabs, t) {
		d.Tab = t
	}
	subs, err := h.loadSubs(c)
	if err != nil {
		return err
	}
	for _, s := range subs {
		if s.CustomerID == cust.ID {
			cust.Subs = append(cust.Subs, s)
		}
	}
	d.Customer = cust
	if d.Followups, err = store.followups(ctx, cust.ID, false, nowFunc()); err != nil {
		return err
	}
	for _, f := range d.Followups {
		if !f.Done {
			d.OpenFU++
		}
	}
	if d.Dups, err = store.duplicates(ctx, cust.ID, cust.Email); err != nil {
		return err
	}
	if d.Lead, err = store.leadFacts(ctx, cust.ID); err != nil {
		return err
	}
	switch d.Tab {
	case "verlauf":
		if d.History, err = store.history(ctx, cust.ID); err != nil {
			return err
		}
	case "wiedervorlagen":
		// Die Liste steht schon in d.Followups.
	default:
		if d.Invoices, err = store.invoices(ctx, cust.ID); err != nil {
			return err
		}
		if d.Licences, err = store.licences(ctx, cust.ID); err != nil {
			return err
		}
	}
	return c.Render(http.StatusOK, "customer.html", d)
}

// AddCustomerNote legt eine Notiz an. CSRF prüft die Middleware der Gruppe.
//
// Geloggt wird WER, an WELCHEM Kunden und WIE LANG — nie der Text. Notizen sind
// Freitext und ziehen personenbezogene Daten an (Story, Risiko 4).
func (h *Handler) AddCustomerNote(c echo.Context) error {
	id := c.Param("id")
	body, err := validateNote(c.FormValue("body"))
	if err != nil {
		if _, getErr := (customerStore{db: h.db}).get(c.Request().Context(), id); errors.Is(getErr, errCustomerNotFound) {
			return c.String(http.StatusNotFound, "Kunde nicht gefunden")
		}
		return c.Redirect(http.StatusSeeOther, customerURL(id, "verlauf", err.Error()))
	}
	if err := (customerStore{db: h.db}).addNote(c.Request().Context(), id, body, requestEmail(c)); err != nil {
		if errors.Is(err, errCustomerNotFound) {
			return c.String(http.StatusNotFound, "Kunde nicht gefunden")
		}
		return err
	}
	log.Info().Str("customer_id", id).Str("by", requestEmail(c)).
		Int("chars", utf8.RuneCountInString(body)).Msg("billing admin: customer note added")
	return c.Redirect(http.StatusSeeOther, customerURL(id, "verlauf", "Notiz gespeichert."))
}

// stageLabel ist die Anzeige der Stufe.
func stageLabel(s string) string {
	switch s {
	case "kunde":
		return "Kunde"
	case "ehemalig":
		return "ehemalig"
	default:
		return "Lead"
	}
}

// greetingName macht aus der Access-Mail einen Vornamen: „stefan.x@…" -> „Stefan".
// Im SSH-Tunnel-Modus gibt es keine Mail — dann ohne Namen.
func greetingName(email string) string {
	local, _, ok := strings.Cut(email, "@")
	if !ok || local == "" {
		return ""
	}
	first, _, _ := strings.Cut(local, ".")
	first, _, _ = strings.Cut(first, "+")
	if first == "" {
		return ""
	}
	r, n := utf8.DecodeRuneInString(first)
	return strings.ToUpper(string(r)) + first[n:]
}

// initial ist der Buchstabe im Avatar-Kreis der Leiste: der erste der Mail, groß.
func initial(who string) string {
	r, _ := utf8.DecodeRuneInString(strings.TrimSpace(who))
	if r == utf8.RuneError {
		return "?"
	}
	return strings.ToUpper(string(r))
}
