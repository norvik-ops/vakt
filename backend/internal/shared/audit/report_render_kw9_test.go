// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package audit

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/shared/pdfutil/pdftest"
)

// Kernweg 9, Audit-Bericht. Ausgangslage wie im Protokoll vom 2026-12-06:
// ISO 27001 mit einer in der SoA ausgeschlossenen Kontrolle (A.7.4).
func kw9ReportData() *ReportData {
	longTitle := "Rollen und Verantwortlichkeiten für Informationssicherheit in der gesamten Organisation"
	rows := []ControlRow{
		{ControlID: "A.5.10", Title: "Zulässiger Gebrauch von Informationen", Domain: "Organisatorische Maßnahmen", Status: "missing"},
		{ControlID: "A.5.2", Title: longTitle, Domain: "Organisatorische Maßnahmen", Status: "in_progress", EvidenceCount: 1},
		{ControlID: "A.5.1", Title: "Informationssicherheitsrichtlinien", Domain: "Organisatorische Maßnahmen", Status: "implemented", EvidenceCount: 2},
		{ControlID: "A.7.4", Title: "Physische Sicherheitsüberwachung", Domain: "Physische Sicherheit", NotApplicable: true,
			NotApplicableReason: "Kein eigenes Rechenzentrum"},
		{ControlID: "A.7.1", Title: "Physische Sicherheitsperimeter", Domain: "Physische Sicherheit", Status: "missing"},
	}
	domains, na := GroupControls(rows)
	return &ReportData{
		OrgName:     "Test GmbH",
		GeneratedAt: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC),
		Frameworks: []FrameworkSection{
			// TotalControls = anwendbare Kontrollen (applyReadiness): 4 von 5.
			{ID: "fw-iso", Name: "ISO27001", TotalControls: 4, Implemented: 1, InProgress: 1, NotStarted: 2, ScorePct: 37.5,
				Domains: domains, NotApplicable: na},
			{ID: "fw-ai", Name: "EUAIACT", TotalControls: 0},
		},
	}
}

func renderTexts(t *testing.T, d *ReportData) []string {
	t.Helper()
	pdf, err := Render(d)
	require.NoError(t, err)
	var out []string
	for _, r := range pdftest.TextRuns(t, pdf) {
		out = append(out, r.Text)
	}
	return out
}

// „N Controls“ und die Zahl der gelisteten Kontrollen stimmen überein; die
// ausgeschlossene Kontrolle steht nur im Abschnitt „Nicht anwendbar“ mit Begründung.
func TestRender_NichtAnwendbarGetrenntUndZahlStimmt(t *testing.T) {
	texts := renderTexts(t, kw9ReportData())

	naIdx := -1
	for i, s := range texts {
		if strings.HasPrefix(s, "Nicht anwendbar (mit Begründung)") {
			naIdx = i
		}
	}
	require.GreaterOrEqual(t, naIdx, 0, "Abschnitt „Nicht anwendbar (mit Begründung)“ fehlt")

	start := -1
	for i, s := range texts {
		if strings.HasPrefix(s, "4 Controls") {
			start = i
		}
	}
	require.GreaterOrEqual(t, start, 0, "„4 Controls“ fehlt")

	var listed []string
	for _, s := range texts[start:naIdx] {
		if strings.HasPrefix(s, "A.") {
			listed = append(listed, s)
		}
	}
	assert.Equal(t, []string{"A.5.1", "A.5.2", "A.5.10", "A.7.1"}, listed,
		"Kontrollliste: genau die 4 anwendbaren, natürlich sortiert")

	rest := strings.Join(texts[naIdx:], "\n")
	assert.Contains(t, rest, "A.7.4")
	assert.Contains(t, rest, "Kein eigenes Rechenzentrum")
}

// Anzeigenamen statt interner Schlüssel in Tabelle und Überschriften.
func TestRender_FrameworkAnzeigenamen(t *testing.T) {
	all := strings.Join(renderTexts(t, kw9ReportData()), "\n")
	assert.Contains(t, all, "Framework: ISO/IEC 27001:2022")
	assert.Contains(t, all, "Framework: EU AI Act")
	assert.NotContains(t, all, "ISO27001")
	assert.NotContains(t, all, "EUAIACT")
}

// Titel werden umbrochen statt gekürzt; der Status steht als Text, nicht als „+“/„-“.
func TestRender_TitelVollstaendigUndStatusAlsText(t *testing.T) {
	texts := renderTexts(t, kw9ReportData())
	all := strings.Join(texts, " ")
	for _, s := range texts {
		assert.False(t, strings.HasSuffix(s, "...") || strings.HasSuffix(s, "…"), "gekürzter Text: %q", s)
		assert.NotContains(t, []string{"+", "-", "~"}, s, "Statusmarker ohne Legende")
	}
	assert.Contains(t, all, "in der gesamten Organisation", "Ende des langen Titels fehlt")

	statusAfter := func(id string) string {
		for i, s := range texts {
			if s == id {
				for _, n := range texts[i+1:] {
					if n == "Umgesetzt" || n == "In Bearbeitung" || n == "Offen" {
						return n
					}
				}
			}
		}
		return ""
	}
	assert.Equal(t, "Umgesetzt", statusAfter("A.5.1"))
	assert.Equal(t, "In Bearbeitung", statusAfter("A.5.2"))
	assert.Equal(t, "Offen", statusAfter("A.5.10"))
}

// Der Status folgt derselben Vorrangregel wie die Zählung (manual_status vor
// Nachweisanzahl). Vorher las der Bericht nur manual_status: eine Kontrolle mit
// einem Nachweis zählte als „in Bearbeitung“, trug in der Liste aber „-“.
func TestEffectiveStatus(t *testing.T) {
	assert.Equal(t, "implemented", EffectiveStatus("implemented", 0))
	assert.Equal(t, "in_progress", EffectiveStatus("in_progress", 5))
	assert.Equal(t, "in_progress", EffectiveStatus("partial", 0))
	assert.Equal(t, "in_progress", EffectiveStatus("", 1))
	assert.Equal(t, "implemented", EffectiveStatus("", 2))
	assert.Equal(t, "missing", EffectiveStatus("", 0))
	assert.Equal(t, "missing", EffectiveStatus("not_implemented", 3))
}
