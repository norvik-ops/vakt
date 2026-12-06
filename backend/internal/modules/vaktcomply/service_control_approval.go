// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package vaktcomply

import (
	"context"
	"errors"
	"fmt"

	"github.com/matharnica/vakt/internal/modules/vaktcomply/policy"
)

// ErrControlStatusNeedsApproval meldet: Die Organisation verlangt für
// Statusänderungen an Kontrollen eine Freigabe (approval_required), und der
// Aufrufer ist kein Admin. Er muss POST /controls/:id/approval-request nutzen.
// Der Handler mappt den Fehler auf 403 mit Code CK_APPROVAL_REQUIRED.
var ErrControlStatusNeedsApproval = errors.New("control status change requires approval")

// statusChangeRequested sagt, ob requested den wirksamen Status der Kontrolle
// ändern würde — dieselbe Frage, die die Oberfläche vor den Freigabe-Dialog
// stellt (ControlDetailPage handleStatusChange): nicht anwendbar ja/nein, die
// Begründung einer nicht anwendbaren Kontrolle und sonst manual_status.
// Reifegrad, Verantwortlicher und Fälligkeit sind keine Statusänderung.
//
// Bei not_applicable=true ignoriert ResolveStatus den manual_status; die
// Oberfläche schickt dann "" mit. Dass das verdeckte Feld trotzdem nicht
// überschrieben wird, stellt guardStatusFields sicher, nicht diese Funktion.
func statusChangeRequested(current, requested policy.ControlStatusFields) bool {
	if current.NotApplicable != requested.NotApplicable {
		return true
	}
	if requested.NotApplicable {
		return current.Reason != requested.Reason
	}
	return current.ManualStatus != requested.ManualStatus
}

// guardStatusFields ist die Entscheidung für Nicht-Admins bei approval_required.
// Ändert die Anfrage den wirksamen Status: abbrechen. Sonst werden alle drei
// Statusfelder auf dem aktuellen Stand belassen — auch die gerade verdeckten
// (manual_status unter NA, Begründung ohne NA). Der Writer schreibt alle drei
// immer zusammen; ohne diese Gleichsetzung ließe sich ein verdecktes Feld still
// umschreiben und stünde nach dem nächsten freigegebenen Wechsel ungeprüft da.
func guardStatusFields(current, requested policy.ControlStatusFields) (policy.ControlStatusFields, error) {
	if statusChangeRequested(current, requested) {
		return current, ErrControlStatusNeedsApproval
	}
	return current, nil
}

// UpdateControlAs aktualisiert eine Kontrolle im Namen eines Aufrufers und setzt
// dabei das Vier-Augen-Prinzip durch: Ist approval_required gesetzt, darf nur
// ein Admin den Status direkt ändern. Vorher stand diese Regel nur in der
// Oberfläche; per API war sie umgehbar. Prüfung und Schreiben laufen in einer
// Transaktion mit Zeilensperre (policy.UpdateControlDecided).
func (s *Service) UpdateControlAs(ctx context.Context, orgID, controlID string, actorIsAdmin bool, input UpdateControlInput) (*Control, error) {
	if actorIsAdmin {
		return s.Policy.UpdateControl(ctx, orgID, controlID, input)
	}
	required, err := s.Audit.OrgApprovalRequired(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("freigabepflicht lesen: %w", err)
	}
	if !required {
		return s.Policy.UpdateControl(ctx, orgID, controlID, input)
	}
	return s.Policy.UpdateControlDecided(ctx, orgID, controlID, input, guardStatusFields)
}

// BulkUpdateControlStatusAs setzt den Status mehrerer Kontrollen. Eine
// Sammeländerung ist immer eine Statusänderung; mit approval_required ist sie
// deshalb nur Admins erlaubt — sonst wäre PATCH /controls/bulk mit einer
// einzigen ID der Weg an der Freigabe vorbei.
func (s *Service) BulkUpdateControlStatusAs(ctx context.Context, orgID string, actorIsAdmin bool, ids []string, status string) error {
	if !actorIsAdmin {
		required, err := s.Audit.OrgApprovalRequired(ctx, orgID)
		if err != nil {
			return fmt.Errorf("freigabepflicht lesen: %w", err)
		}
		if required {
			return ErrControlStatusNeedsApproval
		}
	}
	return s.Policy.BulkUpdateControlStatus(ctx, orgID, ids, status)
}

// SwitchDORAVariantAs wechselt die DORA-Variante im Namen eines Aufrufers. Der
// Wechsel setzt alle Kontrollen der alten Variante auf „nicht anwendbar" — eine
// Statusänderung an vielen Kontrollen auf einmal. Mit approval_required ist er
// deshalb wie die Sammeländerung nur Admins erlaubt; sonst wäre der
// Variantenwechsel ein Weg an der Freigabe vorbei. Einen Freigabeantrag für den
// Wechsel gibt es nicht: Ein Nicht-Admin muss einen Admin bitten.
func (s *Service) SwitchDORAVariantAs(ctx context.Context, orgID, frameworkID string, actorIsAdmin bool, newVariant string) (*Framework, error) {
	if !actorIsAdmin {
		required, err := s.Audit.OrgApprovalRequired(ctx, orgID)
		if err != nil {
			return nil, fmt.Errorf("freigabepflicht lesen: %w", err)
		}
		if required {
			return nil, ErrControlStatusNeedsApproval
		}
	}
	return s.Policy.SwitchDORAVariant(ctx, orgID, frameworkID, newVariant)
}
