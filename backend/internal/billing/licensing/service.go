// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

// Package licensing issues Vakt Pro license keys and mails them out.
//
// It is the single issuance path for the invoice/direct sale (Lexware) and the
// admin CLI. The Polar webhook keeps its own persistence, but shares the two
// things that must never diverge: the Pro feature set (features.ProTier) and the
// key lifetime (license.KeyExpiry). A customer who paid by bank transfer must
// get exactly the license a customer who paid by card gets.
package licensing

import (
	"encoding/base64"
	"fmt"
	"net/smtp"
	"strings"
	"time"

	"github.com/matharnica/vakt/internal/license"
	"github.com/matharnica/vakt/internal/shared/mailhdr"
	"github.com/matharnica/vakt/internal/shared/platform/features"
)

// SMTPConfig mirrors the mail settings used elsewhere on the billing instance.
type SMTPConfig struct {
	Host string
	Port string
	User string
	Pass string
	From string
	// ReplyTo is where a customer lands when they hit "Reply" on an invoice.
	// The From address is pinned to the SMTP login (Proton only sends as
	// addresses that exist in the account), so this is how we stay reachable
	// without provisioning a second mailbox. Empty = header omitted.
	ReplyTo string
}

// Issuer signs and delivers license keys.
type Issuer struct {
	privateKeyPEM string
	smtp          SMTPConfig

	// signatures liefert die im Panel gespeicherte Signatur (signature.go). nil =
	// immer DefaultSignature.
	signatures SignatureSource
}

func NewIssuer(privateKeyPEM string, smtpCfg SMTPConfig) *Issuer {
	return &Issuer{privateKeyPEM: privateKeyPEM, smtp: smtpCfg}
}

// Enabled reports whether key signing is configured. On a customer's
// self-hosted instance the signing key is absent and issuance must not be
// attempted — only the billing instance holds it.
func (i *Issuer) Enabled() bool { return i != nil && i.privateKeyPEM != "" }

// Request describes one license to issue BY HAND — the admin CLI signing a key for
// which no licence row exists.
//
// Everything that has a row behind it uses LicenceRequest instead. See
// renewalToken below for why that is a separate type and not a field anyone may set.
type Request struct {
	OrgName  string // shown inside the key; also the customer's company name
	Email    string
	Interval string // "year" or "month"
	Trial    bool   // provisional key issued at invoice time, before payment lands (Plan.TrialDays)

	// renewalToken lets the customer's instance fetch its next key by itself.
	//
	// Without it the mail hands over a key that expires and nothing else — the
	// customer would have to paste a new one by hand, while .env.example and the
	// docs promise "kein manueller Eingriff bei Verlängerungen". Worse, the token
	// travels INSIDE the key (license.payload.RenewalToken): an instance that is
	// handed a key without one loses the only copy it had, because tryRefresh
	// replaces the key it is holding. AutoRefresher.currentToken() then returns "",
	// the refresher marks itself failing and never calls again, and the instance
	// goes dark after the paid period — while the customer is fully paid up.
	//
	// It is UNEXPORTED on purpose. As an exported field it had to be remembered at
	// six call sites; two of them forgot it (GetLicense's re-sign and the
	// expiring-key sweep) and nothing failed loudly. The only way to set it now is
	// ForLicence, whose signature cannot be satisfied without it.
	renewalToken string

	// seat marks a key that an MSP provisioned FOR ITS END CUSTOMER. That recipient
	// paid us nothing and never saw an order confirmation, so the payment wording
	// must not reach them. Set by LicenceRequest.ForSeat.
	seat bool
}

// LicenceRequest is a Request with a licence ROW behind it: every key that
// billing_licenses can ever renew.
//
// The renewal token is a constructor argument rather than a struct field because
// forgetting it is silent and terminal (see Request.renewalToken). A field can be
// omitted; an argument cannot. That is the whole reason this type exists — it is not
// an abstraction, it is a compiler check.
type LicenceRequest struct{ r Request }

// ForLicence builds the signing request for one licence row.
//
// renewalToken is the ROW's own token (billing_licenses.renewal_token), never the
// subscription id: an MSP's ten seats are ten tokens against one subscription, and
// keying on the subscription would hand all ten instances the MSP's own key.
func ForLicence(renewalToken, orgName, email, interval string) LicenceRequest {
	return LicenceRequest{r: Request{
		OrgName:      orgName,
		Email:        email,
		Interval:     interval,
		renewalToken: renewalToken,
	}}
}

// AsTrial marks the provisional key that goes out WITH the invoice, before the money
// lands. The mail then promises the full key on payment instead of claiming one.
func (l LicenceRequest) AsTrial() LicenceRequest {
	l.r.Trial = true
	return l
}

// ForSeat marks a key an MSP provisioned for one of its end customers, so the mail
// stops telling that recipient their payment arrived.
func (l LicenceRequest) ForSeat() LicenceRequest {
	l.r.seat = true
	return l
}

// SignUntil produces a key that expires exactly when the caller says.
//
// Real sales use this, not Sign: the expiry must be capped at the period the customer
// actually paid for (lexware.Entitlement). Deriving it from the interval instead would
// let a customer who stopped paying keep renewing forever — the subscription's status
// stays "paid" once it has ever been paid.
func (i *Issuer) SignUntil(l LicenceRequest, expires time.Time) (string, error) {
	if !i.Enabled() {
		return "", fmt.Errorf("licensing: no signing key configured (VAKT_LICENSE_PRIVATE_KEY_FILE or VAKT_LICENSE_PRIVATE_KEY)")
	}
	if l.r.renewalToken == "" {
		// Unreachable through ForLicence with a real row (renewal_token is NOT NULL
		// DEFAULT gen_random_uuid()). Loud rather than silent anyway: a token-less key
		// on a row-backed path is the failure this type exists to prevent, and the
		// callers all fall back to serving the key the customer already holds.
		return "", fmt.Errorf("licensing: refusing to sign a licence-row key with no renewal token")
	}
	return license.SignWithToken(i.privateKeyPEM, "pro", i.orgOf(l.r), l.r.renewalToken, features.ProTier, &expires)
}

// Sign produces the license key without sending mail. The admin CLI path: no licence
// row, therefore no renewal token, therefore no auto-renewal — and the mail leaves the
// auto-renewal section out instead of pointing at a token that does not exist.
func (i *Issuer) Sign(r Request) (string, error) {
	key, _, err := i.sign(r)
	return key, err
}

// orgOf is what gets embedded in the key and shown to the customer. The email is
// the fallback so a key is never signed for an empty organisation.
func (i *Issuer) orgOf(r Request) string {
	if org := strings.TrimSpace(r.OrgName); org != "" {
		return org
	}
	return r.Email
}

// sign returns the key AND the moment it stops working.
//
// Issue needs both, because the mail names the expiry date. Deriving that date a
// second time inside sendMail would be a second place to get it wrong — and the
// mail would eventually promise something the key does not do.
func (i *Issuer) sign(r Request) (string, time.Time, error) {
	if !i.Enabled() {
		return "", time.Time{}, fmt.Errorf("licensing: no signing key configured (VAKT_LICENSE_PRIVATE_KEY_FILE or VAKT_LICENSE_PRIVATE_KEY)")
	}
	status := ""
	if r.Trial {
		status = "trialing"
	}
	expiry := license.KeyExpiry(r.Interval, status)
	key, err := license.SignWithToken(i.privateKeyPEM, "pro", i.orgOf(r), r.renewalToken, features.ProTier, &expiry)
	return key, expiry, err
}

// termOf names the period the customer actually bought.
//
// The mail used to say "volle Jahreslaufzeit" no matter what was sold. A customer on
// the Monatslizenz paid 299 €, read that he was getting a full year, and received a
// key that dies after 30 days. The Interval sat in the Request the whole time — the
// text simply ignored it.
//
// The branch mirrors license.KeyExpiry exactly (year, else month). If the two ever
// disagree, the mail is the one that lies.
func termOf(interval string) string {
	if interval == "year" {
		return "ein volles Jahr"
	}
	return "einen vollen Monat"
}

// IssueUntil signs a key with an explicit expiry and mails it. This is what a real
// sale uses — the expiry is capped at the period the customer actually paid for.
func (i *Issuer) IssueUntil(l LicenceRequest, expires time.Time, invoicePDF []byte, invoiceName string) (string, error) {
	key, err := i.SignUntil(l, expires)
	if err != nil {
		return "", err
	}
	if err := i.sendMail(l.r, key, expires, invoicePDF, invoiceName); err != nil {
		return key, err
	}
	return key, nil
}

// SendLicence mails a key that SignUntil produced. Split from IssueUntil for callers
// that must persist the key BEFORE it goes out (lexware settle: the key is stored in
// the same transaction that marks the invoice paid, and only a committed key is
// mailed).
func (i *Issuer) SendLicence(l LicenceRequest, key string, expires time.Time) error {
	return i.sendMail(l.r, key, expires, nil, "")
}

// SendLicenceWithInvoice mails a stored key together with its invoice PDF — the first
// mail of a sale (invoice + provisional key). Split from IssueUntil for the same reason
// as SendLicence: the key is stored before it goes out, and a failed send can be retried
// with the very same key.
func (i *Issuer) SendLicenceWithInvoice(l LicenceRequest, key string, expires time.Time, invoicePDF []byte, invoiceName string) error {
	return i.sendMail(l.r, key, expires, invoicePDF, invoiceName)
}

// Issue signs a key and mails it to the customer. If invoicePDF is non-empty it
// is attached — so the invoice and the key that unlocks the product arrive in
// one message, from us, rather than the customer chasing two senders.
//
// Hand-signed keys only (admin CLI); everything with a licence row uses IssueUntil,
// because only that path can be given the row's renewal token.
func (i *Issuer) Issue(r Request, invoicePDF []byte, invoiceName string) (string, error) {
	key, expires, err := i.sign(r)
	if err != nil {
		return "", err
	}
	if err := i.sendMail(r, key, expires, invoicePDF, invoiceName); err != nil {
		// The key is signed and valid at this point; the caller must persist it
		// even though delivery failed, otherwise a retry would mint a second key.
		return key, fmt.Errorf("send license mail: %w", err)
	}
	return key, nil
}

func (i *Issuer) sendMail(r Request, key string, expires time.Time, pdf []byte, pdfName string) error {
	subject, body := licenseMailSigned(r, key, expires, i.Signature())
	return i.Send(r.Email, subject, body, pdf, pdfName)
}

// licenseMail builds the mail with the default signature — what the content tests
// read. The send path uses licenseMailSigned with the signature from the panel.
func licenseMail(r Request, key string, expires time.Time) (subject, body string) {
	return licenseMailSigned(r, key, expires, DefaultSignature)
}

// licenseMailSigned builds the mail. Pure on purpose: it is the only claim we make to
// a paying customer about what he just bought, and a function that needs an SMTP
// server to run is a function nobody tests.
func licenseMailSigned(r Request, key string, expires time.Time, sig string) (subject, body string) {
	// Zwei Mails, zwei Texte. Der Nicht-Trial-Fall ist die Mail NACH dem
	// Zahlungseingang — sie traegt keinen Anhang mehr, weil die Rechnung schon
	// mit der ersten Mail rausging. Ein "anbei findest du deine Rechnung" haette
	// den Kunden vergeblich nach einem Anhang suchen lassen.
	//
	// Beide nennen das echte Ablaufdatum des mitgeschickten Schluessels. Eine
	// Laufzeit-Floskel ("volle Jahreslaufzeit") stand hier frueher fest im Text und
	// war fuer jeden Monatskunden schlicht falsch; ein Datum kann gar nicht erst
	// vom ausgestellten Schluessel abweichen, weil es aus ihm stammt.
	until := expires.Format("02.01.2006")

	subject = "Deine Vakt Pro Lizenz — Zahlung eingegangen"
	intro := "deine Zahlung ist eingegangen — vielen Dank. Hier ist dein Lizenzschlüssel für " + termOf(r.Interval) + ".\r\n\r\n" +
		"Er ersetzt den vorläufigen Schlüssel aus der Mail mit deiner Rechnung: einfach in deiner Instanz eintragen, dann läuft die Lizenz bis zum " + until + "."
	switch {
	case r.seat:
		// Dritter Text, dritter Empfaenger. Dieser hier ist der ENDKUNDE EINES MSP:
		// sein Dienstleister hat den Platz fuer ihn eingerichtet. Er hat nie an uns
		// gezahlt, nie eine Auftragsbestaetigung gesehen und nie einen
		// 45-Tage-Schluessel gehabt — der Zahlungstext behauptete ihm gegenueber
		// also drei Dinge, von denen keines stimmte, in der einzigen Mail, die er je
		// von uns bekommt.
		//
		// Und keine Laufzeit-Floskel: ein Sitzschluessel endet, wenn die bezahlte
		// Periode DES MSP endet (lexware.Entitlement), nicht nach einem vollen Jahr
		// oder Monat. Wer drei Monate nach dem Jahreskauf einen Platz bekommt, haelt
		// einen 9-Monats-Schluessel. Genannt wird deshalb nur das Datum — das kann
		// vom ausgestellten Schluessel gar nicht erst abweichen, weil es aus ihm
		// stammt.
		subject = "Deine Vakt Pro Lizenz"
		intro = "dein Zugang zu Vakt Pro ist eingerichtet — dein IT-Dienstleister hat ihn für dich bereitgestellt.\r\n\r\n" +
			"Hier ist dein Lizenzschlüssel: einfach in deiner Instanz eintragen, dann läuft die Lizenz bis zum " + until + "."
	case r.Trial:
		subject = "Deine Vakt Pro Lizenz (vorläufig, bis zum Zahlungseingang)"
		intro = "vielen Dank für deinen Auftrag. Anbei findest du deine Rechnung.\r\n\r\n" +
			"Damit du sofort loslegen kannst, liegt schon jetzt ein Lizenzschlüssel bei — er läuft bis zum " + until + ". " +
			"Sobald deine Zahlung eingegangen ist, bekommst du automatisch den Schlüssel für " + termOf(r.Interval) + ". " +
			"Du musst dafür nichts tun."
	}

	// Auto-renewal. Only meaningful when the key came from a quote request — the
	// CLI signs keys that have no row to renew against.
	renewal := ""
	if r.renewalToken != "" {
		renewal = fmt.Sprintf(`
Damit sich die Lizenz künftig von selbst verlängert, trage zusätzlich ein:
  VAKT_LICENSE_TOKEN=%s

Deine Instanz holt sich damit einmal täglich den aktuellen Schlüssel. Bei einer
Verlängerung musst du dann nichts mehr eintragen. Übertragen wird ausschließlich
dieser Token — keine Daten aus deiner Instanz. Der Token ist optional; ohne ihn
funktioniert alles wie gewohnt, nur der Schlüsselwechsel bleibt manuell.
`, r.renewalToken)
	}

	body = fmt.Sprintf(`Hallo,

%s

Dein Lizenzschlüssel:

%s

So aktivierst du ihn:
  1. In deiner Vakt-Instanz auf "Einstellungen" → "Lizenz"
  2. Schlüssel einfügen, speichern — fertig.

Alternativ per Umgebungsvariable in der .env deiner Instanz:
  VAKT_LICENSE_KEY=%s
%s
Fragen? Antworte einfach auf diese Mail.
`, intro, key, key, renewal)

	return subject, Signed(body, sig)
}

// Send delivers one mail. It is the only place that talks to SMTP.
//
// Extracted from sendMail so a renewal invoice — which carries no key, because the
// key is only issued once the money lands — reuses the exact same hardened
// delivery instead of a second copy that would drift. The header sanitising below
// is the whole reason: the company name arrives from a PUBLIC web form, and an
// unsanitised "\r\nBcc:" in it would turn this into an open relay.
func (i *Issuer) Send(toAddr, subject, body string, pdf []byte, pdfName string) error {
	from := mailhdr.Sanitize(i.smtp.From)
	to := mailhdr.Sanitize(toAddr)
	subj := mailhdr.Sanitize(subject)
	replyTo := ""
	if i.smtp.ReplyTo != "" {
		replyTo = "Reply-To: " + mailhdr.Sanitize(i.smtp.ReplyTo) + "\r\n"
	}

	var msg strings.Builder
	if len(pdf) > 0 {
		const boundary = "vakt-license-boundary-8f3a1c"
		msg.WriteString("From: " + from + "\r\n")
		msg.WriteString("To: " + to + "\r\n")
		msg.WriteString(replyTo)
		msg.WriteString("Subject: " + subj + "\r\n")
		msg.WriteString("MIME-Version: 1.0\r\n")
		msg.WriteString("Content-Type: multipart/mixed; boundary=\"" + boundary + "\"\r\n\r\n")

		msg.WriteString("--" + boundary + "\r\n")
		msg.WriteString("Content-Type: text/plain; charset=\"utf-8\"\r\n\r\n")
		msg.WriteString(body + "\r\n")

		msg.WriteString("--" + boundary + "\r\n")
		msg.WriteString("Content-Type: application/pdf\r\n")
		msg.WriteString("Content-Transfer-Encoding: base64\r\n")
		msg.WriteString("Content-Disposition: attachment; filename=\"" + mailhdr.Sanitize(pdfName) + "\"\r\n\r\n")
		msg.WriteString(chunk76(base64.StdEncoding.EncodeToString(pdf)))
		msg.WriteString("\r\n--" + boundary + "--\r\n")
	} else {
		msg.WriteString("From: " + from + "\r\n")
		msg.WriteString("To: " + to + "\r\n")
		msg.WriteString(replyTo)
		msg.WriteString("Subject: " + subj + "\r\n")
		msg.WriteString("MIME-Version: 1.0\r\n")
		msg.WriteString("Content-Type: text/plain; charset=\"utf-8\"\r\n\r\n")
		msg.WriteString(body)
	}

	var auth smtp.Auth
	if i.smtp.User != "" {
		auth = smtp.PlainAuth("", i.smtp.User, i.smtp.Pass, i.smtp.Host)
	}
	return SendMail(i.smtp.Host+":"+i.smtp.Port, auth, i.smtp.From, []string{toAddr}, []byte(msg.String()))
}

// chunk76 wraps base64 at 76 characters, as RFC 2045 requires. Some MTAs reject
// or mangle longer lines, which would corrupt the attached invoice.
func chunk76(s string) string {
	var b strings.Builder
	for len(s) > 76 {
		b.WriteString(s[:76])
		b.WriteString("\r\n")
		s = s[76:]
	}
	b.WriteString(s)
	return b.String()
}
