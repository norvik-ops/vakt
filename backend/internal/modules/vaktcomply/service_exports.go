// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package vaktcomply

import (
	"context"

	"github.com/matharnica/vakt/internal/db"
	"github.com/matharnica/vakt/internal/modules/vaktcomply/policy"
)

// S121-F6 (A3): the export/calendar handlers used to call h.q.* (sqlc) directly,
// breaking the "handlers call the service layer only" rule (CLAUDE.md). These
// service methods own the queries; the handler now calls them and only shapes
// the HTTP/iCal/DTO output.

// ListPolicyTemplates returns the template library, optionally filtered by
// category ("policy" | "dpia" | "avv"; empty = all). ADR-0102: the entries come
// from the compiled-in catalog, not from ck_policy_templates, so a corrected
// text reaches every instance with the next release.
func (s *Service) ListPolicyTemplates(_ context.Context, category string) ([]DBPolicyTemplate, error) {
	return policy.CatalogTemplates(category), nil
}

// GetPolicyTemplate returns one library entry by its public UUID. An unknown ID
// surfaces as the ErrNotFound sentinel so the handler can answer 404.
func (s *Service) GetPolicyTemplate(_ context.Context, id string) (*DBPolicyTemplate, error) {
	tmpl, ok := policy.CatalogTemplateByID(id)
	if !ok {
		return nil, ErrNotFound
	}
	return &tmpl, nil
}

// ICalDeadlines bundles the three deadline sources that feed the compliance
// calendar (iCal) export.
type ICalDeadlines struct {
	Milestones []db.ListCKICalMilestonesRow
	CAPAs      []db.ListCKICalCAPAsRow
	Evidence   []db.ListCKICalExpiringEvidenceRow
}

// ListICalDeadlines fetches all deadline sources for an org's compliance calendar.
func (s *Service) ListICalDeadlines(ctx context.Context, orgID string) (ICalDeadlines, error) {
	milestones, err := s.q.ListCKICalMilestones(ctx, orgID)
	if err != nil {
		return ICalDeadlines{}, err
	}
	capas, err := s.q.ListCKICalCAPAs(ctx, orgID)
	if err != nil {
		return ICalDeadlines{}, err
	}
	evidence, err := s.q.ListCKICalExpiringEvidence(ctx, orgID)
	if err != nil {
		return ICalDeadlines{}, err
	}
	return ICalDeadlines{Milestones: milestones, CAPAs: capas, Evidence: evidence}, nil
}
