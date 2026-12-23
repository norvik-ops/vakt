// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/config"
	"github.com/matharnica/vakt/internal/license"
)

// G-3 (story sso-lauffaehig): /health.sso_enabled is oidc || saml from the
// same resolver as GET /auth/sso/methods — licence-aware, demo-aware. Before,
// it was true whenever CASDOOR_URL was set, so a Community instance showed a
// login button that ended in 402.
func TestHealth_ssoEnabledFollowsSSOMethods(t *testing.T) {
	casdoor := func(c *config.Config) {
		c.CasdoorURL, c.CasdoorClientID, c.CasdoorClientSecret = "https://auth.example.test", "id", "secret"
	}
	past := time.Now().Add(-time.Hour)
	pro := &license.License{Tier: "pro", Features: []string{license.FeatureSSO}}
	cases := []struct {
		name string
		lic  *license.License
		cfg  func(*config.Config)
		want bool
	}{
		{"Pro mit SSO, Casdoor vollständig", pro, casdoor, true},
		{"Community, Casdoor vollständig", &license.License{Tier: "community"}, casdoor, false},
		{"keine Lizenz am Context", nil, casdoor, false},
		{"Lizenz abgelaufen", &license.License{Tier: "pro", Features: []string{license.FeatureSSO}, ExpiresAt: &past, Expired: true}, casdoor, false},
		{"Demo-Modus", pro, func(c *config.Config) { casdoor(c); c.DemoSeed = true }, false},
		{"Casdoor unvollständig", pro, func(c *config.Config) { c.CasdoorURL = "https://auth.example.test" }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Version: "1.2.3"}
			tc.cfg(cfg)
			e := echo.New()
			c := e.NewContext(httptest.NewRequest(http.MethodGet, "/health", nil), httptest.NewRecorder())
			rec := c.Response().Writer.(*httptest.ResponseRecorder)
			if tc.lic != nil {
				c.Set("license", tc.lic)
			}
			require.NoError(t, healthHandler(c, cfg, nil, nil, nil))
			var body struct {
				SSOEnabled bool `json:"sso_enabled"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, tc.want, body.SSOEnabled)
		})
	}
}

// A-10: a partial CASDOOR_* set logs one warning naming the missing variables
// and never a value.
func TestWarnIncompleteCasdoorEnv(t *testing.T) {
	var buf bytes.Buffer
	l := zerolog.New(&buf)

	warnIncompleteCasdoorEnv(l, &config.Config{})
	assert.Empty(t, buf.String(), "ohne CASDOOR_* keine Warnung")

	warnIncompleteCasdoorEnv(l, &config.Config{CasdoorURL: "https://auth.example.test", CasdoorClientID: "id", CasdoorClientSecret: "s"})
	assert.Empty(t, buf.String(), "vollständig: keine Warnung")

	warnIncompleteCasdoorEnv(l, &config.Config{CasdoorURL: "https://auth.example.test", CasdoorClientSecret: "very-secret-value"})
	out := buf.String()
	assert.Contains(t, out, `"level":"warn"`)
	assert.Contains(t, out, "CASDOOR_CLIENT_ID")
	assert.NotContains(t, out, "very-secret-value")
	assert.NotContains(t, out, "auth.example.test")
}
