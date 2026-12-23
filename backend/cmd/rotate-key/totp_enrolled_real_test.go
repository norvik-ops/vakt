//go:build integration

// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package main

import (
	"context"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/auth"
	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
	sharedmw "github.com/matharnica/vakt/internal/shared/middleware"
)

// Review round 4: rotate-key rewrites every TOTP secret and touches updated_at.
// That is not a new enrolment. The step-up for API keys compares the TOTP's
// enrolment with the key's issue time — with updated_at, every key would fail
// after a rotation (MFA_TOTP_NEWER_THAN_KEY). enrolled_at must stay untouched,
// and a key issued after the enrolment must still pass after the rotation.
func TestRotateTOTP_keepsEnrolmentSoAPIKeysStillPassStepUp(t *testing.T) {
	pool, cleanup := bootPostgresForRotate(t)
	defer cleanup()
	ctx := context.Background()

	masterA, masterB := randomKey(t), randomKey(t)
	totpA, err := sharedcrypto.DeriveServiceKey(masterA, purposeTOTP)
	require.NoError(t, err)
	totpB, err := sharedcrypto.DeriveServiceKey(masterB, purposeTOTP)
	require.NoError(t, err)

	var orgID, userID, keyID string
	require.NoError(t, pool.QueryRow(ctx,
		`INSERT INTO organizations (name, slug) VALUES ('rot', 'rot-totp') RETURNING id::text`).Scan(&orgID))
	require.NoError(t, pool.QueryRow(ctx,
		`INSERT INTO users (email, is_active, role) VALUES ('rot@example.com', TRUE, 'admin') RETURNING id::text`).Scan(&userID))
	_, err = pool.Exec(ctx, `INSERT INTO org_members (org_id, user_id, role_id)
		VALUES ($1::uuid, $2::uuid, (SELECT id FROM roles WHERE name = 'Admin'))`, orgID, userID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE organizations SET require_mfa_sensitive_calls = TRUE WHERE id = $1::uuid`, orgID)
	require.NoError(t, err)

	secret, _, err := auth.GenerateTOTPSecret("rot@example.com", "Vakt")
	require.NoError(t, err)
	ct, err := sharedcrypto.Encrypt(totpA, []byte(secret))
	require.NoError(t, err)
	enrolled := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	_, err = pool.Exec(ctx, `INSERT INTO totp_secrets (user_id, secret, enabled, enrolled_at, created_at, updated_at)
		VALUES ($1::uuid, $2, TRUE, $3, $3, $3)`, userID, hex.EncodeToString(ct), enrolled)
	require.NoError(t, err)
	// The key was issued after the enrolment, before the rotation.
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO api_keys (org_id, created_by, name, key_hash, key_prefix, scopes, created_at)
		VALUES ($1::uuid, $2::uuid, 'k', 'hash-rot', 'sk_rot', ARRAY['admin'], now() - interval '30 minutes')
		RETURNING id::text`, orgID, userID).Scan(&keyID))

	res, err := rotateTOTPSecrets(ctx, pool, masterA, masterB)
	require.NoError(t, err)
	require.Equal(t, 1, res.Rotated)

	var gotEnrolled, gotUpdated time.Time
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT enrolled_at, updated_at FROM totp_secrets WHERE user_id = $1::uuid`, userID).Scan(&gotEnrolled, &gotUpdated))
	assert.True(t, gotEnrolled.Equal(enrolled), "rotate-key hat enrolled_at verändert")
	assert.True(t, gotUpdated.After(enrolled), "Gegenprobe: rotate-key setzt updated_at")

	// The real step-up, with the context an authenticated API key carries.
	e := echo.New()
	g := e.Group("", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("org_id", orgID)
			c.Set("user_id", userID)
			c.Set("auth_method", "api_key")
			c.Set("api_key_id", keyID)
			c.Set("api_key_previous", false)
			return next(c)
		}
	}, sharedmw.RequireMFASensitive(pool, totpB, auth.ValidateTOTP))
	g.POST("/admin/probe", func(c echo.Context) error { return c.NoContent(http.StatusNoContent) })

	code, err := totp.GenerateCode(secret, time.Now())
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/admin/probe", nil)
	req.Header.Set("X-MFA-Token", code)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusNoContent, rec.Code, "Schlüssel nach rotate-key abgelehnt: %s", rec.Body.String())
}
