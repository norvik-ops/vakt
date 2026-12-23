// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package main

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAdminUsersInviteRemoved pins G-6e (story sso-lauffaehig, F6) against the
// REAL setupEcho() tree: the old POST /api/v1/admin/users/invite is gone
// (404 or 405), while the invitation route that replaced it is still mounted.
// An Admin token with CSRF credentials is used so that neither auth nor CSRF
// answers first — only the router decides.
func TestAdminUsersInviteRemoved(t *testing.T) {
	dbURL := os.Getenv("VAKT_DB_URL")
	secret := os.Getenv("VAKT_SECRET_KEY")
	if dbURL == "" || secret == "" || os.Getenv("VAKT_REDIS_URL") == "" {
		t.Skip("needs VAKT_DB_URL + VAKT_REDIS_URL + VAKT_SECRET_KEY (CI sets all three)")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	require.NoError(t, err, "connect")
	defer pool.Close()

	adminTok := seedUserWithRole(ctx, t, pool, secret, "Admin", "admin")
	e, _ := setupEcho(ctx, testConfig())

	rec := doRBACReq(e, http.MethodPost, "/api/v1/admin/users/invite", adminTok)
	assert.Contains(t, []int{http.StatusNotFound, http.StatusMethodNotAllowed}, rec.Code,
		"POST /admin/users/invite must be gone; body: %s", rec.Body.String())

	// Control: the replacement is routed (anything but 404/405 — an empty body
	// is a validation error, which proves the handler was reached).
	ctl := doRBACReq(e, http.MethodPost, "/api/v1/admin/invitations", adminTok)
	assert.NotContains(t, []int{http.StatusNotFound, http.StatusMethodNotAllowed}, ctl.Code,
		"POST /admin/invitations must stay routed; body: %s", ctl.Body.String())
}
