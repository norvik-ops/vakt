//go:build integration

// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package integration_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/admin"
	"github.com/matharnica/vakt/internal/config"
	"github.com/matharnica/vakt/internal/license"
	"github.com/matharnica/vakt/internal/shared/apikeys"
)

// Zuschnitt Community/Pro, Paket 4 (Story zuschnitt-community-pro, AK 20, 22, 23).
//
// IP-Allowlist und MFA für sensible Aktionen gehören zu Community. Bis
// 2026-12-06 hingen die zwei Schalter an features.Require(FeatureAPI) und
// antworteten ohne Lizenz mit 402 — obwohl die Durchsetzung (OrgIPAllowlist,
// RequireMFASensitive) an keiner Lizenz hängt. Die Oberfläche zeigte den
// MFA-Schalter trotzdem; ein Klick endete in „Speichern fehlgeschlagen".
//
// Der Test fährt die echte Routen-Verdrahtung aus admin.Register. Was bleibt:
// Nur die Admin-Rolle darf die Schalter setzen (403 sonst), und API-Schlüssel
// bleiben Pro.
func TestSicherheitsschalter_InCommunityOhneSchluessel(t *testing.T) {
	pool, orgID, cleanup := bootPostgresWithOrg(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	noop := func(next echo.HandlerFunc) echo.HandlerFunc { return next }
	// Die zwei Schalter fragen Redis nicht; der Health-Handler braucht nur
	// einen Client, um gebaut zu werden.
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	defer func() { _ = rdb.Close() }()
	past := time.Now().Add(-48 * time.Hour)

	newServer := func(role string, lic *license.License) *echo.Echo {
		e := echo.New()
		g := e.Group("/api/v1", func(next echo.HandlerFunc) echo.HandlerFunc {
			return func(c echo.Context) error {
				c.Set("org_id", orgID)
				c.Set("user_id", "00000000-0000-0000-0000-0000000000aa")
				c.Set("roles", []string{role})
				c.Set("license", lic)
				return next(c)
			}
		})
		h := admin.NewHandler(admin.NewService(pool, "vaktcomply"))
		admin.Register(g, h, admin.NewHealthHandler(pool, rdb, &config.Config{}), pool, rdb, noop)
		apikeys.Register(g, pool, noop)
		return e
	}

	do := func(e *echo.Echo, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}

	readBack := func() (allowlist string, mfa bool) {
		var al *string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT admin_ip_allowlist, require_mfa_sensitive_calls
			FROM organizations WHERE id = $1::uuid`, orgID).Scan(&al, &mfa))
		if al != nil {
			allowlist = *al
		}
		return allowlist, mfa
	}

	community := &license.License{Tier: "community", Features: []string{}, IssuedAt: time.Now()}
	// httptest setzt RemoteAddr 192.0.2.1 — die Allowlist muss den Aufrufer
	// enthalten, sonst lehnt der Handler sie wegen Selbstaussperrung ab.
	const allowlist = "192.0.2.0/24"

	// ── AK 20: Admin ohne Schlüssel setzt beide Schalter. ──
	adminCE := newServer("Admin", community)
	rec := do(adminCE, http.MethodPut, "/admin/org/ip-allowlist", `{"admin_ip_allowlist":"`+allowlist+`"}`)
	require.Equal(t, http.StatusOK, rec.Code, "IP-Allowlist in Community: %s", rec.Body.String())
	rec = do(adminCE, http.MethodPut, "/admin/org/mfa-sensitive", `{"require_mfa_sensitive_calls":true}`)
	require.Equal(t, http.StatusOK, rec.Code, "MFA sensibel in Community: %s", rec.Body.String())
	gotAL, gotMFA := readBack()
	assert.Equal(t, allowlist, gotAL, "die Allowlist muss gespeichert sein")
	assert.True(t, gotMFA, "die MFA-Pflicht muss gespeichert sein")

	// ── AK 20, Negativtest: ohne Admin-Rolle weiter 403 — auch mit Pro-Schlüssel. ──
	pro := &license.License{Tier: "pro", Features: []string{"api_access"}, IssuedAt: time.Now()}
	for _, role := range []string{"Viewer", "SecurityAnalyst"} {
		for _, lic := range []*license.License{community, pro} {
			srv := newServer(role, lic)
			rec = do(srv, http.MethodPut, "/admin/org/ip-allowlist", `{"admin_ip_allowlist":""}`)
			assert.Equal(t, http.StatusForbidden, rec.Code, "%s/%s darf die Allowlist nicht ändern", role, lic.Tier)
			rec = do(srv, http.MethodPut, "/admin/org/mfa-sensitive", `{"require_mfa_sensitive_calls":false}`)
			assert.Equal(t, http.StatusForbidden, rec.Code, "%s/%s darf die MFA-Pflicht nicht ändern", role, lic.Tier)
		}
	}
	gotAL, gotMFA = readBack()
	assert.Equal(t, allowlist, gotAL, "eine abgelehnte Anfrage darf nichts ändern")
	assert.True(t, gotMFA, "eine abgelehnte Anfrage darf nichts ändern")

	// ── AK 22: abgelaufene Pro-Lizenz behält die Einstellungen und kann sie ändern. ──
	expired := &license.License{Tier: "pro", Features: []string{"api_access"}, IssuedAt: past, ExpiresAt: &past, Expired: true}
	adminExpired := newServer("Admin", expired)
	rec = do(adminExpired, http.MethodPut, "/admin/org/mfa-sensitive", `{"require_mfa_sensitive_calls":false}`)
	require.Equal(t, http.StatusOK, rec.Code, "abgelaufene Lizenz: %s", rec.Body.String())
	rec = do(adminExpired, http.MethodPut, "/admin/org/ip-allowlist", `{"admin_ip_allowlist":""}`)
	require.Equal(t, http.StatusOK, rec.Code, "abgelaufene Lizenz: %s", rec.Body.String())
	gotAL, gotMFA = readBack()
	assert.Empty(t, gotAL)
	assert.False(t, gotMFA)

	// ── AK 23: API-Schlüssel bleiben Pro. ──
	rec = do(adminCE, http.MethodPost, "/api-keys", `{"name":"ci"}`)
	assert.Equal(t, http.StatusPaymentRequired, rec.Code, "API-Schlüssel ohne Lizenz: %s", rec.Body.String())
}
