// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
)

// Storno mit Neuausstellung (Korrekturrechnung).
//
// Der Abgleich meldet eine stornierte Rechnung, deren Schlüssel schon beim Kunden liegt,
// und sagte bisher: „Korrektur? Dann neue Rechnung stellen — diese Meldung verschwindet,
// sobald sie bezahlt ist." Das trat nie ein: Eine von Hand in Lexware gestellte Rechnung
// landet nicht in billing_invoices, settle ignoriert ihre Zahlung, der Kunde bekommt
// keinen Vollschlüssel, und die Warnung bleibt stehen.
//
// Entscheid (der kleinere korrekte Weg): Der Mensch ordnet die neue Rechnung im Panel
// von Hand zu, über ihre Rechnungsnummer. Automatisch erkennen ginge nur raten — die
// Lexware-Rechnungsliste verknüpft eine neue Rechnung nicht mit der stornierten, und
// „gleicher Kontakt, gleicher Betrag" ist bei einem Kunden mit mehreren Abos nicht
// eindeutig. Eine Panel-Aktion „neu stellen" über renewInvoice wäre die Alternative; sie
// hätte einen zweiten Weg zu finalisierten Rechnungen eröffnet, während die Korrektur
// (andere Anschrift, anderer Empfänger) ohnehin in Lexware passiert.
//
// Zuordnen geht nur, wenn eindeutig ist, dass es dieselbe Leistung ist:
//   - die stornierte Rechnung ist in Vakt als storniert geführt (der Abgleich setzt das),
//   - die neue steht in Lexware, ist nicht storniert und Vakt noch unbekannt,
//   - sie gehört zum selben Lexware-Kontakt wie das Abo,
//   - ihr Bruttobetrag ist derselbe. Damit stimmen Netto, Steuer und Zeitraum, die von
//     der stornierten Zeile übernommen werden. Ein abweichender Betrag (z. B. ein
//     korrigierter Rabatt) wird abgelehnt statt mit falschen Zahlen gebucht.
//
// Danach läuft die neue Rechnung wie jede andere: settle stellt bei Zahlung den
// Vollschlüssel aus, und die Abgleich-Meldung verschwindet, sobald sie bezahlt ist.

// AssignReissuedInvoice ordnet eine in Lexware neu gestellte Rechnung dem Abo der
// stornierten zu. Die Rückgabe ist die Meldung für das Panel.
func (h *Handler) AssignReissuedInvoice(ctx context.Context, voidedInvoiceID, voucherNumber, by string) (string, error) {
	voucherNumber = strings.TrimSpace(voucherNumber)
	if voucherNumber == "" || len(voucherNumber) > 40 {
		return "", errors.New("Bitte die Rechnungsnummer der neuen Rechnung angeben (z. B. RE0042)")
	}
	if !h.client.Enabled() {
		return "", errors.New("Lexware ist auf dieser Instanz nicht konfiguriert")
	}

	var subID, contactID string
	var grossCents int64
	if err := h.db.QueryRow(ctx, `
		SELECT i.subscription_id::text, COALESCE(s.lexware_contact_id, ''), COALESCE(i.gross_amount_cents, 0)
		  FROM billing_invoices i
		  JOIN billing_quote_requests s ON s.id = i.subscription_id
		 WHERE i.lexware_invoice_id = $1 AND i.status = 'voided' AND NOT s.is_free`, voidedInvoiceID).
		Scan(&subID, &contactID, &grossCents); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", errors.New("Diese Rechnung ist in Vakt nicht als storniert geführt — erst den Abgleich laufen lassen")
		}
		return "", fmt.Errorf("Rechnung konnte nicht gelesen werden")
	}
	if contactID == "" || grossCents <= 0 {
		return "", errors.New("Am Abo fehlt der Lexware-Kontakt oder der Betrag der stornierten Rechnung — " +
			"von Hand klären")
	}

	vouchers, err := h.client.Invoices(ctx)
	if err != nil {
		log.Error().Err(err).Msg("billing: reissue — Lexware invoice list")
		return "", errors.New("Lexware antwortet nicht. Später erneut versuchen")
	}
	var match []Voucher
	for _, v := range vouchers {
		if strings.EqualFold(strings.TrimSpace(v.VoucherNumber), voucherNumber) {
			match = append(match, v)
		}
	}
	if len(match) != 1 {
		return "", fmt.Errorf("Rechnung %s gibt es in Lexware nicht (oder nicht eindeutig)", voucherNumber)
	}
	v := match[0]
	switch {
	case v.Voided():
		return "", fmt.Errorf("Rechnung %s ist selbst storniert", voucherNumber)
	case v.ContactID != contactID:
		return "", fmt.Errorf("Rechnung %s gehört zu einem anderen Lexware-Kontakt als dieses Abo", voucherNumber)
	case int64(math.Round(v.TotalAmount*100)) != grossCents:
		return "", fmt.Errorf("Rechnung %s hat einen anderen Betrag (%s) als die stornierte (%s). Zuordnen "+
			"geht nur bei gleichem Betrag — sonst stimmen Netto und Steuer in Vakt nicht. Von Hand klären",
			voucherNumber, eurFloat(v.TotalAmount), eurCents(grossCents))
	}

	if msg, err := h.insertSuccessor(ctx, subID, voidedInvoiceID, v.ID, voucherNumber); err != nil {
		return msg, err
	}

	log.Warn().Str("subscription_id", subID).Str("invoice_id", v.ID).Str("voided_invoice_id", voidedInvoiceID).
		Str("by", by).Msg("billing: reissued invoice assigned to subscription")

	// Ist sie schon bezahlt, sofort abrechnen — sonst übernimmt der Abgleich (30 min)
	// oder der Webhook. settle prüft den Zahlstatus selbst bei Lexware.
	h.settle(ctx, v.ID)

	var status string
	_ = h.db.QueryRow(ctx, `SELECT status FROM billing_invoices WHERE lexware_invoice_id = $1`, v.ID).Scan(&status)
	if status == "paid" {
		return fmt.Sprintf("Rechnung %s zugeordnet. Sie ist bezahlt — der Vollschlüssel ist ausgestellt "+
			"und geht per Mail an den Kunden. Die Abgleich-Meldung ist damit erledigt.", voucherNumber), nil
	}
	return fmt.Sprintf("Rechnung %s zugeordnet. Sobald sie in Lexware bezahlt ist, stellt Vakt den "+
		"Vollschlüssel aus, und die Abgleich-Meldung verschwindet.", voucherNumber), nil
}

// insertSuccessor bucht die Nachfolgerin in EINER Transaktion: Die stornierte Zeile wird
// gesperrt (FOR UPDATE), dann geprüft, ob sie schon eine Nachfolgerin hat (offene oder
// bezahlte Rechnung desselben Abos für denselben Zeitraum), dann eingefügt. Zwei
// gleichzeitige Zuordnungen derselben stornierten Rechnung laufen so nacheinander, und
// die zweite findet die erste — ein NOT EXISTS allein wäre unter READ COMMITTED nicht
// atomar. Zeitraum und Beträge kommen von der stornierten Zeile.
func (h *Handler) insertSuccessor(ctx context.Context, subID, voidedInvoiceID, newID, voucherNumber string) (string, error) {
	tx, err := h.db.Begin(ctx)
	if err != nil {
		return "", errors.New("Zuordnung konnte nicht gespeichert werden. Siehe Log")
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var lockedID string
	if err := tx.QueryRow(ctx, `
		SELECT id::text FROM billing_invoices
		 WHERE lexware_invoice_id = $1 AND status = 'voided' FOR UPDATE`, voidedInvoiceID).Scan(&lockedID); err != nil {
		return "", errors.New("Die stornierte Rechnung ist nicht mehr als storniert geführt — nichts geändert")
	}

	var successor string
	err = tx.QueryRow(ctx, `
		SELECT o.lexware_invoice_id FROM billing_invoices o
		  JOIN billing_invoices v ON v.subscription_id = o.subscription_id
		                         AND v.period_start = o.period_start AND v.period_end = o.period_end
		 WHERE v.id = $1::uuid AND o.id <> v.id AND o.status IN ('open', 'paid')
		 LIMIT 1`, lockedID).Scan(&successor)
	if err == nil {
		return "", fmt.Errorf("Für die stornierte Rechnung ist schon eine Nachfolgerin zugeordnet (%s) — "+
			"nichts geändert", successor)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		log.Error().Err(err).Str("subscription_id", subID).Msg("billing: reissue — successor check")
		return "", errors.New("Zuordnung konnte nicht geprüft werden. Siehe Log")
	}

	// ON CONFLICT: Kennt Vakt die Rechnung schon, wird nichts angelegt
	// (lexware_invoice_id ist UNIQUE).
	tag, err := tx.Exec(ctx, `
		INSERT INTO billing_invoices
			(subscription_id, lexware_invoice_id, period_start, period_end,
			 net_amount_cents, list_amount_cents, discount_percent, status,
			 gross_amount_cents, tax_amount_cents, tax_rate_pct, tax_type)
		SELECT subscription_id, $2, period_start, period_end,
		       net_amount_cents, list_amount_cents, discount_percent, 'open',
		       gross_amount_cents, tax_amount_cents, tax_rate_pct, tax_type
		  FROM billing_invoices WHERE id = $1::uuid
		ON CONFLICT (lexware_invoice_id) DO NOTHING`, lockedID, newID)
	if err != nil {
		log.Error().Err(err).Str("subscription_id", subID).Msg("billing: reissue — insert")
		return "", errors.New("Zuordnung konnte nicht gespeichert werden. Siehe Log")
	}
	if tag.RowsAffected() != 1 {
		return "", fmt.Errorf("Rechnung %s ist Vakt schon bekannt — nichts geändert", voucherNumber)
	}
	if err := tx.Commit(ctx); err != nil {
		log.Error().Err(err).Str("subscription_id", subID).Msg("billing: reissue — commit")
		return "", errors.New("Zuordnung konnte nicht gespeichert werden. Siehe Log")
	}
	return "", nil
}
