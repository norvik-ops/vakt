//go:build integration

// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/auth"
	"github.com/matharnica/vakt/internal/modules/vaktcomply"
	"github.com/matharnica/vakt/internal/modules/vaktcomply/policy"
	sharedmw "github.com/matharnica/vakt/internal/shared/middleware"
)

// ADR-0102: GET /vaktcomply/templates liest den Katalog aus dem Code, nicht
// mehr aus ck_policy_templates. Der Test prüft gegen echte Postgres, dass die
// Zugriffsregeln gleich bleiben (Modulrecht wie bisher, Viewer darf lesen),
// dass die Antwort aus dem Katalog kommt, obwohl die Tabelle leer ist, und dass
// die Tabelle selbst nicht angefasst wird.
func TestPolicyTemplateLibrary_FromCatalogWithSameAccessRules(t *testing.T) {
	pool, orgID, cleanup := bootPostgresWithOrg(t)
	defer cleanup()
	ctx := context.Background()

	// Dieselbe Kette wie cmd/api/routes.go hinter der Authentisierung:
	// Modulrecht → UUID-Wächter → Routen.
	server := func(userID string, roles []string) *echo.Echo {
		e := echo.New()
		g := e.Group("/vaktcomply",
			func(next echo.HandlerFunc) echo.HandlerFunc {
				return func(c echo.Context) error {
					c.Set("org_id", orgID)
					c.Set("user_id", userID)
					c.Set("roles", roles)
					return next(c)
				}
			},
			auth.RequireModuleAccess(pool, "vaktcomply"),
			sharedmw.ValidateUUIDParams(),
		)
		vaktcomply.Register(g, vaktcomply.NewHandler(vaktcomply.NewService(pool)).WithDB(pool))
		return e
	}

	viewerID := seedUser(t, pool, "viewer-vorlagen@example.org")
	_, err := pool.Exec(ctx, `INSERT INTO user_module_permissions (org_id, user_id, module, can_read, can_write)
		VALUES ($1::uuid, $2::uuid, 'vaktcomply', true, false)`, orgID, viewerID)
	require.NoError(t, err)
	viewer := server(viewerID, []string{"Viewer"})

	// Modulrechte konfiguriert, aber ohne Vakt Comply → 403 wie bisher.
	deniedID := seedUser(t, pool, "ohne-comply@example.org")
	_, err = pool.Exec(ctx, `INSERT INTO user_module_permissions (org_id, user_id, module, can_read, can_write)
		VALUES ($1::uuid, $2::uuid, 'vaktcomply', false, false)`, orgID, deniedID)
	require.NoError(t, err)
	denied := server(deniedID, []string{"Viewer"})

	passwordID := policy.CatalogTemplateID("password-policy")

	t.Run("Viewer liest die Liste aus dem Katalog", func(t *testing.T) {
		rec := doJSON(t, viewer, http.MethodGet, "/vaktcomply/templates?category=policy", "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var list []policy.DBPolicyTemplate
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
		require.Len(t, list, 5)
		var names []string
		for _, tpl := range list {
			names = append(names, tpl.Name)
		}
		assert.Contains(t, names, "Passwort- und Zugangskontrollrichtlinie")
	})

	t.Run("Viewer liest eine Vorlage per fester UUID", func(t *testing.T) {
		rec := doJSON(t, viewer, http.MethodGet, "/vaktcomply/templates/"+passwordID, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var tpl policy.DBPolicyTemplate
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &tpl))
		assert.Equal(t, passwordID, tpl.ID)
		assert.Contains(t, tpl.Content, "Kein anlassloser, zeitgesteuerter Passwortwechsel")
	})

	t.Run("unbekannte UUID → 404", func(t *testing.T) {
		rec := doJSON(t, viewer, http.MethodGet, "/vaktcomply/templates/00000000-0000-0000-0000-000000000001", "")
		assert.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	})

	t.Run("Slug statt UUID → 400 vom UUID-Wächter", func(t *testing.T) {
		rec := doJSON(t, viewer, http.MethodGet, "/vaktcomply/templates/password-policy", "")
		assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	})

	t.Run("ohne Modulrecht → 403", func(t *testing.T) {
		rec := doJSON(t, denied, http.MethodGet, "/vaktcomply/templates?category=policy", "")
		assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		rec = doJSON(t, denied, http.MethodGet, "/vaktcomply/templates/"+passwordID, "")
		assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	})

	// Die Tabelle bleibt liegen (keine Migration, kein Löschen) und wird
	// weder gelesen noch beschrieben.
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM ck_policy_templates`).Scan(&count))
	assert.Zero(t, count, "niemand befüllt ck_policy_templates mehr")
}

// Story FA-10 AK1.4: Eine Richtlinie, die ein Kunde früher aus der alten
// Passwort-Vorlage angelegt hat, ist eine Kopie. Das Lesen des neuen Katalogs
// verändert sie nicht.
func TestPolicyTemplateLibrary_LeavesCustomerPolicyUntouched(t *testing.T) {
	pool, orgID, cleanup := bootPostgresWithOrg(t)
	defer cleanup()
	ctx := context.Background()

	adminID := seedUser(t, pool, "kunde-alt@example.org")
	admin := complyHTTP(t, pool, orgID, adminID, []string{"Admin"})

	const oldBody = "## 3. Änderungsintervalle\n- Systempasswörter: alle 90 Tage"
	var policyID, before string
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO ck_policies (org_id, title, description)
		VALUES ($1::uuid, 'Passwort-Richtlinie', $2)
		RETURNING id::text, updated_at::text`, orgID, oldBody).Scan(&policyID, &before))

	for _, path := range []string{
		"/vaktcomply/templates",
		"/vaktcomply/templates/" + policy.CatalogTemplateID("password-policy"),
		"/vaktcomply/policy-templates",
	} {
		rec := doJSON(t, admin, http.MethodGet, path, "")
		require.Equal(t, http.StatusOK, rec.Code, path+": "+rec.Body.String())
	}

	var content, after string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT description, updated_at::text FROM ck_policies WHERE id = $1::uuid AND org_id = $2::uuid`,
		policyID, orgID).Scan(&content, &after))
	assert.Equal(t, oldBody, content)
	assert.Equal(t, before, after)
}
