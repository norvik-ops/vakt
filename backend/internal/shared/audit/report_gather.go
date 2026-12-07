package audit

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"
	"golang.org/x/sync/errgroup"

	"github.com/matharnica/vakt/internal/shared/controlref"
	"github.com/matharnica/vakt/internal/shared/dashboard"
)

// ReportData is the full dataset gathered for an audit PDF.
type ReportData struct {
	OrgName        string
	GeneratedAt    time.Time
	Frameworks     []FrameworkSection
	Risks          []RiskRow
	OpenIncidents  []IncidentRow
	ActivePolicies []PolicyRow
	OpenCAPAs      []CAPARow
	EvidenceCount  int
	ControlStats   ControlStats
	// OverallScorePct is the org-wide implementation level on the cover page:
	// the canonical readiness (ADR-0086) pooled over all frameworks when a
	// readiness source is wired, else the legacy average of the frameworks.
	OverallScorePct float64
}

// ControlStats contains aggregate control implementation totals.
type ControlStats struct {
	Total       int
	Implemented int
	InProgress  int
	NotStarted  int
}

// FrameworkSection describes one compliance framework.
//
// Domains hold only the applicable controls, so the number of listed controls
// equals TotalControls ("N Controls" in the report). Controls excluded as not
// applicable (ck_controls.not_applicable — set by the control and, since
// ADR-0094, by the SoA) are listed separately with their reason: an auditor
// expects the exclusions, but not as open controls.
type FrameworkSection struct {
	ID            string
	Name          string
	TotalControls int
	Implemented   int
	InProgress    int
	NotStarted    int
	ScorePct      float64
	Domains       []DomainSection
	NotApplicable []ControlRow
}

// DomainSection groups controls by domain within a framework.
type DomainSection struct {
	Name     string
	Controls []ControlRow
}

// ControlRow is a single control entry in the report.
//
// Status is the effective status ("implemented" | "in_progress" | "missing"),
// resolved by EffectiveStatus with the same precedence the readiness count
// uses — so the per-control status matches "x umgesetzt, y in Bearbeitung".
type ControlRow struct {
	ControlID           string
	Title               string
	Domain              string
	Status              string
	EvidenceCount       int
	NotApplicable       bool
	NotApplicableReason string
}

// EffectiveStatus mirrors policy.ResolveStatus (manual_status before evidence
// count) for the audit report; shared must not import the compliance module.
// Not-applicable controls are handled by the caller (separate list).
//
//	manual implemented / covered       -> implemented
//	manual in_progress / partial       -> in_progress
//	other manual value                 -> missing
//	no manual status: evidence >= 2    -> implemented, 1 -> in_progress, 0 -> missing
func EffectiveStatus(manualStatus string, evidenceCount int) string {
	switch manualStatus {
	case "implemented", "covered":
		return "implemented"
	case "in_progress", "partial":
		return "in_progress"
	case "":
		switch {
		case evidenceCount >= 2:
			return "implemented"
		case evidenceCount == 1:
			return "in_progress"
		default:
			return "missing"
		}
	default:
		return "missing"
	}
}

// RiskRow is a risk register entry.
type RiskRow struct {
	Title      string
	Likelihood int
	Impact     int
	Score      int
	Status     string
}

// IncidentRow is an open incident entry.
type IncidentRow struct {
	Title     string
	Severity  string
	Status    string
	CreatedAt time.Time
}

// PolicyRow is an active policy entry.
type PolicyRow struct {
	Title     string
	Version   string
	Status    string
	UpdatedAt time.Time
}

// CAPARow is an open corrective action entry.
type CAPARow struct {
	Title      string
	SourceType string
	Status     string
	DueDate    *time.Time
}

// Collect queries all data needed for the audit PDF from the DB.
//
// UX-38: the cover page ("Gesamtbewertung") and the framework table counted
// only manual_status = implemented, kept not-applicable controls in the
// denominator and averaged the framework percentages — the report opened from
// the Comply overview showed a different number than the dashboard next to it.
// With a readiness source (the same one the dashboard gets, injected by
// cmd/api because shared must not import the compliance module) the counts and
// percentages are the canonical readiness. readiness may be nil (tests, old
// wiring); the legacy figures stay then and a warning is logged.
func Collect(ctx context.Context, db *pgxpool.Pool, orgID string, readiness dashboard.ReadinessSource) (*ReportData, error) {
	d := &ReportData{GeneratedAt: time.Now()}

	// Resolve org name (soft-fail).
	if err := db.QueryRow(ctx, `SELECT name FROM organizations WHERE id=$1::uuid`, orgID).Scan(&d.OrgName); err != nil {
		log.Warn().Err(err).Str("org_id", orgID).Msg("audit: could not resolve org name")
	}
	if d.OrgName == "" {
		d.OrgName = orgID
	}

	g, gctx := errgroup.WithContext(ctx)

	// ── Frameworks + controls per domain ──────────────────────────────────────
	g.Go(func() error {
		fwRows, err := db.Query(gctx, `
			SELECT f.id::text, f.name,
			       COUNT(c.id) FILTER (WHERE NOT c.not_applicable)::int                             AS total,
			       COUNT(c.id) FILTER (WHERE c.manual_status = 'implemented' AND NOT c.not_applicable)::int AS implemented,
			       COUNT(c.id) FILTER (WHERE c.manual_status = 'in_progress' AND NOT c.not_applicable)::int AS in_progress
			FROM ck_frameworks f
			LEFT JOIN ck_controls c ON c.framework_id = f.id AND c.org_id = f.org_id
			WHERE f.org_id = $1::uuid
			GROUP BY f.id, f.name
			ORDER BY f.name`, orgID)
		if err != nil {
			log.Error().Err(err).Msg("auditreport: framework query")
			return nil
		}
		defer fwRows.Close()

		type fwMeta struct {
			id          string
			name        string
			total       int
			implemented int
			inProgress  int
		}
		var frameworks []fwMeta
		for fwRows.Next() {
			var fm fwMeta
			if err := fwRows.Scan(&fm.id, &fm.name, &fm.total, &fm.implemented, &fm.inProgress); err != nil {
				log.Error().Err(err).Msg("auditreport: scan framework")
				continue
			}
			frameworks = append(frameworks, fm)
		}
		_ = fwRows.Err()

		// S98-9: load domains + controls for ALL frameworks in ONE query
		// (was N+1: one controls query per framework), then group in-memory.
		byFw := make(map[string][]ControlRow)
		ctrlRows, cerr := db.Query(gctx, `
			SELECT c.framework_id::text, c.control_id, c.title, c.domain,
			       COALESCE(c.manual_status, '') AS manual_status,
			       c.not_applicable,
			       COALESCE(c.not_applicable_reason, '') AS not_applicable_reason,
			       COUNT(e.id)::int               AS evidence_count
			FROM ck_controls c
			LEFT JOIN ck_evidence e ON e.control_id = c.id
			WHERE c.org_id = $1::uuid
			GROUP BY c.id, c.framework_id, c.control_id, c.title, c.domain, c.manual_status,
			         c.not_applicable, c.not_applicable_reason
			ORDER BY c.framework_id, c.domain, c.control_id`, orgID)
		if cerr != nil {
			log.Error().Err(cerr).Msg("auditreport: controls query")
		} else {
			for ctrlRows.Next() {
				var fwID, manual string
				var cr ControlRow
				if err := ctrlRows.Scan(&fwID, &cr.ControlID, &cr.Title, &cr.Domain, &manual,
					&cr.NotApplicable, &cr.NotApplicableReason, &cr.EvidenceCount); err != nil {
					log.Error().Err(err).Msg("auditreport: scan control")
					continue
				}
				cr.Status = EffectiveStatus(manual, cr.EvidenceCount)
				byFw[fwID] = append(byFw[fwID], cr)
			}
			ctrlRows.Close()
			_ = ctrlRows.Err()
		}

		for _, fm := range frameworks {
			notStarted := fm.total - fm.implemented - fm.inProgress
			if notStarted < 0 {
				notStarted = 0
			}
			scorePct := 0.0
			if fm.total > 0 {
				scorePct = float64(fm.implemented) / float64(fm.total) * 100
			}

			domains, notApplicable := GroupControls(byFw[fm.id])

			d.Frameworks = append(d.Frameworks, FrameworkSection{
				ID:            fm.id,
				Name:          fm.name,
				TotalControls: fm.total,
				Implemented:   fm.implemented,
				InProgress:    fm.inProgress,
				NotStarted:    notStarted,
				ScorePct:      scorePct,
				Domains:       domains,
				NotApplicable: notApplicable,
			})
		}
		return nil
	})

	// ── Top 20 risks by score ─────────────────────────────────────────────────
	g.Go(func() error {
		rows, err := db.Query(gctx, `
			SELECT title,
			       likelihood::int,
			       impact::int,
			       (likelihood * impact)::int AS score,
			       status
			FROM ck_risks
			WHERE org_id = $1::uuid
			ORDER BY score DESC, updated_at DESC
			LIMIT 20`, orgID)
		if err != nil {
			log.Error().Err(err).Msg("auditreport: risks query")
			return nil
		}
		defer rows.Close()
		for rows.Next() {
			var r RiskRow
			if err := rows.Scan(&r.Title, &r.Likelihood, &r.Impact, &r.Score, &r.Status); err != nil {
				log.Error().Err(err).Msg("auditreport: scan risk")
				continue
			}
			d.Risks = append(d.Risks, r)
		}
		return rows.Err()
	})

	// ── Open incidents ────────────────────────────────────────────────────────
	g.Go(func() error {
		rows, err := db.Query(gctx, `
			SELECT title, severity, status, created_at
			FROM ck_incidents
			WHERE org_id = $1::uuid AND status IN ('open','investigating')
			ORDER BY
				CASE severity WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 ELSE 3 END,
				created_at DESC`, orgID)
		if err != nil {
			log.Error().Err(err).Msg("auditreport: incidents query")
			return nil
		}
		defer rows.Close()
		for rows.Next() {
			var r IncidentRow
			if err := rows.Scan(&r.Title, &r.Severity, &r.Status, &r.CreatedAt); err != nil {
				log.Error().Err(err).Msg("auditreport: scan incident")
				continue
			}
			d.OpenIncidents = append(d.OpenIncidents, r)
		}
		return rows.Err()
	})

	// ── Active policies ───────────────────────────────────────────────────────
	g.Go(func() error {
		rows, err := db.Query(gctx, `
			SELECT title, version, status, updated_at
			FROM ck_policies
			WHERE org_id = $1::uuid
			ORDER BY updated_at DESC`, orgID)
		if err != nil {
			log.Error().Err(err).Msg("auditreport: policies query")
			return nil
		}
		defer rows.Close()
		for rows.Next() {
			var r PolicyRow
			if err := rows.Scan(&r.Title, &r.Version, &r.Status, &r.UpdatedAt); err != nil {
				log.Error().Err(err).Msg("auditreport: scan policy")
				continue
			}
			d.ActivePolicies = append(d.ActivePolicies, r)
		}
		return rows.Err()
	})

	// ── Open CAPAs ────────────────────────────────────────────────────────────
	g.Go(func() error {
		rows, err := db.Query(gctx, `
			SELECT title, source_type, status, due_date
			FROM ck_capas
			WHERE org_id = $1::uuid AND status NOT IN ('closed','verified')
			ORDER BY
				CASE priority WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 ELSE 3 END,
				created_at DESC`, orgID)
		if err != nil {
			log.Error().Err(err).Msg("auditreport: capas query")
			return nil
		}
		defer rows.Close()
		for rows.Next() {
			var r CAPARow
			if err := rows.Scan(&r.Title, &r.SourceType, &r.Status, &r.DueDate); err != nil {
				log.Error().Err(err).Msg("auditreport: scan capa")
				continue
			}
			d.OpenCAPAs = append(d.OpenCAPAs, r)
		}
		return rows.Err()
	})

	// ── Evidence count ────────────────────────────────────────────────────────
	g.Go(func() error {
		var n int64
		if err := db.QueryRow(gctx,
			`SELECT COUNT(*)::bigint FROM ck_evidence WHERE org_id=$1::uuid`, orgID,
		).Scan(&n); err != nil {
			log.Error().Err(err).Msg("auditreport: evidence count")
		}
		d.EvidenceCount = int(n)
		return nil
	})

	// ── Global control stats ──────────────────────────────────────────────────
	g.Go(func() error {
		var total, implemented, inProgress int64
		if err := db.QueryRow(gctx, `
			SELECT
				COUNT(*)::bigint,
				COUNT(*) FILTER (WHERE manual_status = 'implemented')::bigint,
				COUNT(*) FILTER (WHERE manual_status = 'in_progress')::bigint
			FROM ck_controls WHERE org_id=$1::uuid AND NOT not_applicable`, orgID,
		).Scan(&total, &implemented, &inProgress); err != nil {
			log.Error().Err(err).Msg("auditreport: control stats")
		}
		d.ControlStats = ControlStats{
			Total:       int(total),
			Implemented: int(implemented),
			InProgress:  int(inProgress),
			NotStarted:  int(total) - int(implemented) - int(inProgress),
		}
		if d.ControlStats.NotStarted < 0 {
			d.ControlStats.NotStarted = 0
		}
		return nil
	})

	_ = g.Wait()
	d.OverallScorePct = averageScore(d.Frameworks)
	if readiness == nil {
		log.Warn().Str("org_id", orgID).Msg("auditreport: no readiness source — legacy control counts")
		return d, nil
	}
	summary, err := readiness.ReadinessSummary(ctx, orgID)
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("auditreport: readiness — legacy control counts")
		return d, nil
	}
	applyReadiness(d, summary)
	return d, nil
}

// GroupControls splits a framework's controls into the applicable ones,
// grouped by domain (domains alphabetical, controls in natural order:
// A.5.2 before A.5.10), and the not-applicable ones in natural order.
func GroupControls(controls []ControlRow) ([]DomainSection, []ControlRow) {
	sorted := slices.Clone(controls)
	slices.SortStableFunc(sorted, func(a, b ControlRow) int {
		if c := strings.Compare(a.Domain, b.Domain); c != 0 {
			return c
		}
		return controlref.Compare(a.ControlID, b.ControlID)
	})
	var domains []DomainSection
	var notApplicable []ControlRow
	for _, c := range sorted {
		if c.NotApplicable {
			notApplicable = append(notApplicable, c)
			continue
		}
		if n := len(domains); n == 0 || domains[n-1].Name != c.Domain {
			domains = append(domains, DomainSection{Name: c.Domain})
		}
		domains[len(domains)-1].Controls = append(domains[len(domains)-1].Controls, c)
	}
	slices.SortStableFunc(notApplicable, func(a, b ControlRow) int { return controlref.Compare(a.ControlID, b.ControlID) })
	return domains, notApplicable
}

// applyReadiness replaces the per-framework counts, the control stats and the
// overall score with the canonical readiness tally. TotalControls becomes the
// number of applicable controls, the denominator of ScorePct — as on the
// dashboard ("x / y umgesetzt").
func applyReadiness(d *ReportData, summary dashboard.ReadinessSummary) {
	for i := range d.Frameworks {
		r := summary.ByFramework[d.Frameworks[i].ID]
		d.Frameworks[i].TotalControls = r.Applicable
		d.Frameworks[i].Implemented = r.Covered
		d.Frameworks[i].InProgress = r.Partial
		d.Frameworks[i].NotStarted = max(r.Applicable-r.Covered-r.Partial, 0)
		d.Frameworks[i].ScorePct = r.Score
	}
	o := summary.Overall
	d.ControlStats = ControlStats{
		Total:       o.Applicable,
		Implemented: o.Covered,
		InProgress:  o.Partial,
		NotStarted:  max(o.Applicable-o.Covered-o.Partial, 0),
	}
	d.OverallScorePct = o.Score
}

// averageScore is the legacy cover value: the plain average of the framework
// percentages. Used only without a readiness source.
func averageScore(fws []FrameworkSection) float64 {
	if len(fws) == 0 {
		return 0
	}
	var sum float64
	for _, fw := range fws {
		sum += fw.ScorePct
	}
	return sum / float64(len(fws))
}
