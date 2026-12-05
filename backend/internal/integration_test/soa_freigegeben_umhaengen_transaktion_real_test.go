//go:build integration

// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSoAReviewNachbesserung pinnt die Nachbesserung zu ADR-0094 nach dem
// unabhängigen Review (Entscheide 2026-12-05):
//
//  1. Freigegebene Version: Der Bearbeiten-Dialog füllt das Formular mit dem
//     EINGEFRORENEN Stand. Wer nur Notizen ändert, schickt diesen Stand mit.
//     Er darf die Kontrolle nie überschreiben — kein Zurücksetzen, kein
//     Audit-Eintrag, und für Nicht-Admins mit Freigabepflicht kein 403.
//  2. ck_control_id lässt sich über die SoA nicht umhängen — für niemanden.
//  3. Kontrolle und SoA-Eintrag werden in EINER Transaktion geschrieben:
//     Scheitert der SoA-Schritt, bleibt die Kontrolle unverändert, und es gibt
//     weder Changelog- noch Audit-Eintrag.
//  4. Ein unbekannter Fehler geht nicht als Text an den Client.
//
// Gegenprobe (2026-12-05 gegen den PR-Stand 17af2425 gefahren, je rot): 1
// setzt dort A.7.4 an der Kontrolle auf den eingefrorenen Ausschluss zurück
// und gibt dem Nicht-Admin 403; 2 hängt um (204 bzw. 403 statt 422); 3 lässt
// die Kontrolle ausgeschlossen samt Audit-Eintrag stehen; 4 gibt den
// Trigger-Text als 400 an den Client.
func TestSoAReviewNachbesserung(t *testing.T) {
	pool, orgID, cleanup := bootPostgresWithOrg(t)
	defer cleanup()
	ctx := context.Background()

	adminID := seedUser(t, pool, "soa-review-admin@example.org")
	analystID := seedUser(t, pool, "soa-review-analyst@example.org")
	seedMembership(ctx, t, pool, adminID, orgID, "Admin")
	seedMembership(ctx, t, pool, analystID, orgID, "SecurityAnalyst")
	admin := complyHTTP(t, pool, orgID, adminID, []string{"Admin"})
	analyst := complyHTTP(t, pool, orgID, analystID, []string{"SecurityAnalyst"})

	fwID := seedFramework(ctx, t, pool, orgID, "ISO27001")
	seed := func(ref, title string) string {
		t.Helper()
		var id string
		require.NoError(t, pool.QueryRow(ctx, `
			INSERT INTO ck_controls (org_id, framework_id, control_id, title, domain, owner)
			VALUES ($1::uuid, $2::uuid, $3, $4, '7', 'Facility-Team')
			RETURNING id::text`, orgID, fwID, ref, title).Scan(&id))
		return id
	}
	a74 := seed("A.7.4", "Physische Sicherheitsüberwachung")
	a51 := seed("A.5.1", "Richtlinien zur Informationssicherheit")
	nis2 := seedFramework(ctx, t, pool, orgID, "NIS2")
	other := seedControl(ctx, t, pool, orgID, nis2, "N-1", "Gov", "")

	require.Equal(t, http.StatusNoContent, doJSON(t, admin, http.MethodPost, "/vaktcomply/soa/init", "").Code)

	put := func(e *echo.Echo, ref string, applicable bool, reason, notes string, link *string) *httptest.ResponseRecorder {
		t.Helper()
		body, _ := json.Marshal(map[string]any{
			"applicable": applicable, "exclusion_reason": reason, "justification": "",
			"ck_control_id": link, "evidence_reference": "", "notes": notes,
		})
		return doJSON(t, e, http.MethodPut, "/vaktcomply/soa/entries/"+ref, string(body))
	}
	control := func(t *testing.T, id string) (na bool, reason, owner string) {
		t.Helper()
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT not_applicable, COALESCE(not_applicable_reason,''), COALESCE(owner,'')
			FROM ck_controls WHERE id = $1::uuid AND org_id = $2::uuid`, id, orgID).Scan(&na, &reason, &owner))
		return
	}
	count := func(t *testing.T, sql string, args ...any) int {
		t.Helper()
		var n int
		require.NoError(t, pool.QueryRow(ctx, sql, args...).Scan(&n))
		return n
	}
	soaAudits := func(t *testing.T, controlID string) int {
		return count(t, `SELECT COUNT(*) FROM audit_log
			WHERE org_id = $1::uuid AND resource_type = 'vakt-comply/control' AND resource_id = $2`, orgID, controlID)
	}
	changes := func(t *testing.T, controlID string) int {
		return count(t, `SELECT COUNT(*) FROM ck_control_changelog WHERE org_id = $1::uuid AND control_id = $2::uuid`, orgID, controlID)
	}
	versions := func(t *testing.T) int {
		return count(t, `SELECT COUNT(*) FROM ck_soa_versions WHERE org_id = $1::uuid`, orgID)
	}
	notesOf := func(t *testing.T, ref string) string {
		t.Helper()
		var n string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COALESCE(notes,'') FROM ck_soa_entries
			WHERE org_id = $1::uuid AND control_ref = $2 ORDER BY version DESC LIMIT 1`, orgID, ref).Scan(&n))
		return n
	}
	storedLink := func(t *testing.T, ref string) string {
		t.Helper()
		var link string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COALESCE(ck_control_id::text,'') FROM ck_soa_entries
			WHERE org_id = $1::uuid AND control_ref = $2 ORDER BY version DESC LIMIT 1`, orgID, ref).Scan(&link))
		return link
	}
	approve := func(t *testing.T) {
		t.Helper()
		rec := doJSON(t, admin, http.MethodPost, "/vaktcomply/soa/approve", "")
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	}

	const reason74 = "Keine eigenen Geschäftsräume — reines Homeoffice."

	t.Run("1 freigegebene Version: nur Notizen ändern setzt die Kontrolle nicht zurück", func(t *testing.T) {
		require.Equal(t, http.StatusNoContent, put(admin, "A.7.4", false, reason74, "", nil).Code)
		approve(t) // Version 1 friert A.7.4 als ausgeschlossen ein.

		// Danach an der Kontrolle wieder anwendbar setzen.
		rec := doJSON(t, admin, http.MethodPatch, "/vaktcomply/controls/"+a74, `{"not_applicable":false}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		audits, chg := soaAudits(t, a74), changes(t, a74)

		// Der Dialog schickt den eingefrorenen Stand (ausgeschlossen) und eine Notiz.
		rec = put(admin, "A.7.4", false, reason74, "nur eine Notiz", nil)
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		na, _, _ := control(t, a74)
		assert.False(t, na, "der eingefrorene Ausschluss darf nicht an die Kontrolle zurück")
		assert.Equal(t, audits, soaAudits(t, a74), "kein Audit-Eintrag für eine Änderung, die nicht stattfand")
		assert.Equal(t, chg, changes(t, a74), "kein Changelog-Eintrag")
		assert.Equal(t, "nur eine Notiz", notesOf(t, "A.7.4"), "die Notiz ist gespeichert (neuer Entwurf)")
	})

	t.Run("1b Nicht-Admin mit Freigabepflicht: Notizen an freigegebener Version ohne 403", func(t *testing.T) {
		approve(t) // Version 2 friert A.7.4 als anwendbar ein.
		rec := doJSON(t, admin, http.MethodPatch, "/vaktcomply/controls/"+a74,
			`{"not_applicable":true,"reason":"live ausgeschlossen"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		_, err := pool.Exec(ctx, `UPDATE organizations SET approval_required = true WHERE id = $1::uuid`, orgID)
		require.NoError(t, err)
		defer func() {
			_, _ = pool.Exec(ctx, `UPDATE organizations SET approval_required = false WHERE id = $1::uuid`, orgID)
		}()
		audits, chg, nVersions := soaAudits(t, a74), changes(t, a74), versions(t)

		// Eingefrorener Stand (anwendbar) + Notiz: kein 403, Kontrolle bleibt live ausgeschlossen.
		rec = put(analyst, "A.7.4", true, "", "Notiz vom Analysten", nil)
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		na, reason, _ := control(t, a74)
		assert.True(t, na)
		assert.Equal(t, "live ausgeschlossen", reason)
		assert.Equal(t, audits, soaAudits(t, a74))
		assert.Equal(t, chg, changes(t, a74))
		assert.Equal(t, "Notiz vom Analysten", notesOf(t, "A.7.4"))
		assert.Equal(t, nVersions+1, versions(t), "Speichern an der freigegebenen Version öffnet einen Entwurf")

		// Eine bewusst neue Anwendbarkeit bleibt für ihn freigabepflichtig — und
		// dann wird gar nichts geschrieben.
		approve(t)
		nVersions = versions(t)
		rec = put(analyst, "A.7.4", false, "andere Begründung", "", nil)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "CK_APPROVAL_REQUIRED")
		_, reason, _ = control(t, a74)
		assert.Equal(t, "live ausgeschlossen", reason)
		assert.Equal(t, nVersions, versions(t), "abgelehnt: kein neuer Entwurf")
	})

	t.Run("2 Umhängen ist für alle verboten", func(t *testing.T) {
		for name, who := range map[string]*echo.Echo{"Admin": admin, "Analyst": analyst} {
			rec := put(who, "A.5.1", true, "", "", &other)
			require.Equal(t, http.StatusUnprocessableEntity, rec.Code, name+": "+rec.Body.String())
			assert.Contains(t, rec.Body.String(), "CK_SOA_LINK_CHANGE_FORBIDDEN", name)
			assert.Contains(t, rec.Body.String(), "lässt sich in der SoA nicht ändern", name)
		}
		assert.Empty(t, storedLink(t, "A.5.1"), "Verknüpfung unverändert")

		// Die verknüpfte Kontrolle selbst zu nennen ist kein Umhängen.
		rec := put(admin, "A.5.1", true, "", "", &a51)
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	})

	t.Run("3 scheitert der SoA-Schritt, bleibt die Kontrolle unverändert", func(t *testing.T) {
		// Ein Trigger nur in dieser Test-Datenbank lässt das Schreiben des
		// SoA-Eintrags scheitern — NACH dem Schreiben an der Kontrolle.
		// orgid-lint: global — DDL-Fixture (Trigger) in der Wegwerf-Testdatenbank, kein Datenzugriff
		_, err := pool.Exec(ctx, `
			CREATE FUNCTION soa_test_fail() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'soa-test-boom interne details'; END $$;
			CREATE TRIGGER soa_test_fail BEFORE UPDATE ON ck_soa_entries
			FOR EACH ROW WHEN (NEW.control_ref = 'A.5.1') EXECUTE FUNCTION soa_test_fail();`)
		require.NoError(t, err)
		defer func() {
			_, _ = pool.Exec(ctx, `DROP TRIGGER soa_test_fail ON ck_soa_entries; DROP FUNCTION soa_test_fail();`)
		}()
		audits, chg, nVersions := soaAudits(t, a51), changes(t, a51), versions(t)

		rec := put(admin, "A.5.1", false, "Leitlinie liegt beim Konzern.", "", nil)
		assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
		na, reason, _ := control(t, a51)
		assert.False(t, na, "Kontrolle bleibt anwendbar — die Transaktion ist zurückgerollt")
		assert.Empty(t, reason)
		assert.Equal(t, audits, soaAudits(t, a51), "kein Audit-Eintrag ohne Erfolg")
		assert.Equal(t, chg, changes(t, a51), "kein Changelog-Eintrag ohne Erfolg")
		assert.Equal(t, nVersions, versions(t), "auch keine halbe Entwurfsversion")

		// 4: Der Client bekommt eine allgemeine Meldung, keine internen Details.
		assert.Contains(t, rec.Body.String(), "CK_SOA_UPDATE_FAILED")
		assert.Contains(t, rec.Body.String(), "SoA-Eintrag konnte nicht gespeichert werden.")
		assert.NotContains(t, rec.Body.String(), "soa-test-boom")
		assert.NotContains(t, rec.Body.String(), "SQLSTATE")
	})

	t.Run("4 bekannter Validierungsfehler: gezielte Meldung", func(t *testing.T) {
		rec := put(admin, "A.5.1", false, "", "", nil)
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "CK_SOA_EXCLUSION_REASON_MISSING")
		assert.Contains(t, rec.Body.String(), "Ausschlussbegründung")
	})
}
