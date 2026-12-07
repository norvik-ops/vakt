// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package controlref

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCompare_NatuerlicheReihenfolge(t *testing.T) {
	got := []string{"A.8.10", "A.5.10", "A.8.2", "A.5.2", "A.5.1", "A.8.1", "A.6.1", "A.5.37"}
	slices.SortStableFunc(got, Compare)
	assert.Equal(t, []string{"A.5.1", "A.5.2", "A.5.10", "A.5.37", "A.6.1", "A.8.1", "A.8.2", "A.8.10"}, got)
}

func TestCompare_AndereFrameworks(t *testing.T) {
	got := []string{"NIS2-E.10", "NIS2-E.2", "AIACT-12.1", "AIACT-9.10", "AIACT-9.2", "TOM-10", "TOM-2"}
	slices.SortStableFunc(got, Compare)
	assert.Equal(t, []string{"AIACT-9.2", "AIACT-9.10", "AIACT-12.1", "NIS2-E.2", "NIS2-E.10", "TOM-2", "TOM-10"}, got)
}

func TestCompare_Randfaelle(t *testing.T) {
	assert.Equal(t, 0, Compare("A.5.1", "A.5.1"))
	assert.Equal(t, -1, Compare("A.5", "A.5.1"), "kürzere Nummer zuerst")
	assert.Equal(t, 1, Compare("A.5.1", "A.5"))
	assert.NotEqual(t, 0, Compare("A.05", "A.5"), "gleicher Zahlwert, aber feste Reihenfolge")
	assert.Equal(t, -1, Compare("", "A"))
	assert.Equal(t, -1, Compare("99999999999999999999.1", "100000000000000000000.1"), "kein Überlauf")
}
