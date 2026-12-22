// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package features

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/matharnica/vakt/internal/license"
)

// Story sso-lauffaehig G-2, G-15, G-21: the SSO browser routes answer a missing
// or expired licence with a redirect, never with 402 JSON. Unlike Require, an
// expired key gets no read-only carve-out on GET: a login issues a session.
func TestRequireOrRedirect(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	cases := []struct {
		name     string
		lic      *license.License
		method   string
		wantNext bool
	}{
		{"keine Lizenz", nil, http.MethodGet, false},
		{"Community", &license.License{Tier: "community"}, http.MethodGet, false},
		{"Pro ohne SSO im Schlüssel", &license.License{Tier: "pro", Features: []string{FeatureAPI}}, http.MethodGet, false},
		{"Pro mit SSO, GET", &license.License{Tier: "pro", Features: []string{FeatureSSO}}, http.MethodGet, true},
		{"Pro mit SSO, POST", &license.License{Tier: "pro", Features: []string{FeatureSSO}}, http.MethodPost, true},
		{"Pro abgelaufen, GET", &license.License{Tier: "pro", Features: []string{FeatureSSO}, ExpiresAt: &past, Expired: true}, http.MethodGet, false},
		{"Pro abgelaufen, POST", &license.License{Tier: "pro", Features: []string{FeatureSSO}, ExpiresAt: &past, Expired: true}, http.MethodPost, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := echo.New()
			rec := httptest.NewRecorder()
			c := e.NewContext(httptest.NewRequest(tc.method, "/api/v1/auth/oidc/initiate", nil), rec)
			if tc.lic != nil {
				c.Set("license", tc.lic)
			}
			ran := false
			h := RequireOrRedirect(FeatureSSO, "/login?error=sso_unavailable")(func(c echo.Context) error {
				ran = true
				return c.NoContent(http.StatusNoContent)
			})
			if err := h(c); err != nil {
				t.Fatalf("handler error: %v", err)
			}
			if ran != tc.wantNext {
				t.Fatalf("handler ran = %v, want %v", ran, tc.wantNext)
			}
			if !tc.wantNext {
				if rec.Code != http.StatusFound || rec.Header().Get(echo.HeaderLocation) != "/login?error=sso_unavailable" {
					t.Fatalf("got %d %q, want 302 /login?error=sso_unavailable", rec.Code, rec.Header().Get(echo.HeaderLocation))
				}
				if rec.Body.Len() != 0 && rec.Header().Get(echo.HeaderContentType) == echo.MIMEApplicationJSON {
					t.Fatalf("redirect carries a JSON body: %s", rec.Body.String())
				}
			}
		})
	}
}
