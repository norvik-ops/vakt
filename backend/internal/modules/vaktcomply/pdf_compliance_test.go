// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package vaktcomply

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/modules/vaktcomply/policy"
	"github.com/matharnica/vakt/internal/shared/pdfutil/pdftest"
)

// Die Compliance-Übersicht im Berichtsstil trägt ihre Kernbestandteile als
// lesbaren Text: Kennzahl mit Aufschlüsselung, Domänen, Lücken mit Grund,
// Kopf („Vertraulich“) und Fußzeile „Seite x/y“ auf jeder Seite — und der
// Tabellenkopf der Lückenliste wiederholt sich auf jeder Folgeseite.
func TestGenerateFrameworkPDF_BerichtsstilKernbestandteile(t *testing.T) {
	var controls []policy.Control
	for i := 0; i < 60; i++ {
		c := policy.Control{
			ID:        fmt.Sprintf("c-%d", i),
			ControlID: fmt.Sprintf("A.8.%d", i+1),
			Title:     fmt.Sprintf("Kontrolle %d", i+1),
			Domain:    []string{"Organisation", "Technik", "Personal"}[i%3],
		}
		switch i % 3 {
		case 0:
			c.ManualStatus = "implemented"
		case 1:
			c.ManualStatus = "in_progress"
		}
		controls = append(controls, c)
	}
	report := policy.ComputeReadinessReport(&policy.Framework{ID: "fw", Name: "ISO/IEC 27001:2022"}, controls, map[string]int{})
	gaps := &GapAnalysis{}
	for _, c := range controls[:45] {
		gaps.Gaps = append(gaps.Gaps, ControlGap{Control: c, Reason: "no_evidence"})
	}

	pdf, err := GenerateFrameworkPDF(report, gaps, "Muster GmbH", "2022")
	require.NoError(t, err)
	runs := pdftest.TextRuns(t, pdf)

	texts := map[string]bool{}
	pages := 0
	for _, r := range runs {
		texts[r.Text] = true
		if r.Page > pages {
			pages = r.Page
		}
		assert.NotEqual(t, pdftest.White, r.Color, "%q ist weiß gesetzt", r.Text)
	}
	require.Greater(t, pages, 1, "der Test braucht eine Lückenliste über mehr als eine Seite")

	for _, want := range []string{
		"COMPLIANCE-ÜBERSICHT", "ISO/IEC 27001:2022", "Muster GmbH", "2022",
		"Bereitschaftsgrad", "50%",
		"Gesamt: 60", "Abgedeckt: 20", "Teilweise: 20", "Fehlend: 20",
		"Domänen-Übersicht", "Organisation", "Technik", "Personal",
		"Lücken (45)", "A.8.1", "Kontrolle 1", "Kein Nachweis",
	} {
		assert.True(t, texts[want], "%q fehlt im PDF", want)
	}

	// Je Seite: „Vertraulich“, „Seite p/N“; ab Seite 2 der wiederholte Tabellenkopf.
	for p := 1; p <= pages; p++ {
		var onPage []string
		for _, r := range runs {
			if r.Page == p {
				onPage = append(onPage, r.Text)
			}
		}
		joined := strings.Join(onPage, "\n")
		assert.Contains(t, joined, "VERTRAULICH", "Seite %d ohne Vertraulichkeitsvermerk", p)
		assert.Contains(t, onPage, fmt.Sprintf("Seite %d/%d", p, pages), "Seite %d ohne Seitenzahl x/y", p)
		if p > 1 {
			assert.Contains(t, onPage, "Kontrolle", "Seite %d ohne wiederholten Tabellenkopf", p)
		}
	}
}

// FA-06: Eine NIS2-Lücke nennt im Compliance-PDF ihre Rechtsgrundlage
// (NIS2-RL, BSIG n.F., DVO-Anhang) als eigene Zeile unter dem Titel.
func TestGenerateFrameworkPDF_LueckeNenntRechtsgrundlage(t *testing.T) {
	cs := []policy.Control{
		{ID: "c-1", ControlID: "NIS2-B.5", Title: "Meldung an Behörde innerhalb 24 Stunden", Domain: "Incident Handling"},
		{ID: "c-2", ControlID: "A.5.1", Title: "Leitlinien", Domain: "Organisation"},
	}
	policy.EnrichControlsWithNIS2Meta(cs)
	report := policy.ComputeReadinessReport(&policy.Framework{ID: "fw", Name: "NIS2"}, cs, map[string]int{})
	gaps := &GapAnalysis{Gaps: []ControlGap{{Control: cs[0], Reason: "no_evidence"}, {Control: cs[1], Reason: "no_evidence"}}}

	pdf, err := GenerateFrameworkPDF(report, gaps, "Muster GmbH", "2022")
	require.NoError(t, err)
	var all strings.Builder
	for _, r := range pdftest.TextRuns(t, pdf) {
		all.WriteString(r.Text)
		all.WriteString(" ")
	}
	text := all.String()
	assert.Contains(t, text, "Meldung an Behörde innerhalb 24 Stunden")
	assert.Contains(t, text, "§ 32 Abs. 1 Nr. 1")
	assert.Contains(t, text, "Rechtsgrundlage:")
	assert.Equal(t, 1, strings.Count(text, "Rechtsgrundlage:"), "nur die NIS2-Lücke trägt eine Rechtsgrundlage")
}
