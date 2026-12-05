//go:build integration

// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package integration_test

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"

	"github.com/matharnica/vakt/internal/license"
	"github.com/matharnica/vakt/internal/modules/vaktcomply"
)

// TestSoAApplicabilityViaControl pinnt ADR-0094 (Kernweg 6, R1-KW-113).
//
// Vorher schrieb ein Ausschluss in der SoA nur ck_soa_entries. SoA und
// SoA-Export zählten die Kontrolle als nicht anwendbar, alle anderen Stellen
// (GET /controls/:id, Framework, Dashboard, controls.csv, Compliance-PDF) lasen
// ck_controls.not_applicable und zählten sie als offene Lücke.
//
// Jetzt:
//  1. Der SoA-Dialog setzt die Anwendbarkeit eines verknüpften Eintrags an der
//     Kontrolle, über denselben Service-Weg wie PATCH /controls/:id —
//     mit Changelog, Audit-Log und Freigabepflicht. ck_soa_entries wird dafür
//     im Entwurf nicht beschrieben (kein zweiter Schreibweg).
//  2. Der Entwurf liest Anwendbarkeit und Begründung live aus der Kontrolle;
//     alle SoA-Exporte zählen dieselbe Zahl.
//  3. Die Freigabe friert beides ein; ältere freigegebene Versionen bleiben,
//     wie sie sind.
//  4. Nicht-Admin bei approval_required: 403, nichts geschrieben — auch nicht
//     über PATCH /soa/:control_id, der bisher ohne Prüfung durchging.
//
// Gegenprobe (2026-12-05 von Hand gefahren, je rot): ohne Kontroll-Schreiben in
// UpdateDedicatedSoAEntryAs fällt Schritt 1; ohne die Anwendbarkeit in
// resolveSoAEntry fällt Schritt 2; ohne applicable/exclusion_reason im Freeze
// von ApproveSoAVersion fällt Schritt 3.
func TestSoAApplicabilityViaControl(t *testing.T) {
	pool, orgID, cleanup := bootPostgresWithOrg(t)
	defer cleanup()
	ctx := context.Background()

	adminID := seedUser(t, pool, "soa-admin@example.org")
	analystID := seedUser(t, pool, "soa-analyst@example.org")
	seedMembership(ctx, t, pool, adminID, orgID, "Admin")
	seedMembership(ctx, t, pool, analystID, orgID, "SecurityAnalyst")
	admin := complyHTTP(t, pool, orgID, adminID, []string{"Admin"})
	analyst := complyHTTP(t, pool, orgID, analystID, []string{"SecurityAnalyst"})

	// Dieselbe Schreibweise wie auf der Kernweg-Instanz ("ISO27001").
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
	a73 := seed("A.7.3", "Sichern von Büros, Räumen und Einrichtungen")
	a74 := seed("A.7.4", "Physische Sicherheitsüberwachung")
	a51 := seed("A.5.1", "Richtlinien zur Informationssicherheit")

	rec := doJSON(t, admin, http.MethodPost, "/vaktcomply/soa/init", "")
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	type entry struct {
		ControlRef      string  `json:"control_ref"`
		Version         int     `json:"version"`
		Applicable      bool    `json:"applicable"`
		ExclusionReason string  `json:"exclusion_reason"`
		Justification   string  `json:"justification"`
		StatusSource    string  `json:"status_source"`
		LinkedControlID *string `json:"linked_control_id"`
	}
	getEntry := func(t *testing.T, ref string) entry {
		t.Helper()
		rec := doJSON(t, admin, http.MethodGet, "/vaktcomply/soa/entries/"+ref, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var e entry
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &e))
		return e
	}
	put := func(e *echo.Echo, ref string, applicable bool, reason, justification string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"applicable": applicable, "exclusion_reason": reason, "justification": justification,
			"ck_control_id": nil, "evidence_reference": "", "notes": "",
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
	stored := func(t *testing.T, version int, ref string) (applicable bool, reason string) {
		t.Helper()
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT applicable, COALESCE(exclusion_reason,'') FROM ck_soa_entries
			WHERE org_id = $1::uuid AND version = $2 AND control_ref = $3`, orgID, version, ref).Scan(&applicable, &reason))
		return
	}
	count := func(t *testing.T, sql string, args ...any) int {
		t.Helper()
		var n int
		require.NoError(t, pool.QueryRow(ctx, sql, args...).Scan(&n))
		return n
	}
	summary := func(t *testing.T) (version, applicableN, excludedN int, status string) {
		t.Helper()
		rec := doJSON(t, admin, http.MethodGet, "/vaktcomply/soa/summary", "")
		require.Equal(t, http.StatusOK, rec.Code)
		var s struct {
			Version         int    `json:"version"`
			Status          string `json:"status"`
			ApplicableCount int    `json:"applicable_count"`
			ExcludedCount   int    `json:"excluded_count"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &s))
		return s.Version, s.ApplicableCount, s.ExcludedCount, s.Status
	}

	const reason74 = "Keine eigenen Geschäftsräume — reines Homeoffice."

	t.Run("1 Ausschluss in der SoA landet an der Kontrolle, mit Changelog und Audit-Log", func(t *testing.T) {
		rec := put(admin, "A.7.4", false, reason74, "")
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

		na, reason, owner := control(t, a74)
		assert.True(t, na, "Kontrolle muss nicht anwendbar sein")
		assert.Equal(t, reason74, reason, "Begründung landet als Ausschlussbegründung der Kontrolle")
		assert.Equal(t, "Facility-Team", owner, "der Verantwortliche darf nicht still gelöscht werden")

		rec = doJSON(t, admin, http.MethodGet, "/vaktcomply/controls/"+a74, "")
		require.Equal(t, http.StatusOK, rec.Code)
		var c struct {
			NotApplicable bool `json:"not_applicable"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &c))
		assert.True(t, c.NotApplicable, "GET /controls/:id zählt wie die SoA")

		assert.Equal(t, 1, count(t, `SELECT COUNT(*) FROM ck_control_changelog
			WHERE org_id = $2::uuid AND control_id = $1::uuid AND field = 'not_applicable' AND old_value = 'false' AND new_value = 'true'`, a74, orgID),
			"Changelog der Kontrolle nennt den Wechsel")
		assert.Equal(t, 1, count(t, `SELECT COUNT(*) FROM audit_log
			WHERE org_id = $1::uuid AND resource_type = 'vakt-comply/control' AND resource_id = $2
			  AND user_id = $3::uuid AND details->>'source' = 'soa' AND details->>'control_ref' = 'A.7.4'`, orgID, a74, adminID),
			"Audit-Log nennt Kontrolle, Person und Herkunft SoA")

		// Kein zweiter Schreibweg: Im Entwurf bleibt die SoA-Spalte unberührt.
		storedApplicable, _ := stored(t, 1, "A.7.4")
		assert.True(t, storedApplicable, "ck_soa_entries.applicable wird im Entwurf nicht geschrieben")

		e := getEntry(t, "A.7.4")
		assert.False(t, e.Applicable)
		assert.Equal(t, reason74, e.ExclusionReason)
		assert.Equal(t, "control", e.StatusSource)
	})

	t.Run("2 Entwurf liest live: Änderung an der Kontrolle erscheint in der SoA", func(t *testing.T) {
		rec := doJSON(t, admin, http.MethodPatch, "/vaktcomply/controls/"+a74, `{"not_applicable":false}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.True(t, getEntry(t, "A.7.4").Applicable, "Kontrolle wieder anwendbar → SoA-Entwurf anwendbar")

		require.Equal(t, http.StatusNoContent, put(admin, "A.7.4", false, reason74, "").Code)
		assert.False(t, getEntry(t, "A.7.4").Applicable)
	})

	t.Run("2b alle SoA-Exporte zählen dieselbe Zahl", func(t *testing.T) {
		v, applicableN, excludedN, status := summary(t)
		assert.Equal(t, 1, v)
		assert.Equal(t, "draft", status)
		assert.Equal(t, 1, excludedN)
		assert.Equal(t, 92, applicableN)

		// CSV
		rec := doJSON(t, admin, http.MethodGet, "/vaktcomply/soa/export?format=csv", "")
		require.Equal(t, http.StatusOK, rec.Code)
		rows, err := csv.NewReader(bytes.NewReader(rec.Body.Bytes())).ReadAll()
		require.NoError(t, err)
		var csvNo []string
		for _, r := range rows[1:] {
			if r[3] == "Nein" {
				csvNo = append(csvNo, r[0])
			}
		}
		assert.Equal(t, []string{"A.7.4"}, csvNo, "SoA-CSV: genau A.7.4 nicht anwendbar")

		// PDF
		rec = doJSON(t, admin, http.MethodGet, "/vaktcomply/soa/export?format=pdf", "")
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Contains(t, pdfVisibleText(t, rec.Body.Bytes()), "Nicht anwendbar: 1", "SoA-PDF zählt wie die Kontrolle")

		// XLSX (Pro): Handler direkt, mit Lizenz im Kontext wie in soa_export_owner_status_real_test.
		h := vaktcomply.NewHandler(vaktcomply.NewService(pool))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		xrec := httptest.NewRecorder()
		c := echo.New().NewContext(req, xrec)
		c.Set("org_id", orgID)
		c.Set("license", &license.License{Tier: "pro", Features: []string{license.FeatureAuditPDF}})
		require.NoError(t, h.ExportDedicatedSoAXLSX(c))
		require.Equal(t, http.StatusOK, xrec.Code)
		f, err := excelize.OpenReader(bytes.NewReader(xrec.Body.Bytes()))
		require.NoError(t, err)
		defer func() { _ = f.Close() }()
		xrows, err := f.GetRows("SoA")
		require.NoError(t, err)
		appCol := colIndex(t, xrows[0], "Anwendbar")
		var xlsxNo []string
		for _, r := range xrows[1:] {
			if appCol < len(r) && r[appCol] == "Nein" {
				xlsxNo = append(xlsxNo, r[0])
			}
		}
		assert.Equal(t, []string{"A.7.4"}, xlsxNo, "SoA-XLSX: genau A.7.4 nicht anwendbar")

		// Gegenstelle außerhalb der SoA: die Kontrollen selbst.
		assert.Equal(t, 1, count(t, `SELECT COUNT(*) FROM ck_controls WHERE org_id = $1::uuid AND not_applicable`, orgID))
	})

	t.Run("3 Freigabe friert Anwendbarkeit und Begründung ein", func(t *testing.T) {
		rec := doJSON(t, admin, http.MethodPost, "/vaktcomply/soa/approve", "")
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

		applicable, reason := stored(t, 1, "A.7.4")
		assert.False(t, applicable, "Freigabe schreibt den Ausschluss in die Version")
		assert.Equal(t, reason74, reason)

		// Danach an der Kontrolle wieder anwendbar setzen: Version 1 bleibt.
		rec = doJSON(t, admin, http.MethodPatch, "/vaktcomply/controls/"+a74, `{"not_applicable":false}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		e := getEntry(t, "A.7.4")
		assert.Equal(t, 1, e.Version)
		assert.False(t, e.Applicable, "freigegebene Version ändert sich nicht nachträglich")
		assert.Equal(t, reason74, e.ExclusionReason)
		assert.Equal(t, "snapshot", e.StatusSource)
	})

	t.Run("4 neuer Entwurf liest live, ältere Version bleibt eingefroren", func(t *testing.T) {
		const reason73 = "Keine eigenen Büroräume."
		rec := put(admin, "A.7.3", false, reason73, "")
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

		v, _, excludedN, status := summary(t)
		assert.Equal(t, 2, v, "eine Änderung an einer freigegebenen Version öffnet Entwurf 2")
		assert.Equal(t, "draft", status)
		assert.Equal(t, 1, excludedN, "Entwurf 2: A.7.3 aus, A.7.4 live wieder an")
		assert.True(t, getEntry(t, "A.7.4").Applicable)
		assert.False(t, getEntry(t, "A.7.3").Applicable)
		na, reason, _ := control(t, a73)
		assert.True(t, na)
		assert.Equal(t, reason73, reason)

		// Version 1 hält ihren Stand.
		applicable, r := stored(t, 1, "A.7.4")
		assert.False(t, applicable)
		assert.Equal(t, reason74, r)
		applicable, _ = stored(t, 1, "A.7.3")
		assert.True(t, applicable, "Version 1 kennt den späteren Ausschluss von A.7.3 nicht")
	})

	t.Run("5 Freigabe blockiert, wenn die Kontrolle ohne Begründung ausgeschlossen ist", func(t *testing.T) {
		// So sieht eine Kontrolle nach einem genehmigten Freigabeantrag aus: n/a ohne Begründung.
		_, err := pool.Exec(ctx, `UPDATE ck_controls SET not_applicable = true, not_applicable_reason = NULL WHERE id = $1::uuid AND org_id = $2::uuid`, a51, orgID)
		require.NoError(t, err)
		rec := doJSON(t, admin, http.MethodPost, "/vaktcomply/soa/approve", "")
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "CK_SOA_EXCLUSION_REASON_MISSING")
		_, err = pool.Exec(ctx, `UPDATE ck_controls SET not_applicable = false WHERE id = $1::uuid AND org_id = $2::uuid`, a51, orgID)
		require.NoError(t, err)
	})

	t.Run("6 Nicht-Admin bei Freigabepflicht: 403, nichts geschrieben", func(t *testing.T) {
		_, err := pool.Exec(ctx, `UPDATE organizations SET approval_required = true WHERE id = $1::uuid`, orgID)
		require.NoError(t, err)
		changes := count(t, `SELECT COUNT(*) FROM ck_control_changelog WHERE control_id = $1::uuid AND org_id = $2::uuid`, a51, orgID)

		rec := put(analyst, "A.5.1", false, "brauchen wir nicht", "")
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "CK_APPROVAL_REQUIRED")
		na, _, _ := control(t, a51)
		assert.False(t, na, "abgelehnte Änderung darf die Kontrolle nicht ändern")
		assert.True(t, getEntry(t, "A.5.1").Applicable)
		assert.Equal(t, changes, count(t, `SELECT COUNT(*) FROM ck_control_changelog WHERE control_id = $1::uuid AND org_id = $2::uuid`, a51, orgID))

		// Die alte Schnittstelle war der Umweg ohne Prüfung.
		rec = doJSON(t, analyst, http.MethodPatch, "/vaktcomply/soa/"+a51,
			`{"applicable":false,"justification_applicable":"","justification_not_applicable":"brauchen wir nicht"}`)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		na, _, _ = control(t, a51)
		assert.False(t, na, "PATCH /soa/:control_id darf die Freigabe nicht mehr umgehen")

		// Felder ohne Statuswirkung bleiben für Nicht-Admins frei.
		rec = put(analyst, "A.5.1", true, "", "Pflicht aus ISO 27001 Kap. 5.2.")
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		assert.Equal(t, "Pflicht aus ISO 27001 Kap. 5.2.", getEntry(t, "A.5.1").Justification)
	})

	t.Run("7 Admin bei Freigabepflicht: direkt, beide Schnittstellen", func(t *testing.T) {
		rec := put(admin, "A.5.1", false, "Leitlinie liegt beim Konzern.", "")
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		na, reason, _ := control(t, a51)
		assert.True(t, na)
		assert.Equal(t, "Leitlinie liegt beim Konzern.", reason)

		rec = doJSON(t, admin, http.MethodPatch, "/vaktcomply/soa/"+a51,
			`{"applicable":true,"justification_applicable":"doch selbst","justification_not_applicable":""}`)
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		na, _, _ = control(t, a51)
		assert.False(t, na)
		assert.Equal(t, 1, count(t, `SELECT COUNT(*) FROM audit_log
			WHERE org_id = $1::uuid AND resource_id = $2 AND details->>'source' = 'soa-legacy'`, orgID, a51),
			"auch die alte Schnittstelle schreibt ins Audit-Log")
	})

	t.Run("8 Eintrag ohne Kontrolle behält die eigene Anwendbarkeit", func(t *testing.T) {
		rec := put(admin, "A.8.9", false, "Kein eigenes Konfigurationsmanagement.", "")
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		e := getEntry(t, "A.8.9")
		assert.Nil(t, e.LinkedControlID)
		assert.Equal(t, "soa", e.StatusSource)
		assert.False(t, e.Applicable)
		assert.True(t, strings.HasPrefix(e.ExclusionReason, "Kein eigenes"))
	})

	t.Run("9 unbekannte Referenz: 404 statt stiller 204", func(t *testing.T) {
		rec := put(admin, "A.9.99", true, "", "")
		require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	})

	// Security-Review + Entscheid 2026-12-05: ck_control_id lässt sich über die
	// SoA nicht umhängen — für niemanden. Sonst änderte ein Umhängen still, aus
	// welcher Kontrolle die SoA liest, oder zeigte auf eine fremde Org.
	putLink := func(e *echo.Echo, ref string, applicable bool, reason string, link *string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"applicable": applicable, "exclusion_reason": reason, "justification": "",
			"ck_control_id": link, "evidence_reference": "", "notes": "",
		})
		return doJSON(t, e, http.MethodPut, "/vaktcomply/soa/entries/"+ref, string(body))
	}
	storedLink := func(t *testing.T, ref string) string {
		t.Helper()
		var link string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COALESCE(ck_control_id::text,'') FROM ck_soa_entries
			WHERE org_id = $1::uuid AND control_ref = $2
			ORDER BY version DESC LIMIT 1`, orgID, ref).Scan(&link))
		return link
	}

	t.Run("10 Verknüpfung umhängen: abgelehnt für alle, auch Admins und fremde Orgs", func(t *testing.T) {
		nis2 := seedFramework(ctx, t, pool, orgID, "NIS2")
		other := seedControl(ctx, t, pool, orgID, nis2, "N-1", "Gov", "")
		var foreignOrg string
		require.NoError(t, pool.QueryRow(ctx, `
			INSERT INTO organizations (name, slug) VALUES ('Fremd', 'fremd-soa') RETURNING id::text`).Scan(&foreignOrg))
		foreignFW := seedFramework(ctx, t, pool, foreignOrg, "ISO27001")
		foreign := seedControl(ctx, t, pool, foreignOrg, foreignFW, "A.5.1", "Gov", "")

		for _, link := range []string{foreign, other} {
			for _, who := range []*echo.Echo{analyst, admin} {
				rec := putLink(who, "A.5.1", false, "über NIS2 abgedeckt", &link)
				require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
				assert.Contains(t, rec.Body.String(), "CK_SOA_LINK_CHANGE_FORBIDDEN")
			}
		}
		assert.Empty(t, storedLink(t, "A.5.1"))
		na, _, _ := control(t, other)
		assert.False(t, na, "die andere Kontrolle bleibt unberührt")
		na, _, _ = control(t, a51)
		assert.False(t, na, "abgelehnt: auch die verknüpfte Kontrolle bleibt unberührt")

		// Ohne ck_control_id bleibt die Verknüpfung, wie sie ist (kein Lösen).
		rec := putLink(admin, "A.5.1", true, "", nil)
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		e := getEntry(t, "A.5.1")
		require.NotNil(t, e.LinkedControlID)
		assert.Equal(t, a51, *e.LinkedControlID)

		// Ohne Aufrufer (Policy direkt) lässt sich die Anwendbarkeit eines
		// verknüpften Eintrags nicht ändern — nichts geschrieben.
		svc := vaktcomply.NewService(pool)
		err := svc.UpdateDedicatedSoAEntry(ctx, orgID, "A.5.1", vaktcomply.UpdateSoAEntryInput{Applicable: false, ExclusionReason: "still"})
		require.ErrorIs(t, err, vaktcomply.ErrSoAApplicabilityOnControl)
		na, _, _ = control(t, a51)
		assert.False(t, na)
	})
}
