// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package demo

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// guardTree builds a tiny Echo tree with the guard in front, registering the
// given "METHOD /path" routes with a handler that answers 200.
func guardTree(demoMode bool, routes ...string) *echo.Echo {
	e := echo.New()
	e.Use(Guard(demoMode))
	ok := func(c echo.Context) error { return c.String(http.StatusOK, "handler reached") }
	for _, r := range routes {
		method, path, _ := strings.Cut(r, " ")
		e.Add(method, path, ok)
	}
	return e
}

func serve(e *echo.Echo, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

// The routes the public demo must refuse because they reach outside the demo
// org: outgoing connections (SSRF), e-mail, credentials, instance settings.
// Each was reachable for an anonymous demo admin before the allowlist.
var mustStayClosed = []string{
	"PUT /api/v1/admin/org/ai-settings",
	"PUT /api/v1/admin/org/smtp",
	"PUT /api/v1/admin/org/backup-dest",
	"PUT /api/v1/admin/org/ip-allowlist",
	"PUT /api/v1/admin/org/saml-config",
	"POST /api/v1/admin/users/invite",
	"POST /api/v1/admin/notifications/channels",
	"PUT /api/v1/integrations/cloud/aws/config",
	"POST /api/v1/integrations/github",
	"POST /api/v1/webhooks",
	"POST /api/v1/webhooks/:id/test",
	"POST /api/v1/api-keys",
	"POST /api/v1/admin/scim/tokens",
	"POST /api/v1/auditor/invites",
	"POST /api/v1/license/activate",
	"POST /api/v1/setup",
	"PUT /api/v1/system/update",
	"POST /api/v1/reports/scheduled",
	"POST /api/v1/vaktcomply/ccm/checks",
	"POST /api/v1/vaktcomply/controls/:id/collect",
	"POST /api/v1/vaktcomply/policies/:id/acceptance-campaigns",
	"POST /api/v1/vaktcomply/suppliers/:id/assessments",
	"POST /api/v1/auth/register",
	"POST /api/v1/auth/password-reset/request",
}

func TestGuard_DemoModeRefusesSensitiveWrites(t *testing.T) {
	e := guardTree(true, mustStayClosed...)
	for _, r := range mustStayClosed {
		method, path, _ := strings.Cut(r, " ")
		rec := serve(e, method, strings.ReplaceAll(path, ":id", "00000000-0000-0000-0000-000000000000"))
		assert.Equal(t, http.StatusForbidden, rec.Code, "%s must be refused in demo mode", r)
		assert.Contains(t, rec.Body.String(), "DEMO_RESTRICTED", r)
	}
}

func TestGuard_DemoModeLetsAllowedWritesAndReadsThrough(t *testing.T) {
	e := guardTree(true,
		"POST /api/v1/vaktcomply/risks",
		"POST /api/v1/auth/login",
		"GET /api/v1/admin/org/ai-settings",
	)
	assert.Equal(t, http.StatusOK, serve(e, http.MethodPost, "/api/v1/vaktcomply/risks").Code)
	assert.Equal(t, http.StatusOK, serve(e, http.MethodPost, "/api/v1/auth/login").Code)
	assert.Equal(t, http.StatusOK, serve(e, http.MethodGet, "/api/v1/admin/org/ai-settings").Code,
		"reads are never restricted")
}

// A write route nobody put on the list is closed — that is the point of an
// allowlist: a new route cannot open the demo by accident.
func TestGuard_DemoModeRefusesUnlistedNewRoute(t *testing.T) {
	e := guardTree(true, "POST /api/v1/some/new/route")
	rec := serve(e, http.MethodPost, "/api/v1/some/new/route")
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

// Without VAKT_DEMO nothing changes: every write reaches its handler.
func TestGuard_OffPassesEveryWrite(t *testing.T) {
	e := guardTree(false, mustStayClosed...)
	for _, r := range mustStayClosed {
		method, path, _ := strings.Cut(r, " ")
		rec := serve(e, method, strings.ReplaceAll(path, ":id", "00000000-0000-0000-0000-000000000000"))
		assert.Equal(t, http.StatusOK, rec.Code, "%s must not be touched outside demo mode", r)
	}
}

func TestAllowedWrites_ExcludeSensitiveRoutes(t *testing.T) {
	for _, r := range mustStayClosed {
		_, listed := AllowedWrites[r]
		assert.False(t, listed, "%s must not be on the demo allowlist", r)
	}
	// Whole areas that must never appear, whatever route is added there later.
	closedAreas := []string{
		"/api/v1/admin/", "/api/v1/integrations/", "/api/v1/webhooks", "/api/v1/alerting/",
		"/api/v1/api-keys", "/api/v1/scim/", "/api/v1/auditor/", "/api/v1/license/",
		"/api/v1/setup", "/api/v1/system/", "/api/v1/settings/", "/api/v1/trust-center/",
		"/api/v1/reports/scheduled", "/api/v1/vaktcomply/ccm/", "/api/v1/auth/2fa/",
	}
	for key := range AllowedWrites {
		method, path, found := strings.Cut(key, " ")
		require.True(t, found, "malformed allowlist key %q", key)
		assert.NotContains(t, []string{"GET", "HEAD", "OPTIONS"}, method, "%q: reads need no entry", key)
		assert.True(t, strings.HasPrefix(path, "/api/v1/"), "%q must be an /api/v1 route template", key)
		for _, area := range closedAreas {
			assert.False(t, strings.HasPrefix(path, area), "%q lies in closed area %s", key, area)
		}
	}
}
