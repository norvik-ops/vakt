// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/config"
)

// GET /auth/saml/metadata serves only the direct SP (2026-12-23). It used to
// fall back to Casdoor's metadata for the removed Casdoor SAML proxy — also
// when the config could not be read (R1-KW-224), so an admin copying the SP
// metadata into the IdP at that moment got the wrong ones.

func serveMetadata(t *testing.T, h *Handler, orgID string) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	rec := httptest.NewRecorder()
	c := e.NewContext(httptest.NewRequest(http.MethodGet, "/api/v1/auth/saml/metadata", nil), rec)
	if orgID != "" {
		c.Set("org_id", orgID)
	}
	require.NoError(t, h.SAMLDirectMetadata(c))
	return rec
}

func requireMetadataCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	require.Equal(t, status, rec.Code, rec.Body.String())
	assert.NotContains(t, rec.Header().Get("Content-Type"), "xml", "an error is not metadata")
	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, code, body["code"])
}

// An un-setup instance (no organisation) has no SP: 404, and Casdoor is not
// asked even when CASDOOR_URL is set.
func TestSAMLMetadata_noOrganisationIsNotConfigured(t *testing.T) {
	casdoor := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("Casdoor must not be asked for SAML metadata")
	}))
	defer casdoor.Close()

	h := NewHandler(nil, &config.Config{CasdoorURL: casdoor.URL, CasdoorClientID: "vakt", SecretKey: samlFlowMasterKey})
	requireMetadataCode(t, serveMetadata(t, h, ""), http.StatusNotFound, "AUTH_SAML_NOT_CONFIGURED")
}

// R1-KW-224: a failed read of org_saml_configs is 503, not someone else's
// metadata. A closed pool fails every query the way a database outage does.
func TestSAMLMetadata_readErrorIsUnavailable(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://vakt@127.0.0.1:1/vakt")
	require.NoError(t, err)
	pool.Close()

	h := NewHandler(nil, &config.Config{SecretKey: samlFlowMasterKey}).WithDB(pool)
	requireMetadataCode(t, serveMetadata(t, h, "00000000-0000-0000-0000-000000000001"),
		http.StatusServiceUnavailable, "AUTH_SAML_UNAVAILABLE")
}

// Review PR #369: a failed lookup of the instance organisation itself (not a
// missing one) is 503 too, not "not configured". No org_id in the context, so
// the handler really resolves the organisation against the closed pool.
func TestSAMLMetadata_orgLookupErrorIsUnavailable(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://vakt@127.0.0.1:1/vakt")
	require.NoError(t, err)
	pool.Close()

	h := NewHandler(NewService(pool, nil, mustInternalKey(t)), &config.Config{SecretKey: samlFlowMasterKey})
	requireMetadataCode(t, serveMetadata(t, h, ""), http.StatusServiceUnavailable, "AUTH_SAML_UNAVAILABLE")
}

// A disabled config and a missing row are "not configured", on the real route
// with a Pro licence and a real database.
func TestSAMLMetadata_disabledOrMissingConfigIsNotConfigured(t *testing.T) {
	env := newOIDCEnv(t, func(c *config.Config) { c.SecretKey = samlFlowMasterKey })
	requireMetadataCode(t, env.do(http.MethodGet, "/api/v1/auth/saml/metadata"), http.StatusNotFound, "AUTH_SAML_NOT_CONFIGURED")

	idp := newTestSAMLIdP(t, "https://idp.example.test/metadata")
	seedFlowSAMLConfig(t, env, idp.metadataXML(t), false, false)
	requireMetadataCode(t, env.do(http.MethodGet, "/api/v1/auth/saml/metadata"), http.StatusNotFound, "AUTH_SAML_NOT_CONFIGURED")
}
