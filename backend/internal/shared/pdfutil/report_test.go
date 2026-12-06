// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package pdfutil_test

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/shared/pdfutil"
	"github.com/matharnica/vakt/internal/shared/pdfutil/pdftest"
)

// Eine Tabellenzeile wird nie über einen Seitenumbruch zerschnitten: alle
// Umbruchzeilen einer Zelle stehen auf derselben Seite wie ihr Schlüssel.
// Eine Zwischenüberschrift steht nie allein am Seitenende.
func TestTable_ZeilenUndGruppenBleibenZusammen(t *testing.T) {
	r := pdfutil.NewReport("P", pdfutil.ReportMeta{
		Kicker: "Test", Title: "Tabelle", Org: "Org", Subject: "Test", GeneratedAt: time.Now(),
	})
	r.AddPage()
	r.TitleBlock(nil)
	tbl := r.NewTable([]pdfutil.Column{
		{Header: "Schlüssel", Width: 30, Align: "L"},
		{Header: "Text", Width: 140, Align: "L"},
	})
	tbl.Header()
	for i := 0; i < 80; i++ {
		if i%10 == 0 {
			tbl.GroupRow(fmt.Sprintf("Gruppe-%d", i/10))
		}
		tbl.Row(
			pdfutil.Cell{Text: fmt.Sprintf("K-%02d", i)},
			pdfutil.Cell{Text: fmt.Sprintf("erste-%02d\nzweite-%02d\ndritte-%02d", i, i, i)},
		)
	}
	var buf bytes.Buffer
	require.NoError(t, r.Output(&buf))

	page := map[string]int{}
	last := 0
	for _, run := range pdftest.TextRuns(t, buf.Bytes()) {
		page[run.Text] = run.Page
		if run.Page > last {
			last = run.Page
		}
	}
	require.Greater(t, last, 2, "der Test braucht mehrere Seiten")
	for i := 0; i < 80; i++ {
		key := fmt.Sprintf("K-%02d", i)
		require.Contains(t, page, key)
		for _, part := range []string{"erste", "zweite", "dritte"} {
			assert.Equal(t, page[key], page[fmt.Sprintf("%s-%02d", part, i)],
				"Zeile %s ist über einen Seitenumbruch zerschnitten", key)
		}
		if i%10 == 0 {
			assert.Equal(t, page[key], page[fmt.Sprintf("Gruppe-%d", i/10)],
				"Gruppe-%d steht ohne ihre erste Zeile am Seitenende", i/10)
		}
	}
}
