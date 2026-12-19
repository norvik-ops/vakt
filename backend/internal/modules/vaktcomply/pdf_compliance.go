// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package vaktcomply

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/matharnica/vakt/internal/shared/controlref"
	"github.com/matharnica/vakt/internal/shared/frameworkname"
	"github.com/matharnica/vakt/internal/shared/pdfutil"
	"github.com/matharnica/vakt/internal/shared/percent"
)

// Compliance-Übersicht und Entwurfs-SoA im gemeinsamen Berichtsstil
// (pdfutil.Report). Die Zahlen kommen unverändert aus ReadinessReport,
// GapAnalysis und SoARow; hier wird nur gesetzt, nicht gerechnet.

// catalogLanguageNote steht in jedem Bericht, der Kontrolltitel aus dem Katalog
// zeigt: Die Titel werden nicht übersetzt, sondern so gesetzt, wie sie
// hinterlegt sind (bei ISO/IEC 27001 teils die englischen Normtitel).
const catalogLanguageNote = "Kontroll- und Domänenbezeichnungen stammen aus dem hinterlegten Kontrollkatalog " +
	"und erscheinen in dessen Sprache; Normtitel können deshalb englisch sein."

// versionLabel gibt die Framework-Version für den Titelblock zurück („—“, wenn
// keine gepflegt ist).
func versionLabel(version string) string {
	if strings.TrimSpace(version) == "" {
		return "—"
	}
	return version
}

func orgOrDash(org string) string {
	if strings.TrimSpace(org) == "" {
		return "—"
	}
	return org
}

// gapReasonLabel und gapReasonTone: Grund einer Lücke als Text und Ton.
var gapReasonLabels = map[string]string{
	"no_evidence":       "Kein Nachweis",
	"evidence_expiring": "Nachweis läuft ab",
	"review_pending":    "Prüfung ausstehend",
}

func gapReasonTone(reason string) pdfutil.Tone {
	switch reason {
	case "no_evidence":
		return pdfutil.ToneMissing
	case "evidence_expiring":
		return pdfutil.TonePartial
	default:
		return pdfutil.ToneNeutral
	}
}

// GenerateFrameworkPDF renders a human-readable compliance overview as PDF bytes.
// frameworkVersion is shown in the title block only ("—" when empty).
func GenerateFrameworkPDF(report *ReadinessReport, gaps *GapAnalysis, orgName, frameworkVersion string) ([]byte, error) {
	now := time.Now()
	// Titel, Feld „Framework“, Kopf- und Fußzeile nennen den Anzeigenamen
	// („ISO/IEC 27001:2022“), nicht den internen Schlüssel („ISO27001“).
	name := frameworkname.Display(report.FrameworkName)
	title := name
	if report.FrameworkName == "DORA" {
		title = "DORA-Framework"
	}

	r := pdfutil.NewReport("P", pdfutil.ReportMeta{
		Kicker:      "Compliance-Übersicht",
		Title:       title,
		Org:         orgName,
		Subject:     name,
		GeneratedAt: now,
	})
	r.AddPage()
	r.TitleBlock([]pdfutil.MetaField{
		{Label: "Organisation", Value: orgOrDash(orgName)},
		{Label: "Framework", Value: name},
		{Label: "Version", Value: versionLabel(frameworkVersion)},
		{Label: "Stand", Value: pdfutil.GermanDateTime(now)},
	})

	drawReadiness(r, report)
	drawDomainTable(r, report)
	drawGapTable(r, gaps)

	r.Section("Hinweise zum Bericht", "", 12)
	r.Note("Bereitschaftsgrad: umgesetzte Kontrollen zählen ganz, teilweise umgesetzte zur Hälfte; " +
		"nicht anwendbare Kontrollen sind nicht mitgezählt.")
	r.Note(catalogLanguageNote)
	r.Note("Automatisch erzeugt von Vakt Comply aus dem Datenstand vom " + pdfutil.GermanDateTime(now) + ".")

	var buf bytes.Buffer
	if err := r.Output(&buf); err != nil {
		return nil, fmt.Errorf("pdf output: %w", err)
	}
	return buf.Bytes(), nil
}

// drawReadiness setzt die Kennzahl: Prozentwert mit Balken links, Verteilung
// der anwendbaren Kontrollen rechts. Die Texte „Gesamt: n“, „Abgedeckt: n“,
// „Teilweise: n“, „Fehlend: n“ sind je ein eigener Textlauf — Kernweg 5 liest sie.
func drawReadiness(r *pdfutil.Report, report *ReadinessReport) {
	r.Section("Bereitschaftsgrad", "", 30)
	x0 := r.Left()
	y0 := r.GetY()
	applicable := report.TotalControls - report.NotApplicable

	r.SetFont("Helvetica", "B", 32)
	r.SetTextColor(24, 28, 36)
	r.SetXY(x0, y0)
	r.CellFormat(50, 13, percent.Format(report.ReadinessScore), "", 0, "L", false, 0, "")
	r.ProgressBar(x0, y0+15, 44, 2.2, report.ReadinessScore)
	r.SetFont("Helvetica", "", 7.5)
	r.SetTextColor(100, 107, 118)
	r.SetXY(x0, y0+19)
	r.CellFormat(50, 4, fmt.Sprintf("über %d anwendbare Kontrollen", applicable), "", 0, "L", false, 0, "")

	bx := x0 + 58
	bw := r.ContentWidth() - 58
	r.SetXY(bx, y0)
	r.CellFormat(bw, 4, "Verteilung der anwendbaren Kontrollen", "", 0, "L", false, 0, "")
	r.StackedBar(bx, y0+6, bw, 4.5, []pdfutil.Segment{
		{Value: report.Covered, Tone: pdfutil.ToneOK},
		{Value: report.Partial, Tone: pdfutil.TonePartial},
		{Value: report.Missing, Tone: pdfutil.ToneMissing},
	})
	step := bw / 3
	r.LegendItem(bx, y0+13, fmt.Sprintf("Abgedeckt: %d", report.Covered), pdfutil.ToneOK, true)
	r.LegendItem(bx+step, y0+13, fmt.Sprintf("Teilweise: %d", report.Partial), pdfutil.TonePartial, true)
	r.LegendItem(bx+2*step, y0+13, fmt.Sprintf("Fehlend: %d", report.Missing), pdfutil.ToneMissing, true)
	r.LegendItem(bx, y0+19, fmt.Sprintf("Gesamt: %d", report.TotalControls), pdfutil.ToneNeutral, false)
	if report.NotApplicable > 0 {
		r.LegendItem(bx+step, y0+19, fmt.Sprintf("Nicht anwendbar: %d", report.NotApplicable), pdfutil.ToneNeutral, true)
	}
	r.SetXY(x0, y0+27)
}

// drawDomainTable setzt die Domänen-Übersicht. Spaltenreihenfolge der Textläufe
// je Zeile: Domäne, Kontrollen, Abgedeckt, Bereitschaft (der Mini-Balken ist
// Grafik, kein Text).
func drawDomainTable(r *pdfutil.Report, report *ReadinessReport) {
	if len(report.ByDomain) == 0 {
		return
	}
	r.Section("Domänen-Übersicht", "", 20)
	w := r.ContentWidth()
	t := r.NewTable([]pdfutil.Column{
		{Header: "Domäne", Width: w - 22 - 22 - 44, Align: "L"},
		{Header: "Kontrollen", Width: 22, Align: "R"},
		{Header: "Abgedeckt", Width: 22, Align: "R"},
		{Header: "Bereitschaft", Width: 44, Align: "R"},
	})
	t.Header()
	// ByDomain kommt aus einer Map und hat keine feste Reihenfolge; im Bericht
	// stehen die Domänen alphabetisch, damit zwei Exporte vergleichbar sind.
	domains := slices.Clone(report.ByDomain)
	slices.SortStableFunc(domains, func(a, b DomainScore) int { return strings.Compare(a.Domain, b.Domain) })
	for _, d := range domains {
		t.Row(
			pdfutil.Cell{Text: d.Domain},
			pdfutil.Cell{Text: fmt.Sprintf("%d", d.Total)},
			pdfutil.Cell{Text: fmt.Sprintf("%d", d.Covered)},
			pdfutil.Cell{Text: percent.Format(d.Score), HasBar: true, Bar: d.Score, Bold: true},
		)
	}
}

// drawGapTable setzt die Lückenliste mit dem Grund als Badge.
func drawGapTable(r *pdfutil.Report, gaps *GapAnalysis) {
	if gaps == nil || len(gaps.Gaps) == 0 {
		r.Section("Lücken", "", 8)
		r.Body("Keine Lücken gefunden — vollständige Abdeckung!")
		return
	}
	r.Section(fmt.Sprintf("Lücken (%d)", len(gaps.Gaps)),
		"Kontrollen ohne gültigen Nachweis, mit ablaufendem Nachweis oder ausstehender Prüfung.", 20)
	w := r.ContentWidth()
	t := r.NewTable([]pdfutil.Column{
		{Header: "Kontrolle", Width: 24, Align: "L"},
		{Header: "Titel", Width: w - 24 - 44, Align: "L"},
		{Header: "Grund", Width: 44, Align: "L"},
	})
	t.Header()
	// Natürliche Reihenfolge (A.5.2 vor A.5.10), wie in SoA und Audit-Bericht.
	list := slices.Clone(gaps.Gaps)
	slices.SortStableFunc(list, func(a, b ControlGap) int { return controlref.Compare(a.Control.ControlID, b.Control.ControlID) })
	for _, gap := range list {
		reason := gapReasonLabels[gap.Reason]
		if reason == "" {
			reason = gap.Reason
		}
		t.Row(
			pdfutil.Cell{Text: gap.Control.ControlID, Bold: true},
			pdfutil.Cell{Text: gapTitleText(gap.Control)},
			pdfutil.Cell{Badge: reason, Tone: gapReasonTone(gap.Reason)},
		)
	}
}

// gapTitleText setzt den Titel einer Lücke; trägt die Kontrolle eine
// Rechtsgrundlage (heute NIS2: NIS2-RL · BSIG · DVO-Anhang, FA-06), steht sie
// als eigene Zeile darunter.
func gapTitleText(c Control) string {
	if c.RegulationSource == "" {
		return c.Title
	}
	return c.Title + "\nRechtsgrundlage: " + c.RegulationSource
}

// soaStatusTone ordnet dem Umsetzungsstand der Entwurfs-SoA einen Ton zu.
func soaStatusTone(label string) pdfutil.Tone {
	switch label {
	case "Umgesetzt":
		return pdfutil.ToneOK
	case "In Bearbeitung", "in Umsetzung":
		return pdfutil.TonePartial
	case "Offen":
		return pdfutil.ToneMissing
	default:
		return pdfutil.ToneNeutral
	}
}

// GenerateSoAPDF renders an ISO 27001 Statement of Applicability as a PDF document.
// Controls are grouped by domain (A.5, A.6, A.7, A.8).
//
// draft marks the output as a non-approved draft derived from control status. It is
// set only when no canonical SoA (ck_soa_entries) has been initialised yet — see
// R1-36a-D02 / ADR-0091. When true, a visible banner keeps this document from being
// mistaken for the canonical, versioned Statement of Applicability.
func GenerateSoAPDF(rows []SoARow, frameworkName, orgName string, generatedAt time.Time, draft bool) ([]byte, error) {
	frameworkName = frameworkname.Display(frameworkName)
	rows = slices.Clone(rows)
	slices.SortStableFunc(rows, func(a, b SoARow) int { return controlref.Compare(a.ControlID, b.ControlID) })
	r := pdfutil.NewReport("L", pdfutil.ReportMeta{
		Kicker:      "Statement of Applicability",
		Title:       frameworkName,
		Org:         orgName,
		Subject:     frameworkName,
		GeneratedAt: generatedAt,
	})
	r.AddPage()
	fields := []pdfutil.MetaField{
		{Label: "Organisation", Value: orgOrDash(orgName)},
		{Label: "Framework", Value: frameworkName},
		{Label: "Erstellt", Value: pdfutil.GermanDateTime(generatedAt)},
	}
	if draft {
		fields = append(fields, pdfutil.MetaField{Label: "Status", Value: "Entwurf"})
	}
	r.TitleBlock(fields)

	r.Body("Dieses Dokument listet alle Maßnahmen gemäß " + frameworkName +
		" und gibt für jede an, ob sie anwendbar ist (inkl. Begründung) sowie den aktuellen Umsetzungsstand." +
		" Es dient als formelles Nachweis-Dokument für interne und externe Audits.")
	r.SetY(r.GetY() + 3)

	// R1-36a-D02 / ADR-0091: stamp the draft fallback unmistakably. The canonical
	// SoA lives in ck_soa_entries; this control-status-derived variant is only a
	// draft and must never look like the approved document.
	if draft {
		r.Callout("ENTWURF — nicht die freigegebene SoA",
			"Aus dem Control-Status abgeleitet, solange keine kanonische SoA "+
				"(Seite „Statement of Applicability“) initialisiert ist.", pdfutil.TonePartial)
	}

	// Group rows by domain, in first-seen order.
	seen := make(map[string]bool)
	var order []string
	byDomain := make(map[string][]SoARow)
	for _, row := range rows {
		if !seen[row.Domain] {
			seen[row.Domain] = true
			order = append(order, row.Domain)
		}
		byDomain[row.Domain] = append(byDomain[row.Domain], row)
	}

	if len(order) > 0 {
		r.Section("Maßnahmen", "", 24)
		w := r.ContentWidth()
		t := r.NewTable([]pdfutil.Column{
			{Header: "Kontrolle", Width: 20, Align: "L"},
			{Header: "Bezeichnung", Width: 70, Align: "L"},
			{Header: "Anwendbar", Width: 20, Align: "L"},
			{Header: "Begründung / Ausschluss", Width: w - 20 - 70 - 20 - 72 - 20, Align: "L"},
			{Header: "Umsetzungsstand", Width: 72, Align: "L"},
			{Header: "Nachweise", Width: 20, Align: "R"},
		})
		t.Header()
		for _, domain := range order {
			t.GroupRow(domain)
			for _, row := range byDomain[domain] {
				applicable := "Ja"
				if !row.Applicable {
					applicable = "Nein"
				}

				status := row.ManualStatus
				if status == "" && row.EvidenceCount > 0 {
					status = "in Umsetzung"
				} else if status == "implemented" {
					status = "Umgesetzt"
				} else if status == "in_progress" {
					status = "In Bearbeitung"
				} else if status == "" {
					status = "Offen"
				}

				var impl []string
				if row.Implementation != "" {
					impl = append(impl, row.Implementation)
				}
				if row.Responsible != "" {
					impl = append(impl, "Verantw.: "+row.Responsible)
				}

				t.Row(
					pdfutil.Cell{Text: row.ControlID, Bold: true},
					pdfutil.Cell{Text: row.Title},
					pdfutil.Cell{Text: applicable},
					pdfutil.Cell{Text: row.Justification},
					pdfutil.Cell{Badge: status, Tone: soaStatusTone(status), Text: strings.Join(impl, "\n")},
					pdfutil.Cell{Text: fmt.Sprintf("%d", row.EvidenceCount)},
				)
			}
		}
	}

	r.Section("Hinweise", "", 10)
	r.Note(catalogLanguageNote)
	r.Note("Dieses Dokument ersetzt keine Rechtsberatung.")

	var out bytes.Buffer
	if err := r.Output(&out); err != nil {
		return nil, fmt.Errorf("render soa pdf: %w", err)
	}
	return out.Bytes(), nil
}
