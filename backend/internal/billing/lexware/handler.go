// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/billing/licensing"
	"github.com/matharnica/vakt/internal/billing/mailtext"
	"github.com/matharnica/vakt/internal/license"
	shareddb "github.com/matharnica/vakt/internal/shared/db"
	"github.com/matharnica/vakt/internal/shared/logsafe"
)

// Handler serves the direct-sale flow: quote request -> human approval ->
// invoice -> payment -> license.
type Handler struct {
	db       *pgxpool.Pool
	client   *Client
	issuer   *licensing.Issuer
	smtp     licensing.SMTPConfig
	baseURL  string // public URL of this billing API, for the approval link
	notifyTo string // where the "new request, approve?" mail goes

	// portalLink mints the MSP self-service link. Injected rather than imported:
	// the portal package imports THIS one for Seats, so importing it back would be
	// a cycle.
	portalLink func(context.Context, string) (string, error)

	// vies prüft USt-IdNrn. von EU-Auslandskunden. Nil = keine Prüfung möglich; ein
	// EU-Auslandsverkauf wird dann abgelehnt statt ungeprüft durchgelassen.
	vies *VIESClient
}

// InvoiceAmountsFor reicht die Betragsberechnung an das Billing-Panel durch.
//
// Das Panel muss dieselbe Zahl zeigen, die auf der Rechnung stehen wird — und zwar aus
// derselben Quelle, nicht aus einer nachgebauten zweiten Rechnung. Es geht hier um einen
// Bestätigungsdialog vor einer UNUMKEHRBAREN Aktion: Wer dort eine andere Zahl liest als
// die, die der Kunde überwiesen bekommt, entscheidet über etwas anderes, als er glaubt.
func (h *Handler) InvoiceAmountsFor(netCents int64, countryCode string, vatIDVerified bool) (InvoiceAmounts, error) {
	return h.client.InvoiceAmountsFor(netCents, countryCode, vatIDVerified)
}

// SearchContacts reicht die Kontaktsuche an das Billing-Panel durch — derselbe Weg,
// den auch InvoiceAmountsFor/Reconcile nehmen (der Client ist unexportiert, das Panel
// spricht nur mit dem Handler).
func (h *Handler) SearchContacts(ctx context.Context, query string) ([]ContactSummary, error) {
	return h.client.SearchContacts(ctx, query)
}

// WithVIES hängt die USt-IdNr.-Prüfung ein.
//
// Getrennt vom Konstruktor, weil sie nur für den Auslandsverkauf gebraucht wird: Eine
// Instanz, die ausschließlich im Inland verkauft, funktioniert ohne sie vollständig.
func (h *Handler) WithVIES(v *VIESClient) *Handler {
	h.vies = v
	return h
}

// WithPortalLink wires the MSP portal link generator.
func (h *Handler) WithPortalLink(f func(context.Context, string) (string, error)) *Handler {
	h.portalLink = f
	return h
}

func NewHandler(db *pgxpool.Pool, c *Client, iss *licensing.Issuer, smtpCfg licensing.SMTPConfig, baseURL, notifyTo string) *Handler {
	// Die Signatur der Kunden-Mails kommt aus dem Panel (billing_mail_texts), mit
	// Rückfall auf den Standard aus dem Code. Hier statt in cmd/billing, weil hier
	// Datenbank und Issuer zusammenkommen; derselbe Issuer geht auch an NewSeats.
	if iss != nil && db != nil {
		iss.SetSignatureSource(mailtext.NewStore(db))
	}
	return &Handler{db: db, client: c, issuer: iss, smtp: smtpCfg, baseURL: strings.TrimRight(baseURL, "/"), notifyTo: notifyTo}
}

// ── 1. Public: request a quote ───────────────────────────────────────────────

// quoteValidate prüft die Pflichtfelder des Bestellformulars (Tags an quoteRequestInput).
var quoteValidate = validator.New()

type quoteRequestInput struct {
	CompanyName string `json:"company_name"`
	ContactName string `json:"contact_name"`
	Email       string `json:"email"`
	VATID       string `json:"vat_id"`
	// Anschrift: Pflicht. Eine Rechnung über 250 € braucht die vollständige Anschrift
	// des Empfängers (§ 14 Abs. 4 Nr. 1 UStG), sonst verliert der Kunde den
	// Vorsteuerabzug. Bis 2026-12 waren die drei Felder optional, und nur der Blick des
	// Verkäufers in die Mail schützte vor einer Rechnung ohne Adresse.
	Street      string `json:"street" validate:"required,max=160"`
	Zip         string `json:"zip" validate:"required,max=12"`
	City        string `json:"city" validate:"required,max=120"`
	CountryCode string `json:"country_code"`
	Note        string `json:"note"`
	Product     string `json:"product"`  // pro (managed, msp planned) — empty means pro
	Quantity    int    `json:"quantity"` // seats; an MSP buys more than one
	Interval    string `json:"interval"` // year | month
	Website     string `json:"website"`  // honeypot — humans never fill this
}

// RequestQuote accepts a quote request from the public pricing page.
//
// It deliberately does NOT create an invoice. A public endpoint that mints
// finalized invoices under our tax number would let anyone flood the books with
// junk — and an invoice, once finalized, cannot be un-finalized through the API.
// Instead we store the request and mail an approval link to the seller (it opens a
// confirmation page; only its POST approves, see Approve).
func (h *Handler) RequestQuote(c echo.Context) error {
	var in quoteRequestInput
	if err := c.Bind(&in); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid request"})
	}

	// Honeypot: bots fill every field they find. Answer 200 so they learn nothing.
	if strings.TrimSpace(in.Website) != "" {
		return c.JSON(http.StatusOK, map[string]bool{"ok": true})
	}

	in.CompanyName = strings.TrimSpace(in.CompanyName)
	in.Email = strings.TrimSpace(in.Email)
	if in.CompanyName == "" || in.Email == "" {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "company_name and email are required"})
	}
	in.Street = strings.TrimSpace(in.Street)
	in.Zip = strings.TrimSpace(in.Zip)
	in.City = strings.TrimSpace(in.City)
	if err := quoteValidate.Struct(in); err != nil {
		// Ein fester Code statt des Validator-Texts: Das Formular zeigt dazu eine
		// deutsche Meldung, und interne Feldpfade gehören nicht an den Client.
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "address_required"})
	}
	if _, err := mail.ParseAddress(in.Email); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid email"})
	}
	if len(in.CompanyName) > 200 || len(in.Note) > 2000 {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "field too long"})
	}
	if in.Interval != "month" {
		in.Interval = "year"
	}

	// Das Land entscheidet nach dem Wechsel zur Regelbesteuerung über die steuerliche
	// Behandlung des Belegs. Bis dahin ist es reine Stammdatenpflege: unter § 19 UStG
	// gibt es überhaupt keine Steuerlogik, deshalb ist ein falsches Land heute folgenlos
	// und morgen ein falscher Beleg.
	//
	// Der Fallback auf DE bleibt, damit ein direkter API-Aufruf ohne Land nicht scheitert —
	// er wird aber protokolliert. Genau dieses stille "DE" war der Fehler: Das Bestellformular
	// hatte bis 2026-07-18 kein Land-Feld, also lag JEDER darüber bestellende Kunde in
	// Lexware als deutscher Kunde, auch der aus Wien oder Zürich.
	in.CountryCode = strings.ToUpper(strings.TrimSpace(in.CountryCode))
	if in.CountryCode == "" {
		in.CountryCode = "DE"
		log.Warn().
			Str("email_redacted", logsafe.RedactEmail(in.Email)).
			Msg("billing: quote request without country_code, defaulting to DE")
	}
	if !isAlpha2(in.CountryCode) {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid country_code"})
	}

	// The approval token is only ever stored hashed. A leaked database backup
	// must not let anyone approve invoices.
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
	token := hex.EncodeToString(tokenBytes)
	sum := sha256.Sum256([]byte(token))

	// The form posts a product. Reject anything we do not sell right here, at the
	// public edge: an unknown value would sail through to Approve() and only fail
	// once a human had already clicked "freigeben", which is a rotten place to
	// discover it. Empty means "pro" — the form shipped before products existed.
	product := in.Product
	if product == "" {
		product = "pro"
	}
	if _, err := PlanFor(product, in.Interval); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "unknown product or interval"})
	}

	// Seats. Bounded on both sides: 0 or negative would invoice nothing, and an
	// absurd number typed into a public form would produce an absurd invoice under
	// our tax number. 500 sits far above every real MSP and far below "someone is
	// having fun with the form".
	quantity := in.Quantity
	if quantity < 1 {
		quantity = 1
	}
	if quantity > 500 {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "quantity out of range"})
	}

	ctx := c.Request().Context()
	var id string
	err := h.db.QueryRow(ctx, `
		INSERT INTO billing_quote_requests
			(company_name, contact_name, email, vat_id, street, zip, city, country_code, note,
			 product, quantity, interval, approval_token_hash)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		RETURNING id`,
		in.CompanyName, in.ContactName, in.Email, in.VATID, in.Street, in.Zip, in.City,
		in.CountryCode, in.Note, product, quantity, in.Interval, hex.EncodeToString(sum[:]),
	).Scan(&id)
	if err != nil {
		log.Error().Err(err).Msg("billing: persist quote request")
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}

	// Erst jetzt, nach dem Speichern: Die Anfrage wird ein Lead im Panel. Scheitert
	// das, bleibt die Anfrage trotzdem stehen (customer_link.go).
	h.attachLead(id)

	if err := h.notifySeller(id, token, in); err != nil {
		// The request is safely stored; a failed notification must not lose it.
		log.Error().Err(err).Str("request_id", id).Msg("billing: notify seller failed")
	}

	log.Info().
		Str("request_id", id).
		Str("email_redacted", logsafe.RedactEmail(in.Email)).
		Msg("billing: quote requested")

	return c.JSON(http.StatusOK, map[string]bool{"ok": true})
}

// verifyVATID prüft die USt-IdNr. eines EU-Auslandskunden und hält das Ergebnis fest.
//
// Rückgabe: (geprüft-und-gültig, Abbruchmeldung). Eine nicht leere Meldung heißt, dass
// die Freigabe NICHT weiterlaufen darf — sie wird dem Menschen angezeigt, der gerade
// geklickt hat, und nennt den Grund und den nächsten Schritt.
//
// Drei Fälle, drei Verhalten:
//
//	Inland / Drittland   Keine Prüfung nötig. VIES kennt nur EU-Mitgliedstaaten; für
//	                     einen CH-Kunden gibt es dort schlicht nichts abzufragen, und
//	                     Reverse Charge greift dort ohnehin nicht.
//	EU-Ausland, gültig   Weiter. Der Nachweis wird gespeichert.
//	EU-Ausland, sonst    ABBRUCH — auch bei "Dienst nicht erreichbar".
//
// Der letzte Fall ist der wichtige und bewusst hart: Ohne nachgewiesene
// Unternehmereigenschaft greift kein Reverse Charge, und die Umsatzsteuer, die wir dann
// nicht berechnet haben, schulden WIR. Ein Ausfall bei der EU-Kommission ist ärgerlich,
// aber die Alternative wäre, im Zweifel eine unumkehrbare Rechnung zu stellen und die
// Haftung zu übernehmen. Warten kostet nichts.
//
// Unter § 19 UStG ist all das folgenlos — es gibt nichts zu verlagern. Trotzdem wird
// geprüft und gespeichert: Der Nachweis kostet nichts und ist am Tag der Umstellung
// bereits vorhanden, statt rückwirkend nicht mehr erhebbar zu sein.
func (h *Handler) verifyVATID(ctx context.Context, subscriptionID, country, vatID string) (bool, string) {
	cc := strings.ToUpper(strings.TrimSpace(country))
	if cc == "" || cc == "DE" || !euCountries[cc] {
		return false, "" // kein EU-Auslandsfall — nichts zu prüfen, kein Abbruch
	}

	if strings.TrimSpace(vatID) == "" {
		return false, "ABBRUCH: " + cc + " ist EU-Ausland, aber es liegt keine " +
			"USt-IdNr. vor.\n\nOhne sie ist kein Reverse Charge möglich — die Umsatzsteuer " +
			"würde bei uns hängenbleiben. Es wurde NICHTS erstellt.\n\nNächster Schritt: " +
			"USt-IdNr. beim Kunden erfragen und in der Anfrage nachtragen."
	}

	if h.vies == nil {
		return false, "ABBRUCH: EU-Auslandsverkauf, aber die USt-IdNr.-Prüfung ist auf " +
			"dieser Instanz nicht konfiguriert. Es wurde NICHTS erstellt."
	}

	res, err := h.vies.Check(ctx, vatID)
	h.recordVATCheck(ctx, subscriptionID, res)

	if errors.Is(err, ErrVIESUnavailable) {
		log.Warn().Err(err).Str("request_id", subscriptionID).Msg("billing: VIES nicht erreichbar")
		return false, "ABBRUCH: Der VIES-Prüfdienst der EU-Kommission ist gerade nicht " +
			"erreichbar.\n\nDie USt-IdNr. konnte deshalb weder bestätigt noch widerlegt " +
			"werden. Es wurde NICHTS erstellt — bitte später erneut freigeben.\n\n" +
			"(Das ist Absicht: Ohne Nachweis greift kein Reverse Charge, und die " +
			"Umsatzsteuer bliebe bei uns.)"
	}
	if err != nil || !res.Valid {
		log.Warn().Err(err).Str("request_id", subscriptionID).
			Msg("billing: USt-IdNr. ungueltig")
		return false, "ABBRUCH: Die USt-IdNr. „" + vatID + "\" ist laut VIES nicht gültig.\n\n" +
			"Es wurde NICHTS erstellt. Bitte die Nummer beim Kunden prüfen lassen — ohne " +
			"gültige Nummer ist kein Reverse Charge möglich."
	}

	return true, ""
}

// recordVATCheck speichert den Nachweis — auch den negativen.
//
// Gerade der negative ist der wertvolle: Er belegt, dass geprüft und deshalb NICHT mit
// Reverse Charge abgerechnet wurde. Ohne ihn sieht ein abgebrochener Verkauf aus wie
// einer, der nie stattgefunden hat.
//
// Ein Fehler beim Speichern bricht die Freigabe NICHT ab: Der Nachweis ist wichtig, aber
// er ist nicht der Verkauf. Er wird laut geloggt statt den Vorgang zu stoppen.
func (h *Handler) recordVATCheck(ctx context.Context, subscriptionID string, res VIESResult) {
	if h.db == nil {
		return
	}
	if _, err := h.db.Exec(ctx, `
		INSERT INTO billing_vat_checks
			(subscription_id, vat_id, country_code, valid, qualified,
			 trader_name, trader_address, raw_status, request_identifier, checked_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		subscriptionID, res.CountryCode+res.VATNumber, res.CountryCode, res.Valid,
		res.Qualified, res.TraderName, res.TraderAddr, res.RawStatus,
		res.RequestIdentifier, res.CheckedAt,
	); err != nil {
		log.Error().Err(err).Str("request_id", subscriptionID).
			Msg("billing: VIES-Nachweis nicht gespeichert — Pruefung lief, Beleg fehlt")
	}
}

// isAlpha2 prüft die FORM eines ISO-3166-1-alpha-2-Codes, nicht seine Mitgliedschaft in
// der Länderliste. Zwei Großbuchstaben ist, was Lexwares countryCode-Feld annimmt.
//
// Bewusst keine Positivliste: Die stünde als zweite Kopie neben der Auswahlliste im
// Bestellformular (sites/vakt/src/pages/angebot.astro) und würde von ihr wegdriften —
// die Liste dort ist die Quelle der Wahrheit dafür, an wen wir verkaufen. Hier geht es
// nur darum, dass kein Freitext in den Beleg wandert.
func isAlpha2(s string) bool {
	if len(s) != 2 {
		return false
	}
	return s[0] >= 'A' && s[0] <= 'Z' && s[1] >= 'A' && s[1] <= 'Z'
}

// missingAddressMessage sagt, ob die Anschrift für eine Rechnung reicht. Leer = ja.
//
// Die Meldung liest der Mensch, der gerade freigeben wollte: Grund, dass NICHTS
// entstanden ist, und der nächste Schritt. Das Panel kann die Anschrift einer Anfrage
// nicht bearbeiten — deshalb der Weg über eine neue Bestellung.
func missingAddressMessage(street, zip, city string) string {
	var missing []string
	if strings.TrimSpace(street) == "" {
		missing = append(missing, "Straße")
	}
	if strings.TrimSpace(zip) == "" {
		missing = append(missing, "PLZ")
	}
	if strings.TrimSpace(city) == "" {
		missing = append(missing, "Ort")
	}
	if len(missing) == 0 {
		return ""
	}
	return "ABBRUCH: Die Anschrift ist unvollständig (es fehlt: " + strings.Join(missing, ", ") + ").\n\n" +
		"Eine Rechnung braucht die vollständige Anschrift des Empfängers (§ 14 Abs. 4 Nr. 1 UStG). " +
		"Es wurde NICHTS erstellt — kein Kontakt, keine Rechnung, keine Mail.\n\n" +
		"Nächster Schritt: Anschrift beim Kunden erfragen und ihn bitten, die Bestellung mit " +
		"Anschrift neu abzuschicken (oder sie im Panel unter „Neues Abo“ anlegen). Diese Anfrage " +
		"danach löschen."
}

func (h *Handler) notifySeller(id, token string, in quoteRequestInput) error {
	link := fmt.Sprintf("%s/api/v1/billing/quote-request/%s/approve?token=%s", h.baseURL, id, token)
	subject, body := sellerNotification(link, in)
	// Header fields carry form input -> mailAdmin sanitises them. A "\r\nBcc:" in a
	// company name would otherwise turn this notification into a relay.
	return h.mailAdmin(subject, body)
}

// sellerNotification baut die Mail an den Verkäufer. Rein, damit der Text getestet
// werden kann, ohne einen SMTP-Server zu brauchen.
//
// Es ist eine BESTELLUNG, keine Angebotsanfrage: Das Formular heißt „Vakt Pro
// bestellen" (sites/vakt/src/pages/angebot.astro). Und kein Rohwert aus der DB im Text
// („month") — die Laufzeit steht so da, wie sie auf der Rechnung heißt.
func sellerNotification(link string, in quoteRequestInput) (subject, body string) {
	subject = "[Vakt] Neue Bestellung: " + in.CompanyName
	body = fmt.Sprintf(`Neue Bestellung für Vakt Pro.

  Firma          : %s
  Ansprechpartner: %s
  E-Mail         : %s
  USt-IdNr.      : %s
  Adresse        : %s, %s %s (%s)
  Laufzeit       : %s
  Anmerkung      : %s

Prüfe kurz, ob das eine echte Firma ist. Der Link öffnet eine Bestätigungsseite.
Erst „Jetzt freigeben“ dort legt den Kontakt in Lexware an, erstellt eine
FINALISIERTE Rechnung, schickt sie dem Kunden mit einem
vorläufigen Lizenzschlüssel (%s) und ist nicht mehr rückgängig zu machen:

%s

Sobald das Geld da ist: Zahlung in Lexware zuordnen. Den Rest (Vollschlüssel bis
zum Ende des bezahlten Zeitraums, Versand) macht Vakt automatisch.
`,
		in.CompanyName, in.ContactName, in.Email, in.VATID,
		in.Street, in.Zip, in.City, in.CountryCode, intervalLabel(in.Interval), in.Note,
		trialLabel(in.Product, in.Interval), link)
	return subject, body
}

// trialLabel nennt die Laufzeit des vorläufigen Schlüssels aus dem Plan — keine Zahl
// im Text, die vom Plan abweichen kann.
func trialLabel(product, interval string) string {
	if product == "" {
		product = "pro"
	}
	plan, err := PlanFor(product, interval)
	if err != nil {
		return "Laufzeit unbekannt — kein Tarif für diese Kombination"
	}
	return fmt.Sprintf("%d Tage gültig", plan.TrialDays)
}

// intervalLabel ist der Name der Laufzeit, wie ihn der Kunde im Bestellformular und auf
// der Rechnung liest. Unbekannte Werte werden nicht übersetzt, sondern sichtbar gemacht.
func intervalLabel(interval string) string {
	switch interval {
	case "month":
		return "Monatslizenz"
	case "year":
		return "Jahreslizenz"
	}
	return "unbekannt (" + interval + ")"
}

// ── 2. Seller approves: create contact + invoice, send it with a trial key ────

// Approve is reached from the link in the notification mail. It only SHOWS what would
// be approved and a button; it changes nothing.
//
// A GET must not be the irreversible step: link scanners in the seller's mailbox
// (Safe Links, spam filters) and mail-client prefetching fetch links on their own. A
// one-click GET let any of them finalise a Lexware invoice and mail a key for an order
// no human had looked at — the manual "is this a real company?" check was gone. The
// approval itself is ApproveConfirm (POST), and reloading this page triggers nothing.
func (h *Handler) Approve(c echo.Context) error {
	id := c.Param("id")
	token := c.QueryParam("token")
	if id == "" || token == "" {
		return renderApprovePage(c, http.StatusBadRequest, linkErrorPage())
	}
	ctx := c.Request().Context()
	if code, ok := h.checkApprovalToken(ctx, id, token); !ok {
		return renderApprovePage(c, code, linkErrorPage())
	}

	var (
		status, company, email, product, interval string
		quantity, discount                        int
		isFree                                    bool
	)
	if err := h.db.QueryRow(ctx, `
		SELECT status, company_name, email, product, interval, quantity, discount_percent, is_free
		  FROM billing_quote_requests WHERE id = $1`, id).
		Scan(&status, &company, &email, &product, &interval, &quantity, &discount, &isFree); err != nil {
		return renderApprovePage(c, http.StatusNotFound, linkErrorPage())
	}
	if status != "requested" {
		return renderApprovePage(c, http.StatusOK, approvePageFor(h.notClaimable(ctx, id)))
	}
	return renderApprovePage(c, http.StatusOK,
		confirmPageFor(token, company, email, product, interval, quantity, discount, isFree))
}

// ApproveConfirm is the button on the confirmation page: it performs the approval.
//
// The token travels in the form BODY, not in the URL — this is what a scanner that
// only follows links cannot send. The token is also the CSRF protection: a foreign
// site cannot post a token it does not know, and it is compared in constant time
// against the stored hash like before.
//
// It is idempotent: a second POST (double click, back button, two tabs) finds the
// request no longer "requested" and creates nothing (claim.go).
func (h *Handler) ApproveConfirm(c echo.Context) error {
	id := c.Param("id")
	token := c.Request().PostFormValue("token")
	if id == "" || token == "" {
		return renderApprovePage(c, http.StatusBadRequest, linkErrorPage())
	}
	ctx := c.Request().Context()
	if code, ok := h.checkApprovalToken(ctx, id, token); !ok {
		return renderApprovePage(c, code, linkErrorPage())
	}

	// Leer: der Mail-Link kennt keinen gewaehlten Kontakt — heutiges Auto-Verhalten.
	res := h.ApproveRequest(ctx, id, "mail-link", "")
	if !res.OK {
		// Der genaue Grund gehoert ins Log, nicht auf die Seite (interne Fehlertexte).
		log.Warn().Str("request_id", id).Str("invoice_id", res.InvoiceID).
			Bool("already", res.Already).
			Msg("billing: approval via mail link not completed")
	}
	// 200, nicht 5xx: Diese Seite liest ein MENSCH. Cloudflare ersetzt 5xx durch seine
	// eigene "Bad gateway"-Seite.
	return renderApprovePage(c, http.StatusOK, approvePageFor(res))
}

// checkApprovalToken compares the token in constant time against the stored hash. The
// returned status code is for the error page; ok=false always means "link invalid".
func (h *Handler) checkApprovalToken(ctx context.Context, id, token string) (int, bool) {
	var storedHash string
	if err := h.db.QueryRow(ctx,
		`SELECT approval_token_hash FROM billing_quote_requests WHERE id = $1`, id).
		Scan(&storedHash); err != nil {
		return http.StatusNotFound, false
	}
	sum := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(storedHash)) != 1 {
		log.Warn().Str("request_id", id).Msg("billing: approval token mismatch")
		return http.StatusForbidden, false
	}
	return http.StatusOK, true
}

// ApproveResult is what a human needs to know afterwards. It is deliberately not an
// error: half of these outcomes are partial successes (the invoice IS out, only the
// mail failed), and collapsing them into err/nil would lose exactly the information
// that decides what to do next.
type ApproveResult struct {
	OK        bool
	InvoiceID string
	Message   string // für das Admin-Panel; darf interne Fehlertexte enthalten

	// Für die Freigabe-Seite (approve_page.go): nur Werte, die der Vorgang selbst
	// kennt. Leer heißt „unbekannt" und wird nicht angezeigt.
	Company     string
	Email       string
	Free        bool           // Freilizenz, keine Rechnung
	Already     bool           // Status war nicht mehr „requested"
	Partial     bool           // etwas Unumkehrbares ist passiert, ein späterer Schritt nicht
	Amounts     InvoiceAmounts // netto/USt./brutto, wie auf dem Beleg
	ListCents   int64
	DiscountPct int
	TrialUntil  time.Time // Ablauf des vorläufigen Schlüssels (Plan.TrialDays)
}

// ApproveRequest turns a quote request into a finalised invoice plus a provisional key
// (Plan.TrialDays).
//
// One implementation, two callers: the one-click link from the notification mail, and
// the admin panel. Two copies would drift, and the way they would drift is that one of
// them forgets to create the licence row — which is not a cosmetic bug: the customer
// then gets a key with no renewal token and can never auto-renew, and there is no
// fixing it after the fact.
//
// Everything it does is IRREVERSIBLE from the API: a finalised Lexware invoice cannot
// be un-finalised, and a mailed key cannot be recalled. So it fails loudly and it says
// exactly what did and did not happen.
// contactID != "" bedeutet: Der Mensch hat im Panel einen bestehenden Lexware-Kontakt
// ausgewaehlt. Dann wird die Rechnung AN DIESEN gebucht — kein LookupOrCreateContact,
// kein Neuanlegen. Leer = heutiges Verhalten (suchen-oder-anlegen per E-Mail).
func (h *Handler) ApproveRequest(ctx context.Context, id, by, contactID string) ApproveResult {
	var (
		company, contact, email, vatID                string
		street, zip, city, country, interval, product string
		quantity, discount                            int
		isFree                                        bool
		// claimedAt ist die Kennung dieses Anspruchs. Jedes spätere Update prüft sie mit:
		// Hat ein Mensch die Anfrage zurückgesetzt und neu freigegeben, schreibt dieser
		// (alte) Lauf nichts mehr.
		claimedAt time.Time
	)
	// Beanspruchen statt nur lesen: Der Status wechselt atomar von „requested" auf
	// „approving", BEVOR irgendetwas in Lexware entsteht. Eine zweite Freigabe derselben
	// Anfrage (Mail-Link und Panel, zwei Tabs) findet keine Zeile mehr und erstellt nichts;
	// das Löschen eines Leads oder Abos lehnt „approving" ab (admin/leads.go, delete.go).
	// Hält das Löschen die Zeile gerade gesperrt, wartet dieses UPDATE und findet danach
	// keine Anfrage mehr — dann wird ebenfalls nichts erstellt.
	err := h.db.QueryRow(ctx, `
		UPDATE billing_quote_requests SET status = 'approving', claimed_at = clock_timestamp()
		 WHERE id = $1 AND status = 'requested'
		RETURNING claimed_at, company_name, contact_name, email, vat_id,
		          street, zip, city, country_code, interval, product, quantity, discount_percent,
		          is_free`, id).
		Scan(&claimedAt, &company, &contact, &email, &vatID, &street, &zip, &city, &country,
			&interval, &product, &quantity, &discount, &isFree)
	if errors.Is(err, pgx.ErrNoRows) {
		return h.notClaimable(ctx, id)
	}
	if err != nil {
		return ApproveResult{Message: "Anfrage nicht gefunden."}
	}

	// Bis die Rechnung in Lexware steht, ist nichts Unumkehrbares passiert: Jeder Abbruch
	// davor gibt die Anfrage wieder frei. Ab dem Rechnungsaufruf gilt: Nur wenn SICHER
	// nichts angelegt wurde (NotCreated), geht sie zurück auf „requested". Sonst — und
	// bei jedem Fehler nach der Rechnung — wird sie „approval_unclear" und wartet auf einen
	// Menschen. Zurück auf „requested" hieße dann, eine zweite Rechnung zu erlauben.
	release := true
	defer func() {
		if release {
			h.releaseClaim(id, claimedAt)
		}
	}()

	// A free licence never touches Lexware: no contact, no invoice, no payment to wait
	// for. It is checked BEFORE the Lexware guard below, because a billing instance
	// without a Lexware key can still hand out free licences — and refusing to would be
	// refusing the one thing that still works.
	if isFree {
		res := h.approveFree(ctx, id, company, email, product, interval, quantity, by, claimedAt)
		if res.OK {
			release = false
			h.customerAfterApproval(id)
		}
		return res
	}

	// Ohne vollständige Anschrift keine Rechnung (§ 14 Abs. 4 Nr. 1 UStG). Geprüft wird
	// hier und nicht nur im Formular: Ältere Anfragen und Anfragen aus dem Panel kamen
	// ohne Pflichtfelder herein, und eine finalisierte Rechnung ist nicht zurückzunehmen.
	if msg := missingAddressMessage(street, zip, city); msg != "" {
		log.Warn().Str("request_id", id).Msg("billing: approval refused — address incomplete")
		return ApproveResult{Company: company, Message: msg}
	}

	if !h.client.Enabled() || !h.issuer.Enabled() {
		return ApproveResult{Company: company, Message: "Billing ist auf dieser Instanz nicht konfiguriert."}
	}

	// Before anything is created in Lexware: is this even a thing we sell? An unknown
	// product/interval must fail HERE, not silently fall back to some default amount —
	// that would invoice a real customer the wrong price.
	plan, err := PlanFor(product, interval)
	if err != nil {
		log.Error().Err(err).Str("request_id", id).Msg("billing: unknown plan")
		return ApproveResult{Company: company, Message: "FEHLER: Für diese Kombination gibt es keinen Tarif (" +
			product + "/" + interval + "). Es wurde nichts erstellt."}
	}

	// Price the invoice ONCE, here, before anything irreversible happens. A discount
	// out of range must stop the sale rather than produce a wrong invoice — a finalised
	// Lexware invoice cannot be un-finalised.
	charge, err := plan.Charge(quantity, discount)
	if err != nil {
		log.Error().Err(err).Str("request_id", id).Int("discount", discount).
			Msg("billing: invalid discount")
		return ApproveResult{Company: company, Message: "FEHLER: " + err.Error() + ".\n\nEs wurde nichts erstellt."}
	}

	// USt-IdNr. prüfen, BEVOR irgendetwas in Lexware entsteht.
	//
	// Die Reihenfolge ist der Punkt: Ein EU-Auslandsverkauf ohne gültige Nummer darf
	// nicht mit einem angelegten Kontakt und einer finalisierten Rechnung enden, die
	// niemand mehr zurücknehmen kann. Der Abbruch gehört vor den ersten Schreibzugriff.
	vatVerified, vatMsg := h.verifyVATID(ctx, id, country, vatID)
	if vatMsg != "" {
		return ApproveResult{Company: company, Message: vatMsg}
	}

	// Die Betraege VOR dem Anlegen ausrechnen, aus derselben Funktion, die auch
	// CreateInvoice benutzt. Scheitert die Einordnung (z. B. EU-Ausland ohne geprüfte
	// USt-IdNr.), bricht es hier ab — bevor ein Kontakt entsteht.
	amounts, err := h.client.InvoiceAmountsFor(charge.NetCents, country, vatVerified)
	if err != nil {
		log.Error().Err(err).Str("request_id", id).Msg("billing: steuerliche Einordnung")
		return ApproveResult{Company: company, Message: "FEHLER: " + err.Error() + "\n\nEs wurde NICHTS erstellt."}
	}

	if contactID != "" {
		// Vom Menschen im Panel gewaehlt: nicht suchen, nicht anlegen, direkt daran buchen.
		log.Info().Str("request_id", id).Str("by", by).Bool("contact_picked", true).
			Msg("billing: lexware contact picked manually")
	} else {
		cid, reused, cErr := h.client.LookupOrCreateContact(ctx, ContactInput{
			CompanyName: company, VATID: vatID, ContactName: contact, Email: email,
			Street: street, Zip: zip, City: city, CountryCode: country,
		})
		if cErr != nil {
			log.Error().Err(cErr).Str("request_id", id).Msg("billing: create lexware contact")
			return ApproveResult{Company: company, Message: "FEHLER: Lexware-Kontakt konnte nicht angelegt werden.\n\n" +
				cErr.Error() + "\n\nEs wurde NICHTS erstellt. Nach dem Fix erneut versuchen."}
		}
		contactID = cid
		log.Info().Str("request_id", id).Bool("contact_reused", reused).
			Msg("billing: lexware contact resolved")
	}

	// Der Leistungszeitraum steht auf der Rechnung (serviceperiod) und in der
	// Rechnungszeile — EIN Aufruf von Period für beide.
	from, to := plan.Period(time.Now())

	invoiceID, err := h.client.CreateInvoice(ctx, InvoiceInput{
		ContactID:     contactID,
		Title:         plan.Title,
		Intro:         "vielen Dank für Ihren Auftrag. Wir stellen Ihnen wie vereinbart in Rechnung:",
		Description:   plan.LineDesc(quantity),
		Charge:        charge,
		DueInDays:     plan.DueDays,
		CountryCode:   country,
		VATIDVerified: vatVerified,
		ServiceFrom:   from,
		ServiceTo:     to,
	})
	if err != nil {
		log.Error().Err(err).Str("request_id", id).Bool("surely_not_created", NotCreated(err)).
			Msg("billing: create lexware invoice")
		if NotCreated(err) {
			return ApproveResult{Company: company, Message: "FEHLER: Rechnung konnte nicht erstellt werden.\n\n" + err.Error() +
				"\n\nLexware hat sie abgelehnt — es ist sicher KEINE Rechnung entstanden. Der Kontakt wurde in " +
				"Lexware angelegt. Nach dem Fix erneut versuchen."}
		}
		// Zeitlimit, Transportfehler, 5xx, unlesbare Antwort: Die Rechnung kann trotzdem
		// entstanden sein. Nicht freigeben — sonst erzeugt der nächste Klick eine zweite.
		release = false
		h.markApprovalUnclear(id, claimedAt)
		return ApproveResult{Company: company, Partial: true, Message: "UNKLAR: Ob die Rechnung in Lexware " +
			"entstanden ist, lässt sich nicht sagen.\n\n" + err.Error() + "\n\nDie Anfrage ist gesperrt " +
			"(„Freigabe unklar“). Bitte in Lexware nachsehen: Gibt es die Rechnung, dort stornieren; dann im Panel " +
			"„Zurück auf angefragt“ und neu freigeben."}
	}
	// Ab hier steht eine finalisierte Rechnung in Lexware: Die Anfrage bleibt beansprucht.
	release = false

	// Und ab hier darf ein geschlossener Tab nichts mehr abbrechen: Lizenzzeile, Schlüssel,
	// Mail und Abschluss gehören zur Rechnung, die schon draußen ist. Eigener Kontext ohne
	// Abbruch durch den Aufrufer, mit eigenem Zeitlimit.
	ctx, cancelAfterInvoice := context.WithTimeout(context.WithoutCancel(ctx), afterInvoiceTimeout)
	defer cancelAfterInvoice()

	// The licence row goes in BEFORE the key is signed, because the key has to carry
	// that licence's renewal token — a key without one leaves the customer unable to
	// auto-renew, and there is no fixing it after the fact.
	//
	// One TrialExpiry() for the row AND the key: computing it twice put the row and the
	// key a few microseconds apart for no reason. The lifetime comes from the plan
	// (Plan.TrialDays) — the full key issued on payment must always outlive it.
	trialExpires := plan.TrialExpiry(time.Now())
	var renewalToken string
	if err := h.db.QueryRow(ctx, `
		INSERT INTO billing_licenses (subscription_id, org_name, license_key, expires_at, kind, note)
		VALUES ($1, $2, '', $3, 'trial', 'mit der Rechnung ausgestellt, vor der Zahlung')
		RETURNING renewal_token`,
		id, company, trialExpires).Scan(&renewalToken); err != nil {
		log.Error().Err(err).Str("request_id", id).Msg("billing: create licence row")
		h.markApprovalUnclear(id, claimedAt)
		return ApproveResult{InvoiceID: invoiceID, Company: company, Amounts: amounts,
			Message: "FEHLER: Lizenz-Datensatz konnte nicht angelegt werden.\n\n" + err.Error() +
				"\n\nDie Rechnung " + invoiceID + " IST in Lexware, der Schlüssel wurde NICHT verschickt. " +
				"Bitte manuell prüfen."}
	}

	// The customer gets a provisional key straight away. Making a B2B buyer wait days for a
	// bank transfer to clear before they can even start would be a strange way to sell
	// software.
	//
	// Signed here, MAILED only after the commit below (mailout.go): Before, the key went
	// out first and was stored afterwards — a failed store left the customer with a key
	// we did not have, and a crash after the commit left a stored key nobody had sent.
	key, err := h.issuer.SignUntil(
		licensing.ForLicence(renewalToken, company, email, interval).AsTrial(), trialExpires)
	if err != nil || key == "" {
		log.Error().Err(err).Str("request_id", id).Msg("billing: sign trial key")
		h.markApprovalUnclear(id, claimedAt)
		return ApproveResult{InvoiceID: invoiceID, Company: company, Amounts: amounts,
			Message: "FEHLER: Der vorläufige Schlüssel konnte nicht signiert werden.\n\nDie Rechnung " +
				invoiceID + " IST in Lexware, es wurde NICHTS an den Kunden geschickt. Bitte manuell prüfen."}
	}

	// The quote request becomes the subscription here, and the invoice gets its own row:
	// from now on there will be many invoices against this one subscription, and settle()
	// has to know which period a payment belongs to.
	//
	// All writes in one transaction: subscription, key, invoice row and the pending mail.
	// An invoice row without its subscription update (or the reverse) would either
	// orphan the payment webhook — customer pays, no key — or bill someone twice; a key
	// without its mail row would be a key nobody ever sends.
	var outboxID string
	tx, dbErr := h.db.Begin(ctx)
	if dbErr == nil {
		var tag pgconn.CommandTag
		tag, dbErr = tx.Exec(ctx, `
			UPDATE billing_quote_requests
			   SET status = 'approved', lexware_contact_id = $2, lexware_invoice_id = $3,
			       license_key = $4, approved_at = NOW(), claimed_at = NULL
			 WHERE id = $1 AND status = 'approving' AND claimed_at = $5`, id, contactID, invoiceID, key, claimedAt)
		if dbErr == nil && tag.RowsAffected() != 1 {
			dbErr = errors.New("Anfrage steht nicht mehr auf „approving“")
		}
		if dbErr == nil {
			// Genau die eben angelegte Lizenzzeile — fehlt sie, darf die Freigabe nicht
			// als abgeschlossen gelten.
			dbErr = shareddb.MustAffect(tx.Exec(ctx,
				`UPDATE billing_licenses SET license_key = $2 WHERE renewal_token = $1::uuid`,
				renewalToken, key))
		}
		var invoiceRowID string
		if dbErr == nil {
			dbErr = tx.QueryRow(ctx, `
				INSERT INTO billing_invoices
					(subscription_id, lexware_invoice_id, period_start, period_end,
					 net_amount_cents, list_amount_cents, discount_percent, status,
					 gross_amount_cents, tax_amount_cents, tax_rate_pct, tax_type)
				VALUES ($1, $2, $3, $4, $5, $6, $7, 'open', $8, $9, $10, $11)
				RETURNING id::text`,
				id, invoiceID, from, to,
				charge.NetCents, charge.ListCents, charge.Percent,
				amounts.GrossCents, amounts.TaxCents, amounts.TaxRatePct, amounts.TaxType).Scan(&invoiceRowID)
		}
		if dbErr == nil {
			outboxID, dbErr = enqueueMail(ctx, tx, invoiceRowID, mailFirstInvoice)
		}
		if dbErr == nil {
			dbErr = tx.Commit(ctx)
		} else {
			_ = tx.Rollback(ctx)
		}
	}
	if dbErr == nil {
		// Lead -> Kunde, Lexware-Kontakt am Kunden. Nach dem Commit und ohne Einfluss
		// auf das Ergebnis der Freigabe (customer_link.go).
		h.customerAfterApproval(id)
	}
	if dbErr != nil {
		// The invoice is out in Lexware and cannot be recalled — losing the link between
		// it and this request would orphan the payment webhook. Loud failure. Nothing was
		// mailed: the key only goes out once it is stored.
		log.Error().Err(dbErr).Str("request_id", id).Str("invoice_id", invoiceID).
			Msg("billing: CRITICAL — invoice sent but request not updated")
		h.markApprovalUnclear(id, claimedAt)
		return ApproveResult{InvoiceID: invoiceID, Company: company, Amounts: amounts,
			Message: "FEHLER: Rechnung " + invoiceID + " wurde in Lexware erstellt, aber die Anfrage " +
				"konnte nicht aktualisiert werden.\n\n" + dbErr.Error() +
				"\n\nEs wurde NICHTS an den Kunden geschickt. Bitte manuell prüfen — die Zahlung kann " +
				"sonst nicht zugeordnet werden."}
	}

	if mailErr := h.deliverMail(ctx, outboxID); mailErr != nil {
		log.Error().Err(mailErr).Str("request_id", id).Msg("billing: license mail failed — retried by the next poll")
		return ApproveResult{InvoiceID: invoiceID, Company: company, Amounts: amounts,
			Message: "Rechnung " + invoiceID + " wurde erstellt, aber die E-Mail an den Kunden ist " +
				"fehlgeschlagen. Vakt versucht den Versand automatisch erneut (alle 30 Minuten, " +
				"höchstens " + fmt.Sprint(maxMailAttempts) + "-mal) und meldet sich per Alarm-Mail, " +
				"wenn es nicht klappt."}
	}

	log.Info().Str("request_id", id).Str("invoice_id", invoiceID).Str("by", by).
		Int("discount_percent", charge.Percent).Int64("net_cents", charge.NetCents).
		Msg("billing: invoice sent, trial key issued")

	// The amount is spelled out, not implied. This message is the last thing a human
	// reads after an IRREVERSIBLE action, and "did that just go out at the right price?"
	// is the one question it must not leave open.
	amount := "über " + fmtEUR(charge.NetEUR())
	if charge.Discounted() {
		amount += " (" + fmtEUR(charge.ListEUR()) + " − " + fmt.Sprint(charge.Percent) +
			" % Rabatt, dauerhaft — auch auf jede Verlängerung)"
	}

	return ApproveResult{OK: true, InvoiceID: invoiceID, Company: company, Email: email,
		Amounts: amounts, ListCents: charge.ListCents, DiscountPct: charge.Percent, TrialUntil: trialExpires,
		Message: "Erledigt. Rechnung " + invoiceID + " " + amount + " ist finalisiert und mit einem " +
			"vorläufigen Schlüssel (gültig bis " + trialExpires.Format("02.01.2006") + ") an " + email + " raus. Sobald die Zahlung in Lexware zugeordnet ist, " +
			"verschickt Vakt den Vollschlüssel automatisch."}
}

// ── 3. Lexware webhook: payment landed ───────────────────────────────────────

// Webhook receives payment.changed.
//
// The payload is treated as an UNTRUSTED HINT and nothing more. It carries only
// a resource ID, so we go and ask the Lexware API what actually happened. Two
// attacks and one accident are defeated by that alone:
//
//   - A forged webhook cannot mint a license: the API would report the invoice
//     as unpaid.
//   - A replayed webhook cannot mint a second license: status is already 'paid'.
//   - A PARTIAL payment cannot mint a license: payment.changed fires for those
//     too, so we require paymentStatus == "balanced" rather than assuming the
//     event means "settled". A 100 € transfer must not unlock a 2.990 € licence.
//   - A CREDIT NOTE cannot mint a license: a storno by credit note is "balanced"
//     too, so the balance must come from real money (Payment.Settlement).
//
// Lexware retries on non-2xx, so transient failures are safe to surface.
func (h *Handler) Webhook(c echo.Context) error {
	var ev WebhookEvent
	if err := c.Bind(&ev); err != nil {
		return c.NoContent(http.StatusBadRequest)
	}
	if ev.EventType != EventPaymentChanged || ev.ResourceID == "" {
		return c.NoContent(http.StatusOK) // not ours; ack so Lexware stops retrying
	}
	if !h.client.Enabled() || !h.issuer.Enabled() {
		return c.NoContent(http.StatusOK)
	}

	// Lexware's read timeout is 5s. Do the work on our own clock, not theirs.
	go h.settle(context.WithoutCancel(c.Request().Context()), ev.ResourceID)
	return c.NoContent(http.StatusOK)
}

func (h *Handler) settle(ctx context.Context, invoiceID string) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	pay, err := h.client.PaymentStatus(ctx, invoiceID)
	if err != nil {
		log.Error().Err(err).Str("invoice_id", invoiceID).Msg("billing: read payment status")
		return
	}
	if pay == nil {
		return // 406: voucher is a draft. Nothing to do.
	}
	switch outcome, why := pay.Settlement(); outcome {
	case settlementOpen:
		log.Info().Str("invoice_id", invoiceID).Str("payment_status", pay.PaymentStatus).
			Msg("billing: payment changed but not settled — no key issued")
		return
	case settlementVoided:
		h.markUnpaid(ctx, invoiceID, "voided", why)
		return
	case settlementUnclear:
		h.markUnpaid(ctx, invoiceID, invoicePaymentUnclear, why)
		return
	}

	// Claim the INVOICE before doing anything irreversible.
	//
	// Two webhooks can arrive at once, and the fallback poller can run while a
	// webhook is in flight. Reading the status and then writing it would let both
	// pass the check and mail the customer two different license keys for the same
	// invoice — confusing at best, and the second one silently replaces the first.
	// A conditional UPDATE makes exactly one of them the winner.
	//
	// The claim moved from the subscription row to the invoice row when billing
	// became recurring: a subscription is paid many times, so "status = 'approved'"
	// stopped being a usable guard after the first cycle. The invoice is the thing
	// that is paid exactly once.
	//
	// Claim, key and cycle land in ONE transaction. Before, the invoice was marked
	// paid first and the key issued afterwards: any abort in between (DB error,
	// a deploy killing this goroutine, a signing failure) left a paid invoice with no
	// full key — and nothing ever looked again, because the poller only asks about
	// OPEN invoices. Now an abort rolls the claim back, the invoice stays open, and
	// the next poll (PollPayments, every 30 min) or webhook settles it. A second
	// settle running at the same time waits on the row lock and then finds the
	// invoice paid. The mail goes out only after the commit: a key we did not store
	// is never sent.
	tx, err := h.db.Begin(ctx)
	if err != nil {
		log.Error().Err(err).Str("invoice_id", invoiceID).
			Msg("billing: settle could not start a transaction — the next poll retries")
		return
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var subID, invoiceRowID string
	var periodEnd time.Time
	err = tx.QueryRow(ctx, `
		UPDATE billing_invoices
		   SET status = 'paid', paid_at = NOW()
		 WHERE lexware_invoice_id = $1 AND status = 'open'
		RETURNING subscription_id, period_end, id::text`, invoiceID).
		Scan(&subID, &periodEnd, &invoiceRowID)
	if errors.Is(err, pgx.ErrNoRows) {
		// No row claimed: either already settled (webhook replay, poller overlap)
		// or the invoice belongs to no subscription at all — someone paid a manual
		// invoice that has nothing to do with Vakt. Neither is an error.
		return
	}
	if err != nil {
		log.Error().Err(err).Str("invoice_id", invoiceID).
			Msg("billing: settle could not claim the invoice — the next poll retries")
		return
	}

	// Ab hier heißt jeder Abbruch: Die Rechnung bleibt offen, der nächste Lauf holt
	// nach. Laut loggen, damit ein wiederkehrender Fehler auffällt.
	abort := func(err error, msg string) {
		log.Error().Err(err).Str("invoice_id", invoiceID).Str("subscription_id", subID).
			Msg("billing: CRITICAL — " + msg + " — Rechnung bleibt offen, der naechste Abgleich versucht es erneut")
	}

	var company, email, interval, product string
	if err := tx.QueryRow(ctx, `
		SELECT company_name, email, interval, product
		  FROM billing_quote_requests WHERE id = $1`, subID).
		Scan(&company, &email, &interval, &product); err != nil {
		abort(err, "invoice paid but its subscription could not be read")
		return
	}

	plan, err := PlanFor(product, interval)
	if err != nil {
		abort(err, "payment settled for a plan that no longer exists")
		return
	}

	// The customer's own licence — the one that got the provisional key — keeps its
	// renewal token. Handing them a NEW token on payment would silently orphan the
	// VAKT_LICENSE_TOKEN they already put in their .env, and their auto-renewal would
	// stop working the moment they paid us. Reuse it.
	var renewalToken string
	if err := tx.QueryRow(ctx, `
		SELECT renewal_token FROM billing_licenses
		 WHERE subscription_id = $1 AND org_name = $2
		 ORDER BY created_at ASC LIMIT 1`, subID, company).Scan(&renewalToken); err != nil {
		abort(err, "paid subscription has no licence row to renew")
		return
	}

	// The key is valid to the end of the period THIS invoice paid for, plus grace.
	// Not "a year from now" — that would drift away from what was actually bought, and
	// not a fixed 90 days — that would make a customer who paid in advance depend on us
	// staying up.
	entitledTo := periodEnd.AddDate(0, 0, plan.GraceDays)

	key, err := h.issuer.SignUntil(licensing.ForLicence(renewalToken, company, email, interval), entitledTo)
	if err != nil || key == "" {
		abort(err, "payment settled but license key could not be signed")
		return
	}

	// The new key and the next billing date land together. next_invoice_at is set
	// HERE and nowhere else: an invoice is only ever raised for a customer whose
	// previous one was paid.
	if _, err := tx.Exec(ctx, `
		UPDATE billing_quote_requests
		   SET status = 'paid', paid_at = COALESCE(paid_at, NOW()),
		       license_key = $2, next_invoice_at = $3
		 WHERE id = $1`, subID, key, plan.NextInvoiceAt(periodEnd)); err != nil {
		abort(err, "next_invoice_at could not be set")
		return
	}

	// Same licence, upgraded from trial to full. NOT a second row: that would count
	// as a second seat and show a one-seat customer as "2 / 1 used".
	if _, err := tx.Exec(ctx, `
		UPDATE billing_licenses
		   SET license_key = $2, expires_at = $3, kind = 'full', note = 'issued on payment'
		 WHERE renewal_token = $1::uuid`,
		renewalToken, key, entitledTo); err != nil {
		abort(err, "licence row could not be upgraded to the full key")
		return
	}

	// Die Mail an den Kunden wird in DERSELBEN Transaktion vorgemerkt. Stirbt der Prozess
	// nach dem Commit oder scheitert der Versand, holt der nächste Abgleich sie nach
	// (mailout.go) — vorher gab es dafür nur eine Logzeile.
	outboxID, err := enqueueMail(ctx, tx, invoiceRowID, mailFullKey)
	if err != nil {
		abort(err, "key mail could not be queued")
		return
	}

	if err := tx.Commit(ctx); err != nil {
		abort(err, "settle transaction could not be committed")
		return
	}

	if err := h.deliverMail(ctx, outboxID); err != nil {
		log.Error().Err(err).Str("invoice_id", invoiceID).Str("subscription_id", subID).
			Msg("billing: key issued but mail failed — the next poll retries it")
	}

	log.Info().
		Str("invoice_id", invoiceID).
		Str("subscription_id", subID).
		Str("next_invoice_at", plan.NextInvoiceAt(periodEnd).Format("2006-01-02")).
		Str("email_redacted", logsafe.RedactEmail(email)).
		Msg("billing: payment settled, full license key issued, cycle advanced")
}

// invoicePaymentUnclear: Lexware nennt die Rechnung ausgeglichen, aber nicht (nur) durch
// Geld — teils Gutschrift, Forderungsausfall oder ein unbekannter Posten. Kein Schlüssel,
// der Poller fragt nicht mehr nach, ein Mensch entscheidet (Alarm in alerts.go).
const invoicePaymentUnclear = "payment_unclear"

// markUnpaid hält fest, dass eine ausgeglichene Rechnung NICHT bezahlt ist: storniert
// ('voided', wie der Lexware-Abgleich) oder unklar. Danach ist sie nicht mehr 'open',
// der Poller fragt sie nicht mehr ab, und der Alarm leitet sich aus dem Status ab.
// Nur 'open' wird umgeschrieben: eine schon bezahlte Rechnung bleibt, wie sie ist.
func (h *Handler) markUnpaid(ctx context.Context, invoiceID, status, why string) {
	tag, err := h.db.Exec(ctx, `
		UPDATE billing_invoices SET status = $2
		 WHERE lexware_invoice_id = $1 AND status = 'open'`, invoiceID, status)
	if err != nil {
		log.Error().Err(err).Str("invoice_id", invoiceID).
			Msg("billing: balanced but not paid — status could not be recorded, the next poll retries")
		return
	}
	if tag.RowsAffected() == 0 {
		return // nicht unsere Rechnung, oder schon erledigt (Webhook-Wiederholung)
	}
	log.Warn().Str("invoice_id", invoiceID).Str("status", status).Str("reason", why).
		Msg("billing: invoice balanced without being paid — no key issued, alert raised")
}

// RecheckPayment gibt eine Rechnung mit unklarer Zahlung zur erneuten Prüfung frei.
//
// payment_unclear war sonst eine Sackgasse: Der Poller fragt nur offene Rechnungen,
// „Neue Rechnung zuordnen" verlangt eine stornierte. Ein Kunde, der wirklich gezahlt
// hat (Kulanz-Gutschrift neben der Überweisung, ein neuer Lexware-Posten-Typ), bekäme
// nie einen Schlüssel. Der Weg: Buchung in Lexware korrigieren, dann hier zurück auf
// 'open' — und sofort derselbe settle-Lauf wie bei Webhook und Poller. Es gibt bewusst
// KEIN „trotzdem als bezahlt werten": Bezahlt ist, was Lexware als Geld meldet.
//
// Nur von payment_unclear aus, atomar: eine bezahlte oder stornierte Rechnung bleibt.
// Die Rückgabe ist die Meldung fürs Panel.
func (h *Handler) RecheckPayment(ctx context.Context, invoiceID, by string) (string, error) {
	if err := shareddb.MustAffect(h.db.Exec(ctx, `
		UPDATE billing_invoices SET status = 'open'
		 WHERE lexware_invoice_id = $1 AND status = '`+invoicePaymentUnclear+`'`, invoiceID)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", errors.New("keine Rechnung mit unklarer Zahlung unter dieser Nummer")
		}
		log.Error().Err(err).Str("invoice_id", invoiceID).Msg("billing: recheck payment")
		return "", errors.New("konnte nicht zurückgesetzt werden")
	}
	log.Info().Str("invoice_id", invoiceID).Str("by", logsafe.RedactEmail(by)).
		Msg("billing: unclear payment released for a new check")

	if h.client.Enabled() && h.issuer.Enabled() {
		h.settle(ctx, invoiceID)
	}
	var status string
	if err := h.db.QueryRow(ctx,
		`SELECT status FROM billing_invoices WHERE lexware_invoice_id = $1`, invoiceID).Scan(&status); err != nil {
		return "Zur Prüfung freigegeben — der nächste Abgleich fragt Lexware erneut.", nil
	}
	switch status {
	case "paid":
		return "Zahlung bestätigt — Vollschlüssel ausgestellt.", nil
	case invoicePaymentUnclear:
		return "Weiterhin unklar: Lexware meldet den Ausgleich nicht nur als Geld. Buchung in Lexware prüfen.", nil
	case "voided":
		return "Nur per Gutschrift ausgeglichen — als storniert gebucht.", nil
	}
	return "Zur Prüfung freigegeben — noch nicht ausgeglichen, der Abgleich fragt weiter nach.", nil
}

// PollPayments periodically asks Lexware whether an approved-but-unpaid invoice
// has been settled, and issues the key if so.
//
// The webhook is the fast path, not the only path. It is a single point of
// failure with a nasty failure mode: rotating the Lexware API key silently
// deletes every event subscription, and Lexware itself drops subscriptions whose
// callback looks dead. If it stops firing, a customer pays 2.990 € and receives
// nothing — and nobody notices until they complain. That is the worst possible
// way to find out.
//
// So we ask, too. Slower (up to one interval), but it cannot silently stop.
func (h *Handler) PollPayments(ctx context.Context, interval time.Duration) {
	if !h.client.Enabled() || !h.issuer.Enabled() {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.pollOnce(ctx)
		}
	}
}

func (h *Handler) pollOnce(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	// Every OPEN invoice, not just the first one of a subscription. Once billing
	// became recurring, "the subscription is still in status approved" stopped
	// meaning "an invoice is waiting for money" — a subscription in its fifth month
	// is long since 'paid', and its fifth invoice would never have been polled.
	rows, err := h.db.Query(ctx, `
		SELECT lexware_invoice_id
		  FROM billing_invoices
		 WHERE status = 'open'
		   AND created_at > NOW() - INTERVAL '180 days'`)
	// 'voided' faellt hier raus: eine in Lexware stornierte Rechnung wird nie bezahlt,
	// und sie weiter abzufragen ist Laerm. Reconcile() setzt den Status.
	if err != nil {
		log.Error().Err(err).Msg("billing: poll open invoices")
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()

	for _, id := range ids {
		// settle() re-checks payment status against Lexware and claims the row
		// atomically, so running it here is safe even while a webhook fires.
		h.settle(ctx, id)
	}

	// Mails, die nach einem Commit nicht rausgingen (Versandfehler, Neustart), holt
	// derselbe Lauf nach — höchstens maxMailAttempts-mal, nie doppelt (mailout.go).
	h.retryPendingMails(ctx)
}

// GetLicense hands a customer's instance its current licence key.
//
// This is the endpoint behind the renewal token (carried inside the signed Pro key;
// VAKT_LICENSE_TOKEN only as a fallback for older keys). The instance checks its own
// clock daily but calls here only shortly before the key expires — in the last
// quarter of its lifetime, at most 30 days — then daily until a newer key arrives,
// and swaps in whatever key it gets back, so a renewal needs no manual step.
// It used to live in the Polar webhook package and read polar_subscriptions,
// which meant it only ever worked for customers who bought through Polar. Invoice
// customers received a key by e-mail and nothing else — their auto-renewal was
// dead on arrival, while .env.example and the docs promised otherwise.
//
// The token travels in the Authorization header, not the query string: query
// strings end up in access logs, and these are shipped to Loki on another host.
// (redactQuery in cmd/api/middleware.go would mask it, but not relying on that is
// cheaper than relying on it.)
//
// Not-found and wrong-token return the same 404 on purpose — a distinguishable
// response would turn this into an oracle for guessing tokens.
func (h *Handler) GetLicense(c echo.Context) error {
	auth := c.Request().Header.Get("Authorization")
	token := strings.TrimPrefix(auth, "Bearer ")
	if token == "" || token == auth {
		return c.JSON(http.StatusUnauthorized, map[string]string{"error": "Authorization: Bearer <token> required"})
	}
	if h.db == nil {
		return c.JSON(http.StatusServiceUnavailable, map[string]string{"error": "billing not configured"})
	}

	// The token identifies ONE LICENCE, not the subscription.
	//
	// It used to identify the subscription, which works for a direct customer and is
	// broken for an MSP: ten seats are ten different keys (each carries its end
	// customer's organisation name, signed), and all ten instances polling one
	// subscription token would have been handed the same key — the MSP's own. Nine
	// customers would have silently replaced their correct key with a stranger's.
	//
	// The UPDATE doubles as the heartbeat. This is the only thing a Vakt instance
	// ever tells us, it is off with VAKT_LICENSE_AUTORENEW=false, and it is a token and a
	// timestamp — no ISMS data, ever. That is the line the no-phone-home promise
	// actually draws, and it is drawn around compliance data, not around a licence
	// check.
	ctx := c.Request().Context()

	var key, orgName, interval string
	var expires time.Time
	err := h.db.QueryRow(ctx, `
		UPDATE billing_licenses bl
		   SET last_seen_at = NOW()
		  FROM billing_quote_requests s
		 WHERE bl.subscription_id = s.id
		   AND bl.renewal_token = $1::uuid
		   AND bl.revoked_at IS NULL
		   AND bl.license_key <> ''
		   AND s.status = 'paid'
		   AND s.cancelled_at IS NULL
		RETURNING bl.license_key, bl.org_name, bl.expires_at, s.interval`, token).
		Scan(&key, &orgName, &expires, &interval)
	if err != nil {
		// Revoked, cancelled, unpaid, unknown token — all the same 404. Distinguishing
		// them would turn this into an oracle: try tokens until one answers differently.
		//
		// Note what this means: a licence is withdrawn simply by no longer answering
		// here. No kill switch is needed, and none exists — the key the customer holds
		// stays valid until it expires (end of the paid period plus grace).
		return c.JSON(http.StatusNotFound, map[string]string{"error": "not found"})
	}

	// Re-sign when the key is running low — but NEVER past what the customer paid for.
	//
	// The cap is the whole point, and without it there is a hole big enough to drive a
	// year through: a subscription's status stays 'paid' forever after the first
	// payment. A customer who paid year 1 and then stopped would have kept polling,
	// kept being re-signed, and never gone dark at all.
	//
	// Entitlement() answers "paid through when?" from the invoices that were actually
	// settled. Past that, we simply have nothing to give them.
	limit, err := EntitlementByToken(ctx, h.db, token)
	if err != nil {
		log.Error().Err(err).Str("org", orgName).Msg("billing: cannot determine entitlement")
		return c.JSON(http.StatusOK, map[string]string{"key": key}) // serve what they have
	}
	if !limit.After(time.Now()) {
		// Paid period is over and the next invoice was not settled. Their key runs out
		// on its own; we do not extend it. This is what "cutting someone off" is — not
		// a switch, just the absence of a new key.
		return c.JSON(http.StatusNotFound, map[string]string{"error": "not found"})
	}

	if h.issuer.Enabled() && time.Until(expires) < license.RenewBelowDays*24*time.Hour && limit.After(expires) {
		// ForLicence, not a bare request: the token this instance authenticated with
		// has to travel back INSIDE the fresh key. It used to be left out here, and the
		// consequence was the exact opposite of a renewal — tryRefresh replaced the
		// customer's key with one carrying no token, currentToken() went empty, the
		// refresher marked itself failing and never called again. A paid-up instance
		// went dark at the end of its period, and the replacement mail did not heal it
		// (it dropped the token too, subscription.go).
		fresh, err := h.issuer.SignUntil(
			licensing.ForLicence(token, orgName, "", interval), limit)
		if err != nil {
			// Serve the old key. It is still valid, and the customer did not break
			// anything — locking them out over OUR signing problem would be the worst
			// possible response.
			log.Error().Err(err).Str("org", orgName).Msg("billing: could not re-sign licence on renewal")
			return c.JSON(http.StatusOK, map[string]string{"key": key})
		}
		if _, err := h.db.Exec(ctx, `
			UPDATE billing_licenses SET license_key = $2, expires_at = $3
			 WHERE renewal_token = $1::uuid`, token, fresh, limit); err != nil {
			log.Error().Err(err).Msg("billing: could not store re-signed licence")
			return c.JSON(http.StatusOK, map[string]string{"key": key})
		}
		log.Info().Str("org", orgName).Str("expires", limit.Format("2006-01-02")).
			Msg("billing: licence re-signed up to the paid-through date")
		key = fresh
	}

	return c.JSON(http.StatusOK, map[string]string{"key": key})
}
