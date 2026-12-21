// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package audit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/auth"
)

// serveAuditLog mounts RegisterRoutes on a bare group (no RequireRole) and
// serves one request. The bare mount is deliberate: it exercises the handler's
// own checks, which must hold even without the route middleware (authz
// invariant 1). db is nil — every case here must be answered before the
// handler touches the database, otherwise the nil pool panics and the test
// fails loudly instead of passing by accident.
func serveAuditLog(t *testing.T, roles []string, query string) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	g := e.Group("/audit-log", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("org_id", "00000000-0000-0000-0000-000000000001")
			c.Set("roles", roles)
			return next(c)
		}
	})
	RegisterRoutes(g, nil)
	req := httptest.NewRequest(http.MethodGet, "/audit-log"+query, nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

// Decision of the owner (2026-12-21): only Admin, AuditorReadOnly and
// InternalAuditor read the audit log. The real-router matrix lives in
// cmd/api/rbac_matrix_test.go (TestRBACMatrix_AuditLogReadRoles).
func TestAuditLog_HandlerRejectsRolesOutsideReadRoles(t *testing.T) {
	for _, roles := range [][]string{{"Viewer"}, {"SecurityAnalyst"}, nil} {
		rec := serveAuditLog(t, roles, "")
		require.Equal(t, http.StatusForbidden, rec.Code, "roles %v, body: %s", roles, rec.Body.String())

		var body auth.InsufficientRoleResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		assert.Equal(t, "AUTH_INSUFFICIENT_ROLE", body.Code)
		assert.Equal(t, ReadRoles, body.RequiredRoles)
	}
}

// An unbounded offset lets a caller make PostgreSQL walk and discard an
// arbitrary number of rows per request. The cap sits above what the frontend's
// complete CSV export ever asks for (50,000 items in pages of 500).
func TestAuditLog_OffsetAboveCapIsRejected(t *testing.T) {
	rec := serveAuditLog(t, []string{"Admin"}, "?offset="+strconv.Itoa(MaxListOffset+1))
	require.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "AUDIT_LOG_OFFSET_TOO_LARGE")
}

func TestAuditLog_ParseListFilters_CapsLimit(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/audit-log?limit=100000&offset="+strconv.Itoa(MaxListOffset), nil)
	c := e.NewContext(req, httptest.NewRecorder())

	f, ok := parseListFilters(c)
	require.True(t, ok, "offset exactly at the cap is allowed")
	assert.Equal(t, MaxListLimit, f.Limit)
	assert.Equal(t, MaxListOffset, f.Offset)
}
