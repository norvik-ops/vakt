// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package csvsafe

import (
	"bufio"
	"io"
	"strings"
)

// Writer writes comma-separated CSV like encoding/csv, with two differences
// that matter for spreadsheets:
//
//   - every field goes through Cell first (formula neutralisation), and
//   - a field containing ';' is quoted as well.
//
// The second point is for German-locale Excel, which splits CSV at ';'.
// encoding/csv only quotes for its own delimiter, so "x;=1+1;" came out
// unquoted and became the cells "x" and "=1+1" — a formula, because the
// neutralisation in Cell only looks at the start of the whole value. A quoted
// field is never split, so quoting is enough; no per-segment neutralisation is
// needed.
//
// The method set mirrors the subset of *csv.Writer the exports use (Write,
// Flush, Error), so a call site swaps csv.NewWriter for NewWriter.
type Writer struct {
	w   *bufio.Writer
	err error
}

// NewWriter returns a Writer that writes to w.
func NewWriter(w io.Writer) *Writer {
	return &Writer{w: bufio.NewWriter(w)}
}

// needsQuotes: the encoding/csv rule (comma, quote, CR, LF, leading space)
// plus ';'.
func needsQuotes(field string) bool {
	if field == "" {
		return false
	}
	if strings.ContainsAny(field, ",;\"\r\n") {
		return true
	}
	return field[0] == ' ' || field[0] == '\t'
}

// Write writes one record, terminated by "\n".
func (w *Writer) Write(record []string) error {
	if w.err != nil {
		return w.err
	}
	var b strings.Builder
	for i, f := range record {
		if i > 0 {
			b.WriteByte(',')
		}
		f = Cell(f)
		if needsQuotes(f) {
			b.WriteByte('"')
			b.WriteString(strings.ReplaceAll(f, `"`, `""`))
			b.WriteByte('"')
		} else {
			b.WriteString(f)
		}
	}
	b.WriteByte('\n')
	_, w.err = w.w.WriteString(b.String())
	return w.err
}

// Flush writes any buffered data to the underlying io.Writer. Check Error
// afterwards.
func (w *Writer) Flush() {
	if w.err == nil {
		w.err = w.w.Flush()
	}
}

// Error reports any error from a previous Write or Flush.
func (w *Writer) Error() error {
	return w.err
}
