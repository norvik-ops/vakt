// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package dataexport

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/auth"
)

// TestExportHandler_RejectsNonAdminInHandler checks the handler's own role check,
// independent of the route mount (authz invariant 1: the handler authorises
// itself; middleware is convenience). The archive holds the full audit log and
// the personal data of the archived modules, so only Admin may pull it.
//
// db is nil on purpose: a non-Admin must be rejected before the handler touches
// the database. If the check were missing, the nil pool would panic instead of
// answering 403 — the test cannot pass by accident.
//
// The Admin path needs a real database and is covered against the real router
// in cmd/api/rbac_matrix_test.go (TestRBACMatrix_DataExportAdminOnly).
func TestExportHandler_RejectsNonAdminInHandler(t *testing.T) {
	cases := []struct {
		name  string
		roles []string
	}{
		{"Viewer", []string{"Viewer"}},
		{"SecurityAnalyst", []string{"SecurityAnalyst"}},
		{"AuditorReadOnly", []string{"AuditorReadOnly"}},
		{"InternalAuditor", []string{"InternalAuditor"}},
		{"no roles", nil},
	}
	h := ExportHandler(nil, "test")

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := echo.New()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/export", nil)
			rec := httptest.NewRecorder()
			c := e.NewContext(req, rec)
			c.Set("org_id", "00000000-0000-0000-0000-000000000001")
			c.Set("roles", tc.roles)

			require.NoError(t, h(c))
			assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())

			var body auth.InsufficientRoleResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, "AUTH_INSUFFICIENT_ROLE", body.Code)
			assert.Equal(t, []string{"Admin"}, body.RequiredRoles)
		})
	}
}
