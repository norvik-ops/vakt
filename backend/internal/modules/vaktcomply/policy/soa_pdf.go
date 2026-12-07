// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package policy

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/shared/controlref"
	"github.com/matharnica/vakt/internal/shared/pdfutil"
	"github.com/matharnica/vakt/internal/shared/percent"
)

// orgName liest den Namen der Organisation für Titelblock und Fußzeile. Ein
// Fehler bricht den Export nicht ab; dann steht dort „—“.
func (s *Service) orgName(ctx context.Context, orgID string) string {
	if s.q == nil {
		return ""
	}
	name, err := s.q.GetCKOrgName(ctx, orgID)
	if err != nil {
		log.Warn().Err(err).Str("org_id", orgID).Msg("soa pdf: org name not loaded, title block shows a dash")
		return ""
	}
	return name
}

// soaTone ordnet einem SoA-Status (statusLabel) einen Ton zu.
func soaTone(label string) pdfutil.Tone {
	switch label {
	case "Umgesetzt":
		return pdfutil.ToneOK
	case "In Bearbeitung":
		return pdfutil.TonePartial
	case "Offen":
		return pdfutil.ToneMissing
	default:
		return pdfutil.ToneNeutral
	}
}

// buildSoAPDF renders the canonical Statement of Applicability (ck_soa_entries)
// in the shared report style. Counts come unchanged from SoASummary.
func buildSoAPDF(entries []SoADedicatedEntry, summary *SoASummary, version int, orgName string) ([]byte, error) {
	exportedAt := time.Now().UTC()
	title := "ISO/IEC 27001:2022 — Anhang A"

	r := pdfutil.NewReport("L", pdfutil.ReportMeta{
		Kicker:      "Statement of Applicability",
		Title:       title,
		Org:         orgName,
		Subject:     fmt.Sprintf("Version %d · ISO/IEC 27001:2022", version),
		GeneratedAt: exportedAt,
	})
	r.AddPage()

	status := "Entwurf"
	if summary.Status == "approved" {
		status = "Genehmigt"
	}
	org := orgName
	if strings.TrimSpace(org) == "" {
		org = "—"
	}
	r.TitleBlock([]pdfutil.MetaField{
		{Label: "Organisation", Value: org},
		{Label: "Version", Value: fmt.Sprintf("%d", version)},
		{Label: "Status", Value: status},
		{Label: "Erstellt", Value: pdfutil.GermanDate(exportedAt)},
	})

	drawSoASummary(r, summary)
	drawSoATable(r, entries)

	r.Section("Hinweise", "", 10)
	r.Note("Umsetzungsgrad: umgesetzte Kontrollen zählen ganz, Kontrollen in Bearbeitung zur Hälfte; " +
		"Basis sind die anwendbaren Kontrollen.")
	r.Note("Kontrollbezeichnungen stammen aus dem hinterlegten Kontrollkatalog und erscheinen in dessen Sprache; " +
		"Normtitel können deshalb englisch sein.")

	var buf bytes.Buffer
	if err := r.Output(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// drawSoASummary setzt die Übersicht. Jede Zahl steht als eigener Textlauf
// „Beschriftung: Wert“ (Integrationstests lesen „Umsetzungsgrad: n%“).
func drawSoASummary(r *pdfutil.Report, summary *SoASummary) {
	r.Section("Übersicht", "", 30)
	x0 := r.Left()
	y0 := r.GetY()

	r.SetFont("Helvetica", "B", 14)
	r.SetTextColor(24, 28, 36)
	r.SetXY(x0, y0)
	r.CellFormat(80, 7, "Umsetzungsgrad: "+percent.Format(summary.ImplementationPct), "", 0, "L", false, 0, "")
	r.ProgressBar(x0, y0+9, 70, 2.4, summary.ImplementationPct)

	bx := x0 + 90
	bw := r.ContentWidth() - 90
	segs := []pdfutil.Segment{
		{Value: summary.ImplementedCount, Tone: pdfutil.ToneOK},
		{Value: summary.PartialCount, Tone: pdfutil.TonePartial},
		{Value: summary.PlannedCount, Tone: pdfutil.ToneNeutral},
		{Value: summary.NotStartedCount, Tone: pdfutil.ToneMissing},
	}
	r.StackedBar(bx, y0+1.5, bw, 4.5, segs)
	step := bw / 4
	x := bx
	r.LegendItem(x, y0+8.5, fmt.Sprintf("%s: %d", statusLabel("implemented"), summary.ImplementedCount), pdfutil.ToneOK, true)
	x += step
	r.LegendItem(x, y0+8.5, fmt.Sprintf("%s: %d", statusLabel("partial"), summary.PartialCount), pdfutil.TonePartial, true)
	x += step
	if summary.PlannedCount > 0 {
		// Only snapshots approved before the status came from the control carry "planned".
		r.LegendItem(x, y0+8.5, fmt.Sprintf("%s: %d", statusLabel("planned"), summary.PlannedCount), pdfutil.ToneNeutral, true)
		x += step
	}
	r.LegendItem(x, y0+8.5, fmt.Sprintf("%s: %d", statusLabel("not_started"), summary.NotStartedCount), pdfutil.ToneMissing, true)

	r.LegendItem(bx, y0+14.5, fmt.Sprintf("Kontrollen gesamt: %d", summary.ApplicableCount+summary.ExcludedCount), pdfutil.ToneNeutral, false)
	r.LegendItem(bx+step, y0+14.5, fmt.Sprintf("Anwendbar: %d", summary.ApplicableCount), pdfutil.ToneNeutral, false)
	r.LegendItem(bx+2*step, y0+14.5, fmt.Sprintf("Nicht anwendbar: %d", summary.ExcludedCount), pdfutil.ToneNeutral, false)
	r.SetXY(x0, y0+22)
}

// drawSoATable setzt alle Einträge, gruppiert nach Anhang-A-Kapitel.
func drawSoATable(r *pdfutil.Report, entries []SoADedicatedEntry) {
	if len(entries) == 0 {
		return
	}
	// Natürliche Reihenfolge (A.5.2 vor A.5.10): Die Datenbank sortiert die
	// Nummer als Text. Die Kapitelgruppen bleiben dabei zusammenhängend.
	entries = slices.Clone(entries)
	slices.SortStableFunc(entries, func(a, b SoADedicatedEntry) int { return controlref.Compare(a.ControlRef, b.ControlRef) })

	r.Section("Maßnahmen nach Anhang A", "", 24)
	w := r.ContentWidth()
	t := r.NewTable([]pdfutil.Column{
		{Header: "Kontrolle", Width: 20, Align: "L"},
		{Header: "Bezeichnung", Width: 72, Align: "L"},
		{Header: "Anwendbar", Width: 20, Align: "L"},
		{Header: "Begründung / Ausschluss", Width: w - 20 - 72 - 20 - 38 - 50, Align: "L"},
		{Header: "Status", Width: 38, Align: "L"},
		{Header: "Nachweis-Referenz", Width: 50, Align: "L"},
	})
	t.Header()

	groupLabels := map[string]string{"5": "A.5 — Organisatorisch", "6": "A.6 — Personal", "7": "A.7 — Physisch", "8": "A.8 — Technologisch"}
	currentGroup := ""
	for _, e := range entries {
		if e.ControlGroup != currentGroup {
			currentGroup = e.ControlGroup
			label := groupLabels[e.ControlGroup]
			if label == "" {
				label = "A." + e.ControlGroup
			}
			t.GroupRow(label)
		}
		applicable := "Ja"
		justText := e.Justification
		label := statusLabel(e.ImplementationStatus)
		tone := soaTone(label)
		if !e.Applicable {
			applicable = "Nein"
			justText = e.ExclusionReason
			label = "Nicht anwendbar"
			tone = pdfutil.ToneNeutral
		}
		t.Row(
			pdfutil.Cell{Text: e.ControlRef, Bold: true},
			pdfutil.Cell{Text: e.ControlName},
			pdfutil.Cell{Text: applicable},
			pdfutil.Cell{Text: justText},
			pdfutil.Cell{Badge: label, Tone: tone},
			pdfutil.Cell{Text: e.EvidenceReference},
		)
	}
}
