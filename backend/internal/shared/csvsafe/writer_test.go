// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package csvsafe

import (
	"bytes"
	"encoding/csv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeRow(t *testing.T, fields ...string) string {
	t.Helper()
	var buf bytes.Buffer
	w := NewWriter(&buf)
	require.NoError(t, w.Write(fields))
	w.Flush()
	require.NoError(t, w.Error())
	return buf.String()
}

// German Excel splits an unquoted CSV line at ';'. "x;=1+1;" unquoted would
// become the cells "x", "=1+1" and "" there — the second one a formula.
// encoding/csv only quotes for its own delimiter, so this writer quotes ';' too.
func TestWriter_QuotesSemicolon(t *testing.T) {
	assert.Equal(t, "a,\"x;'=1+1;\"\n", writeRow(t, "a", "x;=1+1;"))
}

func TestWriter_StdlibDoesNotQuoteSemicolon(t *testing.T) {
	// Documents why the wrapper exists: if the standard library ever starts
	// quoting ';', this test tells us the wrapper may be redundant.
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	require.NoError(t, w.Write([]string{"x;=1+1;"}))
	w.Flush()
	assert.Equal(t, "x;=1+1;\n", buf.String())
}

func TestWriter_NeutralisesAndQuotes(t *testing.T) {
	assert.Equal(t, "'=1+1\n", writeRow(t, "=1+1"))
	assert.Equal(t, "\"'=HYPERLINK(\"\"http://x\"\")\"\n", writeRow(t, `=HYPERLINK("http://x")`))
	assert.Equal(t, "\"a,b\",\"a\rb\",\"a\nb\",-5,\n", writeRow(t, "a,b", "a\rb", "a\nb", "-5", ""))
	assert.Equal(t, "\" lead\"\n", writeRow(t, " lead"))
}

// The output must stay readable as standard CSV, so a round trip through
// encoding/csv returns the (neutralised) values.
func TestWriter_RoundTrip(t *testing.T) {
	out := writeRow(t, "x;=1+1;", "sagt \"ja\"", "=1", "a\nb")
	rec, err := csv.NewReader(strings.NewReader(out)).Read()
	require.NoError(t, err)
	assert.Equal(t, []string{"x;'=1+1;", "sagt \"ja\"", "'=1", "a\nb"}, rec)
}
