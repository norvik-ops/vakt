// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package policy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-pdf/fpdf"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/shared/pdfutil"
	"github.com/matharnica/vakt/internal/shared/percent"
)

// ErrSoANotInitialized is returned when no dedicated SoA exists for the org.
var ErrSoANotInitialized = errors.New("SoA not initialized — call POST /soa/init first")

// ErrExclusionReasonRequired is returned when applicable=false entries lack an exclusion_reason.
var ErrExclusionReasonRequired = errors.New("all excluded controls must have an exclusion_reason")

// ErrSoAApplicabilityOnControl meldet: Der Eintrag ist mit einer Kontrolle
// verknüpft, und die Anfrage will Anwendbarkeit oder Ausschlussbegründung
// anders setzen, als die Kontrolle sie trägt. Beides gehört der Kontrolle
// (ADR-0094); ohne Aufrufer (UpdateDedicatedSoAEntry) darf die SoA es nicht
// ändern. Mit Aufrufer läuft es über UpdateDedicatedSoAEntryDecided.
var ErrSoAApplicabilityOnControl = errors.New("applicability of a linked SoA entry is set on its control")

// ErrSoALinkChangeForbidden meldet: Die Anfrage nennt in ck_control_id eine
// andere Kontrolle als die, mit der der Eintrag verknüpft ist. Umhängen über
// die SoA ist für alle verboten (Entscheid 2026-12-05, ADR-0094) — es würde
// still ändern, aus welcher Kontrolle die SoA ihren Stand liest.
var ErrSoALinkChangeForbidden = errors.New("ck_control_id of a SoA entry cannot be changed")

// ErrSoAExclusionReasonMissing meldet: applicable=false ohne exclusion_reason.
var ErrSoAExclusionReasonMissing = errors.New("exclusion_reason is required when applicable = false")

// ErrSoAEntryNotFound meldet: kein Eintrag mit dieser control_ref in der aktuellen Version.
var ErrSoAEntryNotFound = errors.New("SoA entry not found")

// InitDedicatedSoA creates version 1 with all 93 Annex A controls for the org.
// It is idempotent — calling it again when entries exist is a no-op.
func (s *Service) InitDedicatedSoA(ctx context.Context, orgID string) error {
	exists, err := s.repo.HasDedicatedSoA(ctx, orgID)
	if err != nil {
		return fmt.Errorf("check dedicated SoA: %w", err)
	}
	if exists {
		return nil
	}
	if err := s.repo.CreateSoAVersion(ctx, orgID, 1); err != nil {
		return fmt.Errorf("create SoA version: %w", err)
	}
	if err := s.repo.InitSoAEntries(ctx, orgID, 1, ISO27001AnnexAControls); err != nil {
		return fmt.Errorf("init SoA entries: %w", err)
	}
	log.Info().Str("org_id", orgID).Int("controls", len(ISO27001AnnexAControls)).Msg("dedicated SoA initialized")
	return nil
}

// ListDedicatedSoAEntries returns entries for the org's current (highest) version.
func (s *Service) ListDedicatedSoAEntries(ctx context.Context, orgID string) ([]SoADedicatedEntry, error) {
	version, err := s.repo.GetCurrentSoAVersion(ctx, orgID)
	if err != nil {
		return nil, err
	}
	if version == 0 {
		return nil, ErrSoANotInitialized
	}
	return s.repo.ListSoAEntries(ctx, orgID, version)
}

// GetDedicatedSoAEntry returns a single entry by control_ref at the current version.
func (s *Service) GetDedicatedSoAEntry(ctx context.Context, orgID, controlRef string) (*SoADedicatedEntry, error) {
	version, err := s.repo.GetCurrentSoAVersion(ctx, orgID)
	if err != nil {
		return nil, err
	}
	if version == 0 {
		return nil, ErrSoANotInitialized
	}
	return s.repo.GetSoAEntry(ctx, orgID, controlRef, version)
}

func normLink(p *string) *string {
	if p == nil || *p == "" {
		return nil
	}
	return p
}

// UpdateDedicatedSoAEntry writes the SoA-owned fields of a single entry without
// an actor. It cannot change the applicability of an entry linked to a control
// (ErrSoAApplicabilityOnControl); see UpdateDedicatedSoAEntryDecided.
func (s *Service) UpdateDedicatedSoAEntry(ctx context.Context, orgID, controlRef string, in UpdateSoAEntryInput) error {
	_, err := s.UpdateDedicatedSoAEntryDecided(ctx, orgID, controlRef, in, nil)
	return err
}

// UpdateDedicatedSoAEntryDecided speichert einen SoA-Eintrag (PUT
// /soa/entries/:control_ref, ADR-0094).
//
// Verglichen wird mit dem Stand, den die Seite zeigt (GetSoAEntry): im
// Entwurf der Live-Stand der verknüpften Kontrolle, in einer freigegebenen
// Version der eingefrorene Stand.
//
//   - ck_control_id: Eine andere Kontrolle als die verknüpfte →
//     ErrSoALinkChangeForbidden. Fehlt das Feld (oder ist es leer), bleibt die
//     gespeicherte Verknüpfung.
//   - Freigegebene Version: Entsprechen Anwendbarkeit und Begründung dem
//     eingefrorenen Stand, wird die Kontrolle NIE geschrieben (Entscheid
//     2026-12-05) — so lassen sich Notizen, Begründung und Nachweis-Referenz
//     ändern, ohne dass der eingefrorene Stand die Kontrolle überschreibt.
//     Weicht die Anfrage davon ab, ist das eine bewusste neue Anwendbarkeit:
//     Sie gilt für den neuen Entwurf und damit für die Kontrolle, wie im
//     Entwurf. Gleicht sie dem Live-Stand, bleibt die Kontrolle unberührt.
//   - Entwurf mit verknüpfter Kontrolle: Weicht die Anfrage vom Live-Stand ab,
//     wird die Anwendbarkeit an der Kontrolle gesetzt. decide entscheidet unter
//     Zeilensperre (Freigabepflicht); decide == nil verbietet das
//     (ErrSoAApplicabilityOnControl).
//
// Kontrolle, neue Entwurfsversion und SoA-Eintrag werden in EINER Transaktion
// geschrieben: scheitert ein Schritt, bleibt nichts davon stehen. Die Rückgabe
// nennt, was sich an der Kontrolle geändert hat (nil = nichts); Changelog und
// Audit-Log schreibt der Aufrufer erst danach, also nur bei Erfolg.
func (s *Service) UpdateDedicatedSoAEntryDecided(ctx context.Context, orgID, controlRef string, in UpdateSoAEntryInput, decide StatusDecider) (*SoAControlChange, error) {
	version, err := s.repo.GetCurrentSoAVersion(ctx, orgID)
	if err != nil {
		return nil, err
	}
	if version == 0 {
		return nil, ErrSoANotInitialized
	}
	if !in.Applicable && strings.TrimSpace(in.ExclusionReason) == "" {
		return nil, ErrSoAExclusionReasonMissing
	}

	approved, err := s.repo.isSoAVersionApproved(ctx, orgID, version)
	if err != nil {
		return nil, err
	}
	shown, err := s.repo.GetSoAEntry(ctx, orgID, controlRef, version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSoAEntryNotFound
	}
	if err != nil {
		return nil, err
	}

	if req := normLink(in.CKControlID); req != nil {
		if shown.LinkedControlID == nil || *req != *shown.LinkedControlID {
			return nil, ErrSoALinkChangeForbidden
		}
	} else {
		in.CKControlID = shown.CKControlID
	}
	linked := shown.LinkedControlID != nil

	var ctl *soaControlWrite
	if linked && SoAApplicabilityDiffers(*shown, in) {
		// Im Entwurf ist shown der Live-Stand. In einer freigegebenen Version ist
		// shown eingefroren; die Anfrage weicht also bewusst davon ab, und
		// setApplicabilityLocked vergleicht unter Sperre noch mit dem Live-Stand.
		if decide == nil {
			return nil, ErrSoAApplicabilityOnControl
		}
		ctl = &soaControlWrite{
			ControlID:     *shown.LinkedControlID,
			NotApplicable: !in.Applicable,
			Reason:        in.ExclusionReason,
			Decide:        decide,
		}
	}

	change, err := s.repo.UpdateSoAEntryTx(ctx, orgID, controlRef, version, approved, in, !linked, ctl)
	if err != nil {
		return nil, err
	}
	if change != nil {
		ctrl, err := s.afterStatusWrite(ctx, orgID, change.ControlID, change.After, true)
		if err != nil {
			return nil, err
		}
		change.Title = ctrl.Title
	}
	return change, nil
}

// SetControlApplicabilityDecided setzt Anwendbarkeit und (bei einem
// Ausschluss) die Ausschlussbegründung einer Kontrolle und dazu die beiden
// SoA-Begründungstexte ihrer Legacy-Spalten — in einer Transaktion, unter
// Zeilensperre (PATCH /soa/:control_id, ADR-0094). Verantwortlicher,
// Reifegrad, Fälligkeit und manual_status werden nicht geschrieben.
func (s *Service) SetControlApplicabilityDecided(ctx context.Context, orgID, controlID string, applicable bool, reason, justYes, justNo string, decide StatusDecider) (*SoAControlChange, error) {
	change, err := s.repo.SetControlApplicabilityTx(ctx, orgID, &soaControlWrite{
		ControlID: controlID, NotApplicable: !applicable, Reason: reason, Decide: decide,
	}, justYes, justNo)
	if err != nil {
		return nil, err
	}
	if change != nil {
		ctrl, err := s.afterStatusWrite(ctx, orgID, change.ControlID, change.After, true)
		if err != nil {
			return nil, err
		}
		change.Title = ctrl.Title
	}
	return change, nil
}

// SoAApplicabilityDiffers says whether in sets applicability or exclusion
// reason differently from the (live) entry. The reason only counts for an
// exclusion; an applicable entry carries none.
func SoAApplicabilityDiffers(live SoADedicatedEntry, in UpdateSoAEntryInput) bool {
	if live.Applicable != in.Applicable {
		return true
	}
	return !in.Applicable && live.ExclusionReason != in.ExclusionReason
}

// ApproveDedicatedSoA approves the current draft version.
// Returns an error if any excluded entry lacks an exclusion_reason.
func (s *Service) ApproveDedicatedSoA(ctx context.Context, orgID, approverID string) error {
	version, err := s.repo.GetCurrentSoAVersion(ctx, orgID)
	if err != nil {
		return err
	}
	if version == 0 {
		return ErrSoANotInitialized
	}

	// The draft shows the live control state (status and applicability);
	// approval checks and freezes exactly that. Counting the stored column
	// instead would miss an exclusion set on the control — e.g. one granted by
	// an approval request, which carries no reason.
	entries, err := s.repo.ListSoAEntries(ctx, orgID, version)
	if err != nil {
		return err
	}
	missing := 0
	for _, e := range entries {
		if !e.Applicable && strings.TrimSpace(e.ExclusionReason) == "" {
			missing++
		}
	}
	if missing > 0 {
		return fmt.Errorf("%w: %d excluded controls have no reason", ErrExclusionReasonRequired, missing)
	}
	return s.repo.ApproveSoAVersion(ctx, orgID, version, approverID, entries)
}

// GetDedicatedSoAVersions returns all versions for the org.
func (s *Service) GetDedicatedSoAVersions(ctx context.Context, orgID string) ([]SoAVersion, error) {
	return s.repo.ListSoAVersions(ctx, orgID)
}

// GetDedicatedSoASummary returns aggregate statistics for the current version.
func (s *Service) GetDedicatedSoASummary(ctx context.Context, orgID string) (*SoASummary, error) {
	version, err := s.repo.GetCurrentSoAVersion(ctx, orgID)
	if err != nil {
		return nil, err
	}
	if version == 0 {
		return &SoASummary{}, nil
	}
	return s.repo.GetSoASummary(ctx, orgID, version)
}

// ExportDedicatedSoAPDF generates a PDF for the current (or specified) version.
func (s *Service) ExportDedicatedSoAPDF(ctx context.Context, orgID string) ([]byte, error) {
	version, err := s.repo.GetCurrentSoAVersion(ctx, orgID)
	if err != nil {
		return nil, err
	}
	if version == 0 {
		return nil, ErrSoANotInitialized
	}
	entries, err := s.repo.ListSoAEntries(ctx, orgID, version)
	if err != nil {
		return nil, err
	}
	summary, err := s.repo.GetSoASummary(ctx, orgID, version)
	if err != nil {
		return nil, err
	}
	return buildSoAPDF(entries, summary, version)
}

// ExportDedicatedSoACSV generates a CSV for the current version.
func (s *Service) ExportDedicatedSoACSV(ctx context.Context, orgID string) ([][]string, error) {
	version, err := s.repo.GetCurrentSoAVersion(ctx, orgID)
	if err != nil {
		return nil, err
	}
	if version == 0 {
		return nil, ErrSoANotInitialized
	}
	entries, err := s.repo.ListSoAEntries(ctx, orgID, version)
	if err != nil {
		return nil, err
	}

	rows := [][]string{
		{"Control-ID", "Control-Name", "Gruppe", "Anwendbar", "Begründung", "Ausschluss-Begründung", "Status", "Evidence-Referenz"},
	}
	for _, e := range entries {
		applicable := "Ja"
		if !e.Applicable {
			applicable = "Nein"
		}
		rows = append(rows, []string{
			e.ControlRef, e.ControlName, "A." + e.ControlGroup,
			applicable, e.Justification, e.ExclusionReason,
			statusLabel(e.ImplementationStatus), e.EvidenceReference,
		})
	}
	return rows, nil
}

// buildSoAPDF renders a PDF with all SoA entries.
func buildSoAPDF(entries []SoADedicatedEntry, summary *SoASummary, version int) ([]byte, error) {
	pdf := pdfutil.NewCustom(&fpdf.InitType{
		OrientationStr: "L",
		UnitStr:        "mm",
		SizeStr:        "A4",
	})
	pdf.SetMargins(10, 12, 10)
	pdf.SetAutoPageBreak(true, 12)

	exportedAt := time.Now().UTC()

	pdf.SetFooterFunc(func() {
		pdf.SetY(-10)
		pdf.SetFont("Helvetica", "I", 7)
		pdf.SetTextColor(150, 150, 160)
		pdf.CellFormat(0, 5, fmt.Sprintf("Vakt — Statement of Applicability v%d — %s — Seite %d/{nb}",
			version, exportedAt.Format("02.01.2006"), pdf.PageNo()), "", 0, "C", false, 0, "")
	})
	pdf.AliasNbPages("{nb}")

	// Cover page
	pdf.AddPage()
	pdf.SetFont("Helvetica", "B", 20)
	pdf.SetTextColor(30, 30, 30)
	pdf.SetY(60)
	pdf.CellFormat(0, 12, "Statement of Applicability", "", 1, "C", false, 0, "")
	pdf.SetFont("Helvetica", "", 13)
	pdf.CellFormat(0, 8, fmt.Sprintf("Version %d — ISO 27001:2022 Annex A", version), "", 1, "C", false, 0, "")
	pdf.SetFont("Helvetica", "", 10)
	pdf.SetTextColor(100, 100, 110)
	pdf.CellFormat(0, 7, fmt.Sprintf("Erstellt: %s", exportedAt.Format("02. January 2006")), "", 1, "C", false, 0, "")
	if summary.Status == "approved" {
		pdf.CellFormat(0, 7, "Status: Genehmigt", "", 1, "C", false, 0, "")
	} else {
		pdf.CellFormat(0, 7, "Status: Entwurf", "", 1, "C", false, 0, "")
	}

	// Statistics page
	pdf.AddPage()
	pdf.SetFont("Helvetica", "B", 12)
	pdf.SetTextColor(30, 30, 30)
	pdf.CellFormat(0, 8, "Übersicht", "", 1, "L", false, 0, "")
	pdf.SetFont("Helvetica", "", 10)
	pdf.CellFormat(60, 6, fmt.Sprintf("Controls gesamt: %d", summary.ApplicableCount+summary.ExcludedCount), "", 1, "L", false, 0, "")
	pdf.CellFormat(60, 6, fmt.Sprintf("Anwendbar: %d", summary.ApplicableCount), "", 1, "L", false, 0, "")
	pdf.CellFormat(60, 6, fmt.Sprintf("Nicht anwendbar: %d", summary.ExcludedCount), "", 1, "L", false, 0, "")
	pdf.CellFormat(60, 6, fmt.Sprintf("%s: %d", statusLabel("implemented"), summary.ImplementedCount), "", 1, "L", false, 0, "")
	pdf.CellFormat(60, 6, fmt.Sprintf("%s: %d", statusLabel("partial"), summary.PartialCount), "", 1, "L", false, 0, "")
	if summary.PlannedCount > 0 {
		// Only snapshots approved before the status came from the control carry "planned".
		pdf.CellFormat(60, 6, fmt.Sprintf("%s: %d", statusLabel("planned"), summary.PlannedCount), "", 1, "L", false, 0, "")
	}
	pdf.CellFormat(60, 6, fmt.Sprintf("%s: %d", statusLabel("not_started"), summary.NotStartedCount), "", 1, "L", false, 0, "")
	// Same counting rule as the readiness score: umgesetzt = ganz, in Bearbeitung = halb.
	pdf.CellFormat(60, 6, "Umsetzungsgrad: "+percent.Format(summary.ImplementationPct), "", 1, "L", false, 0, "")

	// Controls table
	pdf.AddPage()
	colWidths := []float64{18, 80, 12, 50, 40, 35, 42}
	headers := []string{"Control", "Name", "Applic.", "Begründung / Ausschluss", "Status", "Evidence-Referenz", "Gruppe"}

	// renderHeader draws the table head and restores the row style afterwards.
	// It also runs after every page break; without the reset the following rows
	// inherited the white header text and stood white on white.
	renderHeader := func() {
		pdf.SetFont("Helvetica", "B", 7)
		pdf.SetFillColor(45, 55, 72)
		pdf.SetTextColor(255, 255, 255)
		for i, h := range headers {
			pdf.CellFormat(colWidths[i], 6, h, "1", 0, "C", true, 0, "")
		}
		pdf.Ln(-1)
		pdf.SetFont("Helvetica", "", 7)
		pdf.SetTextColor(30, 30, 30)
	}
	renderHeader()

	groupLabels := map[string]string{"5": "5 — Organisatorisch", "6": "6 — Personal", "7": "7 — Physisch", "8": "8 — Technologisch"}
	currentGroup := ""

	for _, e := range entries {
		if e.ControlGroup != currentGroup {
			currentGroup = e.ControlGroup
			pdf.SetFont("Helvetica", "B", 7)
			pdf.SetFillColor(240, 242, 245)
			pdf.SetTextColor(30, 30, 30)
			label := groupLabels[e.ControlGroup]
			pdf.CellFormat(sum(colWidths), 5, "  "+label, "1", 1, "L", true, 0, "")
			pdf.SetFont("Helvetica", "", 7)
		}
		applicable := "Ja"
		if !e.Applicable {
			applicable = "Nein"
		}
		justText := e.Justification
		if !e.Applicable {
			justText = e.ExclusionReason
		}
		statusLabel := statusLabel(e.ImplementationStatus)
		if !e.Applicable {
			statusLabel = "N/A"
		}

		pdf.SetFillColor(255, 255, 255)
		pdf.CellFormat(colWidths[0], 5, e.ControlRef, "1", 0, "L", false, 0, "")
		pdf.CellFormat(colWidths[1], 5, Truncate(e.ControlName, 55), "1", 0, "L", false, 0, "")
		pdf.CellFormat(colWidths[2], 5, applicable, "1", 0, "C", false, 0, "")
		pdf.CellFormat(colWidths[3], 5, Truncate(justText, 40), "1", 0, "L", false, 0, "")
		pdf.CellFormat(colWidths[4], 5, statusLabel, "1", 0, "C", false, 0, "")
		pdf.CellFormat(colWidths[5], 5, Truncate(e.EvidenceReference, 28), "1", 0, "L", false, 0, "")
		pdf.CellFormat(colWidths[6], 5, groupLabels[e.ControlGroup], "1", 1, "L", false, 0, "")

		if pdf.GetY() > 185 {
			pdf.AddPage()
			renderHeader()
		}
	}

	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func sum(widths []float64) float64 {
	var total float64
	for _, w := range widths {
		total += w
	}
	return total
}

func Truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max-1] + "…"
}

// statusLabel uses the labels of the control page (controlDetailPage.status*
// in de.json): the SoA status IS the control status, so it reads the same.
// "planned" only occurs in snapshots approved before that rule.
func statusLabel(s string) string {
	switch s {
	case "implemented":
		return "Umgesetzt"
	case "partial":
		return "In Bearbeitung"
	case "planned":
		return "Geplant"
	default:
		return "Offen"
	}
}

// SoAStatusLabel maps an implementation_status enum to its German label. It is
// the single source shared by the SoA PDF (buildSoAPDF), XLSX and DOCX exports
// so all three read identically instead of the XLSX/DOCX leaking the raw English
// enum ("not_started", "partial", …) into a German product (R1-20-07).
func SoAStatusLabel(s string) string { return statusLabel(s) }
