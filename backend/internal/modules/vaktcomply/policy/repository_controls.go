// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package policy

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/matharnica/vakt/internal/db"
	"github.com/matharnica/vakt/internal/shared/apperr"
	shareddb "github.com/matharnica/vakt/internal/shared/db"
)

// --- Controls ---

// BulkInsertControls inserts a slice of controls for a framework in a single transaction.
func (r *Repository) BulkInsertControls(ctx context.Context, controls []Control) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op when Commit succeeded
	qtx := r.q.WithTx(tx)

	for _, c := range controls {
		if err := qtx.BulkInsertCKControl(ctx, db.BulkInsertCKControlParams{
			FrameworkID:  c.FrameworkID,
			OrgID:        c.OrgID,
			ControlID:    c.ControlID,
			Title:        c.Title,
			Description:  ckOptText(c.Description),
			Domain:       c.Domain,
			EvidenceType: c.EvidenceType,
			Weight:       int32(c.Weight),
		}); err != nil {
			return fmt.Errorf("insert control %s: %w", c.ControlID, err)
		}
	}

	return tx.Commit(ctx)
}

// UpdateBSIRequirementLevels batch-sets the requirement_level column for BSI controls after seeding.
// Uses raw SQL because BulkInsertCKControl (sqlc-generated) does not include requirement_level.
func (r *Repository) UpdateBSIRequirementLevels(ctx context.Context, frameworkID, orgID string, levels map[string]string) error {
	if len(levels) == 0 {
		return nil
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for controlID, stufe := range levels {
		if _, err := tx.Exec(ctx,
			`UPDATE ck_controls SET requirement_level=$1 WHERE framework_id=$2 AND org_id=$3 AND control_id=$4`,
			stufe, frameworkID, orgID, controlID,
		); err != nil {
			return fmt.Errorf("update requirement_level %s: %w", controlID, err)
		}
	}
	return tx.Commit(ctx)
}

// UpdateControl sets not_applicable, reason, manual_status, optionally maturity_score, and due_date on a control.
func (r *Repository) UpdateControl(ctx context.Context, orgID, controlID string, notApplicable bool, reason, manualStatus, owner string, maturityScore *int, dueDate *string) error {
	n, err := r.q.UpdateCKControl(ctx, db.UpdateCKControlParams{
		ID:            controlID,
		OrgID:         orgID,
		NotApplicable: notApplicable,
		Reason:        ckOptText(reason),
		ManualStatus:  ckOptText(manualStatus),
		Owner:         ckOptText(owner),
		MaturityScore: ckOptIntPtr(maturityScore),
		DueDate:       ckOptDatePtr(dueDate),
	})
	if err != nil {
		return fmt.Errorf("update control: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ControlStatusFields ist der freigabepflichtige Teil einer Kontrolle: die drei
// Spalten, aus denen ResolveStatus (zusammen mit den Nachweisen) den wirksamen
// Status bildet und die UpdateCKControl immer gemeinsam schreibt.
type ControlStatusFields struct {
	NotApplicable bool
	Reason        string
	ManualStatus  string
}

// UpdateControlLocked schreibt eine Kontrolle wie UpdateControl, liest aber
// vorher in derselben Transaktion die Statusfelder mit FOR UPDATE und lässt
// decide entscheiden, welche Statusfelder geschrieben werden (oder abbrechen).
// So kann zwischen Prüfung und Schreiben kein anderer Schreiber den Status
// ändern, und die Prüfung arbeitet nie auf einem veralteten Stand.
func (r *Repository) UpdateControlLocked(ctx context.Context, orgID, controlID string,
	decide func(current ControlStatusFields) (ControlStatusFields, error),
	owner string, maturityScore *int, dueDate *string,
) (ControlStatusFields, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return ControlStatusFields{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op when Commit succeeded

	var cur ControlStatusFields
	err = tx.QueryRow(ctx, `
		SELECT not_applicable, COALESCE(not_applicable_reason, ''), COALESCE(manual_status, '')
		FROM ck_controls
		WHERE id = $1::uuid AND org_id = $2::uuid
		FOR UPDATE`, controlID, orgID).Scan(&cur.NotApplicable, &cur.Reason, &cur.ManualStatus)
	if err != nil {
		if err == pgx.ErrNoRows {
			return ControlStatusFields{}, ErrNotFound
		}
		return ControlStatusFields{}, fmt.Errorf("lock control %s: %w", controlID, err)
	}

	next, err := decide(cur)
	if err != nil {
		return ControlStatusFields{}, err
	}

	n, err := r.q.WithTx(tx).UpdateCKControl(ctx, db.UpdateCKControlParams{
		ID:            controlID,
		OrgID:         orgID,
		NotApplicable: next.NotApplicable,
		Reason:        ckOptText(next.Reason),
		ManualStatus:  ckOptText(next.ManualStatus),
		Owner:         ckOptText(owner),
		MaturityScore: ckOptIntPtr(maturityScore),
		DueDate:       ckOptDatePtr(dueDate),
	})
	if err != nil {
		return ControlStatusFields{}, fmt.Errorf("update control: %w", err)
	}
	if n == 0 {
		return ControlStatusFields{}, ErrNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return ControlStatusFields{}, fmt.Errorf("commit control update: %w", err)
	}
	return next, nil
}

// ListControls returns all controls for a framework within an organisation.
// Uses ListCKControlsPaged with an explicit ceiling of 10 000 rows to prevent
// silent truncation on large BSI-Grundschutz or custom-control sets.
func (r *Repository) ListControls(ctx context.Context, orgID, frameworkID string) ([]Control, error) {
	rows, err := r.q.ListCKControlsPaged(ctx, db.ListCKControlsPagedParams{
		FrameworkID: frameworkID,
		OrgID:       orgID,
		Limit:       10_000,
		Offset:      0,
	})
	if err != nil {
		return nil, fmt.Errorf("list controls: %w", err)
	}
	out := make([]Control, 0, len(rows))
	for _, row := range rows {
		out = append(out, controlFromFields(controlFields{
			ID: row.ID, FrameworkID: row.FrameworkID, OrgID: row.OrgID,
			ControlID: row.ControlID, Title: row.Title, Description: row.Description,
			Domain: row.Domain, EvidenceType: row.EvidenceType, Weight: row.Weight,
			NotApplicable: row.NotApplicable, NotApplicableReason: row.NotApplicableReason,
			ManualStatus: row.ManualStatus, MaturityScore: row.MaturityScore, Owner: row.Owner,
			LastReviewedAt: row.LastReviewedAt, ReviewIntervalDays: row.ReviewIntervalDays,
			NextReviewDue: row.NextReviewDue, LastReviewedBy: row.LastReviewedBy,
			ReviewNote: row.ReviewNote, DueDate: row.DueDate,
		}))
	}
	return out, nil
}

// GetControl returns a single control by its UUID within an organisation.
func (r *Repository) GetControl(ctx context.Context, orgID, controlID string) (*Control, error) {
	row, err := r.q.GetCKControl(ctx, db.GetCKControlParams{ID: controlID, OrgID: orgID})
	if err != nil {
		return nil, fmt.Errorf("get control: %w", err)
	}
	c := controlFromFields(controlFields{
		ID: row.ID, FrameworkID: row.FrameworkID, OrgID: row.OrgID,
		ControlID: row.ControlID, Title: row.Title, Description: row.Description,
		Domain: row.Domain, EvidenceType: row.EvidenceType, Weight: row.Weight,
		NotApplicable: row.NotApplicable, NotApplicableReason: row.NotApplicableReason,
		ManualStatus: row.ManualStatus, MaturityScore: row.MaturityScore, Owner: row.Owner,
		LastReviewedAt: row.LastReviewedAt, ReviewIntervalDays: row.ReviewIntervalDays,
		NextReviewDue: row.NextReviewDue, LastReviewedBy: row.LastReviewedBy,
		ReviewNote: row.ReviewNote, DueDate: row.DueDate,
	})
	return &c, nil
}

// UpdateSoAMetadata persists the SoA-specific fields for a single control.
func (r *Repository) UpdateSoAMetadata(ctx context.Context, orgID, controlID, justification, implementation, responsible string) error {
	n, err := r.q.UpdateCKControlSoAMetadata(ctx, db.UpdateCKControlSoAMetadataParams{
		ID:             controlID,
		OrgID:          orgID,
		Justification:  ckOptText(justification),
		Implementation: ckOptText(implementation),
		Responsible:    ckOptText(responsible),
	})
	if err != nil {
		return fmt.Errorf("update soa metadata: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListControlsForSoA returns all controls for a framework with SoA metadata and evidence counts,
// ordered by control_id for consistent PDF output.
func (r *Repository) ListControlsForSoA(ctx context.Context, orgID, frameworkID string) ([]SoARow, error) {
	rows, err := r.q.ListCKControlsForSoA(ctx, db.ListCKControlsForSoAParams{FrameworkID: frameworkID, OrgID: orgID})
	if err != nil {
		return nil, fmt.Errorf("list controls for soa: %w", err)
	}
	out := make([]SoARow, 0, len(rows))
	for _, row := range rows {
		out = append(out, SoARow{
			ControlID:      row.ControlID,
			Title:          row.Title,
			Domain:         row.Domain,
			Applicable:     row.Applicable,
			Justification:  row.Justification,
			Implementation: row.Implementation,
			Responsible:    row.Responsible,
			ManualStatus:   row.ManualStatus,
			EvidenceCount:  int(row.EvidenceCount),
		})
	}
	return out, nil
}

// GetSoAEntries returns all controls for the org's frameworks with SoA applicability metadata.
func (r *Repository) GetSoAEntries(ctx context.Context, orgID string) ([]SoAEntry, error) {
	rows, err := r.q.ListCKSoAEntries(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("get soa entries: %w", err)
	}
	entries := make([]SoAEntry, 0, len(rows))
	for _, row := range rows {
		entries = append(entries, SoAEntry{
			ControlID:                  row.ControlID,
			FrameworkName:              row.FrameworkName,
			Domain:                     row.Domain,
			Title:                      row.Title,
			Applicable:                 row.Applicable,
			Status:                     row.Status,
			JustificationApplicable:    row.JustYes,
			JustificationNotApplicable: row.JustNo,
		})
	}
	return entries, nil
}

// UpdateSoAJustifications sets the two SoA justification texts of a control.
//
// Hinweis (2026-12-05, ADR-0094): schreibt not_applicable nicht mehr. Die
// Anwendbarkeit setzt PATCH /soa/:control_id jetzt über den Kontroll-Service
// (Freigabepflicht, Changelog, Audit-Log); hier bleiben nur die beiden Texte.
func (r *Repository) UpdateSoAJustifications(ctx context.Context, orgID, controlID, justYes, justNo string) error {
	// Raw Exec (not the generated :exec) so the CommandTag is available: PATCH
	// /soa/:control_id returned 204 for a non-existent control while its sibling
	// PATCH /controls/:id/soa (same operation) correctly returned 404 (R-H18/S131-A1).
	//
	// R1-20-02: soa_applicable ist seit Migration 264 aus not_applicable
	// abgeleitet (GENERATED ALWAYS, ADR-0082) und hier nie Ziel. not_applicable
	// selbst setzt seit ADR-0094 nur noch der Kontroll-Service.
	tag, err := r.db.Exec(ctx, `
		UPDATE ck_controls
		SET soa_justification_yes = NULLIF($1,''),
		    soa_justification_no  = NULLIF($2,'')
		WHERE id = $3::uuid AND org_id = $4::uuid`,
		justYes, justNo, controlID, orgID)
	return shareddb.MustAffect(tag, err)
}

// GetUserDisplayName returns the display_name (falling back to email) for a user.
func (r *Repository) GetUserDisplayName(ctx context.Context, userID string) (string, error) {
	return r.q.GetUserDisplayName(ctx, userID)
}

// FindControlsByKeywords returns controls whose title or domain matches any of
// the given lowercase keywords. Used by cross-module evidence workers.
func (r *Repository) FindControlsByKeywords(ctx context.Context, orgID string, keywords []string) ([]Control, error) {
	if len(keywords) == 0 {
		return nil, nil
	}
	patterns := make([]string, len(keywords))
	for i, kw := range keywords {
		patterns[i] = "%" + strings.ToLower(kw) + "%"
	}
	rows, err := r.q.FindCKControlsByKeywords(ctx, db.FindCKControlsByKeywordsParams{
		OrgID:    orgID,
		Patterns: patterns,
	})
	if err != nil {
		return nil, fmt.Errorf("find controls by keywords: %w", err)
	}
	controls := make([]Control, 0, len(rows))
	for _, row := range rows {
		controls = append(controls, controlFromFields(controlFields{
			ID: row.ID, FrameworkID: row.FrameworkID, OrgID: row.OrgID,
			ControlID: row.ControlID, Title: row.Title, Description: row.Description,
			Domain: row.Domain, EvidenceType: row.EvidenceType, Weight: row.Weight,
			NotApplicable: row.NotApplicable, NotApplicableReason: row.NotApplicableReason,
			ManualStatus: row.ManualStatus, MaturityScore: row.MaturityScore, Owner: row.Owner,
			LastReviewedAt: row.LastReviewedAt, ReviewIntervalDays: row.ReviewIntervalDays,
			NextReviewDue: row.NextReviewDue, LastReviewedBy: row.LastReviewedBy,
			ReviewNote: row.ReviewNote, DueDate: row.DueDate,
		}))
	}
	return controls, nil
}

// FindPatchControls returns controls whose title or domain mentions patch,
// vulnerability, or update.  Used by the SecPulse auto-evidence worker to
// attach resolved-finding evidence to relevant compliance controls.
func (r *Repository) FindPatchControls(ctx context.Context, orgID string) ([]Control, error) {
	rows, err := r.q.FindCKPatchControls(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("find patch controls: %w", err)
	}
	controls := make([]Control, 0, len(rows))
	for _, row := range rows {
		controls = append(controls, controlFromFields(controlFields{
			ID: row.ID, FrameworkID: row.FrameworkID, OrgID: row.OrgID,
			ControlID: row.ControlID, Title: row.Title, Description: row.Description,
			Domain: row.Domain, EvidenceType: row.EvidenceType, Weight: row.Weight,
			NotApplicable: row.NotApplicable, NotApplicableReason: row.NotApplicableReason,
			ManualStatus: row.ManualStatus, MaturityScore: row.MaturityScore, Owner: row.Owner,
			LastReviewedAt: row.LastReviewedAt, ReviewIntervalDays: row.ReviewIntervalDays,
			NextReviewDue: row.NextReviewDue, LastReviewedBy: row.LastReviewedBy,
			ReviewNote: row.ReviewNote, DueDate: row.DueDate,
		}))
	}
	return controls, nil
}

// --- Control Review Cycles (Migration 075) ---

// scanControl is a helper that scans the standard control SELECT columns including review fields.
func scanControl(row interface {
	Scan(dest ...any) error
}) (Control, error) {
	var c Control
	var nextReviewDue *time.Time
	err := row.Scan(
		&c.ID, &c.FrameworkID, &c.OrgID, &c.ControlID, &c.Title,
		&c.Description, &c.Domain, &c.EvidenceType, &c.Weight,
		&c.NotApplicable, &c.NotApplicableReason, &c.ManualStatus, &c.MaturityScore,
		&c.LastReviewedAt, &c.ReviewIntervalDays, &nextReviewDue,
		&c.LastReviewedBy, &c.ReviewNote,
	)
	if err != nil {
		return Control{}, err
	}
	c.NextReviewDue = nextReviewDue
	c.IsReviewOverdue = nextReviewDue != nil && nextReviewDue.Before(time.Now())
	return c, nil
}

// RecordControlReview records a review event for a control:
//   - Updates last_reviewed_at, review_interval_days, last_reviewed_by, review_note on ck_controls.
//   - Inserts a row into ck_control_reviews.
//   - Returns the updated control.
//
// embedded SQL by design — see Sitzung F-Wrap-Up commit. Die UPDATE-Query ist
// dynamisch (interval_expr wechselt zwischen "$5" und "review_interval_days"),
// das wäre in sqlc nur über zwei separate Queries machbar (with/without interval
// override). Da das Verhalten in einer Transaktion atomar bleiben muss und
// sqlc-WithTx-Pattern bereits etabliert ist, wäre die Aufteilung mehr Code
// für wenig Gewinn.
func (r *Repository) RecordControlReview(ctx context.Context, orgID, controlID string, in RecordReviewInput, statusAtReview string) (Control, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return Control{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Determine interval: use provided value or keep existing.
	// Use a parameterised placeholder ($5) when a new interval is given to avoid SQL injection
	// via integer interpolation, even though in.ReviewInterval is typed as int.
	var (
		intervalExpr string
		queryArgs    []any
	)
	if in.ReviewInterval > 0 {
		intervalExpr = "$5"
		queryArgs = []any{controlID, orgID, in.ReviewedBy, in.ReviewNote, in.ReviewInterval}
	} else {
		intervalExpr = "review_interval_days"
		queryArgs = []any{controlID, orgID, in.ReviewedBy, in.ReviewNote}
	}

	q := fmt.Sprintf(`
		UPDATE ck_controls
		SET last_reviewed_at      = NOW(),
		    review_interval_days  = %s,
		    last_reviewed_by      = $3,
		    review_note           = $4
		WHERE id = $1::uuid AND org_id = $2::uuid
		RETURNING id::text, framework_id::text, org_id::text, control_id, title,
		          COALESCE(description,''), domain, evidence_type, weight,
		          not_applicable, COALESCE(not_applicable_reason,''),
		          COALESCE(manual_status,''), maturity_score,
		          last_reviewed_at, review_interval_days, next_review_due,
		          last_reviewed_by, review_note`, intervalExpr)

	c, err := scanControl(tx.QueryRow(ctx, q, queryArgs...))
	if err != nil {
		return Control{}, fmt.Errorf("update control for review: %w", err)
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO ck_control_reviews (org_id, control_id, reviewed_by, review_note, status_at_review)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5)`,
		orgID, controlID, in.ReviewedBy, in.ReviewNote, statusAtReview,
	)
	if err != nil {
		return Control{}, fmt.Errorf("insert control review: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Control{}, fmt.Errorf("commit review tx: %w", err)
	}
	return c, nil
}

// ListControlReviews returns the review history for a control, newest first.
func (r *Repository) ListControlReviews(ctx context.Context, orgID, controlID string) ([]ControlReview, error) {
	rows, err := r.q.ListCKControlReviews(ctx, db.ListCKControlReviewsParams{
		ControlID: controlID,
		OrgID:     orgID,
	})
	if err != nil {
		return nil, fmt.Errorf("list control reviews: %w", err)
	}
	reviews := make([]ControlReview, 0, len(rows))
	for _, row := range rows {
		reviews = append(reviews, ControlReview{
			ID:             row.ID,
			ControlID:      row.ControlID,
			ReviewedBy:     row.ReviewedBy,
			ReviewNote:     row.ReviewNote,
			StatusAtReview: row.StatusAtReview,
			ReviewedAt:     ckTsToTime(row.ReviewedAt),
		})
	}
	return reviews, nil
}

// ListOverdueControls returns controls whose next_review_due is in the past, ordered by urgency.
func (r *Repository) ListOverdueControls(ctx context.Context, orgID string) ([]Control, error) {
	rows, err := r.q.ListCKOverdueControls(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("list overdue controls: %w", err)
	}
	controls := make([]Control, 0, len(rows))
	for _, row := range rows {
		controls = append(controls, controlFromFields(controlFields{
			ID: row.ID, FrameworkID: row.FrameworkID, OrgID: row.OrgID,
			ControlID: row.ControlID, Title: row.Title, Description: row.Description,
			Domain: row.Domain, EvidenceType: row.EvidenceType, Weight: row.Weight,
			NotApplicable: row.NotApplicable, NotApplicableReason: row.NotApplicableReason,
			ManualStatus: row.ManualStatus, MaturityScore: row.MaturityScore, Owner: row.Owner,
			LastReviewedAt: row.LastReviewedAt, ReviewIntervalDays: row.ReviewIntervalDays,
			NextReviewDue: row.NextReviewDue, LastReviewedBy: row.LastReviewedBy,
			ReviewNote: row.ReviewNote, DueDate: row.DueDate,
		}))
	}
	return controls, nil
}

// --- Framework Mappings (Story 28.2) ---

func frameworkMappingFromCk(r db.CkFrameworkMappings) FrameworkMapping {
	return FrameworkMapping{
		ID:              r.ID,
		OrgID:           r.OrgID,
		SourceControlID: r.SourceControlID,
		TargetControlID: r.TargetControlID,
		CreatedAt:       ckTsToTime(r.CreatedAt),
	}
}

// CreateMapping inserts a new cross-framework control mapping.
// Returns nil, nil (no error) when the mapping already exists (ON CONFLICT DO NOTHING).
func (r *Repository) CreateMapping(ctx context.Context, orgID, sourceControlID, targetControlID string) (*FrameworkMapping, error) {
	row, err := r.q.CreateCKMapping(ctx, db.CreateCKMappingParams{
		OrgID:           orgID,
		SourceControlID: sourceControlID,
		TargetControlID: targetControlID,
	})
	if err != nil {
		if err == pgx.ErrNoRows {
			// ON CONFLICT DO NOTHING — mapping already exists, not an error.
			return nil, nil
		}
		return nil, fmt.Errorf("create mapping: %w", err)
	}
	m := frameworkMappingFromCk(db.CkFrameworkMappings(row))
	return &m, nil
}

// ListMappingsByOrg returns all framework mappings for an organisation.
func (r *Repository) ListMappingsByOrg(ctx context.Context, orgID string) ([]FrameworkMapping, error) {
	rows, err := r.q.ListCKMappingsByOrg(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("list mappings: %w", err)
	}
	out := make([]FrameworkMapping, 0, len(rows))
	for _, row := range rows {
		out = append(out, frameworkMappingFromCk(db.CkFrameworkMappings(row)))
	}
	return out, nil
}

// DeleteMapping removes a framework mapping by ID within an organisation.
func (r *Repository) DeleteMapping(ctx context.Context, orgID, mappingID string) error {
	n, err := r.q.DeleteCKMapping(ctx, db.DeleteCKMappingParams{ID: mappingID, OrgID: orgID})
	if err != nil {
		return fmt.Errorf("delete mapping: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("mapping %w", apperr.ErrNotFound)
	}
	return nil
}

// GetMappingsBySourceControlIDs returns mappings keyed by source_control_id for a set of source UUIDs.
func (r *Repository) GetMappingsBySourceControlIDs(ctx context.Context, orgID string, sourceIDs []string) (map[string]FrameworkMapping, error) {
	if len(sourceIDs) == 0 {
		return map[string]FrameworkMapping{}, nil
	}
	rows, err := r.q.GetCKMappingsBySourceControlIDs(ctx, db.GetCKMappingsBySourceControlIDsParams{
		OrgID:   orgID,
		Column2: sourceIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("get mappings by source ids: %w", err)
	}
	result := make(map[string]FrameworkMapping, len(rows))
	for _, row := range rows {
		m := frameworkMappingFromCk(db.CkFrameworkMappings(row))
		result[m.SourceControlID] = m
	}
	return result, nil
}

// --- Cross-Framework Mappings (global reference table) ---

// GetMappingsForControl returns all framework controls that map to/from the given control UUID.
// It resolves the global text-code table (ck_framework_control_mappings) to org-specific UUIDs via JOIN.
//
// embedded SQL by design — see Sitzung F-Wrap-Up commit. Diese UNION mit 4-stufigem
// JOIN-Chain (jeweils mit LIKE-Subquery zur Framework-Auflösung) ist sqlc-machbar,
// aber das resultierende Query-File würde ~50 Zeilen Aliase + Casts brauchen und
// der generierte Go-Code würde keine Lesbarkeit gewinnen. Diese Query ist
// stabil seit Sprint 3 und wird höchstens als „read-once" pro Page-Render aufgerufen.
//
// orgid-lint: join-ok — each JOIN ON clause explicitly includes AND cN.org_id = $1::uuid;
// the lint regex stops at the subquery-inner WHERE and misses these multi-line ON conditions.
func (r *Repository) GetMappingsForControl(ctx context.Context, orgID, controlID string) ([]ControlMapping, error) {
	rows, err := r.db.Query(ctx, `
		SELECT m.id::text, m.source_framework, m.source_control_code,
		       m.target_framework, m.target_control_code, m.mapping_type,
		       c2.id::text, c2.title, f2.name
		FROM ck_framework_control_mappings m
		JOIN ck_controls c1 ON c1.control_id = m.source_control_code
		    AND c1.framework_id IN (
		        SELECT id FROM ck_frameworks
		        WHERE lower(name) LIKE '%' || lower(m.source_framework) || '%'
		          AND org_id = $1::uuid
		    )
		    AND c1.org_id = $1::uuid
		    AND c1.id = $2::uuid
		JOIN ck_controls c2 ON c2.control_id = m.target_control_code
		    AND c2.framework_id IN (
		        SELECT id FROM ck_frameworks
		        WHERE lower(name) LIKE '%' || lower(m.target_framework) || '%'
		          AND org_id = $1::uuid
		    )
		    AND c2.org_id = $1::uuid
		JOIN ck_frameworks f2 ON f2.id = c2.framework_id

		UNION

		SELECT m.id::text, m.target_framework, m.target_control_code,
		       m.source_framework, m.source_control_code, m.mapping_type,
		       c1.id::text, c1.title, f1.name
		FROM ck_framework_control_mappings m
		JOIN ck_controls c2 ON c2.control_id = m.target_control_code
		    AND c2.framework_id IN (
		        SELECT id FROM ck_frameworks
		        WHERE lower(name) LIKE '%' || lower(m.target_framework) || '%'
		          AND org_id = $1::uuid
		    )
		    AND c2.org_id = $1::uuid
		    AND c2.id = $2::uuid
		JOIN ck_controls c1 ON c1.control_id = m.source_control_code
		    AND c1.framework_id IN (
		        SELECT id FROM ck_frameworks
		        WHERE lower(name) LIKE '%' || lower(m.source_framework) || '%'
		          AND org_id = $1::uuid
		    )
		    AND c1.org_id = $1::uuid
		JOIN ck_frameworks f1 ON f1.id = c1.framework_id

		ORDER BY 4, 5`,
		orgID, controlID,
	)
	if err != nil {
		return nil, fmt.Errorf("get control mappings: %w", err)
	}
	defer rows.Close()

	var mappings []ControlMapping
	for rows.Next() {
		var m ControlMapping
		if err := rows.Scan(
			&m.ID, &m.SourceFramework, &m.SourceControlCode,
			&m.TargetFramework, &m.TargetControlCode, &m.MappingType,
			&m.TargetControlID, &m.TargetControlTitle, &m.TargetFrameworkName,
		); err != nil {
			return nil, fmt.Errorf("scan control mapping: %w", err)
		}
		mappings = append(mappings, m)
	}
	return mappings, rows.Err()
}

// SeedGlobalControlMapping inserts a single row into ck_framework_control_mappings,
// silently ignoring duplicates (ON CONFLICT DO NOTHING).
func (r *Repository) SeedGlobalControlMapping(ctx context.Context, srcFW, srcCode, tgtFW, tgtCode, mappingType string) error {
	err := r.q.SeedCKGlobalControlMapping(ctx, db.SeedCKGlobalControlMappingParams{
		SourceFramework:   srcFW,
		SourceControlCode: srcCode,
		TargetFramework:   tgtFW,
		TargetControlCode: tgtCode,
		MappingType:       mappingType,
	})
	if err != nil {
		return fmt.Errorf("seed global control mapping %s/%s→%s/%s: %w", srcFW, srcCode, tgtFW, tgtCode, err)
	}
	return nil
}

// --- Risk ↔ Control Links ---

// LinkRiskControl creates a link between a risk and a control within an organisation.
func (r *Repository) LinkRiskControl(ctx context.Context, orgID, riskID, controlID string) error {
	if err := r.q.LinkCKRiskControl(ctx, db.LinkCKRiskControlParams{
		RiskID: riskID, ControlID: controlID, OrgID: orgID,
	}); err != nil {
		return fmt.Errorf("link risk control: %w", err)
	}
	return nil
}

// UnlinkRiskControl removes the link between a risk and a control within an organisation.
func (r *Repository) UnlinkRiskControl(ctx context.Context, orgID, riskID, controlID string) error {
	n, err := r.q.UnlinkCKRiskControl(ctx, db.UnlinkCKRiskControlParams{
		RiskID: riskID, ControlID: controlID, OrgID: orgID,
	})
	if err != nil {
		return fmt.Errorf("unlink risk control: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("link %w", apperr.ErrNotFound)
	}
	return nil
}

// ListRiskControls returns all controls linked to a risk within an organisation.
func (r *Repository) ListRiskControls(ctx context.Context, orgID, riskID string) ([]Control, error) {
	rows, err := r.q.ListCKRiskControls(ctx, db.ListCKRiskControlsParams{RiskID: riskID, OrgID: orgID})
	if err != nil {
		return nil, fmt.Errorf("list risk controls: %w", err)
	}
	out := make([]Control, 0, len(rows))
	for _, row := range rows {
		out = append(out, controlFromFields(controlFields{
			ID: row.ID, FrameworkID: row.FrameworkID, OrgID: row.OrgID,
			ControlID: row.ControlID, Title: row.Title, Description: row.Description,
			Domain: row.Domain, EvidenceType: row.EvidenceType, Weight: row.Weight,
			NotApplicable: row.NotApplicable, NotApplicableReason: row.NotApplicableReason,
			ManualStatus: row.ManualStatus, MaturityScore: row.MaturityScore, Owner: row.Owner,
			LastReviewedAt: row.LastReviewedAt, ReviewIntervalDays: row.ReviewIntervalDays,
			NextReviewDue: row.NextReviewDue, LastReviewedBy: row.LastReviewedBy,
			ReviewNote: row.ReviewNote, DueDate: row.DueDate,
		}))
	}
	return out, nil
}

// --- Paginated + cursor control helpers ---

// ListControlsPaged returns a page of controls plus the total count.
func (r *Repository) ListControlsPaged(ctx context.Context, orgID, frameworkID string, offset, limit int) ([]Control, int, error) {
	total, err := r.q.CountCKControls(ctx, db.CountCKControlsParams{
		FrameworkID: frameworkID,
		OrgID:       orgID,
	})
	if err != nil {
		return nil, 0, fmt.Errorf("count controls: %w", err)
	}
	rows, err := r.q.ListCKControlsPaged(ctx, db.ListCKControlsPagedParams{
		FrameworkID: frameworkID,
		OrgID:       orgID,
		Limit:       int32(limit),
		Offset:      int32(offset),
	})
	if err != nil {
		return nil, 0, fmt.Errorf("list controls paged: %w", err)
	}
	controls := make([]Control, 0, len(rows))
	for _, row := range rows {
		controls = append(controls, controlFromFields(controlFields{
			ID: row.ID, FrameworkID: row.FrameworkID, OrgID: row.OrgID,
			ControlID: row.ControlID, Title: row.Title, Description: row.Description,
			Domain: row.Domain, EvidenceType: row.EvidenceType, Weight: row.Weight,
			NotApplicable: row.NotApplicable, NotApplicableReason: row.NotApplicableReason,
			ManualStatus: row.ManualStatus, MaturityScore: row.MaturityScore, Owner: row.Owner,
			LastReviewedAt: row.LastReviewedAt, ReviewIntervalDays: row.ReviewIntervalDays,
			NextReviewDue: row.NextReviewDue, LastReviewedBy: row.LastReviewedBy,
			ReviewNote: row.ReviewNote, DueDate: row.DueDate,
		}))
	}
	return controls, int(total), nil
}

// ListControlsCursor returns controls using keyset pagination ordered by (control_id ASC, id ASC).
// Returns limit+1 rows so the caller can detect HasMore.
func (r *Repository) ListControlsCursor(ctx context.Context, orgID, frameworkID string, cursorControlID, cursorID string, limit int) ([]Control, error) {
	const baseQ = `
		SELECT id, framework_id, org_id, control_id, title, description, domain,
		       evidence_type, weight,
		       not_applicable, not_applicable_reason, manual_status, maturity_score, owner,
		       last_reviewed_at, review_interval_days, next_review_due,
		       last_reviewed_by, review_note, due_date
		FROM ck_controls
		WHERE framework_id = $1 AND org_id = $2`

	args := []any{frameworkID, orgID}
	q := baseQ
	n := 3
	if cursorControlID != "" && cursorID != "" {
		args = append(args, cursorControlID, cursorID)
		q += fmt.Sprintf(" AND (control_id > $%d OR (control_id = $%d AND id::text > $%d))", n, n, n+1)
		n += 2
	}
	args = append(args, int32(limit+1))
	q += fmt.Sprintf(" ORDER BY control_id ASC, id ASC LIMIT $%d", n)

	rows, err := r.db.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list controls cursor: %w", err)
	}
	defer rows.Close()

	var out []Control
	for rows.Next() {
		var f controlFields
		if err := rows.Scan(
			&f.ID, &f.FrameworkID, &f.OrgID, &f.ControlID, &f.Title, &f.Description, &f.Domain,
			&f.EvidenceType, &f.Weight,
			&f.NotApplicable, &f.NotApplicableReason, &f.ManualStatus, &f.MaturityScore, &f.Owner,
			&f.LastReviewedAt, &f.ReviewIntervalDays, &f.NextReviewDue,
			&f.LastReviewedBy, &f.ReviewNote, &f.DueDate,
		); err != nil {
			return nil, fmt.Errorf("scan control cursor row: %w", err)
		}
		out = append(out, controlFromFields(f))
	}
	return out, rows.Err()
}

// BulkUpdateControlStatus sets manual_status for all controls in ids that belong to the org.
func (r *Repository) BulkUpdateControlStatus(ctx context.Context, orgID string, ids []string, status string) error {
	if err := r.q.BulkUpdateCKControlStatus(ctx, db.BulkUpdateCKControlStatusParams{
		Status: status,
		Ids:    ids,
		OrgID:  orgID,
	}); err != nil {
		return fmt.Errorf("bulk update control status: %w", err)
	}
	return nil
}

// FindControlByCode looks up a control UUID by its text control_id code within an org.
// Returns an empty string if not found.
func (r *Repository) FindControlByCode(ctx context.Context, orgID, code string) (string, error) {
	id, err := r.q.FindCKControlByCode(ctx, db.FindCKControlByCodeParams{
		OrgID:     orgID,
		ControlID: code,
	})
	if err != nil {
		if err == pgx.ErrNoRows {
			return "", nil
		}
		return "", fmt.Errorf("find control by code %q: %w", code, err)
	}
	return id, nil
}

// --- S69-1: Prerequisite Chains ---

// UpsertControlPrerequisite inserts a row into ck_control_prerequisites,
// silently ignoring duplicates (ON CONFLICT DO NOTHING).
func (r *Repository) UpsertControlPrerequisite(ctx context.Context, e PrerequisiteEntry) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO ck_control_prerequisites
			(control_framework, control_code, prerequisite_framework, prerequisite_code,
			 dependency_type, rationale, source)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (control_framework, control_code, prerequisite_framework, prerequisite_code)
		DO NOTHING`,
		e.ControlFW, e.ControlCode, e.PrereqFW, e.PrereqCode,
		e.DependencyType, e.Rationale, e.Source,
	)
	return err
}

// ListPrerequisitesByFramework returns all prerequisite rows where the control
// OR the prerequisite belongs to the given framework (for cross-framework display).
func (r *Repository) ListPrerequisitesByFramework(ctx context.Context, frameworkName string) ([]ControlPrerequisiteRow, error) {
	// orgid-lint: global — ck_control_prerequisites is a system-level prerequisite catalogue shared across all orgs
	rows, err := r.db.Query(ctx, `
		SELECT control_framework, control_code, prerequisite_framework, prerequisite_code,
		       dependency_type, COALESCE(rationale, '')
		FROM ck_control_prerequisites
		WHERE control_framework = $1 OR prerequisite_framework = $1`,
		frameworkName,
	)
	if err != nil {
		return nil, fmt.Errorf("list prerequisites by framework: %w", err)
	}
	defer rows.Close()

	var out []ControlPrerequisiteRow
	for rows.Next() {
		var p ControlPrerequisiteRow
		if err := rows.Scan(
			&p.ControlFramework, &p.ControlCode,
			&p.PrerequisiteFramework, &p.PrerequisiteCode,
			&p.DependencyType, &p.Rationale,
		); err != nil {
			return nil, fmt.Errorf("scan prerequisite row: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetFrameworkMappingCounts returns the number of global mappings per framework-pair.
// Uses the global ck_framework_control_mappings table (text-code based).
func (r *Repository) GetFrameworkMappingCounts(ctx context.Context, orgID string) ([]FrameworkPairCountRow, error) {
	rows, err := r.db.Query(ctx, `
		SELECT m.source_framework, m.target_framework, COUNT(*) AS cnt
		FROM ck_framework_control_mappings m
		WHERE EXISTS (
			SELECT 1 FROM ck_frameworks
			WHERE org_id = $1::uuid
			  AND lower(name) LIKE '%' || lower(m.source_framework) || '%'
		)
		AND EXISTS (
			SELECT 1 FROM ck_frameworks
			WHERE org_id = $1::uuid
			  AND lower(name) LIKE '%' || lower(m.target_framework) || '%'
		)
		GROUP BY m.source_framework, m.target_framework`,
		orgID,
	)
	if err != nil {
		return nil, fmt.Errorf("get framework mapping counts: %w", err)
	}
	defer rows.Close()

	var out []FrameworkPairCountRow
	for rows.Next() {
		var p FrameworkPairCountRow
		if err := rows.Scan(&p.FrameworkAName, &p.FrameworkBName, &p.MappingCount); err != nil {
			return nil, fmt.Errorf("scan mapping count row: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SeedGlobalControlMappingsBatch writes all pairs into ck_framework_control_mappings in one
// statement (ON CONFLICT DO NOTHING) and returns the number of newly inserted rows.
func (r *Repository) SeedGlobalControlMappingsBatch(ctx context.Context, pairs []frameworkPair) (int64, error) {
	arg := db.SeedCKGlobalControlMappingsBatchParams{
		SourceFrameworks:   make([]string, len(pairs)),
		SourceControlCodes: make([]string, len(pairs)),
		TargetFrameworks:   make([]string, len(pairs)),
		TargetControlCodes: make([]string, len(pairs)),
		MappingTypes:       make([]string, len(pairs)),
	}
	for i, p := range pairs {
		arg.SourceFrameworks[i] = p.src
		arg.SourceControlCodes[i] = p.srcCode
		arg.TargetFrameworks[i] = p.tgt
		arg.TargetControlCodes[i] = p.tgtCode
		arg.MappingTypes[i] = p.mtype
	}
	n, err := r.q.SeedCKGlobalControlMappingsBatch(ctx, arg)
	if err != nil {
		return 0, fmt.Errorf("seed global control mappings (%d pairs): %w", len(pairs), err)
	}
	return n, nil
}
