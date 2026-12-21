// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package csvsafe

import (
	"encoding/csv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// splitLikeAnySpreadsheet cuts CSV text at every character some spreadsheet
// locale treats as a cell or row separator (',' and ';', tab, CR, LF) and
// strips what a naive parser drops at the start of a cell: spaces and quotes,
// because German Excel honours quotes only at the very start of a field.
func splitLikeAnySpreadsheet(s string) []string {
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return strings.ContainsRune(separators, r)
	})
	for i, p := range parts {
		parts[i] = strings.TrimLeft(p, ` "`)
	}
	return parts
}

// Parser differential: German Excel opens a comma-separated file, splits at
// ';' and treats quotes only at the start of a field. For the line
// abc,"x;=cmd" its second cell starts in the middle of the quoted field and
// reads =cmd" — a formula. Quoting alone is not enough: a formula character
// after ANY embedded separator must be neutralised, too.
func TestWriter_NoFragmentStartsWithFormula(t *testing.T) {
	fields := []string{
		"abc", "x;=cmd", `a,"b;=1"`, "foo\n=1", "t\t+2", "r\r@3",
		"s; -4", `q;"=5`, " =6", "-5", "+3.5",
	}
	out := writeRow(t, fields...)

	numbers := map[string]bool{"-5": true, "+3.5": true}
	for _, frag := range splitLikeAnySpreadsheet(out) {
		if numbers[frag] {
			continue // a whole-field number stays a number
		}
		require.NotEmpty(t, frag)
		assert.False(t, strings.ContainsAny(frag[:1], "=+-@"),
			"fragment %q starts with a formula character; line: %q", frag, out)
	}

	// Standard CSV readers still get the values back, only marked as text.
	rec, err := csv.NewReader(strings.NewReader(out)).Read()
	require.NoError(t, err)
	assert.Equal(t, []string{
		"abc", "x;'=cmd", `a,"b;'=1"`, "foo\n'=1", "t\t'+2", "r\r'@3",
		"s; '-4", `q;"'=5`, " '=6", "-5", "+3.5",
	}, rec)
}

func TestCell_NeutralisesAfterEmbeddedSeparators(t *testing.T) {
	assert.Equal(t, "x;'=cmd", Cell("x;=cmd"))
	assert.Equal(t, `a,"b;'=1"`, Cell(`a,"b;=1"`))
	assert.Equal(t, "foo\n'=1", Cell("foo\n=1"))
	assert.Equal(t, "'=a;'+b", Cell("=a;+b"))
	assert.Equal(t, "a=b;c", Cell("a=b;c"), "a formula character inside a segment stays")
}

// Security review: the number exception checks the raw value, so a tab or CR
// in front of a number is not waved through as "a number".
func TestCell_NumberCheckOnRawValue(t *testing.T) {
	assert.Equal(t, "'\t5", Cell("\t5"))
	assert.Equal(t, "'\r5", Cell("\r5"))
	assert.Equal(t, "-5", Cell("-5"))
	assert.Equal(t, "'-Inf", Cell("-Inf"), "ParseFloat would accept -Inf; Excel reads it as a formula")
}

// Security review: leading spaces before a formula character are neutralised.
func TestCell_LeadingSpacesBeforeFormula(t *testing.T) {
	assert.Equal(t, " '=1", Cell(" =1"))
	assert.Equal(t, "  '@SUM(A1)", Cell("  @SUM(A1)"))
	assert.Equal(t, " text", Cell(" text"))
}
