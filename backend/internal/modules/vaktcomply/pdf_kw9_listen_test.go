// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package vaktcomply

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/modules/vaktcomply/policy"
	"github.com/matharnica/vakt/internal/shared/pdfutil/pdftest"
)

// Kernweg 9, Compliance-Übersicht: Die Lückenliste führt keine nicht
// anwendbare Kontrolle, nennt das Framework mit Anzeigenamen und listet die
// Kontrollen in natürlicher Reihenfolge.
func TestGenerateFrameworkPDF_LueckenlisteOhneNichtAnwendbare(t *testing.T) {
	fw := &policy.Framework{ID: "fw-1", Name: "ISO27001"}
	controls := []policy.Control{
		{ID: "c-1", ControlID: "A.5.1", Title: "Leitlinien", Domain: "Organisatorisch"},
		{ID: "c-2", ControlID: "A.5.10", Title: "Zulässiger Gebrauch", Domain: "Organisatorisch"},
		{ID: "c-3", ControlID: "A.5.2", Title: "Rollen", Domain: "Organisatorisch"},
		{ID: "c-4", ControlID: "A.7.4", Title: "Physische Überwachung", Domain: "Physisch", NotApplicable: true},
	}
	counts := map[string]int{}
	report := policy.ComputeReadinessReport(fw, controls, counts)
	gaps := policy.BuildGapAnalysis(fw.ID, controls, counts, nil)

	pdf, err := GenerateFrameworkPDF(report, gaps, "Test GmbH", "2022")
	require.NoError(t, err)
	runs := pdftest.TextRuns(t, pdf)

	var texts, ids []string
	for _, r := range runs {
		texts = append(texts, r.Text)
		if strings.HasPrefix(r.Text, "A.") {
			ids = append(ids, r.Text)
		}
	}
	all := strings.Join(texts, "\n")

	assert.Contains(t, texts, "Nicht anwendbar: 1")
	assert.Contains(t, texts, "Fehlend: 3")
	assert.Contains(t, texts, "Lücken (3)", "Lückenzahl = Fehlend")
	assert.NotContains(t, ids, "A.7.4", "nicht anwendbare Kontrolle steht als Lücke in der Liste")
	assert.Equal(t, []string{"A.5.1", "A.5.2", "A.5.10"}, ids, "Lückenliste natürlich sortiert")

	assert.Contains(t, all, "ISO/IEC 27001:2022")
	assert.NotContains(t, all, "ISO27001", "interner Schlüssel im PDF")
}

// Entwurfs-SoA: Anzeigename statt Schlüssel, natürliche Reihenfolge.
func TestGenerateSoAPDF_AnzeigenameUndReihenfolge(t *testing.T) {
	var rows []SoARow
	for _, id := range []string{"A.5.10", "A.5.2", "A.5.1"} {
		rows = append(rows, SoARow{ControlID: id, Title: "Kontrolle " + id, Domain: "A.5 Organisatorisch", Applicable: true})
	}
	pdf, err := GenerateSoAPDF(rows, "ISO27001", "Test GmbH", time.Now(), true)
	require.NoError(t, err)

	var texts, ids []string
	for _, r := range pdftest.TextRuns(t, pdf) {
		texts = append(texts, r.Text)
		if strings.HasPrefix(r.Text, "A.5.") {
			ids = append(ids, r.Text)
		}
	}
	assert.Equal(t, []string{"A.5.1", "A.5.2", "A.5.10"}, ids)
	assert.NotContains(t, strings.Join(texts, "\n"), "ISO27001")
}
