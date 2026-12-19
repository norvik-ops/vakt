// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package policy

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Feste Erwartungswerte, unabhängig berechnet (Python uuid.uuid5 mit demselben
// Namespace). Ändert sich einer, haben sich Namespace oder Slug geändert — beides
// bricht die IDs, die API-Clients halten (ADR-0102).
const (
	wantPasswordPolicyID = "2b1f47cc-cfa5-5805-be69-815787a7d2bf"
	wantISMSPolicyID     = "8beb74a7-2170-55c8-9c16-f3c00513bc7d"
)

func TestCatalogTemplateID_FixedAndStable(t *testing.T) {
	assert.Equal(t, wantPasswordPolicyID, CatalogTemplateID("password-policy"))
	assert.Equal(t, wantISMSPolicyID, CatalogTemplateID("isms-policy"))
	// Zwei Aufrufe (Neustart-Ersatz: keine Laufzeit-Zufallswerte) liefern dieselben IDs.
	first := CatalogTemplates("")
	second := CatalogTemplates("")
	require.Equal(t, len(first), len(second))
	for i := range first {
		assert.Equal(t, first[i].ID, second[i].ID)
	}
}

func TestCatalogTemplates_SlugsTitlesIDsUnique(t *testing.T) {
	require.NotEmpty(t, builtinDBTemplates, "leerer Katalog ist ein Programmierfehler")
	slugs, names, ids := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, tpl := range builtinDBTemplates {
		require.NotEmpty(t, tpl.slug, "Vorlage %q ohne Slug", tpl.name)
		assert.Equal(t, strings.ToLower(tpl.slug), tpl.slug, "Slug klein geschrieben")
		assert.False(t, slugs[tpl.slug], "Slug doppelt: %s", tpl.slug)
		assert.False(t, names[tpl.name], "Titel doppelt: %s", tpl.name)
		slugs[tpl.slug], names[tpl.name] = true, true
	}
	for _, d := range CatalogTemplates("") {
		assert.False(t, ids[d.ID], "ID doppelt: %s", d.ID)
		ids[d.ID] = true
	}
	assert.Len(t, ids, len(builtinDBTemplates))
}

func TestCatalogTemplates_FilterOrderAndShape(t *testing.T) {
	policies := CatalogTemplates("policy")
	require.Len(t, policies, 5)
	for i, p := range policies {
		assert.Equal(t, "policy", p.Category)
		assert.NotNil(t, p.Tags, "tags ist immer ein Array, nie null")
		assert.Equal(t, catalogCreatedAt, p.CreatedAt)
		if i > 0 {
			assert.Less(t, policies[i-1].Name, p.Name, "Sortierung nach Name wie ORDER BY category, name")
		}
	}
	assert.Len(t, CatalogTemplates("dpia"), 2)
	assert.Len(t, CatalogTemplates("avv"), 1)
	assert.Empty(t, CatalogTemplates("unbekannt"))
	assert.Len(t, CatalogTemplates(""), len(builtinDBTemplates))

	// Kernweg 7 klickt diesen Titel in der Vorlagenbibliothek an.
	var titles []string
	for _, p := range policies {
		titles = append(titles, p.Name)
	}
	assert.Contains(t, titles, "Passwort- und Zugangskontrollrichtlinie")
}

func TestCatalogTemplateByID(t *testing.T) {
	got, ok := CatalogTemplateByID(wantPasswordPolicyID)
	require.True(t, ok)
	assert.Equal(t, "Passwort- und Zugangskontrollrichtlinie", got.Name)
	assert.Equal(t, wantPasswordPolicyID, got.ID)

	_, ok = CatalogTemplateByID(strings.ToUpper(wantPasswordPolicyID))
	assert.True(t, ok, "Groß-/Kleinschreibung egal wie bei der früheren uuid-Spalte")

	_, ok = CatalogTemplateByID("00000000-0000-0000-0000-000000000001")
	assert.False(t, ok, "unbekannte UUID")
	_, ok = CatalogTemplateByID("password-policy")
	assert.False(t, ok, "ein Slug ist keine ID")
	_, ok = CatalogTemplateByID("")
	assert.False(t, ok)
}

// Die Rückgabe ist eine Kopie: Wer sie ändert, ändert nicht den Katalog.
func TestCatalogTemplates_ReturnsCopies(t *testing.T) {
	first := CatalogTemplates("policy")
	first[0].Tags = append(first[0].Tags[:0], "manipuliert")
	first[0].Name = "manipuliert"
	again := CatalogTemplates("policy")
	assert.NotEqual(t, "manipuliert", again[0].Name)
	for _, tag := range again[0].Tags {
		assert.NotEqual(t, "manipuliert", tag)
	}
}
