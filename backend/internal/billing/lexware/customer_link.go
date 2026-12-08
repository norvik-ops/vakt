// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"context"
	"time"

	"github.com/rs/zerolog/log"
)

// Kundenverwaltung, Slice 3 (Story docs/stories/billing-crm-und-panel-design.md, AK 5):
// Eine Anfrage aus dem Formular wird sofort ein Kunde der Stufe „lead"; die Freigabe
// macht ihn zum Kunden und verknüpft den Lexware-Kontakt.
//
// Beides berührt Kernweg 1 (Kauf & Lizenz) und ist deshalb BEWUSST nachrangig:
//   - Es läuft erst, NACHDEM die Anfrage bzw. die Freigabe gespeichert ist.
//   - Ein Fehler wird geloggt und sonst geschluckt. Er darf weder die Anfrage noch die
//     Freigabe scheitern lassen — die Kundenklammer ist Komfort, Anfrage und Rechnung
//     sind Geld. Fehlt die Zuordnung, holt das Panel sie beim Öffnen der Kundenliste
//     nach (billing_assign_customer, Slice 1).
//   - Eigener, kurzer Kontext: Ein abgebrochener Request soll die Zuordnung nicht
//     halb stehen lassen, und eine hängende DB soll die Antwort nicht aufhalten.
//
// Die Regel selbst steht in SQL (Migration 274/275), nicht hier — dieselbe, die die
// Kundenliste benutzt.

const customerLinkTimeout = 3 * time.Second

// attachLead ordnet eine gerade gespeicherte Anfrage einem Kunden zu (neu: Stufe lead,
// Quelle formular; oder ein bestehender Kunde mit derselben Mail).
func (h *Handler) attachLead(subscriptionID string) {
	h.linkCustomer(subscriptionID, `SELECT billing_assign_customer_locked($1::uuid)`, "billing: assigning quote request to customer failed")
}

// customerAfterApproval zieht nach einer Freigabe Stufe und Lexware-Kontakt am Kunden nach.
func (h *Handler) customerAfterApproval(subscriptionID string) {
	h.linkCustomer(subscriptionID, `SELECT billing_customer_after_approval($1::uuid)`, "billing: updating customer after approval failed")
}

func (h *Handler) linkCustomer(subscriptionID, query, failMsg string) {
	if h.db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), customerLinkTimeout)
	defer cancel()
	var customerID *string
	if err := h.db.QueryRow(ctx, query, subscriptionID).Scan(&customerID); err != nil {
		// Nur IDs ins Log — nie Firma, Mail oder sonstige Kontaktfelder.
		log.Error().Err(err).Str("request_id", subscriptionID).Msg(failMsg)
	}
}
