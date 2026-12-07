// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package policy

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/shared/frameworkname"
)

// Eine in der SoA ausgeschlossene Kontrolle (not_applicable) ist keine Lücke.
// Vorher stand A.7.4 in der Lückenliste der Compliance-Übersicht mit „Kein
// Nachweis“, während der Kopf desselben PDFs sie als „Nicht anwendbar: 1“ zählte.
func TestBuildGapAnalysis_NichtAnwendbarIstKeineLuecke(t *testing.T) {
	soon := time.Now().Add(24 * time.Hour)
	controls := []Control{
		{ID: "c-1", ControlID: "A.7.3"},
		{ID: "c-2", ControlID: "A.7.4", NotApplicable: true, NotApplicableReason: "Kein eigenes Gebäude"},
		{ID: "c-3", ControlID: "A.7.5", NotApplicable: true},
		{ID: "c-4", ControlID: "A.7.6"},
	}
	counts := map[string]int{"c-3": 1, "c-4": 2}
	expiry := map[string]*time.Time{"c-3": &soon}

	got := BuildGapAnalysis("fw-1", controls, counts, expiry)

	var ids []string
	for _, g := range got.Gaps {
		ids = append(ids, g.Control.ControlID)
	}
	assert.Equal(t, []string{"A.7.3"}, ids, "nur die anwendbare Kontrolle ohne Nachweis ist eine Lücke")

	// Die Lückenliste und die Zählung „Fehlend“ des Bereitschaftsgrads stimmen überein.
	report := ComputeReadinessReport(&Framework{ID: "fw-1"}, controls, counts)
	require.Equal(t, 2, report.NotApplicable)
	assert.Equal(t, report.Missing, len(got.Gaps))
}

// Jedes eingebaute Framework hat einen Anzeigenamen für die Berichte — sonst
// stünde dort der interne Schlüssel („EUAIACT“).
func TestBuiltinFrameworks_HabenAnzeigenamen(t *testing.T) {
	for _, b := range builtinAvailable {
		assert.True(t, frameworkname.Known(b.name), "%s hat keinen Eintrag in shared/frameworkname", b.name)
	}
}
