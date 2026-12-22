// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"

	"github.com/matharnica/vakt/internal/auth"
	"github.com/matharnica/vakt/internal/config"
)

// R1-07-B07-3 (the entry accepted a provider the callback could not complete)
// is gone with the provider itself: the OIDC flow no longer has one
// (story sso-lauffaehig A-2). That a provider parameter is ignored and still
// leads to the identity provider is pinned in oidc_flow_test.go
// (TestOIDCFlow_initiateRedirectsAndBindsState).

// R1-F3W2A-02 — the admin password-reset route mounted itself WITHOUT the
// step-up when the middleware could not be built, and only logged a warning.
//
// It mints a credential for another member of the org; ESK-5 named it the
// weakest-protected admin action. A guard whose absence is merely logged is not
// a guard.
func TestRegisterAdminRoutes_refusesWhenStepUpCannotBeBuilt(t *testing.T) {
	// No secret key -> buildMFASensitive cannot derive the TOTP key -> nil.
	h := auth.NewHandler(auth.NewService(nil, nil, mustKey(t)), &config.Config{})

	e := echo.New()
	g := e.Group("/api/v1", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("roles", []string{"Admin"})
			return next(c)
		}
	})
	auth.RegisterAdminRoutes(g, h)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/users/victim@example.com/password-reset-token", nil)
	e.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusServiceUnavailable, rec.Code,
		"the password-reset-token route answered without its step-up guard: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "MFA_STEPUP_UNAVAILABLE")
}
