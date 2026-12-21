// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package vaktcomply

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/matharnica/vakt/internal/modules/vaktcomply/bsi"
)

// The BSI gap report CSV goes through csvsafe.Writer. German Excel splits at
// ';' and honours quotes only at the start of a field, so no fragment of the
// line — cut at ',' or ';' or a line break — may start with a formula
// character, also not inside a quoted field.
func TestBuildGapReportCSV_NoFragmentStartsWithFormula(t *testing.T) {
	out := buildGapReportCSV(bsi.BSIGapReport{Gaps: []bsi.BSIGapDetail{{
		BausteinID:       "ISMS.1",
		AnforderungID:    "ISMS.1.A1",
		AnforderungTitle: "x;=cmd",
		Zielobjekt:       `a,"b;=1"`,
		Umsetzungsstatus: "foo\n=1",
		Verantwortlicher: " =2",
		Umsetzungsdatum:  "+cmd",
	}}})

	frags := strings.FieldsFunc(out, func(r rune) bool { return strings.ContainsRune(",;\t\r\n", r) })
	assert.Greater(t, len(frags), 7, "header and data line must be present")
	for _, f := range frags {
		f = strings.TrimLeft(f, ` "`)
		if f == "" {
			continue
		}
		assert.False(t, strings.ContainsAny(f[:1], "=+-@"), "fragment %q starts with a formula character; csv: %q", f, out)
	}
	assert.True(t, strings.HasPrefix(out, "baustein_id,anforderung_id,"), "header unchanged")
}
