// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package policy

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// FA-06: Jede NIS2-Kontrolle nennt neben dem EU-Artikel die deutsche Umsetzung
// im BSIG n.F. (BSI-Gesetz vom 2. Dezember 2025, BGBl. 2025 I Nr. 301).
// § 30 Abs. 2 Nr. 1–10 entspricht Art. 21 Abs. 2 lit. a–j; die Gruppe der
// Kontroll-ID (A–J) bestimmt die Nummer.
func TestNIS2Controls_EveryControlCitesBSIG(t *testing.T) {
	cs := nis2Controls("fw", "org")
	require.Len(t, cs, 88)

	groupNr := map[byte]string{
		'A': "Nr. 1", 'B': "Nr. 2", 'C': "Nr. 3", 'D': "Nr. 4", 'E': "Nr. 5",
		'F': "Nr. 6", 'G': "Nr. 7", 'H': "Nr. 8", 'I': "Nr. 9", 'J': "Nr. 10",
	}
	// Meldepflichten stehen in § 32 BSIG (Art. 23 NIS2-RL), nicht in § 30.
	reporting := map[string]string{
		"NIS2-B.5": "BSIG § 32 Abs. 1 Nr. 1",
		"NIS2-B.6": "BSIG § 32 Abs. 1 Nr. 2",
	}

	for _, c := range cs {
		src := c.RegulationSource
		assert.Contains(t, src, "NIS2-RL Art. ", "%s: EU-Artikel fehlt", c.ControlID)
		assert.Contains(t, src, "BSIG §", "%s: BSIG-Paragraph fehlt", c.ControlID)

		if want, ok := reporting[c.ControlID]; ok {
			assert.Contains(t, src, want, c.ControlID)
			continue
		}
		want := "BSIG § 30 Abs. 2 " + groupNr[c.ControlID[5]]
		// "Nr. 1" darf nicht von "Nr. 10" erfüllt werden.
		assert.True(t, strings.Contains(src, want+",") || strings.Contains(src, want+" ") || strings.HasSuffix(src, want),
			"%s: erwartet %q in %q", c.ControlID, want, src)
	}
}

// Die DVO 2024/2690 gilt nach ihrem Art. 1 nur für bestimmte digitale Dienste.
// Sie darf deshalb nie als allgemein verbindliche Quelle erscheinen, und die
// früheren Artikel-Verweise (Art. 4–13 regeln Sicherheitsvorfälle, nicht
// Maßnahmen) dürfen nicht zurückkommen.
func TestNIS2Controls_DVOOnlyAsOrientation(t *testing.T) {
	for _, c := range nis2Controls("fw", "org") {
		src := c.RegulationSource
		assert.NotContains(t, src, "2024/2690 Art.", c.ControlID)
		if strings.Contains(src, "2024/2690") {
			assert.Contains(t, src, "Orientierung: DVO (EU) 2024/2690 Anhang Nr. ", c.ControlID)
		}
	}
}

func TestNIS2Controls_ManagementDutiesCiteSection38(t *testing.T) {
	bySrc := map[string]string{}
	for _, c := range nis2Controls("fw", "org") {
		bySrc[c.ControlID] = c.RegulationSource
	}
	assert.Contains(t, bySrc["NIS2-A.5"], "§ 38 Abs. 1")
	assert.Contains(t, bySrc["NIS2-F.3"], "§ 38 Abs. 1")
	assert.Contains(t, bySrc["NIS2-G.3"], "§ 38 Abs. 3")
	assert.Contains(t, bySrc["NIS2-A.10"], "§§ 28, 33")
}

// EnrichControlsWithNIS2Meta liefert dieselbe Quelle für Kontrollen, die aus
// der Datenbank gelesen werden (Bestandsinstanzen ohne Reseed der Metadaten).
func TestEnrichControlsWithNIS2Meta_SetsBSIGSource(t *testing.T) {
	cs := []Control{{ControlID: "NIS2-J.1"}, {ControlID: "ISO27001-A.5.1"}}
	EnrichControlsWithNIS2Meta(cs)
	assert.Equal(t, "NIS2-RL Art. 21 Abs. 2 lit. j · BSIG § 30 Abs. 2 Nr. 10 · Orientierung: DVO (EU) 2024/2690 Anhang Nr. 11.7", cs[0].RegulationSource)
	assert.Empty(t, cs[1].RegulationSource)
}

func TestBuiltinVersion_C5AndKRITIS(t *testing.T) {
	assert.Equal(t, "2026", BuiltinVersion("C5"))
	assert.Equal(t, "2026", BuiltinVersion("KRITIS"))
	assert.Equal(t, "2022", BuiltinVersion("NIS2"))
	assert.Equal(t, "8.1", BuiltinVersion("CIS"))
}
