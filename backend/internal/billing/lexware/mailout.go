// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/billing/licensing"
)

// Mailstatus im Geldweg (Migration 277, billing_mail_outbox).
//
// Jede Mail, die zu einer Rechnung gehört, wird in DERSELBEN Transaktion vorgemerkt wie
// die Rechnungs- bzw. Schlüsselzeile und erst nach dem Commit verschickt. Vorher ging sie
// ohne Spur raus: Starb der Prozess zwischen Commit und Versand oder scheiterte der
// Versand, war der Schlüssel gespeichert, und nichts merkte, dass der Kunde ihn nie bekam.
//
// Zustände einer Zeile:
//
//	pending   noch zu senden — der Abgleich (pollOnce, alle 30 min) holt sie nach
//	sending   beansprucht; der Versand läuft oder der Prozess ist MITTEN im Versand
//	          gestorben. Hängt sie länger als mailStuckAfter, meldet der Alarm sie
//	          (alerts.go); nach mailAbandonAfter gilt der Versand als abgebrochen und
//	          die Zeile geht zurück auf pending (bzw. failed, wenn die Versuche aufgebraucht
//	          sind).
//	sent      verschickt — automatisch (eine Rechnungs-Mail nur MIT PDF, siehe
//	          invoicePDFForMail), oder ein Mensch hat im Panel nachgesendet
//	          („Schlüssel erneut schicken", „Zahlungserinnerung"; markHandSent)
//	failed    maxMailAttempts Fehlversuche — Alarm, ein Mensch übernimmt
//
// Abwägung beim abgebrochenen Versand: Er kann schon draußen sein. Ihn nie zu wiederholen
// hieße aber, dass ein Kunde ohne Schlüssel bleibt, bis jemand den Alarm liest. Die Mail
// trägt nur Gespeichertes (derselbe Schlüssel, dieselbe Rechnung): Eine zweite, gleiche
// Mail stört, ein fehlender Schlüssel kostet den Kunden die Lizenz. Deshalb wird nach
// mailAbandonAfter wiederholt. Doppelt gehen kann eine Mail damit nur in zwei seltenen
// Fällen: Der Prozess stirbt zwischen SMTP-Annahme und Statuswechsel, oder der Server
// nimmt die Mail an und meldet danach einen Fehler. In beiden Fällen kommt derselbe
// Inhalt, nie ein zweiter Schlüssel. Zwei gleichzeitige Läufe verschicken sie nie
// doppelt: Nur pending → sending wird beansprucht (bedingtes UPDATE, ein Gewinner).

const (
	mailFirstInvoice   = "first_invoice"   // Erstrechnung + vorläufiger Schlüssel
	mailRenewalInvoice = "renewal_invoice" // Folgerechnung
	mailFullKey        = "full_key"        // Vollschlüssel nach der Zahlung

	// maxMailAttempts: so oft versucht der Abgleich eine Mail, bevor sie als failed an
	// einen Menschen geht. Bei 30 min Takt sind das gut zwei Stunden.
	maxMailAttempts = 5

	// mailStuckAfter: So lange darf ein Versand laufen (SMTP-Zeitlimit 30 s), bevor der
	// Alarm ihn als hängend meldet.
	mailStuckAfter = "10 minutes"

	// mailAbandonAfter: Danach gilt ein hängender Versand als abgebrochen und wird
	// wiederholt (Abwägung oben).
	mailAbandonAfter = "1 hour"
)

// enqueueMail merkt eine Mail vor — im Aufrufer-Transaktionskontext. Eine zweite
// Vormerkung derselben Art für dieselbe Rechnung legt nichts an (UNIQUE) und liefert die
// bestehende Zeile.
func enqueueMail(ctx context.Context, tx pgx.Tx, invoiceRowID, kind string) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `
		INSERT INTO billing_mail_outbox (invoice_id, kind) VALUES ($1::uuid, $2)
		ON CONFLICT (invoice_id, kind) DO UPDATE SET kind = EXCLUDED.kind
		RETURNING id::text`, invoiceRowID, kind).Scan(&id)
	return id, err
}

// deliverMail versendet EINE vorgemerkte Mail. nil = verschickt, oder nichts mehr zu tun
// (die Zeile war nicht pending: ein anderer Lauf hat sie, oder sie ist schon raus).
func (h *Handler) deliverMail(ctx context.Context, outboxID string) error {
	if outboxID == "" {
		return errors.New("billing: no mail queued")
	}
	var invoiceRowID, kind string
	var attempts int
	err := h.db.QueryRow(ctx, `
		UPDATE billing_mail_outbox
		   SET status = 'sending', attempts = attempts + 1, updated_at = NOW()
		 WHERE id = $1::uuid AND status = 'pending'
		RETURNING invoice_id::text, kind, attempts`, outboxID).Scan(&invoiceRowID, &kind, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("claim mail: %w", err)
	}

	sendErr := h.sendQueued(ctx, invoiceRowID, kind)

	// Eigener Kontext: Das Ergebnis muss in die DB, auch wenn der Aufrufer schon weg ist —
	// sonst bliebe eine verschickte Mail auf sending (Alarm) oder eine gescheiterte darauf
	// (nie wiederholt).
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	if sendErr == nil {
		//idempotent: Statuswechsel der eben beanspruchten Zeile; 0 Zeilen nur, wenn ein Mensch sie inzwischen erledigt hat
		if _, err := h.db.Exec(wctx, `
			UPDATE billing_mail_outbox SET status = 'sent', updated_at = NOW() WHERE id = $1::uuid`,
			outboxID); err != nil {
			log.Error().Err(err).Str("mail_id", outboxID).
				Msg("billing: mail sent but not marked — it stays on sending and raises an alarm, it is NOT resent")
		}
		if kind == mailFullKey {
			h.sendPortalLink(ctx, invoiceRowID)
		}
		log.Info().Str("mail_id", outboxID).Str("kind", kind).Int("attempt", attempts).
			Msg("billing: customer mail sent")
		return nil
	}

	next := "pending"
	if attempts >= maxMailAttempts {
		next = "failed"
	}
	//idempotent: Statuswechsel der eben beanspruchten Zeile; 0 Zeilen nur, wenn ein Mensch sie inzwischen erledigt hat
	if _, err := h.db.Exec(wctx, `
		UPDATE billing_mail_outbox SET status = $2, updated_at = NOW()
		 WHERE id = $1::uuid AND status = 'sending'`,
		outboxID, next); err != nil {
		log.Error().Err(err).Str("mail_id", outboxID).Msg("billing: mail failed and could not be marked")
	}
	log.Error().Err(sendErr).Str("mail_id", outboxID).Str("kind", kind).Int("attempt", attempts).
		Str("next", next).Msg("billing: customer mail failed")
	return sendErr
}

// retryPendingMails holt ausstehende Mails nach. Läuft im Zahlungs-Abgleich.
func (h *Handler) retryPendingMails(ctx context.Context) {
	if h.db == nil || !h.issuer.Enabled() {
		return
	}
	// Abgebrochene Versände (Abwägung oben) zurück in die Warteschlange — oder auf
	// failed, wenn die Versuche aufgebraucht sind.
	//idempotent: Aufräumen, 0 Zeilen ist der Normalfall
	if _, err := h.db.Exec(ctx, `
		UPDATE billing_mail_outbox
		   SET status = CASE WHEN attempts >= $1 THEN 'failed' ELSE 'pending' END, updated_at = NOW()
		 WHERE status = 'sending' AND updated_at < NOW() - INTERVAL '`+mailAbandonAfter+`'`,
		maxMailAttempts); err != nil {
		log.Error().Err(err).Msg("billing: abandoned mails could not be requeued")
	}
	rows, err := h.db.Query(ctx, `
		SELECT id::text FROM billing_mail_outbox WHERE status = 'pending' ORDER BY created_at`)
	if err != nil {
		log.Error().Err(err).Msg("billing: pending mails query")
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
		_ = h.deliverMail(ctx, id) // Ergebnis steht in der Zeile, Fehler sind geloggt
	}
}

// sendQueued baut die Mail aus dem, was gespeichert ist, und schickt sie. Gespeichert,
// nicht neu erzeugt: Ein Wiederholungsversuch verschickt genau den Schlüssel, der in der
// Datenbank steht — nie einen zweiten.
func (h *Handler) sendQueued(ctx context.Context, invoiceRowID, kind string) error {
	var subID, lexwareID, company, email, interval string
	var periodStart, periodEnd time.Time
	if err := h.db.QueryRow(ctx, `
		SELECT i.subscription_id::text, i.lexware_invoice_id, i.period_start, i.period_end,
		       s.company_name, s.email, s.interval
		  FROM billing_invoices i
		  JOIN billing_quote_requests s ON s.id = i.subscription_id
		 WHERE i.id = $1::uuid`, invoiceRowID).
		Scan(&subID, &lexwareID, &periodStart, &periodEnd, &company, &email, &interval); err != nil {
		return fmt.Errorf("load invoice for mail: %w", err)
	}

	switch kind {
	case mailRenewalInvoice:
		pdf, err := h.invoicePDFForMail(ctx, lexwareID)
		if err != nil {
			return err
		}
		return h.issuer.Send(email, "Deine Vakt-Rechnung für den nächsten Zeitraum",
			renewalInvoiceMail(periodStart, periodEnd, h.issuer.Signature()), pdf, "Rechnung-Vakt.pdf")

	case mailFirstInvoice, mailFullKey:
		// Die Lizenz des Kunden — dieselbe Zeile, die Freigabe und settle beschreiben.
		var token, key, licKind string
		var expires time.Time
		if err := h.db.QueryRow(ctx, `
			SELECT renewal_token::text, license_key, expires_at, kind FROM billing_licenses
			 WHERE subscription_id = $1::uuid AND org_name = $2
			 ORDER BY created_at ASC LIMIT 1`, subID, company).
			Scan(&token, &key, &expires, &licKind); err != nil {
			return fmt.Errorf("load licence for mail: %w", err)
		}
		if key == "" {
			return errors.New("billing: licence has no stored key")
		}
		l := licensing.ForLicence(token, company, email, interval)
		if kind == mailFullKey {
			return h.issuer.SendLicence(l, key, expires)
		}
		if licKind == "trial" {
			l = l.AsTrial()
		}
		pdf, err := h.invoicePDFForMail(ctx, lexwareID)
		if err != nil {
			return err
		}
		return h.issuer.SendLicenceWithInvoice(l, key, expires, pdf, "Rechnung-Vakt-Pro.pdf")
	}
	return fmt.Errorf("billing: unknown mail kind %q", kind)
}

// markHandSent: Ein Mensch hat im Panel nachgesendet. Offene Mails dieser Art (ausstehend,
// hängend, gescheitert) gelten damit als erledigt — sonst käme der Alarm jeden Tag, und
// der Abgleich schickte womöglich hinterher noch einmal dasselbe. where ist eine FESTE
// Bedingung aus diesem Paket (nie Nutzereingabe) auf die Rechnungszeile i.
func (h *Handler) markHandSent(ctx context.Context, where, arg string, kinds ...string) {
	//idempotent: 0 Zeilen, wenn nichts offen war — der Normalfall
	if _, err := h.db.Exec(ctx, `
		UPDATE billing_mail_outbox o SET status = 'sent', updated_at = NOW()
		  FROM billing_invoices i
		 WHERE i.id = o.invoice_id AND `+where+`
		   AND o.kind = ANY($2::text[]) AND o.status <> 'sent'`, arg, kinds); err != nil {
		log.Error().Err(err).Msg("billing: hand-sent mail could not be marked — the alarm may repeat")
	}
}

// errNoInvoicePDF: Die Rechnung ist (noch) nicht als PDF abrufbar.
var errNoInvoicePDF = errors.New("billing: invoice pdf not available")

// invoicePDFForMail holt das PDF für eine Mail mit Rechnungsbezug. Ohne PDF gibt es
// einen Fehler, und die Mail geht NICHT raus: Ihr Text sagt „anbei die Rechnung“, und
// als sent markiert gälte sie als zugestellt, obwohl der Kunde nie eine Rechnung bekam.
// Der Fehler läuft durch den normalen Fehlerweg von deliverMail — die Zeile bleibt
// pending, der Abgleich versucht es erneut (Lexware rendert das PDF oft erst nach
// einigen Sekunden, oder die API ist kurz weg), nach maxMailAttempts wird sie failed und
// löst den Alarm aus. Das kostet bei der Erstrechnung den vorläufigen Schlüssel um bis zu
// zwei Stunden; eine Mail ohne Rechnung, die als erledigt gilt, kostet die Zahlung.
func (h *Handler) invoicePDFForMail(ctx context.Context, lexwareID string) ([]byte, error) {
	if !h.client.Enabled() {
		return nil, errNoInvoicePDF
	}
	pdf, err := h.client.InvoicePDF(ctx, lexwareID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNoInvoicePDF, err)
	}
	if len(pdf) == 0 {
		return nil, errNoInvoicePDF
	}
	return pdf, nil
}

// renewalInvoiceMail ist der Text der Folgerechnung. Rein, damit Erstversand und
// Wiederholung denselben Text schicken.
func renewalInvoiceMail(from, to time.Time, sig string) string {
	return licensing.Signed(fmt.Sprintf(`Hallo,

anbei die Rechnung für den nächsten Abrechnungszeitraum (%s – %s).

Dein aktueller Lizenzschlüssel bleibt bis zum Zahlungseingang gültig — du musst
nichts tun und es geht nichts aus. Sobald die Zahlung da ist, verlängert sich die
Lizenz automatisch.

Du möchtest nicht verlängern? Antworte einfach auf diese Mail, dann beenden wir
das Abo zum Ende des laufenden Zeitraums.
`, from.Format("02.01.2006"), to.Format("02.01.2006")), sig)
}

// portalLinkMail ist der Text der Mail mit dem Link zur MSP-Lizenzverwaltung. Rein,
// damit der Text ohne SMTP prüfbar ist.
func portalLinkMail(quantity int, link, sig string) string {
	return licensing.Signed("Hallo,\n\nihr habt "+fmt.Sprint(quantity)+" Vakt-Pro-Lizenzen gekauft.\n\n"+
		"Unter diesem Link seht ihr, wie viele Plätze noch frei sind, und stellt euch die\n"+
		"Schlüssel für eure Kunden selbst aus — ihr müsst uns dafür nicht schreiben:\n\n"+
		link+"\n\n"+
		"Der Link ist euer Zugang, bitte behandelt ihn wie ein Passwort. Braucht ihr einen\n"+
		"neuen, sagt Bescheid — dann wird der alte ungültig.\n\n"+
		"Wichtig: Der Name der Organisation wird in den Schlüssel signiert und erscheint in\n"+
		"der Vakt-Instanz eures Kunden. Er lässt sich nachträglich nicht ändern.\n", sig)
}

// sendPortalLink: Mehr als ein Platz heißt MSP (oder eine Gruppe mit mehreren
// Standorten). Sie bekommen nach dem Vollschlüssel einen Self-Service-Link, statt uns für
// jeden Kunden zu schreiben. Hängt am Erfolg der Schlüssel-Mail: Vorher fiel der Link
// still weg, wenn die Schlüssel-Mail scheiterte; jetzt kommt er mit dem Nachholen.
func (h *Handler) sendPortalLink(ctx context.Context, invoiceRowID string) {
	if h.portalLink == nil {
		return
	}
	var subID, email string
	var quantity int
	if err := h.db.QueryRow(ctx, `
		SELECT s.id::text, s.email, s.quantity
		  FROM billing_invoices i JOIN billing_quote_requests s ON s.id = i.subscription_id
		 WHERE i.id = $1::uuid`, invoiceRowID).Scan(&subID, &email, &quantity); err != nil || quantity <= 1 {
		return
	}
	link, err := h.portalLink(ctx, subID)
	if err != nil {
		log.Error().Err(err).Str("subscription_id", subID).Msg("billing: could not create portal link")
		return
	}
	body := portalLinkMail(quantity, link, h.issuer.Signature())
	if err := h.issuer.Send(email, "Eure Vakt-Lizenzverwaltung", body, nil, ""); err != nil {
		log.Error().Err(err).Str("subscription_id", subID).Msg("billing: portal link mail failed")
	}
}
