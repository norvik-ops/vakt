// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCasdoorSAMLProxyRemoved pins the removal of the Casdoor SAML proxy
// (2026-12-23, story sso-lauffaehig) against the REAL setupEcho() tree: no
// route POST /api/v1/auth/saml/callback is registered, and a request there
// answers 404 or 405. Casdoor v4.38.0 has no POST /api/saml/login, so the
// proxy could never log anyone in; direct SAML replaces it.
//
// Control: the direct-SAML ACS stays routed (anything but 404/405 — without a
// licence it answers the 302 of the redirect gate).
func TestCasdoorSAMLProxyRemoved(t *testing.T) {
	if os.Getenv("VAKT_DB_URL") == "" || os.Getenv("VAKT_SECRET_KEY") == "" || os.Getenv("VAKT_REDIS_URL") == "" {
		t.Skip("needs VAKT_DB_URL + VAKT_REDIS_URL + VAKT_SECRET_KEY (CI sets all three)")
	}
	e, _ := setupEcho(context.Background(), testConfig())

	var acsSeen bool
	for _, r := range e.Routes() {
		if strings.EqualFold(r.Path, "/api/v1/auth/saml/callback") {
			t.Errorf("route %s %s is still registered", r.Method, r.Path)
		}
		if r.Method == http.MethodPost && r.Path == "/api/v1/auth/saml/acs" {
			acsSeen = true
		}
	}
	require.True(t, acsSeen, "POST /auth/saml/acs is missing — the control would be empty")

	serve := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"saml_response":"x"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}

	rec := serve("/api/v1/auth/saml/callback")
	assert.Contains(t, []int{http.StatusNotFound, http.StatusMethodNotAllowed}, rec.Code,
		"POST /auth/saml/callback must be gone; body: %s", rec.Body.String())

	ctl := serve("/api/v1/auth/saml/acs")
	assert.NotContains(t, []int{http.StatusNotFound, http.StatusMethodNotAllowed}, ctl.Code,
		"POST /auth/saml/acs must stay routed; body: %s", ctl.Body.String())
}
