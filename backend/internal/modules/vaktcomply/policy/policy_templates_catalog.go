// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package policy

import (
	"sort"

	"github.com/google/uuid"
)

// ADR-0102: the template library behind GET /vaktcomply/templates is read from
// the compiled-in list builtinDBTemplates, not from ck_policy_templates. A
// corrected text reaches every instance with the next release. The table stays
// in the schema untouched (no migration, no delete) and is neither read nor
// written any more.

// catalogNamespace is the fixed UUIDv5 namespace for library entries. Changing
// it changes every public template ID — never edit it.
var catalogNamespace = uuid.MustParse("9550d980-3b4c-4792-8a70-f7d19e472463")

// catalogCreatedAt is the release stand of the compiled-in catalog. It replaces
// the seed timestamp the table used to report as created_at.
const catalogCreatedAt = "2026-12-19T00:00:00Z"

// CatalogTemplateID returns the stable public ID of a library entry: a UUIDv5
// of its slug. Same slug → same ID, across restarts, instances and releases.
func CatalogTemplateID(slug string) string {
	return uuid.NewSHA1(catalogNamespace, []byte(slug)).String()
}

func (t seedTemplate) toDTO() DBPolicyTemplate {
	var fw *string
	if t.framework != nil {
		v := *t.framework
		fw = &v
	}
	tags := append([]string(nil), t.tags...)
	if tags == nil {
		tags = []string{}
	}
	return DBPolicyTemplate{
		ID:          CatalogTemplateID(t.slug),
		Category:    t.category,
		Name:        t.name,
		Description: t.description,
		Content:     t.content,
		Tags:        tags,
		Framework:   fw,
		CreatedAt:   catalogCreatedAt,
	}
}

// CatalogTemplates returns the library entries, optionally filtered by category
// ("policy" | "dpia" | "avv"; empty = all), ordered by category and name — the
// order the former SQL query (ORDER BY category, name) returned.
func CatalogTemplates(category string) []DBPolicyTemplate {
	out := make([]DBPolicyTemplate, 0, len(builtinDBTemplates))
	for _, t := range builtinDBTemplates {
		if category == "" || t.category == category {
			out = append(out, t.toDTO())
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Category != out[j].Category {
			return out[i].Category < out[j].Category
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// CatalogTemplateByID returns the library entry with the given public ID.
// ok is false for an unknown or malformed ID. Case does not matter, as it did
// not for the former uuid column.
func CatalogTemplateByID(id string) (DBPolicyTemplate, bool) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return DBPolicyTemplate{}, false
	}
	want := parsed.String()
	for _, t := range builtinDBTemplates {
		if CatalogTemplateID(t.slug) == want {
			return t.toDTO(), true
		}
	}
	return DBPolicyTemplate{}, false
}
