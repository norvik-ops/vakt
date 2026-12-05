// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package vaktcomply

import (
	"context"
	"fmt"
	"strconv"

	"github.com/matharnica/vakt/internal/modules/vaktcomply/policy"
	"github.com/matharnica/vakt/internal/shared/audit"
)

// ControlActor ist der Aufrufer einer Kontrolländerung: wer (für Changelog und
// Audit-Log) und ob er Admin ist (für die Freigabepflicht, UpdateControlAs).
type ControlActor struct {
	UserID  string
	Email   string
	IP      string
	IsAdmin bool
}

// UpdateControlAudited ist der eine Schreibweg für eine Kontrolle im Namen
// eines Menschen: Freigabepflicht (UpdateControlAs, unter Zeilensperre),
// danach je geändertem Feld ein Changelog-Eintrag und ein Audit-Log-Eintrag.
// PATCH /controls/:id läuft hier durch; vorher standen Changelog und Audit-Log
// im Handler. Die SoA (ADR-0094) nutzt dieselbe Freigaberegel, schreibt aber in
// einer Transaktion mit dem SoA-Eintrag (UpdateDedicatedSoAEntryAs) und danach
// Changelog und Audit-Log über recordControlChange.
//
// details landet im Audit-Eintrag und sagt, von wo die Änderung kam; nil für
// die Kontrollseite.
func (s *Service) UpdateControlAudited(ctx context.Context, orgID, controlID string, actor ControlActor, in UpdateControlInput, details map[string]string) (*Control, error) {
	// Alter Stand für den Changelog. Ein Lesefehler verhindert die Änderung
	// nicht (wie bisher im Handler); es fehlen dann nur die Changelog-Zeilen.
	oldCtrl, _ := s.GetControl(ctx, orgID, controlID)

	ctrl, err := s.UpdateControlAs(ctx, orgID, controlID, actor.IsAdmin, in)
	if err != nil {
		return nil, err
	}

	if oldCtrl != nil {
		appendIfChanged := func(field, oldVal, newVal string) {
			if oldVal != newVal {
				s.repo.AppendControlChange(ctx, orgID, ctrl.ID, actor.UserID, actor.Email, field, oldVal, newVal)
			}
		}
		appendIfChanged("not_applicable", strconv.FormatBool(oldCtrl.NotApplicable), strconv.FormatBool(ctrl.NotApplicable))
		appendIfChanged("not_applicable_reason", oldCtrl.NotApplicableReason, ctrl.NotApplicableReason)
		appendIfChanged("manual_status", oldCtrl.ManualStatus, ctrl.ManualStatus)
		appendIfChanged("maturity_score", strconv.Itoa(oldCtrl.MaturityScore), strconv.Itoa(ctrl.MaturityScore))
	}

	audit.Write(ctx, s.db, audit.WriteEntry{
		OrgID:        orgID,
		UserID:       actor.UserID,
		UserEmail:    actor.Email,
		Action:       "update",
		ResourceType: "vakt-comply/control",
		ResourceID:   ctrl.ID,
		ResourceName: ctrl.Title,
		Details:      details,
		IPAddress:    actor.IP,
	})
	return ctrl, nil
}

// soaDecider ist die Freigabepflicht für eine Anwendbarkeitsänderung aus der
// SoA — dieselbe Regel wie UpdateControlAs: Admins und Organisationen ohne
// approval_required schreiben direkt, sonst entscheidet guardStatusFields unter
// der Zeilensperre.
func (s *Service) soaDecider(ctx context.Context, orgID string, actor ControlActor) (policy.StatusDecider, error) {
	direct := func(_, requested policy.ControlStatusFields) (policy.ControlStatusFields, error) {
		return requested, nil
	}
	if actor.IsAdmin {
		return direct, nil
	}
	required, err := s.Audit.OrgApprovalRequired(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("freigabepflicht lesen: %w", err)
	}
	if required {
		return guardStatusFields, nil
	}
	return direct, nil
}

// recordControlChange schreibt Changelog und Audit-Log für eine Änderung, die
// die SoA an einer Kontrolle vorgenommen hat — erst nach dem Commit, also nur,
// wenn die Änderung wirklich steht (ADR-0094).
func (s *Service) recordControlChange(ctx context.Context, orgID string, actor ControlActor, ch *policy.SoAControlChange, details map[string]string) {
	if ch == nil {
		return
	}
	if ch.Before.NotApplicable != ch.After.NotApplicable {
		s.repo.AppendControlChange(ctx, orgID, ch.ControlID, actor.UserID, actor.Email, "not_applicable",
			strconv.FormatBool(ch.Before.NotApplicable), strconv.FormatBool(ch.After.NotApplicable))
	}
	if ch.Before.Reason != ch.After.Reason {
		s.repo.AppendControlChange(ctx, orgID, ch.ControlID, actor.UserID, actor.Email, "not_applicable_reason",
			ch.Before.Reason, ch.After.Reason)
	}
	audit.Write(ctx, s.db, audit.WriteEntry{
		OrgID:        orgID,
		UserID:       actor.UserID,
		UserEmail:    actor.Email,
		Action:       "update",
		ResourceType: "vakt-comply/control",
		ResourceID:   ch.ControlID,
		ResourceName: ch.Title,
		Details:      details,
		IPAddress:    actor.IP,
	})
}

// UpdateDedicatedSoAEntryAs speichert einen Eintrag der SoA im Namen eines
// Aufrufers (PUT /soa/entries/:control_ref, ADR-0094).
//
// Ist der Eintrag mit einer Kontrolle verknüpft, gehören Anwendbarkeit und
// Ausschlussbegründung der Kontrolle. Sie werden dort gesetzt — mit
// Freigabepflicht (unter Zeilensperre), Changelog, Audit-Log und
// Cache-Invalidierung wie bei PATCH /controls/:id — und zwar in derselben
// Transaktion wie der SoA-Eintrag (policy.UpdateDedicatedSoAEntryDecided).
// Scheitert ein Schritt, bleibt weder an der Kontrolle noch an der SoA etwas
// stehen, und es entsteht kein Changelog- oder Audit-Eintrag.
//
// Eine freigegebene Version schreibt ihren eingefrorenen Stand nie an die
// Kontrolle; ck_control_id lässt sich über die SoA nicht umhängen (beides
// Entscheid 2026-12-05).
func (s *Service) UpdateDedicatedSoAEntryAs(ctx context.Context, orgID, controlRef string, actor ControlActor, in UpdateSoAEntryInput) error {
	decide, err := s.soaDecider(ctx, orgID, actor)
	if err != nil {
		return err
	}
	ch, err := s.Policy.UpdateDedicatedSoAEntryDecided(ctx, orgID, controlRef, in, decide)
	if err != nil {
		return err
	}
	s.recordControlChange(ctx, orgID, actor, ch, map[string]string{"source": "soa", "control_ref": controlRef})
	return nil
}

// UpdateSoAApplicabilityAs ist PATCH /soa/:control_id (ältere, spaltenbasierte
// SoA-Schnittstelle, ohne Aufrufer in der Oberfläche). Sie schrieb
// not_applicable bisher direkt und ohne Freigabeprüfung; jetzt läuft die
// Anwendbarkeit über dieselbe Regel wie PATCH /controls/:id (ADR-0094). Die
// Begründung bei „nicht anwendbar" wird zur Ausschlussbegründung der
// Kontrolle; beide Begründungstexte bleiben zusätzlich in den SoA-Spalten der
// Kontrolle (Legacy-CSV /soa.csv). Alles in einer Transaktion.
func (s *Service) UpdateSoAApplicabilityAs(ctx context.Context, orgID, controlID string, actor ControlActor, applicable bool, justYes, justNo string) error {
	decide, err := s.soaDecider(ctx, orgID, actor)
	if err != nil {
		return err
	}
	ch, err := s.Policy.SetControlApplicabilityDecided(ctx, orgID, controlID, applicable, justNo, justYes, justNo, decide)
	if err != nil {
		return err
	}
	s.recordControlChange(ctx, orgID, actor, ch, map[string]string{"source": "soa-legacy"})
	return nil
}
