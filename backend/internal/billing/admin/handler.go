// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/billing/lexware"
	"github.com/matharnica/vakt/internal/billing/portal"
)

type Handler struct {
	db      *pgxpool.Pool
	seats   *lexware.Seats
	billing *lexware.Handler // for the Lexware reconciliation
	baseURL string

	// showLogout steuert den „Abmelden"-Link im Header. Nur im Cloudflare-Access-Modus
	// gibt es eine Edge-Session, die man beenden kann; im local-Modus (SSH-Tunnel) gaebe
	// es nichts abzumelden. Gesetzt in Register aus cfg.Mode.
	showLogout bool
}

func NewHandler(db *pgxpool.Pool, seats *lexware.Seats, billing *lexware.Handler, baseURL string) *Handler {
	return &Handler{db: db, seats: seats, billing: billing, baseURL: baseURL}
}

func Register(e *echo.Echo, h *Handler, cfg Config) {
	// Abmelden nur dort anzeigen, wo es eine Cloudflare-Access-Session zum Beenden gibt.
	h.showLogout = cfg.Mode == ModeCloudflareAccess

	e.GET("/apple-touch-icon.png", AppleTouchIcon)

	g := e.Group("", RequireCloudflareAccess(cfg), setCSRF, requireCSRF)

	g.GET("/", h.Dashboard)
	g.GET("/subscriptions", h.Subscriptions)
	g.GET("/invoices", h.Invoices)
	g.GET("/licences", h.Licences)
	g.GET("/lexware", h.LexwareCheck)
	g.GET("/steuern", h.TaxOverview)
	g.GET("/subscriptions/:id", h.Subscription)
	g.GET("/new", h.NewSubscriptionForm)
	g.GET("/invoices/:id/pdf", h.InvoicePDF)
	g.GET("/contacts/search", h.SearchContacts)
	g.GET("/customers", h.Customers)
	g.GET("/customers/new", h.NewCustomerForm)
	g.GET("/customers/:id", h.Customer)
	g.GET("/followups", h.Followups)
	g.GET("/mails", h.MailPreview)
	g.GET("/mails/signatur", h.SignatureEdit)

	g.POST("/new", h.CreateSubscription)
	g.POST("/subscriptions/:id/approve", h.ApproveSubscription)
	g.POST("/subscriptions/:id/notes", h.SaveNotes)
	g.POST("/customers/:id/notes", h.AddCustomerNote)
	g.POST("/customers/new", h.CreateCustomer)
	g.POST("/customers/:id/followups", h.AddFollowup)
	g.POST("/customers/:id/delete", h.DeleteLead)
	g.POST("/followups/:id/done", h.DoneFollowup)
	g.POST("/followups/:id/postpone", h.PostponeFollowup)
	g.POST("/followups/:id/delete", h.DeleteFollowup)
	g.POST("/mails/signatur", h.SignatureSave)
	g.POST("/customers/:id/notes/:note/delete", h.DeleteNote)
	g.POST("/subscriptions/:id/delete", h.DeleteSubscription)
	g.POST("/licences/:id/delete", h.DeleteLicence)
	g.POST("/subscriptions/:id/claim-reset", h.ResetClaim)
	g.POST("/subscriptions/:id/discount", h.SetDiscount)
	g.POST("/subscriptions/:id/convert", h.ConvertToPaid)
	g.POST("/subscriptions/:id/resend", h.ResendKey)
	g.POST("/invoices/:id/remind", h.SendReminder)
	g.POST("/invoices/:id/recheck", h.RecheckPayment)
	g.POST("/lexware/reissue", h.AssignReissuedInvoice)
	g.POST("/subscriptions/:id/cancel", h.CancelSubscription)
	g.POST("/subscriptions/:id/seat", h.IssueSeat)
	g.POST("/subscriptions/:id/portal", h.CreatePortalLink)
	g.POST("/subscriptions/:id/revoke", h.RevokeLicence)
	g.POST("/subscriptions/:id/revoke-all", h.RevokeAll)

	// POST, nicht GET: Der volle Schlüssel kommt nur auf ausdrückliche Anforderung
	// und nur mit CSRF-Token — ein GET wäre per <img src> von fremden Seiten
	// auslösbar und landete in Verlauf und Proxy-Logs.
	g.POST("/licences/:id/key", h.RevealKey)
}

// setCSRF hands out the double-submit token. SameSite=Strict on top, so the cookie
// is not even sent on a cross-site POST — belt and braces, because this panel can
// sign licences.
func setCSRF(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		if ck, err := c.Cookie(csrfCookie); err == nil && ck.Value != "" {
			c.Set("csrf", ck.Value)
			return next(c)
		}
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return err
		}
		tok := hex.EncodeToString(b)
		c.SetCookie(&http.Cookie{
			Name: csrfCookie, Value: tok, Path: "/",
			HttpOnly: false, // the form has to read it
			SameSite: http.SameSiteStrictMode,
			Secure:   c.Scheme() == "https",
		})
		c.Set("csrf", tok)
		return next(c)
	}
}

// ── shared row types ─────────────────────────────────────────────────────────

type subRow struct {
	ID           string
	CustomerID   string // billing_customers.id — leer, solange das Abo noch keinem Kunden zugeordnet ist
	Company      string
	Email        string
	Plan         string
	Quantity     int
	SeatsUsed    int
	Status       string // bezahlt | läuft aus | abgelaufen | gekündigt | angefragt — für die Seitenlogik
	NextInvoice  string
	OpenInvoices int
	Discount     int  // Prozent, dauerhaft — gilt auch fuer jede Verlaengerung
	IsFree       bool // Freilizenz: keine Rechnung, kein Lexware-Kontakt
	MRRCents     int64
	Notes        string

	// Was der Mensch im Badge liest, abgeleitet aus Abo + Schlüsseln + Rechnungen
	// (deriveState). Status oben bleibt für die Seitenlogik, State ist die Anzeige.
	State     string
	Tone      string
	Live      bool // zählt in MRR und „Aktive Abos"
	Cancelled bool
	LiveKeys  int // nicht gesperrte Schlüssel — ohne sie gibt es nichts zu sperren
	Keys      int // alle Schlüssel, gesperrte mitgezählt — der Löschdialog nennt sie

	// Löschen im Panel (delete.go): Deletable = keine echte Rechnung, jeder Schlüssel
	// gesperrt oder nie ausgestellt, keine laufende Freigabe. Invoiced = es gibt eine
	// echte Rechnung — dann lässt sich auch kein einzelner Schlüssel löschen.
	Deletable bool
	Invoiced  bool

	// Unclear: welcher Lexware-Vorgang unklar ausgegangen ist (Freigabe, Umwandlung,
	// Verlängerung) — leer = keiner. Dann bietet die Abo-Seite „Zurücksetzen" an.
	Unclear string
	Busy    bool // ein Lexware-Vorgang läuft oder ist unklar (NOT lexwareIdleSQL)
}

type invoiceRow struct {
	SubID     string
	Company   string
	LexwareID string
	Period    string
	Amount    string
	Paid      bool
	PaidOn    string
	Overdue   bool
	Voided    bool // in Lexware storniert — sichtbar, nicht versteckt
	Unclear   bool // ausgeglichen, aber nicht nur durch Geld (payment_unclear) — keine Erinnerung
	Reminded  string
}

// licenceRow trägt bewusst WEDER den vollen Schlüssel NOCH den Renewal-Token: Was
// nicht im Modell steht, kann kein Template ausgeben. Beide sind gleich viel wert —
// mit dem Token holt sich jeder den Schlüssel bei api.norvikops.de. Aktionen laufen
// über die Zeilen-ID, der Token wird erst im Handler nachgeschlagen.
type licenceRow struct {
	ID       string
	SubID    string
	Company  string
	OrgName  string
	Kind     string
	Status   string
	Expires  string
	Expired  bool
	LastSeen string
	Revoked  bool
	KeyShort string // maskKey: Anfang … Ende, zum Abgleichen am Telefon
	Note     string

	// PaidThrough: bis wann der Anspruch bezahlt ist (Periode + Karenz) — das Datum,
	// aus dem Status folgt. Leer = nie etwas bezahlt. Steht neben Expires, damit
	// „abgelaufen" neben einem Schlüsseldatum in der Zukunft erklärt ist.
	PaidThrough string

	// Deletable: gesperrt und am Abo keine echte Rechnung (delete.go). Nur dann bietet
	// die Seite „Löschen" an; die Prüfung selbst läuft unter Sperre im Handler.
	Deletable bool
}

// loadSubs is the one query behind the overview and the subscription list. One
// query, one shape: a second one would drift, and the number on the dashboard would
// stop matching the list you get when you click through to it.
func (h *Handler) loadSubs(c echo.Context) ([]subRow, error) {
	rows, err := h.db.Query(c.Request().Context(), `
		SELECT s.id, COALESCE(s.customer_id::text, ''), s.company_name, s.email, s.product, s.interval, s.quantity, s.status,
		       s.discount_percent, s.is_free, s.next_invoice_at, s.cancelled_at, s.notes,
		       (SELECT count(*) FROM billing_invoices bi
		         WHERE bi.subscription_id = s.id AND bi.status = 'open'),
		       -- DISTINCT: a normal customer gets TWO keys for ONE organisation (the
		       -- provisional key with the invoice, the full one on payment). Counting rows
		       -- would show them as "2 / 1 seats used".
		       (SELECT count(DISTINCT bl.org_name) FROM billing_licenses bl
		         WHERE bl.subscription_id = s.id),
		       -- Für den Status (deriveState): Schlüssel, gesperrte, Laufzeit,
		       -- überfällige und stornierte Rechnungen.
		       (SELECT count(*) FROM billing_licenses bl WHERE bl.subscription_id = s.id),
		       (SELECT count(*) FROM billing_licenses bl
		         WHERE bl.subscription_id = s.id AND bl.revoked_at IS NULL),
		       (SELECT max(bl.expires_at) FROM billing_licenses bl
		         WHERE bl.subscription_id = s.id AND bl.revoked_at IS NULL),
		       (SELECT count(*) FROM billing_invoices bi
		         WHERE bi.subscription_id = s.id AND bi.status = 'open'
		           AND bi.created_at < NOW() - INTERVAL '14 days'),
		       COALESCE((SELECT bi.status = 'voided' FROM billing_invoices bi
		         WHERE bi.subscription_id = s.id ORDER BY bi.created_at DESC LIMIT 1), false),
		       `+subDeletableSQL+`, `+realInvoiceSQL+`, `+unclearSQL+`, NOT `+lexwareIdleSQL+`
		  FROM billing_quote_requests s
		 ORDER BY s.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []subRow
	for rows.Next() {
		var r subRow
		var product, interval string
		var next, cancelled, runsUntil *time.Time
		var keys, overdue int
		var latestVoided bool
		if err := rows.Scan(&r.ID, &r.CustomerID, &r.Company, &r.Email, &product, &interval, &r.Quantity,
			&r.Status, &r.Discount, &r.IsFree, &next, &cancelled, &r.Notes,
			&r.OpenInvoices, &r.SeatsUsed,
			&keys, &r.LiveKeys, &runsUntil, &overdue, &latestVoided, &r.Deletable, &r.Invoiced, &r.Unclear, &r.Busy); err != nil {
			return nil, err
		}
		st := deriveState(subFacts{
			Raw: r.Status, Cancelled: cancelled != nil, IsFree: r.IsFree,
			Licences: keys, LiveLicences: r.LiveKeys, RunsUntil: runsUntil,
			Open: r.OpenInvoices, Overdue: overdue, LatestVoided: latestVoided, Unclear: r.Unclear,
		}, time.Now())
		r.State, r.Tone, r.Live, r.Cancelled = st.Label, st.Tone, st.Live, cancelled != nil
		r.Keys = keys
		r.Plan = product + "/" + interval
		r.NextInvoice = dayp(next)

		switch {
		case cancelled != nil:
			r.Status = string(lexware.StatusCancelled)
		case r.Status == "requested":
			r.Status = "angefragt"
		case r.Status == lexware.StatusApproving:
			r.Status = "wird freigegeben"
		case r.Status == lexware.StatusApprovalUnclear:
			r.Status = "Freigabe unklar"
		case r.Status == "rejected":
			r.Status = "abgelehnt"
		case r.Status == "paid":
			if r.OpenInvoices > 0 {
				r.Status = string(lexware.StatusExpiring)
			} else {
				r.Status = string(lexware.StatusPaid)
			}
			// "läuft aus" zählt MIT: Der Kunde ist noch in dem Zeitraum, den er bezahlt
			// hat — nur seine Verlängerung steht aus. Ihn aus dem MRR zu nehmen, sobald
			// die Folgerechnung raus ist, würde die Zahl jeden Monat kurz einbrechen
			// lassen, ohne dass sich irgendetwas geändert hätte.
			// Eine Freilizenz bringt 0 € — sie mitzuzaehlen waere ein Umsatz, den
			// nie jemand ueberweist.
			if p, err := lexware.PlanFor(product, interval); err == nil && !r.IsFree {
				// Nach Rabatt — die MRR ist das, was der Kunde WIRKLICH zahlt. Den
				// Listenpreis zu summieren hiesse, sich selbst Umsatz vorzurechnen,
				// den nie jemand in Rechnung gestellt bekommen hat.
				if ch, err := p.Charge(r.Quantity, r.Discount); err == nil {
					cents := ch.NetCents
					if interval == "year" {
						cents /= 12 // auf den Monat normalisiert, sonst läse ein Jahresplan als 2.990 € MRR
					}
					r.MRRCents = cents
				}
			}
		case r.Status == "approved":
			r.Status = "Rechnung raus"
		}
		// Gesperrt oder storniert: Von diesem Abo kommt kein Geld, auch wenn es
		// formal „bezahlt" ist. Es in den MRR zu zählen hieße, sich Umsatz
		// vorzurechnen, den niemand mehr überweist.
		if !r.Live {
			r.MRRCents = 0
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ── Übersicht ────────────────────────────────────────────────────────────────

type dashboardData struct {
	page
	Hello    string
	Date     string
	Period   string
	Periods  []struct{ Key, Label string }
	Tiles    []tile
	Revenue  revenueChart
	Cards    []actionCard
	MRR      string
	Active   []subRow
	Pending  []subRow
	Warnings []string

	// Wiedervorlagen-Liste „Heute" (Story 4.4): höchstens todayMax fällige Zeilen,
	// darunter der Link auf alle offenen.
	Today  []followupRow
	OpenFU int
}

// todayMax: so viele fällige Wiedervorlagen zeigt die Übersicht, der Rest steht in
// der Liste.
const todayMax = 5

func (h *Handler) Dashboard(c echo.Context) error {
	subs, err := h.loadSubs(c)
	if err != nil {
		return err
	}
	d := dashboardData{page: h.chrome(c, "Übersicht", "overview")}

	var mrr int64
	for _, s := range subs {
		mrr += s.MRRCents
		switch {
		case s.Status == "angefragt":
			d.Pending = append(d.Pending, s)
		case s.Live:
			d.Active = append(d.Active, s)
		}

		// Loud on the two states that cost real money if nobody looks.
		if s.Status == "Rechnung raus" && s.OpenInvoices > 0 {
			d.Warnings = append(d.Warnings, fmt.Sprintf(
				"%s — Rechnung ist raus, Geld ist nicht da. Der vorläufige Schlüssel läuft irgendwann aus.", s.Company))
		}
		if s.Quantity > s.SeatsUsed && s.Status == string(lexware.StatusPaid) {
			d.Warnings = append(d.Warnings, fmt.Sprintf(
				"%s — %d von %d Plätzen vergeben. %d Lizenzen sind bezahlt, aber nie ausgestellt worden.",
				s.Company, s.SeatsUsed, s.Quantity, s.Quantity-s.SeatsUsed))
		}
	}
	// Ein Storno, der bereits einen Lizenzschluessel produziert hat, gehoert auf die
	// ERSTE Seite — nicht auf eine, die man vielleicht nie oeffnet. Der Abgleich laeuft
	// ohnehin alle 6 h im Hintergrund; hier wird nur gelesen, was er zuletzt fand.
	if h.billing != nil {
		if drifts, err := h.billing.Reconcile(c.Request().Context()); err == nil {
			for _, x := range drifts {
				if x.Severe {
					d.Warnings = append(d.Warnings, fmt.Sprintf(
						"Lexware-Abgleich: %s (%s, %s) — %s", x.Kind, x.Company, x.Amount,
						"siehe „Abgleich“, das braucht eine Entscheidung."))
				}
			}
		}
	}

	d.MRR = eur(mrr)

	now := time.Now()
	p := periodFor(c.QueryParam("zeitraum"), now)
	d.Period, d.Periods = p.Key, periodKeys
	d.Hello, d.Date = greeting(greetingName(requestEmail(c)), now)
	n, err := loadTileCounts(c.Request().Context(), h.db, p, now)
	if err != nil {
		return err
	}
	n.MRRCents = mrr
	d.Tiles = buildTiles(n, p)
	d.Cards = buildActionCards(n)
	// Wiedervorlagen sind Komfort; auf dieser Seite sitzt der Freigabe-Knopf. Scheitert
	// die Abfrage, bleibt die Liste leer und die Übersicht rendert trotzdem.
	open, err := loadOpenFollowups(c.Request().Context(), customerStore{db: h.db}, now)
	if err != nil {
		log.Error().Err(err).Msg("billing admin: loading follow-ups for the overview failed")
		open = nil
	}
	d.OpenFU = len(open)
	for _, f := range open {
		if f.Due && len(d.Today) < todayMax {
			d.Today = append(d.Today, f)
		}
	}
	sums, err := loadRevenue(c.Request().Context(), h.db, now)
	if err != nil {
		return err
	}
	d.Revenue = buildRevenue(sums, now)
	return c.Render(http.StatusOK, "dashboard.html", d)
}

// ── Abos ─────────────────────────────────────────────────────────────────────

type listData struct {
	page
	Q    string
	Subs []subRow

	// Gekündigte Abos sind standardmäßig ausgeblendet, nicht gelöscht (GoBD: der Nachweis
	// für Lizenz und Zahlung bleibt). ShowCancelled = ?gekuendigte=1; Hidden zählt, was
	// die aktuelle Suche ohne den Filter zusätzlich zeigen würde.
	ShowCancelled bool
	Hidden        int
}

func (h *Handler) Subscriptions(c echo.Context) error {
	subs, err := h.loadSubs(c)
	if err != nil {
		return err
	}
	d := listData{page: h.chrome(c, "Abos", "subs"), Q: strings.TrimSpace(c.QueryParam("q")),
		ShowCancelled: c.QueryParam("gekuendigte") == "1"}
	for _, s := range subs {
		if d.Q != "" && !matches(d.Q, s.Company, s.Email, s.Plan) {
			continue
		}
		if s.Cancelled && !d.ShowCancelled {
			d.Hidden++
			continue
		}
		d.Subs = append(d.Subs, s)
	}
	return c.Render(http.StatusOK, "subscriptions.html", d)
}

// ── Rechnungen ───────────────────────────────────────────────────────────────

type invoicesData struct {
	page
	Q        string
	Open     []invoiceRow
	Paid     []invoiceRow
	Voided   []invoiceRow // in Lexware storniert — zählt in keine Summe
	OpenSum  string
	PaidSum  string
	Overdues int
}

func (h *Handler) Invoices(c echo.Context) error {
	rows, err := h.db.Query(c.Request().Context(), `
		SELECT i.subscription_id, s.company_name, i.lexware_invoice_id,
		       i.period_start, i.period_end, i.net_amount_cents, i.status, i.paid_at,
		       i.created_at, i.reminded_at
		  FROM billing_invoices i
		  JOIN billing_quote_requests s ON s.id = i.subscription_id
		 ORDER BY i.created_at DESC`)
	if err != nil {
		return err
	}
	defer rows.Close()

	d := invoicesData{page: h.chrome(c, "Rechnungen", "invoices"), Q: strings.TrimSpace(c.QueryParam("q"))}
	var openSum, paidSum int64

	for rows.Next() {
		var r invoiceRow
		var from, to, created time.Time
		var cents int64
		var status string
		var paid, reminded *time.Time
		if err := rows.Scan(&r.SubID, &r.Company, &r.LexwareID, &from, &to, &cents,
			&status, &paid, &created, &reminded); err != nil {
			return err
		}
		r.Period = day(from) + " – " + day(to)
		r.Amount = eur(cents)
		r.Paid = status == "paid"
		r.PaidOn = dayp(paid)
		r.Unclear = status == "payment_unclear"
		r.Reminded = dayp(reminded)

		if d.Q != "" && !matches(d.Q, r.Company, r.LexwareID) {
			continue
		}
		// Ein Storno verschwindet nicht einfach: Er ist der Grund, warum ein Abo
		// plötzlich ohne Rechnung dasteht, und gehört deshalb sichtbar daneben.
		if status == "voided" {
			r.Voided = true
			d.Voided = append(d.Voided, r)
			continue
		}
		if r.Paid {
			paidSum += cents
			d.Paid = append(d.Paid, r)
		} else {
			// Overdue = the invoice's own payment term has run out. 14 days is the
			// longest term the plans print; older than that is genuinely late,
			// not merely "recent".
			r.Overdue = time.Since(created) > 14*24*time.Hour
			if r.Overdue {
				d.Overdues++
			}
			openSum += cents
			d.Open = append(d.Open, r)
		}
	}
	d.OpenSum, d.PaidSum = eur(openSum), eur(paidSum)
	return c.Render(http.StatusOK, "invoices.html", d)
}

// ── Lizenzen ─────────────────────────────────────────────────────────────────

type licencesData struct {
	page
	Q        string
	Licences []licenceRow
}

// Licences lists every key ever issued, searchable.
//
// This is the screen for "customer X is on the phone, which key do they have?".
// Before the ledger existed, the only copy of a customer's key was the mail we sent
// them — if they lost it, so had we.
func (h *Handler) Licences(c echo.Context) error {
	rows, err := h.db.Query(c.Request().Context(), `
		SELECT l.id::text, l.subscription_id, s.company_name, l.org_name, l.kind, l.license_key,
		       l.expires_at, l.last_seen_at, l.revoked_at, l.renewal_token::text, l.note,
		       `+lexwareIdleSQL+` AND NOT `+realInvoiceSQL+`
		  FROM billing_licenses l
		  JOIN billing_quote_requests s ON s.id = l.subscription_id
		 ORDER BY l.created_at DESC`)
	if err != nil {
		return err
	}
	defer rows.Close()

	d := licencesData{page: h.chrome(c, "Lizenzen", "licences"), Q: clipQuery(c.QueryParam("q"))}
	for rows.Next() {
		var r licenceRow
		var key, token string
		var expires time.Time
		var lastSeen, revoked *time.Time
		var noInvoice bool
		if err := rows.Scan(&r.ID, &r.SubID, &r.Company, &r.OrgName, &r.Kind, &key,
			&expires, &lastSeen, &revoked, &token, &r.Note, &noInvoice); err != nil {
			return err
		}
		r.KeyShort = maskKey(key)
		r.Expires = day(expires)
		r.Expired = expires.Before(time.Now())
		r.Revoked = revoked != nil
		r.Deletable = r.Revoked && noInvoice
		// "Nie gesehen" is NOT "unused". The instance only reports in when the key is
		// close to expiry and auto-renewal is on — saying "unused" would be a claim we
		// cannot support and the customer cannot disprove.
		if lastSeen != nil {
			r.LastSeen = day(*lastSeen)
		} else {
			r.LastSeen = "—"
		}
		if st, through, err := lexware.LicenceStatus(c.Request().Context(), h.db, token); err == nil {
			r.Status, r.PaidThrough = string(st), dayOrEmpty(through)
		}
		if d.Q == "" || matches(d.Q, r.Company, r.OrgName) || keyPrefixMatches(d.Q, key) {
			d.Licences = append(d.Licences, r)
		}
	}
	return c.Render(http.StatusOK, "licences.html", d)
}

// ── Abo-Detail ───────────────────────────────────────────────────────────────

type subDetail struct {
	page
	Sub       subRow
	Invoices  []invoiceRow
	Licences  []licenceRow
	SeatsLeft int

	// Was „Abo löschen" mitlöscht — nur gefüllt, wenn Sub.Deletable.
	DeleteFacts subDeleteFacts

	// PrimaryLicence ist der Schlüssel, den „Schlüssel erneut schicken" in der
	// Aktionsleiste meint: der jüngste nicht gesperrte — aber nur, wenn alle nicht
	// gesperrten Schlüssel zu EINER Organisation gehören. Bei einem MSP mit mehreren
	// Endkunden wäre „der" Schlüssel geraten; dann bleibt nur die Liste.
	PrimaryLicence string

	// Was die naechste Rechnung sagen wird — in Euro, nicht in Prozent. Wer den
	// Rabatt-Knopf drueckt, will „2.392 € statt 2.990 €" lesen, nicht „20 %" und
	// dann selbst rechnen muessen.
	NextNet  string
	NextList string

	// NextGross ist der Betrag, den der Kunde überweist — und damit der, über den der
	// Mensch am Freigabeknopf tatsächlich entscheidet. Unter § 19 UStG identisch mit
	// NextNet; ab der Regelbesteuerung weichen sie ab, und dann wäre eine Nettozahl im
	// Bestätigungsdialog einer UNUMKEHRBAREN Aktion schlicht die falsche Information.
	//
	// NextTaxNote nennt den Grund, wenn keine Umsatzsteuer anfällt (Reverse Charge,
	// Drittland, § 19). Leer, wenn Steuer ausgewiesen wird — dann sagt die Differenz
	// zwischen Netto und Brutto schon alles.
	NextGross   string
	NextTaxNote string

	// Rechnungsadresse — nur fuer die Umwandlung einer Freilizenz. Die hat oft gar
	// keine, weil bei „gratis" nie jemand danach gefragt hat.
	ContactName string
	VATID       string
	Street      string
	Zip         string
	City        string
	CountryCode string
}

func (h *Handler) Subscription(c echo.Context) error {
	return h.renderSubscription(c, "")
}

// renderSubscription baut die Abo-Seite. flash ersetzt die Meldung aus ?flash= —
// für Meldungen, die nie in einer URL stehen dürfen (der einmalige Portal-Link).
func (h *Handler) renderSubscription(c echo.Context, flash string) error {
	ctx := c.Request().Context()
	id := c.Param("id")

	subs, err := h.loadSubs(c)
	if err != nil {
		return err
	}
	d := subDetail{page: h.chrome(c, "Abo", "subs")}
	if flash != "" {
		d.Flash = flash
	}
	found := false
	for _, s := range subs {
		if s.ID == id {
			d.Sub, found = s, true
			break
		}
	}
	if !found {
		return c.String(http.StatusNotFound, "Abo nicht gefunden")
	}
	d.Title = d.Sub.Company

	// Plan/Interval stecken in subRow nur noch als "pro/year" — hier wieder auftrennen,
	// statt sie ein zweites Mal aus der DB zu holen: eine zweite Query waere eine zweite
	// Wahrheit.
	// Eine zweite, winzige Query statt loadSubs aufzublaehen: die Adresse braucht genau
	// EINE Seite, und die Uebersicht laedt sie sonst fuer jede Zeile mit.
	_ = h.db.QueryRow(ctx, `
		SELECT COALESCE(contact_name,''), COALESCE(vat_id,''), COALESCE(street,''),
		       COALESCE(zip,''), COALESCE(city,''), COALESCE(country_code,'DE')
		  FROM billing_quote_requests WHERE id = $1`, id).
		Scan(&d.ContactName, &d.VATID, &d.Street, &d.Zip, &d.City, &d.CountryCode)

	if product, interval, ok := strings.Cut(d.Sub.Plan, "/"); ok {
		if p, err := lexware.PlanFor(product, interval); err == nil {
			if ch, err := p.Charge(d.Sub.Quantity, d.Sub.Discount); err == nil {
				d.NextNet, d.NextList = eur(ch.NetCents), eur(ch.ListCents)

				// Aus DERSELBEN Funktion, die auch die Rechnung baut. Eine hier
				// nachgebaute Berechnung wäre genau der Weg, auf dem Panel und Beleg
				// auseinanderlaufen — und der Fehler fiele erst auf, wenn ein Kunde
				// einen anderen Betrag überweist als den bestätigten.
				//
				// vatVerified=false: Die Vorschau darf keinen Nachweis behaupten, den
				// es noch nicht gibt. Für einen EU-Auslandskunden schlägt die Einordnung
				// deshalb fehl — und genau das soll das Panel zeigen, statt eine Zahl zu
				// nennen, die so nie zustande käme.
				// Ohne Lexware (nicht konfiguriert, Tests) gibt es keine Steuer-
				// einordnung — dann nennt die Seite den Nettobetrag, statt mit einem
				// nil-Zeiger abzustürzen wie bisher als einzige Seite des Panels.
				if h.billing == nil {
					d.NextGross = d.NextNet
					d.NextTaxNote = "Lexware ist nicht konfiguriert — Betrag ohne Steuereinordnung."
				} else if amounts, taxErr := h.billing.InvoiceAmountsFor(ch.NetCents, d.CountryCode, false); taxErr != nil {
					d.NextGross = d.NextNet
					d.NextTaxNote = "Steuerliche Einordnung nicht möglich: " + taxErr.Error()
				} else {
					d.NextGross = eur(amounts.GrossCents)
					if amounts.TaxCents == 0 {
						d.NextTaxNote = "ohne Umsatzsteuer (" + amounts.TaxType + ")"
					}
				}
			}
		}
	}

	rows, err := h.db.Query(ctx, `
		SELECT lexware_invoice_id, period_start, period_end, net_amount_cents, status,
		       paid_at, created_at, reminded_at
		  FROM billing_invoices
		 WHERE subscription_id = $1
		 ORDER BY period_start DESC`, id)
	if err != nil {
		return err
	}
	for rows.Next() {
		var r invoiceRow
		var from, to, created time.Time
		var cents int64
		var status string
		var paid, reminded *time.Time
		if err := rows.Scan(&r.LexwareID, &from, &to, &cents, &status, &paid, &created, &reminded); err != nil {
			continue
		}
		r.Period, r.Amount = day(from)+" – "+day(to), eur(cents)
		r.Paid, r.PaidOn = status == "paid", dayp(paid)
		r.Voided = status == "voided"
		r.Unclear = status == "payment_unclear"
		r.Reminded = dayp(reminded)
		r.Overdue = !r.Paid && !r.Voided && time.Since(created) > 14*24*time.Hour
		d.Invoices = append(d.Invoices, r)
	}
	rows.Close()

	if st, err := h.seats.State(ctx, id); err == nil {
		d.SeatsLeft = st.Free
		ids, err := h.licenceIDs(ctx, id)
		if err != nil {
			return err
		}
		liveOrgs := map[string]bool{}
		for _, l := range st.Licences {
			r := licenceRow{
				ID: ids[l.RenewalToken], OrgName: l.OrgName, Kind: l.Kind, Note: l.Note,
				KeyShort: maskKey(l.Key), Revoked: l.Revoked, Status: string(l.Status),
				Expires: day(l.ExpiresAt), Expired: l.ExpiresAt.Before(time.Now()),
				LastSeen: dayp(l.LastSeen), PaidThrough: dayOrEmpty(l.PaidThrough),
				Deletable: l.Revoked && !d.Sub.Invoiced && !d.Sub.Busy,
			}
			d.Licences = append(d.Licences, r)
			if !l.Revoked {
				liveOrgs[l.OrgName] = true
				if d.PrimaryLicence == "" { // st.Licences ist neueste zuerst
					d.PrimaryLicence = r.ID
				}
			}
		}
		if len(liveOrgs) != 1 {
			d.PrimaryLicence = ""
		}
	}
	if d.Sub.Deletable {
		if d.DeleteFacts, err = (customerStore{db: h.db}).subDeleteFacts(ctx, id); err != nil {
			return err
		}
	}
	return c.Render(http.StatusOK, "subscription.html", d)
}

// ── Aktionen ─────────────────────────────────────────────────────────────────

func (h *Handler) CancelSubscription(c echo.Context) error {
	id := c.Param("id")
	if err := lexware.Cancel(c.Request().Context(), h.db, id); err != nil {
		return redirect(c, id, "Konnte nicht kündigen: "+err.Error())
	}
	log.Warn().Str("subscription_id", id).Str("by", requestEmail(c)).
		Msg("billing admin: subscription cancelled")
	return redirect(c, id, "Gekündigt. Keine weiteren Rechnungen, und die Schlüssel werden nicht mehr verlängert. "+
		"Der vorhandene Schlüssel läuft bis zu seinem Ablaufdatum weiter.")
}

func (h *Handler) IssueSeat(c echo.Context) error {
	id := c.Param("id")
	lic, err := h.seats.Issue(c.Request().Context(), id,
		strings.TrimSpace(c.FormValue("org_name")), strings.TrimSpace(c.FormValue("email")), requestEmail(c))
	switch {
	case err != nil && lic == nil:
		return redirect(c, id, seatErr(err))
	case err != nil:
		return redirect(c, id, "Schlüssel für „"+lic.OrgName+"“ ausgestellt, aber die Mail ist fehlgeschlagen. Er steht unten in der Liste.")
	}
	return redirect(c, id, "Schlüssel für „"+lic.OrgName+"“ ausgestellt und verschickt.")
}

// CreatePortalLink mints (or rotates) the customer's self-service link. The token is
// shown exactly ONCE, here — only its hash is stored, so a leaked database backup
// cannot hand anyone the portal. Rotating invalidates the old link.
func (h *Handler) CreatePortalLink(c echo.Context) error {
	id := c.Param("id")
	link, err := portal.NewPortalToken(c.Request().Context(), h.db, id, h.baseURL)
	if err != nil {
		return redirect(c, id, "Link konnte nicht erzeugt werden.")
	}
	log.Warn().Str("subscription_id", id).Str("by", requestEmail(c)).
		Msg("billing admin: portal link created/rotated — the old one is now invalid")
	// KEIN Redirect: Über ?flash= stünde der Link in der Adresszeile, im Verlauf, im
	// Referer und in den Cloudflare-/Proxy-Logs — genau dort, wo ein einmaliges
	// Geheimnis nicht hingehört. Die Seite wird als Antwort auf den POST gerendert,
	// no-store, damit auch kein Cache sie aufhebt. (Neu laden fragt der Browser nach
	// „erneut senden?" — das erzeugte einen weiteren Link, was hier nicht schadet.)
	c.Response().Header().Set("Cache-Control", "no-store")
	return h.renderSubscription(c, "Neuer Portal-Link (wird NUR JETZT angezeigt, danach nie wieder): "+link)
}

// RevokeLicence stops renewals for one key. It is not a kill switch and the UI says
// so: the signed key stays valid until it expires. Sperren wirkt über die
// Verlängerung: Eine Pro-Instanz fragt kurz vor Ablauf ihres Schlüssels mit dem
// Lizenz-Token bei api.norvikops.de nach (license/autorefresh.go) und bekommt für
// einen gesperrten Schlüssel ein 404 — also keinen neuen.
func (h *Handler) RevokeLicence(c echo.Context) error {
	id := c.Param("id")
	ctx := c.Request().Context()
	token, err := h.licenceToken(ctx, id, c.FormValue("licence"))
	if err != nil {
		return redirect(c, id, "Konnte nicht sperren: Schlüssel gehört nicht zu diesem Abo.")
	}
	if err := h.seats.Revoke(ctx, token, requestEmail(c)); err != nil {
		return redirect(c, id, "Konnte nicht sperren: "+err.Error())
	}
	return redirect(c, id, revokedMsg+h.cancelHint(c, id))
}

// RevokeAll sperrt jeden noch nicht gesperrten Schlüssel des Abos — die Aktion
// „Sperren" oben auf der Abo-Seite und im Zeilenmenü. Der Bestätigungsdialog nennt
// die Anzahl, damit bei einem MSP niemand aus Versehen alle Endkunden sperrt.
func (h *Handler) RevokeAll(c echo.Context) error {
	id := c.Param("id")
	if !isUUID(id) {
		return c.String(http.StatusNotFound, "Abo nicht gefunden")
	}
	ctx := c.Request().Context()
	rows, err := h.db.Query(ctx, `
		SELECT renewal_token::text FROM billing_licenses
		 WHERE subscription_id = $1::uuid AND revoked_at IS NULL`, id)
	if err != nil {
		log.Error().Err(err).Str("subscription_id", id).Msg("billing admin: revoke-all lookup failed")
		return redirect(c, id, "Konnte nicht sperren — siehe Log.")
	}
	var tokens []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			rows.Close()
			log.Error().Err(err).Str("subscription_id", id).Msg("billing admin: revoke-all scan failed")
			return redirect(c, id, "Konnte nicht sperren — siehe Log. Es wurde nichts gesperrt.")
		}
		tokens = append(tokens, t)
	}
	rows.Close()
	// Ein Abbruch mitten in der Liste hieße: nur ein Teil gesperrt, und die Meldung
	// behauptete trotzdem „alle". Dann lieber gar nichts tun und es sagen.
	if err := rows.Err(); err != nil {
		log.Error().Err(err).Str("subscription_id", id).Msg("billing admin: revoke-all lookup failed")
		return redirect(c, id, "Konnte nicht sperren — siehe Log. Es wurde nichts gesperrt.")
	}
	if len(tokens) == 0 {
		return redirect(c, id, "Es gibt keinen Schlüssel mehr, der sich sperren ließe.")
	}
	done := 0
	for _, t := range tokens {
		if err := h.seats.Revoke(ctx, t, requestEmail(c)); err != nil {
			log.Error().Err(err).Str("subscription_id", id).Msg("billing admin: revoke failed")
			continue
		}
		done++
	}
	if done < len(tokens) {
		return redirect(c, id, fmt.Sprintf("Nur %d von %d Schlüsseln gesperrt — siehe Log.", done, len(tokens)))
	}
	return redirect(c, id, fmt.Sprintf("%d Schlüssel gesperrt. ", done)+revokedMsg+h.cancelHint(c, id))
}

const revokedMsg = "Gesperrt: Fragt die Instanz kurz vor Ablauf nach dem nächsten Schlüssel, " +
	"bekommt sie keinen mehr. Der vorhandene Schlüssel läuft bis zu seinem Ablaufdatum weiter."

// cancelHint ist die Rückfrage nach dem Sperren. Sperren beendet NICHT das Abo: Ohne
// Kündigung geht zum nächsten Termin trotzdem eine Rechnung raus — für einen
// Schlüssel, der nicht mehr verlängert wird.
func (h *Handler) cancelHint(c echo.Context, subID string) string {
	var next, cancelled *time.Time
	var isFree bool
	if err := h.db.QueryRow(c.Request().Context(), `
		SELECT next_invoice_at, cancelled_at, is_free
		  FROM billing_quote_requests WHERE id = $1::uuid`, subID).
		Scan(&next, &cancelled, &isFree); err != nil || cancelled != nil || isFree {
		return ""
	}
	if next == nil {
		return " Das Abo läuft weiter. Auch kündigen? Dann oben „Kündigen“."
	}
	return " Abo auch kündigen? Sonst kommt am " + day(*next) + " eine neue Rechnung."
}

// licenceIDs ordnet den Renewal-Tokens eines Abos ihre Zeilen-IDs zu. Die Seite
// trägt nur die ID; der Token bleibt auf dem Server (siehe licenceRow).
func (h *Handler) licenceIDs(ctx context.Context, subID string) (map[string]string, error) {
	rows, err := h.db.Query(ctx, `
		SELECT renewal_token::text, id::text FROM billing_licenses WHERE subscription_id = $1::uuid`, subID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var tok, lid string
		if err := rows.Scan(&tok, &lid); err != nil {
			return nil, err
		}
		out[tok] = lid
	}
	return out, rows.Err()
}

// licenceToken schlägt den Token zu einer Zeilen-ID nach — nur innerhalb des Abos,
// auf dessen Seite geklickt wurde. Eine ID aus einem anderen Abo ergibt einen Fehler,
// keinen Treffer.
func (h *Handler) licenceToken(ctx context.Context, subID, licenceID string) (string, error) {
	if !isUUID(subID) || !isUUID(licenceID) {
		return "", fmt.Errorf("ungültige ID")
	}
	var tok string
	err := h.db.QueryRow(ctx, `
		SELECT renewal_token::text FROM billing_licenses
		 WHERE id = $1::uuid AND subscription_id = $2::uuid`, licenceID, subID).Scan(&tok)
	return tok, err
}

// RevealKey liefert den vollen Schlüssel einer Lizenz — nur auf Klick („Kopieren"),
// nur per POST mit CSRF-Token, nie im HTML. no-store, damit er in keinem Cache
// liegen bleibt. Geloggt wird, WER ihn abgerufen hat, nie der Schlüssel selbst.
func (h *Handler) RevealKey(c echo.Context) error {
	lid := c.Param("id")
	if !isUUID(lid) {
		return c.String(http.StatusNotFound, "nicht gefunden")
	}
	var key string
	if err := h.db.QueryRow(c.Request().Context(),
		`SELECT license_key FROM billing_licenses WHERE id = $1::uuid`, lid).Scan(&key); err != nil || key == "" {
		return c.String(http.StatusNotFound, "nicht gefunden")
	}
	log.Info().Str("licence_id", lid).Str("by", requestEmail(c)).Msg("billing admin: licence key revealed for copying")
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.String(http.StatusOK, key)
}

// isUUID prüft nur die Form — damit eine kaputte ID ein 404 wird und kein
// Postgres-Fehler im Log.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
				return false
			}
		}
	}
	return true
}

func redirect(c echo.Context, id, flash string) error {
	return c.Redirect(http.StatusSeeOther, "/subscriptions/"+id+"?flash="+urlq(flash))
}

func seatErr(err error) string {
	switch err {
	case lexware.ErrNoSeatsLeft:
		return "Alle Plätze sind vergeben. Für einen weiteren muss der Kunde aufstocken."
	case lexware.ErrOrgNameRequired:
		return "Bitte den Namen der Organisation angeben — er wird in den Schlüssel signiert."
	case lexware.ErrCancelled:
		return "Das Abo ist gekündigt. Kein neuer Schlüssel."
	case lexware.ErrNoSuchSubscription:
		return "Abo nicht gefunden oder noch nicht bezahlt."
	default:
		log.Error().Err(err).Msg("billing admin: seat issue failed")
		return "Das hat nicht geklappt — siehe Log."
	}
}

// matches is the search. Case-insensitive substring across the fields a human would
// actually type: a company name, an e-mail, an invoice number, a licence key.
func matches(q string, fields ...string) bool {
	q = strings.ToLower(q)
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
}

func csrfOf(c echo.Context) string {
	v, _ := c.Get("csrf").(string)
	return v
}

// ── Abgleich mit Lexware ─────────────────────────────────────────────────────

type lexwareData struct {
	page
	Drifts []lexware.Drift
	Severe int
	Err    string
}

// LexwareCheck asks Lexware what it thinks and shows where the two disagree.
//
// Vakt LISTENS for payments. It does not hear a storno — cancelling an invoice in
// Lexware raises no payment event. So an invoice we booked as paid, for which a
// licence key was already signed and mailed, can quietly become void and nothing in
// our database would notice. That is not fixable by listening harder; it needs asking.
func (h *Handler) LexwareCheck(c echo.Context) error {
	d := lexwareData{page: h.chrome(c, "Abgleich mit Lexware", "lexware")}
	if h.billing == nil {
		d.Err = "Lexware ist auf dieser Instanz nicht konfiguriert."
		return c.Render(http.StatusOK, "lexware.html", d)
	}
	drifts, err := h.billing.Reconcile(c.Request().Context())
	if err != nil {
		// Never the raw error: it can carry the API key in a URL or internal paths.
		log.Error().Err(err).Msg("billing admin: Lexware reconciliation failed")
		d.Err = "Lexware antwortet nicht. Siehe Log."
		return c.Render(http.StatusOK, "lexware.html", d)
	}
	d.Drifts = drifts
	for _, x := range drifts {
		if x.Severe {
			d.Severe++
		}
	}
	return c.Render(http.StatusOK, "lexware.html", d)
}

// AssignReissuedInvoice ordnet eine in Lexware neu gestellte Rechnung (Storno mit
// Neuausstellung) dem Abo der stornierten zu. Die Prüfungen stehen in
// lexware.AssignReissuedInvoice; hier nur Eingabe und Rückmeldung.
func (h *Handler) AssignReissuedInvoice(c echo.Context) error {
	if h.billing == nil {
		return c.Redirect(http.StatusSeeOther, "/lexware?flash="+urlq("Lexware ist auf dieser Instanz nicht konfiguriert."))
	}
	voided := strings.TrimSpace(c.FormValue("voided"))
	number := strings.TrimSpace(c.FormValue("number"))
	msg, err := h.billing.AssignReissuedInvoice(c.Request().Context(), voided, number, requestEmail(c))
	if err != nil {
		// Die Meldungen aus AssignReissuedInvoice sind für Menschen geschrieben und tragen
		// keine internen Fehlertexte (die gehen ins Log).
		msg = "Nicht zugeordnet: " + err.Error() + "."
	}
	return c.Redirect(http.StatusSeeOther, "/lexware?flash="+urlq(msg))
}

// ── Freigeben ────────────────────────────────────────────────────────────────

// ApproveSubscription turns a request into a finalised invoice + provisional key, from the
// panel.
//
// I originally left this out on purpose: "a second way to mint a finalised invoice
// under your tax number is attack surface without a benefit". That was before
// Cloudflare Access. The e-mail link is now the WEAKER path — a mail can be forwarded,
// a mailbox can be taken over — while this panel sits behind edge authentication plus
// its own JWT check, with exactly one address allowed. The reasoning changed because
// the facts did.
//
// Both paths call the SAME ApproveRequest. Two implementations would drift, and the way
// they would drift is that one forgets the licence row — after which the customer holds
// a key that can never auto-renew, and nothing can fix it retroactively.
func (h *Handler) ApproveSubscription(c echo.Context) error {
	id := c.Param("id")
	if h.billing == nil {
		return redirect(c, id, "Billing ist auf dieser Instanz nicht konfiguriert.")
	}
	// Optional: ein im Panel von Hand gewaehlter Lexware-Kontakt. Leer = Auto
	// (suchen-oder-anlegen per E-Mail) — das heutige Verhalten bleibt der Default.
	contactID := strings.TrimSpace(c.FormValue("contact_id"))
	res := h.billing.ApproveRequest(c.Request().Context(), id, requestEmail(c), contactID)
	log.Warn().Str("subscription_id", id).Str("by", requestEmail(c)).Bool("ok", res.OK).
		Bool("contact_picked", contactID != "").
		Msg("billing admin: invoice approved from the panel")
	return redirect(c, id, res.Message)
}

// SearchContacts liefert dem Freigabe-Formular eine JSON-Trefferliste bestehender
// Lexware-Kontakte, damit der Mensch die Rechnung an einen VORHER gepflegten Lead
// buchen kann, statt einen zweiten anzulegen. GET hinter Cloudflare Access — kein
// CSRF noetig, weil nichts veraendert wird.
//
// Unter drei Zeichen (oder ohne Lexware) kommt eine leere Liste zurueck, kein Fehler:
// die Suche ist ein Hilfsmittel, das nie den Freigabe-Weg blockieren darf.
func (h *Handler) SearchContacts(c echo.Context) error {
	if h.billing == nil {
		return c.JSON(http.StatusOK, []lexware.ContactSummary{})
	}
	results, err := h.billing.SearchContacts(c.Request().Context(), c.QueryParam("q"))
	if err != nil {
		// Nie der rohe Fehler: er kann den API-Key in einer URL oder interne Pfade tragen.
		log.Error().Err(err).Msg("billing admin: Lexware-Kontaktsuche fehlgeschlagen")
		return c.JSON(http.StatusBadGateway, map[string]string{"error": "Lexware antwortet nicht."})
	}
	if results == nil {
		results = []lexware.ContactSummary{}
	}
	return c.JSON(http.StatusOK, results)
}

// ── Abo von Hand anlegen ─────────────────────────────────────────────────────

type newSubData struct {
	page
	Err string

	// Customer ist gesetzt, wenn das Abo von der Kundenseite aus angelegt wird
	// („Neues Abo" am Lead): Das Formular ist mit seinen Daten vorbefüllt, und das
	// neue Abo hängt danach an genau diesem Kunden.
	Customer *customerRow
}

func (h *Handler) NewSubscriptionForm(c echo.Context) error {
	d := newSubData{page: h.chrome(c, "Neues Abo", "subs")}
	if id := c.QueryParam("customer"); id != "" {
		cust, err := (customerStore{db: h.db}).get(c.Request().Context(), id)
		if errors.Is(err, errCustomerNotFound) {
			return c.String(http.StatusNotFound, "Kunde nicht gefunden")
		}
		if err != nil {
			return err
		}
		d.Customer = &cust
	}
	return c.Render(http.StatusOK, "new.html", d)
}

// CreateSubscription records a customer who phoned instead of using the form.
//
// Without it, such a sale can only be raised directly in Lexware — and then Vakt does
// not know it exists. No renewal, no key, and it turns up in the reconciliation as
// "nur in Lexware" while every number in this panel is quietly wrong.
func (h *Handler) CreateSubscription(c echo.Context) error {
	if h.billing == nil {
		return c.Redirect(http.StatusSeeOther, "/new?flash="+urlq("Billing ist nicht konfiguriert."))
	}
	qty, _ := strconv.Atoi(c.FormValue("quantity"))
	discount, _ := strconv.Atoi(c.FormValue("discount_percent"))
	id, err := h.billing.CreateSubscription(c.Request().Context(), lexware.NewSubscription{
		CompanyName:     c.FormValue("company_name"),
		ContactName:     c.FormValue("contact_name"),
		Email:           c.FormValue("email"),
		VATID:           c.FormValue("vat_id"),
		Street:          c.FormValue("street"),
		Zip:             c.FormValue("zip"),
		City:            c.FormValue("city"),
		CountryCode:     c.FormValue("country_code"),
		Product:         "pro",
		Interval:        c.FormValue("interval"),
		Quantity:        qty,
		DiscountPercent: discount,
		IsFree:          c.FormValue("is_free") == "on",
		Notes:           c.FormValue("notes"),
	}, requestEmail(c))
	customerID := c.FormValue("customer_id")
	if err != nil {
		back := "/new?flash=" + urlq(err.Error())
		if isUUID(customerID) {
			back += "&customer=" + customerID
		}
		return c.Redirect(http.StatusSeeOther, back)
	}
	if customerID != "" {
		// Das Abo steht schon. Scheitert nur das Anhängen, ordnet die Kundenliste es
		// beim nächsten Öffnen per Mail-Regel zu — kein Grund, den Menschen aufzuhalten.
		if err := (customerStore{db: h.db}).attachSubscription(c.Request().Context(), id, customerID); err != nil {
			log.Error().Err(err).Str("subscription_id", id).Str("customer_id", customerID).
				Msg("billing admin: attaching new subscription to customer failed")
		}
	}
	return redirect(c, id,
		"Abo angelegt. Es steht auf „angefragt“ — es ist noch KEINE Rechnung erstellt. "+
			"Mit „Freigeben“ geht die finalisierte Rechnung samt vorläufigem Schlüssel raus.")
}

// SetDiscount grants or changes a customer's permanent rebate.
//
// It applies to every invoice that is raised FROM NOW ON — the first one, if the
// subscription is still „angefragt", and every renewal after that. It deliberately
// does NOT touch invoices that already exist: a finalised Lexware invoice cannot be
// changed through the API, and rewriting our copy of it would make our books disagree
// with the customer's. Correcting an invoice that is already out is a storno in
// Lexware, by hand, on purpose.
func (h *Handler) SetDiscount(c echo.Context) error {
	id := c.Param("id")
	if h.billing == nil {
		return redirect(c, id, "nicht konfiguriert")
	}
	pct, err := strconv.Atoi(strings.TrimSpace(c.FormValue("discount_percent")))
	if err != nil {
		return redirect(c, id, "Rabatt muss eine ganze Zahl sein (0–90).")
	}
	msg, err := h.billing.SetDiscount(c.Request().Context(), id, pct, requestEmail(c))
	if err != nil {
		return redirect(c, id, err.Error())
	}
	return redirect(c, id, msg)
}

// ConvertToPaid turns a free licence into a paying subscription.
//
// Deliberately its own action rather than a checkbox on the discount form: it creates a
// Lexware contact and may create a finalised invoice. That is not the kind of thing that
// should be one stray click away from „Rabatt speichern".
func (h *Handler) ConvertToPaid(c echo.Context) error {
	id := c.Param("id")
	if h.billing == nil {
		return redirect(c, id, "nicht konfiguriert")
	}
	discount, _ := strconv.Atoi(c.FormValue("discount_percent"))
	msg, err := h.billing.ConvertToPaid(c.Request().Context(), id, lexware.ConvertInput{
		ContactName:     c.FormValue("contact_name"),
		VATID:           c.FormValue("vat_id"),
		Street:          c.FormValue("street"),
		Zip:             c.FormValue("zip"),
		City:            c.FormValue("city"),
		CountryCode:     c.FormValue("country_code"),
		DiscountPercent: discount,
		InvoiceNow:      c.FormValue("invoice_now") == "on",
	}, requestEmail(c))
	if err != nil {
		return redirect(c, id, err.Error())
	}
	return redirect(c, id, msg)
}

// ── Notizen, Erinnerung, Schlüssel erneut ────────────────────────────────────

func (h *Handler) SaveNotes(c echo.Context) error {
	id := c.Param("id")
	if h.billing == nil {
		return redirect(c, id, "nicht konfiguriert")
	}
	if err := h.billing.SetNotes(c.Request().Context(), id, c.FormValue("notes")); err != nil {
		return redirect(c, id, "Notiz konnte nicht gespeichert werden.")
	}
	return redirect(c, id, "Notiz gespeichert.")
}

func (h *Handler) SendReminder(c echo.Context) error {
	invoiceID := c.Param("id")
	sub := c.FormValue("sub")
	if h.billing == nil {
		return c.Redirect(http.StatusSeeOther, "/invoices")
	}
	if err := h.billing.SendReminder(c.Request().Context(), invoiceID, requestEmail(c)); err != nil {
		return redirect(c, sub, "Erinnerung nicht verschickt: "+err.Error())
	}
	return redirect(c, sub, "Zahlungserinnerung verschickt.")
}

// RecheckPayment gibt eine Rechnung mit unklarer Zahlung (payment_unclear) zur
// erneuten Prüfung frei — nachdem die Buchung in Lexware korrigiert wurde.
func (h *Handler) RecheckPayment(c echo.Context) error {
	sub := c.FormValue("sub")
	if h.billing == nil {
		return redirect(c, sub, "nicht konfiguriert")
	}
	msg, err := h.billing.RecheckPayment(c.Request().Context(), c.Param("id"), requestEmail(c))
	if err != nil {
		return redirect(c, sub, "Nicht erneut geprüft: "+err.Error())
	}
	return redirect(c, sub, msg)
}

// ResendKey mails an EXISTING key again — the customer deleted the mail. Nothing is
// signed anew: the same key, so a re-send can never quietly change what they hold.
func (h *Handler) ResendKey(c echo.Context) error {
	id := c.Param("id")
	if h.billing == nil {
		return redirect(c, id, "nicht konfiguriert")
	}
	token, err := h.licenceToken(c.Request().Context(), id, c.FormValue("licence"))
	if err != nil {
		return redirect(c, id, "Konnte nicht verschickt werden: Schlüssel gehört nicht zu diesem Abo.")
	}
	if err := h.billing.ResendKey(c.Request().Context(), token,
		strings.TrimSpace(c.FormValue("email")), requestEmail(c)); err != nil {
		return redirect(c, id, "Konnte nicht verschickt werden: "+err.Error())
	}
	return redirect(c, id, "Schlüssel erneut verschickt — derselbe wie zuvor, es wurde nichts neu ausgestellt.")
}

// InvoicePDF streams the invoice straight from Lexware, so looking at a bill does not
// mean opening a second application.
func (h *Handler) InvoicePDF(c echo.Context) error {
	if h.billing == nil {
		return c.String(http.StatusServiceUnavailable, "nicht konfiguriert")
	}
	pdf, err := h.billing.InvoicePDF(c.Request().Context(), c.Param("id"))
	if err != nil {
		log.Error().Err(err).Msg("billing admin: invoice pdf")
		return c.String(http.StatusBadGateway, "Lexware liefert das PDF nicht.")
	}
	c.Response().Header().Set("Content-Disposition", `inline; filename="Rechnung.pdf"`)
	return c.Blob(http.StatusOK, "application/pdf", pdf)
}

// Suche nach Schlüssel: nur über den ANFANG, höchstens keyPrefixMax Zeichen.
//
// Die Suche ist ein GET — was man eintippt, steht in der Adresszeile, im Verlauf und
// in den Cloudflare-Logs. Den ganzen Schlüssel dort zu suchen hieße, ihn genau dort
// abzulegen, wo die gekürzte Anzeige ihn fernhalten soll. Der Anfang (so, wie die
// Liste ihn zeigt) reicht, um die Zeile zu finden; er allein ist kein Schlüssel.
const (
	keyPrefixMax = 24 // mehr als die angezeigten 12 Zeichen, weit weniger als ein Schlüssel
	queryMax     = 60 // = maxlength des Suchfelds; schneidet einen eingefügten Schlüssel ab
)

func keyPrefixMatches(q, key string) bool {
	return len(q) <= keyPrefixMax && strings.HasPrefix(strings.ToLower(key), strings.ToLower(q))
}

// clipQuery kürzt die Suche auf queryMax Zeichen, bevor sie zurück ins Suchfeld
// geschrieben wird — ein trotzdem eingefügter Schlüssel steht so nie vollständig im HTML.
func clipQuery(q string) string {
	q = strings.TrimSpace(q)
	if r := []rune(q); len(r) > queryMax {
		q = string(r[:queryMax])
	}
	return q
}
