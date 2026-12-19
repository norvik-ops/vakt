// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package frameworkname

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDisplay(t *testing.T) {
	assert.Equal(t, "ISO/IEC 27001:2022", Display("ISO27001"))
	assert.Equal(t, "EU AI Act", Display("EUAIACT"))
	assert.Equal(t, "Eigenes Framework", Display("Eigenes Framework"), "unbekannte Namen bleiben")
	assert.Equal(t, "ISO/IEC 27001:2022", Display("ISO/IEC 27001:2022"), "ausgeschriebene Namen bleiben")
	assert.True(t, Known("NIS2"))
	assert.False(t, Known("XYZ"))
}

// Die Anzeigenamen landen in Audit-PDFs. Sie müssen den Stand nennen, den die
// Kontrollen abbilden (C5:2026, CIS v8.1), und EN 18286 nicht mehr als Entwurf
// führen — Bestandsaufnahme 2026-12-19.
func TestDisplayNamesNennenAbgebildetenStand(t *testing.T) {
	assert.Equal(t, "BSI C5:2026", Display("C5"))
	assert.Equal(t, "CIS Controls v8.1", Display("CIS"))
	assert.Equal(t, "EN 18286:2026", Display("prEN18286"))
}
