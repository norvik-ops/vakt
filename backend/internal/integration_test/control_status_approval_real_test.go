//go:build integration

// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package integration_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Vier-Augen-Prinzip für Kontroll-Statusänderungen: Ist in der Organisation
// approval_required gesetzt, darf ein Nicht-Admin den Status einer Kontrolle
// nicht direkt ändern, sondern muss einen Freigabeantrag stellen
// (POST /controls/:id/approval-request). Bis zu diesem Fix stand die Regel nur
// in der Oberfläche (ControlDetailPage.tsx handleStatusChange). PATCH
// /controls/:id und PATCH /controls/bulk nahmen die Änderung von jedem
// SecurityAnalyst direkt an — die Freigabe war per API umgehbar.
//
// Der Test läuft durch die echte Routenregistrierung samt auth.RequireRole und
// prüft am Ende den DATENBANKZUSTAND, nicht nur den Statuscode. Admin wird wie
// in RequestControlApproval über org_members bestimmt (isOrgAdmin).
func TestControlStatusChangeNeedsApprovalServerSide(t *testing.T) {
	pool, orgID, cleanup := bootPostgresWithOrg(t)
	defer cleanup()
	ctx := context.Background()

	adminID := seedUser(t, pool, "freigabe-admin@example.org")
	analystID := seedUser(t, pool, "freigabe-analyst@example.org")
	seedMembership(ctx, t, pool, adminID, orgID, "Admin")
	seedMembership(ctx, t, pool, analystID, orgID, "SecurityAnalyst")

	fwID := seedFramework(ctx, t, pool, orgID, "ISO27001")
	admin := complyHTTP(t, pool, orgID, adminID, []string{"Admin"})
	analyst := complyHTTP(t, pool, orgID, analystID, []string{"SecurityAnalyst"})

	setApprovalRequired := func(on bool) {
		t.Helper()
		_, err := pool.Exec(ctx, `UPDATE organizations SET approval_required = $2 WHERE id = $1::uuid`, orgID, on)
		require.NoError(t, err)
	}
	state := func(controlID string) (notApplicable bool, manualStatus, reason string) {
		t.Helper()
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT not_applicable, COALESCE(manual_status, ''), COALESCE(not_applicable_reason, '')
			FROM ck_controls WHERE id = $1::uuid AND org_id = $2::uuid`, controlID, orgID).
			Scan(&notApplicable, &manualStatus, &reason))
		return
	}

	setApprovalRequired(true)

	t.Run("Nicht-Admin darf nicht direkt auf nicht anwendbar setzen", func(t *testing.T) {
		id := seedControl(ctx, t, pool, orgID, fwID, "A-1", "Gov", "")
		rec := doJSON(t, analyst, http.MethodPatch, "/vaktcomply/controls/"+id,
			`{"not_applicable":true,"reason":"brauchen wir nicht","manual_status":""}`)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "CK_APPROVAL_REQUIRED")
		na, _, _ := state(id)
		assert.False(t, na, "die abgelehnte Änderung darf nichts geschrieben haben")
	})

	t.Run("Nicht-Admin darf manual_status nicht direkt ändern", func(t *testing.T) {
		id := seedControl(ctx, t, pool, orgID, fwID, "A-2", "Gov", "")
		rec := doJSON(t, analyst, http.MethodPatch, "/vaktcomply/controls/"+id,
			`{"not_applicable":false,"reason":"","manual_status":"implemented"}`)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		_, ms, _ := state(id)
		assert.Equal(t, "", ms)
	})

	t.Run("Nicht-Admin darf die Begründung einer NA-Kontrolle nicht ändern", func(t *testing.T) {
		id := seedControl(ctx, t, pool, orgID, fwID, "A-3", "Gov", "")
		_, err := pool.Exec(ctx, `UPDATE ck_controls SET not_applicable = true, not_applicable_reason = 'freigegeben' WHERE id = $1::uuid AND org_id = $2::uuid`, id, orgID)
		require.NoError(t, err)
		rec := doJSON(t, analyst, http.MethodPatch, "/vaktcomply/controls/"+id,
			`{"not_applicable":true,"reason":"still umgeschrieben","manual_status":""}`)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		_, _, reason := state(id)
		assert.Equal(t, "freigegeben", reason)
	})

	t.Run("Nicht-Admin darf bei unverändertem Status andere Felder ändern", func(t *testing.T) {
		id := seedControl(ctx, t, pool, orgID, fwID, "A-4", "Gov", "in_progress")
		rec := doJSON(t, analyst, http.MethodPatch, "/vaktcomply/controls/"+id,
			`{"not_applicable":false,"reason":"","manual_status":"in_progress","maturity_score":2}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var score int
		require.NoError(t, pool.QueryRow(ctx, `SELECT COALESCE(maturity_score, 0) FROM ck_controls WHERE id = $1::uuid AND org_id = $2::uuid`, id, orgID).Scan(&score))
		assert.Equal(t, 2, score)
	})

	// Security-Review PR #254: Der Writer persistiert not_applicable, Begründung
	// und manual_status immer zusammen. Ein Nicht-Admin darf keins davon
	// verändern — auch nicht die Felder, die für den wirksamen Status gerade
	// verdeckt sind (manual_status unter NA, Begründung ohne NA). Sonst stünde
	// nach dem nächsten freigegebenen Wechsel ein nie freigegebener Wert da.
	t.Run("Nicht-Admin: verdeckter manual_status einer NA-Kontrolle bleibt", func(t *testing.T) {
		id := seedControl(ctx, t, pool, orgID, fwID, "A-9", "Gov", "in_progress")
		_, err := pool.Exec(ctx, `UPDATE ck_controls SET not_applicable = true, not_applicable_reason = 'freigegeben' WHERE id = $1::uuid AND org_id = $2::uuid`, id, orgID)
		require.NoError(t, err)
		rec := doJSON(t, analyst, http.MethodPatch, "/vaktcomply/controls/"+id,
			`{"not_applicable":true,"reason":"freigegeben","manual_status":"implemented","maturity_score":1}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		na, ms, reason := state(id)
		assert.True(t, na)
		assert.Equal(t, "freigegeben", reason)
		assert.Equal(t, "in_progress", ms, "manual_status darf ohne Freigabe nicht umgeschrieben werden")
	})

	t.Run("Nicht-Admin: verdeckte Begründung einer anwendbaren Kontrolle bleibt", func(t *testing.T) {
		id := seedControl(ctx, t, pool, orgID, fwID, "A-10", "Gov", "implemented")
		_, err := pool.Exec(ctx, `UPDATE ck_controls SET not_applicable_reason = 'alte Begründung' WHERE id = $1::uuid AND org_id = $2::uuid`, id, orgID)
		require.NoError(t, err)
		rec := doJSON(t, analyst, http.MethodPatch, "/vaktcomply/controls/"+id,
			`{"not_applicable":false,"reason":"vorbereitet für später","manual_status":"implemented"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		na, ms, reason := state(id)
		assert.False(t, na)
		assert.Equal(t, "implemented", ms)
		assert.Equal(t, "alte Begründung", reason, "die Begründung darf ohne Freigabe nicht umgeschrieben werden")
	})

	// Review PR #254 („Sollte 1"): manual_status kann Werte tragen, die die
	// Oberfläche nicht kennt — 'not_implemented' aus der Sammeländerung,
	// 'not_implemented'/'partial' aus dem NIS2-Assistenten. Die Oberfläche
	// schickt bei Reifegrad, Verantwortlichem und Fälligkeit deshalb keine
	// Statusfelder mehr; fehlende Statusfelder heißen „unverändert". Vorher
	// rechnete sie den Status aus dem wirksamen Status zurück, schickte '' oder
	// 'in_progress' und bekam 403 — obwohl niemand den Status ändern wollte.
	for _, seeded := range []string{"not_implemented", "partial"} {
		t.Run("Nicht-Admin ändert Verantwortlichen und Reifegrad bei manual_status="+seeded, func(t *testing.T) {
			id := seedControl(ctx, t, pool, orgID, fwID, "B-"+seeded, "Gov", seeded)

			rec := doJSON(t, analyst, http.MethodPatch, "/vaktcomply/controls/"+id, `{"owner":"Erika Muster"}`)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			rec = doJSON(t, analyst, http.MethodPatch, "/vaktcomply/controls/"+id, `{"owner":"Erika Muster","maturity_score":2}`)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			rec = doJSON(t, analyst, http.MethodPatch, "/vaktcomply/controls/"+id, `{"owner":"Erika Muster","due_date":"2027-03-31"}`)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			na, ms, reason := state(id)
			assert.False(t, na)
			assert.Equal(t, seeded, ms, "manual_status muss unverändert bleiben")
			assert.Equal(t, "", reason)
			var owner string
			var score int
			require.NoError(t, pool.QueryRow(ctx, `
				SELECT COALESCE(owner, ''), COALESCE(maturity_score, 0)
				FROM ck_controls WHERE id = $1::uuid AND org_id = $2::uuid`, id, orgID).Scan(&owner, &score))
			assert.Equal(t, "Erika Muster", owner)
			assert.Equal(t, 2, score)
		})
	}

	// Die Regel bleibt scharf, auch wenn nur ein einzelnes Statusfeld gesendet wird.
	t.Run("Nicht-Admin: einzelnes Statusfeld ist weiter eine Statusänderung", func(t *testing.T) {
		id := seedControl(ctx, t, pool, orgID, fwID, "B-single", "Gov", "not_implemented")
		for _, body := range []string{
			`{"manual_status":""}`,
			`{"manual_status":"implemented"}`,
			`{"not_applicable":true}`,
			`{"not_applicable":true,"reason":"brauchen wir nicht","owner":"Erika Muster"}`,
		} {
			rec := doJSON(t, analyst, http.MethodPatch, "/vaktcomply/controls/"+id, body)
			require.Equal(t, http.StatusForbidden, rec.Code, body+" → "+rec.Body.String())
			assert.Contains(t, rec.Body.String(), "CK_APPROVAL_REQUIRED")
		}
		na, ms, _ := state(id)
		assert.False(t, na)
		assert.Equal(t, "not_implemented", ms)
	})

	t.Run("Admin darf direkt ändern", func(t *testing.T) {
		id := seedControl(ctx, t, pool, orgID, fwID, "A-5", "Gov", "")
		rec := doJSON(t, admin, http.MethodPatch, "/vaktcomply/controls/"+id,
			`{"not_applicable":true,"reason":"Admin-Entscheid","manual_status":""}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		na, _, reason := state(id)
		assert.True(t, na)
		assert.Equal(t, "Admin-Entscheid", reason)
	})

	t.Run("Admin: fehlende Statusfelder lassen den Status unverändert", func(t *testing.T) {
		id := seedControl(ctx, t, pool, orgID, fwID, "A-11", "Gov", "in_progress")
		_, err := pool.Exec(ctx, `UPDATE ck_controls SET not_applicable = true, not_applicable_reason = 'freigegeben' WHERE id = $1::uuid AND org_id = $2::uuid`, id, orgID)
		require.NoError(t, err)
		rec := doJSON(t, admin, http.MethodPatch, "/vaktcomply/controls/"+id, `{"maturity_score":3}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		na, ms, reason := state(id)
		assert.True(t, na)
		assert.Equal(t, "freigegeben", reason)
		assert.Equal(t, "in_progress", ms)
	})

	t.Run("Sammeländerung: Nicht-Admin abgelehnt, Admin erlaubt", func(t *testing.T) {
		id := seedControl(ctx, t, pool, orgID, fwID, "A-6", "Gov", "")
		body := `{"ids":["` + id + `"],"status":"not_applicable"}`
		rec := doJSON(t, analyst, http.MethodPatch, "/vaktcomply/controls/bulk", body)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "CK_APPROVAL_REQUIRED")
		na, ms, _ := state(id)
		assert.False(t, na)
		assert.Equal(t, "", ms)

		rec = doJSON(t, admin, http.MethodPatch, "/vaktcomply/controls/bulk", `{"ids":["`+id+`"],"status":"implemented"}`)
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		_, ms, _ = state(id)
		assert.Equal(t, "implemented", ms)
	})

	t.Run("Ohne approval_required darf der Nicht-Admin direkt ändern", func(t *testing.T) {
		setApprovalRequired(false)
		defer setApprovalRequired(true)
		id := seedControl(ctx, t, pool, orgID, fwID, "A-7", "Gov", "")
		rec := doJSON(t, analyst, http.MethodPatch, "/vaktcomply/controls/"+id,
			`{"not_applicable":true,"reason":"kein Vier-Augen-Prinzip","manual_status":""}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		na, _, _ := state(id)
		assert.True(t, na)

		id2 := seedControl(ctx, t, pool, orgID, fwID, "A-8", "Gov", "")
		rec = doJSON(t, analyst, http.MethodPatch, "/vaktcomply/controls/bulk", `{"ids":["`+id2+`"],"status":"implemented"}`)
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	})
}

// seedMembership trägt userID mit der eingebauten Rolle roleName in orgID ein.
// isOrgAdmin liest die Rolle aus org_members — ohne Zeile gilt jeder als Nicht-Admin.
func seedMembership(ctx context.Context, t *testing.T, pool *pgxpool.Pool, userID, orgID, roleName string) {
	t.Helper()
	_, err := pool.Exec(ctx, `
		INSERT INTO org_members (user_id, org_id, role_id)
		SELECT $1::uuid, $2::uuid, id FROM roles WHERE name = $3
		ON CONFLICT DO NOTHING`, userID, orgID, roleName)
	require.NoError(t, err)
}
