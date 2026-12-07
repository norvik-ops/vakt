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
