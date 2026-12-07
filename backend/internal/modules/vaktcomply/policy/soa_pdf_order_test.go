// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package policy

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/shared/pdfutil/pdftest"
)

// Das SoA-PDF listet die Kontrollen in natürlicher Reihenfolge (A.5.2 vor
// A.5.10, A.8.2 vor A.8.10), auch wenn die Datenbank sie als Text sortiert.
func TestBuildSoAPDF_NatuerlicheReihenfolge(t *testing.T) {
	var entries []SoADedicatedEntry
	for _, ref := range []string{"A.5.1", "A.5.10", "A.5.2", "A.8.1", "A.8.10", "A.8.2"} {
		entries = append(entries, SoADedicatedEntry{
			ControlRef: ref, ControlName: "Kontrolle " + ref, ControlGroup: ref[2:3], Applicable: true,
		})
	}
	pdf, err := buildSoAPDF(entries, &SoASummary{Version: 1, ApplicableCount: 6}, 1, "Test GmbH")
	require.NoError(t, err)

	var got []string
	for _, r := range pdftest.TextRuns(t, pdf) {
		for _, e := range entries {
			if r.Text == e.ControlRef {
				got = append(got, r.Text)
			}
		}
	}
	assert.Equal(t, []string{"A.5.1", "A.5.2", "A.5.10", "A.8.1", "A.8.2", "A.8.10"}, got)
}
