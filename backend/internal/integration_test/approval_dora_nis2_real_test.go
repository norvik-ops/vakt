//go:build integration

// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package integration_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/license"
	"github.com/matharnica/vakt/internal/modules/vaktcomply"
	"github.com/matharnica/vakt/internal/shared/nis2wizard"
)

// Zwei weitere Wege am Vier-Augen-Prinzip vorbei (vgl.
// control_status_approval_real_test.go): Ist approval_required gesetzt, durfte
// ein SecurityAnalyst trotzdem
//   - per PUT /vaktcomply/frameworks/dora/variant alle Kontrollen der alten
//     DORA-Variante auf „nicht anwendbar" setzen und
//   - per POST /vaktcomply/nis2-assessment/migrate-from-anonymous den
//     manual_status von NIS2-Kontrollen aus Fragebogen-Antworten schreiben.
// Beide Wege prüfen jetzt im Service: Nicht-Admins bekommen 403
// CK_APPROVAL_REQUIRED, und die Datenbank bleibt unverändert. Admins und
// Organisationen ohne Freigabepflicht verhalten sich wie bisher.

func setApprovalRequiredFor(ctx context.Context, t *testing.T, pool *pgxpool.Pool, orgID string, on bool) {
	t.Helper()
	_, err := pool.Exec(ctx, `UPDATE organizations SET approval_required = $2 WHERE id = $1::uuid`, orgID, on)
	require.NoError(t, err)
}

// doraHTTP baut den vaktcomply-Router mit einer Lizenz, die DORA freischaltet —
// die Route trägt features.Require(FeatureDORA).
func doraHTTP(pool *pgxpool.Pool, orgID, userID string, roles []string) *echo.Echo {
	e := echo.New()
	g := e.Group("/vaktcomply", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("org_id", orgID)
			c.Set("user_id", userID)
			c.Set("roles", roles)
			c.Set("license", &license.License{Tier: "pro", Features: []string{license.FeatureDORA}})
			return next(c)
		}
	})
	vaktcomply.Register(g, vaktcomply.NewHandler(vaktcomply.NewService(pool)).WithDB(pool))
	return e
}

func TestDORAVariantSwitchNeedsApprovalServerSide(t *testing.T) {
	pool, orgID, cleanup := bootPostgresWithOrg(t)
	defer cleanup()
	ctx := context.Background()

	adminID := seedUser(t, pool, "dora-admin@example.org")
	analystID := seedUser(t, pool, "dora-analyst@example.org")
	seedMembership(ctx, t, pool, adminID, orgID, "Admin")
	seedMembership(ctx, t, pool, analystID, orgID, "SecurityAnalyst")
	admin := doraHTTP(pool, orgID, adminID, []string{"Admin"})
	analyst := doraHTTP(pool, orgID, analystID, []string{"SecurityAnalyst"})

	// freshDORA legt ein DORA-Framework in der Vollvariante mit einer
	// Kontrolle der Vollvariante an und gibt deren ID zurück.
	freshDORA := func(t *testing.T) string {
		t.Helper()
		_, err := pool.Exec(ctx, `DELETE FROM ck_frameworks WHERE org_id = $1::uuid AND name = 'DORA'`, orgID)
		require.NoError(t, err)
		fwID := seedFramework(ctx, t, pool, orgID, "DORA")
		_, err = pool.Exec(ctx, `UPDATE ck_frameworks SET framework_variant = 'full' WHERE id = $1::uuid AND org_id = $2::uuid`, fwID, orgID)
		require.NoError(t, err)
		return seedControl(ctx, t, pool, orgID, fwID, "DORA-1.1", "ICT", "implemented")
	}
	state := func(t *testing.T, controlID string) (notApplicable bool, variant string) {
		t.Helper()
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT c.not_applicable, COALESCE(f.framework_variant, '')
			FROM ck_controls c JOIN ck_frameworks f ON f.id = c.framework_id
			WHERE c.id = $1::uuid AND c.org_id = $2::uuid`, controlID, orgID).Scan(&notApplicable, &variant))
		return
	}
	const body = `{"variant":"simplified"}`

	t.Run("Nicht-Admin mit Freigabepflicht wird abgelehnt, DB unverändert", func(t *testing.T) {
		setApprovalRequiredFor(ctx, t, pool, orgID, true)
		id := freshDORA(t)
		rec := doJSON(t, analyst, http.MethodPut, "/vaktcomply/frameworks/dora/variant", body)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "CK_APPROVAL_REQUIRED")
		na, variant := state(t, id)
		assert.False(t, na, "die Kontrolle darf nicht auf nicht anwendbar gesetzt sein")
		assert.Equal(t, "full", variant, "die Variante darf nicht gewechselt sein")
	})

	t.Run("Admin mit Freigabepflicht darf wechseln", func(t *testing.T) {
		setApprovalRequiredFor(ctx, t, pool, orgID, true)
		id := freshDORA(t)
		rec := doJSON(t, admin, http.MethodPut, "/vaktcomply/frameworks/dora/variant", body)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		na, variant := state(t, id)
		assert.True(t, na)
		assert.Equal(t, "simplified", variant)
	})

	t.Run("Ohne Freigabepflicht darf der SecurityAnalyst wechseln", func(t *testing.T) {
		setApprovalRequiredFor(ctx, t, pool, orgID, false)
		id := freshDORA(t)
		rec := doJSON(t, analyst, http.MethodPut, "/vaktcomply/frameworks/dora/variant", body)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		na, variant := state(t, id)
		assert.True(t, na)
		assert.Equal(t, "simplified", variant)
	})
}

// nis2HTTP baut die authentifizierte NIS2-Assistent-Gruppe so, wie
// cmd/api/routes.go sie unter /vaktcomply einhängt.
func nis2HTTP(pool *pgxpool.Pool, orgID, userID string, roles []string) *echo.Echo {
	e := echo.New()
	g := e.Group("/vaktcomply", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("org_id", orgID)
			c.Set("user_id", userID)
			c.Set("roles", roles)
			return next(c)
		}
	})
	nis2wizard.RegisterAuthenticated(g, nis2wizard.NewHandler(nis2wizard.NewService(pool), "test-secret"))
	return e
}

func TestNIS2MigrationNeedsApprovalServerSide(t *testing.T) {
	pool, orgID, cleanup := bootPostgresWithOrg(t)
	defer cleanup()
	ctx := context.Background()

	adminID := seedUser(t, pool, "nis2-admin@example.org")
	analystID := seedUser(t, pool, "nis2-analyst@example.org")
	seedMembership(ctx, t, pool, adminID, orgID, "Admin")
	seedMembership(ctx, t, pool, analystID, orgID, "SecurityAnalyst")
	admin := nis2HTTP(pool, orgID, adminID, []string{"Admin"})
	analyst := nis2HTTP(pool, orgID, analystID, []string{"SecurityAnalyst"})

	fwID := seedFramework(ctx, t, pool, orgID, "NIS2")

	// freshRun legt eine NIS2-Kontrolle ohne manual_status und einen
	// abgeschlossenen anonymen Run an, dessen Antwort „gov.policy" (Art. 21
	// Abs. 2 a)) auf diese Kontrolle abgebildet wird.
	freshRun := func(t *testing.T, token string) string {
		t.Helper()
		_, err := pool.Exec(ctx, `DELETE FROM ck_controls WHERE org_id = $1::uuid AND framework_id = $2::uuid`, orgID, fwID)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `DELETE FROM ck_nis2_assessments WHERE org_id = $1::uuid`, orgID)
		require.NoError(t, err)
		id := seedControl(ctx, t, pool, orgID, fwID, "NIS2-21-2a", "Gov", "")
		_, err = pool.Exec(ctx, `UPDATE ck_controls SET description = 'Art. 21 Abs. 2 a) Risikoanalyse' WHERE id = $1::uuid AND org_id = $2::uuid`, id, orgID)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `
			INSERT INTO nis2_anonymous_runs (token, answers, score, completed_at)
			VALUES ($1, '{"gov.policy":{"value":4}}'::jsonb, 80, NOW())`, token)
		require.NoError(t, err)
		return id
	}
	manualStatus := func(t *testing.T, controlID string) string {
		t.Helper()
		var ms string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COALESCE(manual_status, '') FROM ck_controls WHERE id = $1::uuid AND org_id = $2::uuid`,
			controlID, orgID).Scan(&ms))
		return ms
	}
	assessments := func(t *testing.T) int {
		t.Helper()
		var n int
		require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM ck_nis2_assessments WHERE org_id = $1::uuid`, orgID).Scan(&n))
		return n
	}
	runExists := func(t *testing.T, token string) bool {
		t.Helper()
		var n int
		require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM nis2_anonymous_runs WHERE token = $1`, token).Scan(&n))
		return n == 1
	}

	t.Run("Nicht-Admin mit Freigabepflicht wird abgelehnt, DB unverändert", func(t *testing.T) {
		setApprovalRequiredFor(ctx, t, pool, orgID, true)
		token := "a0000000000000000000000000000001"
		id := freshRun(t, token)
		rec := doJSON(t, analyst, http.MethodPost, "/vaktcomply/nis2-assessment/migrate-from-anonymous", `{"token":"`+token+`"}`)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "CK_APPROVAL_REQUIRED")
		assert.Equal(t, "", manualStatus(t, id), "manual_status darf ohne Freigabe nicht geschrieben sein")
		assert.Equal(t, 0, assessments(t), "es darf keine Selbsteinschätzung übernommen sein")
		assert.True(t, runExists(t, token), "der anonyme Run muss für einen Admin weiter übernehmbar sein")
	})

	t.Run("Admin mit Freigabepflicht darf übernehmen", func(t *testing.T) {
		setApprovalRequiredFor(ctx, t, pool, orgID, true)
		token := "a0000000000000000000000000000002"
		id := freshRun(t, token)
		rec := doJSON(t, admin, http.MethodPost, "/vaktcomply/nis2-assessment/migrate-from-anonymous", `{"token":"`+token+`"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "implemented", manualStatus(t, id))
		assert.Equal(t, 1, assessments(t))
	})

	t.Run("Ohne Freigabepflicht darf der SecurityAnalyst übernehmen", func(t *testing.T) {
		setApprovalRequiredFor(ctx, t, pool, orgID, false)
		token := "a0000000000000000000000000000003"
		id := freshRun(t, token)
		rec := doJSON(t, analyst, http.MethodPost, "/vaktcomply/nis2-assessment/migrate-from-anonymous", `{"token":"`+token+`"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "implemented", manualStatus(t, id))
		assert.Equal(t, 1, assessments(t))
	})
}
