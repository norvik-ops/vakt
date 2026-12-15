// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"context"
	"fmt"
	"net/smtp"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/billing/licensing"
	"github.com/matharnica/vakt/internal/shared/mailhdr"
)

// Alarm für den Geldweg.
//
// Unklare Lexware-Vorgänge (Freigabe, Umwandeln, Verlängern), Verlängerungen, die nicht
// rausgehen, und Kundenmails, die endgültig scheitern, standen bisher nur im Panel und im
// Log. Eine Verlängerung blieb liegen, bis jemand zufällig das Panel öffnete — und der
// Schlüssel des Kunden lief derweil aus.
//
// Jetzt gehen sie als Mail an dieselbe Adresse wie die Bestell-Benachrichtigung
// (VAKT_BILLING_NOTIFY_EMAIL) und als Gauges an Zabbix (metrics.go).
//
// Die Befunde werden aus dem ZUSTAND abgeleitet, nicht aus einem Ereignis: Ein Abo, das
// seit einem Tag fällig ist und keine Rechnung hat, IST eine gescheiterte Verlängerung —
// egal, ob der Sweep einen Fehler loggte, abstürzte oder das Abo still überging. Ein
// erledigter Befund verschwindet von selbst, sobald der Zustand nicht mehr gilt.
//
// Drosselung: Ein neuer Befund geht sofort raus. Danach erinnert die Mail höchstens
// einmal je alertRemindAfter an alles, was noch offen ist. Ohne das käme bei jedem Lauf
// dieselbe Mail — und eine Mail, die jede Stunde kommt, liest niemand mehr.
//
// Stornierte Rechnungen eines weiterlaufenden Abos ohne Ersatzrechnung und Rechnungen,
// die ohne Geld ausgeglichen sind (Gutschrift), stehen seit 2026-12-15 ebenfalls hier.
//
// Was hier NICHT geprüft wird: Stornos mit ausgestelltem Schlüssel (das meldet der
// Lexware-Abgleich als vakt_billing_drift_severe), offene oder überfällige Rechnungen
// (vakt_billing_invoices_overdue) und ob die Alarm-Mail selbst ankommt.

const (
	// alertRemindAfter: frühestens so lange nach der letzten Alarm-Mail kommt die
	// Erinnerung an noch offene Befunde.
	alertRemindAfter = 24 * time.Hour

	// renewalOverdueAfter: So lange darf ein Abo fällig sein, ohne dass eine Rechnung
	// entsteht. Der Sweep läuft alle 6 h und einmal beim Start — nach einem Tag hat er
	// es mehrfach vergeblich versucht.
	renewalOverdueAfter = "1 day"
)

// billingAlert ist ein offener Befund. Key ist stabil, solange der Befund besteht.
type billingAlert struct {
	Key  string
	Kind string // unclear | renewal | mail | unpaid
	Text string
}

// alertCounts geht an die Metriken.
type alertCounts struct {
	unclear, renewals, mails int64
}

// collectAlerts liest alle offenen Befunde.
func (h *Handler) collectAlerts(ctx context.Context) ([]billingAlert, alertCounts, error) {
	var out []billingAlert
	var n alertCounts

	// 1. Unklare oder hängende Lexware-Vorgänge — dieselbe Regel wie im Panel
	//    (admin/delete.go unclearSQL, claimStaleAfter = 10 Minuten).
	rows, err := h.db.Query(ctx, `
		SELECT s.id::text, s.company_name,
		       CASE WHEN s.status IN ('approving', 'approval_unclear') THEN 'Freigabe'
		            WHEN s.lexware_claim IN ('converting', 'convert_unclear') THEN 'Umwandlung'
		            ELSE 'Verlängerung' END
		  FROM billing_quote_requests s
		 WHERE s.status = 'approval_unclear'
		    OR (s.status = 'approving' AND s.claimed_at < NOW() - INTERVAL '10 minutes')
		    OR s.lexware_claim IN ('renew_unclear', 'convert_unclear')
		    OR (s.lexware_claim IN ('renewing', 'converting') AND s.claimed_at < NOW() - INTERVAL '10 minutes')
		 ORDER BY s.created_at`)
	if err != nil {
		return nil, n, fmt.Errorf("unclear claims: %w", err)
	}
	for rows.Next() {
		var id, company, what string
		if err := rows.Scan(&id, &company, &what); err != nil {
			rows.Close()
			return nil, n, err
		}
		n.unclear++
		out = append(out, billingAlert{Key: "unclear:" + id + ":" + what, Kind: "unclear",
			Text: what + " unklar — " + company + " (Abo " + id + "). Womöglich steht eine Rechnung in " +
				"Lexware, von der Vakt nichts weiß. In Lexware nachsehen, dann im Panel zurücksetzen."})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, n, err
	}

	// 2. Verlängerungen, die nicht rausgehen: bezahlt, nicht gekündigt, seit über einem
	//    Tag fällig — und keine Rechnung dazu (renewInvoice setzt next_invoice_at beim
	//    Erfolg auf NULL). Ein unklarer Anspruch steht schon unter 1.
	rows, err = h.db.Query(ctx, `
		SELECT s.id::text, s.company_name, s.next_invoice_at
		  FROM billing_quote_requests s
		 WHERE s.status = 'paid' AND s.cancelled_at IS NULL
		   AND s.next_invoice_at IS NOT NULL
		   AND s.next_invoice_at < NOW() - INTERVAL '`+renewalOverdueAfter+`'
		   AND s.lexware_claim IS NULL
		 ORDER BY s.next_invoice_at`)
	if err != nil {
		return nil, n, fmt.Errorf("overdue renewals: %w", err)
	}
	for rows.Next() {
		var id, company string
		var due time.Time
		if err := rows.Scan(&id, &company, &due); err != nil {
			rows.Close()
			return nil, n, err
		}
		n.renewals++
		out = append(out, billingAlert{Key: "renewal:" + id, Kind: "renewal",
			Text: "Verlängerung geht nicht raus — " + company + " (Abo " + id + "), fällig seit " +
				due.Format("02.01.2006") + ". Ohne Rechnung läuft der Schlüssel des Kunden aus. " +
				"Grund steht im Log (subscription_id); häufig: USt-IdNr. per VIES nicht bestätigt " +
				"oder kein Lexware-Kontakt."})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, n, err
	}

	// 3. Kundenmails im Geldweg, die endgültig gescheitert sind oder mitten im Versand
	//    hängen (mailout.go).
	rows, err = h.db.Query(ctx, `
		SELECT o.id::text, o.kind, o.status, o.attempts, s.company_name, i.lexware_invoice_id
		  FROM billing_mail_outbox o
		  JOIN billing_invoices i ON i.id = o.invoice_id
		  JOIN billing_quote_requests s ON s.id = i.subscription_id
		 WHERE o.status = 'failed'
		    OR (o.status = 'sending' AND o.updated_at < NOW() - INTERVAL '`+mailStuckAfter+`')
		 ORDER BY o.created_at`)
	if err != nil {
		return nil, n, fmt.Errorf("undelivered mails: %w", err)
	}
	for rows.Next() {
		var id, kind, status, company, invoice string
		var attempts int
		if err := rows.Scan(&id, &kind, &status, &attempts, &company, &invoice); err != nil {
			rows.Close()
			return nil, n, err
		}
		n.mails++
		why := fmt.Sprintf("nach %d Versuchen aufgegeben", attempts)
		if status == "sending" {
			why = "Versand abgebrochen (Neustart?) — kann schon draußen sein, wird NICHT automatisch wiederholt"
		}
		out = append(out, billingAlert{Key: "mail:" + id, Kind: "mail",
			Text: mailKindLabel(kind) + " nicht zugestellt — " + company + " (Rechnung " + invoice + "), " +
				why + ". Im Panel „Schlüssel erneut schicken“ bzw. die Rechnung von Hand senden."})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, n, err
	}

	// 4. Rechnungen, die ausgeglichen sind, ohne dass Geld kam (settle, Payment.Settlement),
	//    solange das Abo weiterläuft:
	//    - 'voided': storniert — in Lexware oder per Gutschrift. Ohne Ersatzrechnung läuft
	//      das Abo ohne Rechnung weiter. Erledigt durch Kündigen oder durch Zuordnen einer
	//      neuen Rechnung (reissue.go legt sie später an).
	//    - 'payment_unclear': teils Geld, teils Gutschrift oder ein unbekannter Posten.
	//      Erledigt durch Kündigen.
	rows, err = h.db.Query(ctx, `
		SELECT i.lexware_invoice_id, i.status, s.id::text, s.company_name
		  FROM billing_invoices i
		  JOIN billing_quote_requests s ON s.id = i.subscription_id
		 WHERE s.cancelled_at IS NULL AND NOT s.is_free
		   AND (i.status = '`+invoicePaymentUnclear+`'
		        -- paid_at IS NULL: nur was nie bezahlt war. Bezahlt und danach storniert
		        -- (Schlüssel liegt beim Kunden) meldet der Abgleich als storniert-mit-key
		        -- (vakt_billing_drift_severe) — hier wäre „kein Vollschlüssel" falsch.
		        OR (i.status = 'voided' AND i.paid_at IS NULL AND NOT EXISTS (
		              SELECT 1 FROM billing_invoices o
		               WHERE o.subscription_id = i.subscription_id AND o.id <> i.id
		                 AND o.created_at > i.created_at)))
		 ORDER BY i.created_at`)
	if err != nil {
		return nil, n, fmt.Errorf("unpaid balanced invoices: %w", err)
	}
	for rows.Next() {
		var invoice, status, subID, company string
		if err := rows.Scan(&invoice, &status, &subID, &company); err != nil {
			rows.Close()
			return nil, n, err
		}
		text := "Rechnung " + invoice + " storniert (in Lexware oder per Gutschrift ausgeglichen) — " +
			company + " (Abo " + subID + ") läuft weiter, ohne dass eine Rechnung offen oder bezahlt ist. " +
			"Kein Vollschlüssel ausgestellt. War es eine Korrektur: die neue Rechnung im Panel zuordnen. " +
			"Sonst: Abo im Panel kündigen."
		if status == invoicePaymentUnclear {
			text = "Zahlung unklar — Rechnung " + invoice + ", " + company + " (Abo " + subID + "): " +
				"In Lexware ausgeglichen, aber nicht nur durch Geld (Gutschrift, Forderungsausfall oder " +
				"unbekannter Posten, Grund im Log). Kein Vollschlüssel ausgestellt. Hat der Kunde bezahlt: " +
				"Buchung in Lexware korrigieren, dann im Panel „Zahlung erneut prüfen“. " +
				"Ist es eine Stornierung: Abo im Panel kündigen."
		}
		out = append(out, billingAlert{Key: "unpaid:" + invoice, Kind: "unpaid", Text: text})
	}
	rows.Close()
	return out, n, rows.Err()
}

func mailKindLabel(kind string) string {
	switch kind {
	case mailFirstInvoice:
		return "Rechnung mit vorläufigem Schlüssel"
	case mailRenewalInvoice:
		return "Folgerechnung"
	case mailFullKey:
		return "Vollschlüssel"
	}
	return kind
}

// checkAlerts ist EIN Lauf: Befunde lesen, Metriken setzen, gedrosselt mailen.
func (h *Handler) checkAlerts(ctx context.Context) {
	alerts, n, err := h.collectAlerts(ctx)
	if err != nil {
		log.Error().Err(err).Msg("billing: alert check failed")
		return
	}
	billingMetrics.claimsUnclear.Store(n.unclear)
	billingMetrics.renewalsOverdue.Store(n.renewals)
	billingMetrics.mailsUndelivered.Store(n.mails)

	keys := make([]string, 0, len(alerts))
	for _, a := range alerts {
		keys = append(keys, a.Key)
	}

	// Erledigtes vergessen, Neues vormerken.
	//idempotent: Aufräumen der Drosselung, 0 Zeilen ist der Normalfall
	if _, err := h.db.Exec(ctx,
		`DELETE FROM billing_alerts WHERE NOT (alert_key = ANY($1::text[]))`, keys); err != nil {
		log.Error().Err(err).Msg("billing: alert bookkeeping (cleanup)")
		return
	}
	if len(alerts) == 0 {
		return
	}
	//idempotent: ON CONFLICT DO NOTHING — bekannte Befunde bleiben unverändert
	if _, err := h.db.Exec(ctx, `
		INSERT INTO billing_alerts (alert_key) SELECT unnest($1::text[])
		ON CONFLICT (alert_key) DO NOTHING`, keys); err != nil {
		log.Error().Err(err).Msg("billing: alert bookkeeping (insert)")
		return
	}

	// Fällig: noch nie gemeldet, oder die letzte Mail ist älter als alertRemindAfter.
	rows, err := h.db.Query(ctx, `
		SELECT alert_key FROM billing_alerts
		 WHERE alert_key = ANY($1::text[])
		   AND (last_mailed_at IS NULL OR last_mailed_at < $2)`, keys, time.Now().Add(-alertRemindAfter))
	if err != nil {
		log.Error().Err(err).Msg("billing: alert bookkeeping (due)")
		return
	}
	due := map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err == nil {
			due[k] = true
		}
	}
	rows.Close()
	if len(due) == 0 {
		return
	}

	// Gemeldet wird alles Offene, nicht nur das Fällige: Die Mail ist das Lagebild.
	if err := h.mailAdmin(alertMail(alerts, due)); err != nil {
		// Nicht als gemeldet markieren — der nächste Lauf versucht es erneut.
		log.Error().Err(err).Int("open", len(alerts)).Msg("billing: alert mail failed")
		return
	}
	//idempotent: Zeitstempel der Drosselung; eine inzwischen gelöschte Zeile ist kein Fehler
	if _, err := h.db.Exec(ctx,
		`UPDATE billing_alerts SET last_mailed_at = NOW() WHERE alert_key = ANY($1::text[])`, keys); err != nil {
		log.Error().Err(err).Msg("billing: alert mail sent but not recorded — it will repeat")
	}
	log.Warn().Int("open", len(alerts)).Int("new_or_due", len(due)).Msg("billing: alert mail sent")
}

// alertMail baut Betreff und Text. Rein, damit der Text testbar ist.
func alertMail(alerts []billingAlert, due map[string]bool) (subject, body string) {
	subject = fmt.Sprintf("[Vakt Billing] %d offene Punkte im Geldweg", len(alerts))
	if len(alerts) == 1 {
		subject = "[Vakt Billing] 1 offener Punkt im Geldweg"
	}
	var b strings.Builder
	b.WriteString("Im Billing gibt es Punkte, die ein Mensch klären muss:\n\n")
	for _, a := range alerts {
		mark := "  - "
		if due[a.Key] {
			mark = "  * "
		}
		b.WriteString(mark + a.Text + "\n\n")
	}
	b.WriteString("(* = neu oder seit über einem Tag offen. Diese Mail kommt bei neuen Punkten sofort,\n" +
		"sonst höchstens einmal am Tag, solange etwas offen ist. Details im Billing-Panel.)\n")
	return subject, b.String()
}

// mailAdmin schickt eine Mail an die Verkäufer-Adresse — dieselbe wie die
// Bestell-Benachrichtigung (notifySeller).
func (h *Handler) mailAdmin(subject, body string) error {
	if h.notifyTo == "" {
		return fmt.Errorf("billing: VAKT_BILLING_NOTIFY_EMAIL is empty — no alert can be sent")
	}
	msg := "From: " + mailhdr.Sanitize(h.smtp.From) + "\r\n" +
		"To: " + mailhdr.Sanitize(h.notifyTo) + "\r\n" +
		"Subject: " + mailhdr.Sanitize(subject) + "\r\n" +
		"Content-Type: text/plain; charset=\"utf-8\"\r\n\r\n" + body
	var auth smtp.Auth
	if h.smtp.User != "" {
		auth = smtp.PlainAuth("", h.smtp.User, h.smtp.Pass, h.smtp.Host)
	}
	return licensing.SendMail(h.smtp.Host+":"+h.smtp.Port, auth, h.smtp.From, []string{h.notifyTo}, []byte(msg))
}

// AlertLoop prüft den Geldweg regelmäßig. Läuft nur auf der Billing-Instanz.
func (h *Handler) AlertLoop(ctx context.Context, every time.Duration) {
	if h.db == nil {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	// Kurz nach dem Start einmal: Die Metriken stehen sonst bis zum ersten Tick auf null.
	first := time.After(time.Minute)
	for {
		select {
		case <-ctx.Done():
			return
		case <-first:
			h.runAlertCheck(ctx)
		case <-t.C:
			h.runAlertCheck(ctx)
		}
	}
}

func (h *Handler) runAlertCheck(ctx context.Context) {
	c, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	h.checkAlerts(c)
}
