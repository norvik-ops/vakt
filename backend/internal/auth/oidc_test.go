package auth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/auth"
	"github.com/matharnica/vakt/internal/config"
)

// TestOIDCLogin_CasdoorNotConfigured checks that the sentinel error is returned
// when CasdoorURL is empty — no network calls should happen.
func TestOIDCLogin_CasdoorNotConfigured(t *testing.T) {
	svc := auth.NewService(nil, nil, mustKey(t))
	cfg := &config.Config{CasdoorURL: ""}

	_, err := svc.OIDCLoginForTest(context.Background(), cfg, "code", "")
	require.Error(t, err)
	assert.ErrorIs(t, err, auth.ErrCasdoorNotConfigured)
}

// TestSAMLLogin_CasdoorNotConfigured verifies the same guard for SAML.
func TestSAMLLogin_CasdoorNotConfigured(t *testing.T) {
	svc := auth.NewService(nil, nil, mustKey(t))
	cfg := &config.Config{CasdoorURL: ""}

	_, err := svc.SAMLLogin(context.Background(), cfg, "base64response", "relayState", "")
	require.Error(t, err)
	assert.ErrorIs(t, err, auth.ErrCasdoorNotConfigured)
}

// The Casdoor token error (former TestOIDCLogin_CasdoorTokenError) is covered
// with a real database in oidc_flow_test.go (G-19): it now writes login_history.

// TestSAMLLogin_CasdoorError checks that a Casdoor SAML endpoint error propagates.
func TestSAMLLogin_CasdoorError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/saml/login", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error": "invalid_saml_response",
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	svc := auth.NewService(nil, nil, mustKey(t))
	cfg := &config.Config{
		CasdoorURL:  srv.URL,
		FrontendURL: "http://localhost:5173",
	}

	_, err := svc.SAMLLogin(context.Background(), cfg, "badresponse", "relay", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid_saml_response")
}

// mustKey is a test helper that generates a symmetric key from the shared test hex key.
func mustKey(t *testing.T) auth.SymmetricKey {
	t.Helper()
	key, err := auth.GenerateSymmetricKey(testHexKey)
	require.NoError(t, err)
	return key
}
