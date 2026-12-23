package auth_test

import (
	"context"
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

// The Casdoor token error (former TestOIDCLogin_CasdoorTokenError) is covered
// with a real database in oidc_flow_test.go (G-19): it now writes login_history.

// mustKey is a test helper that generates a symmetric key from the shared test hex key.
func mustKey(t *testing.T) auth.SymmetricKey {
	t.Helper()
	key, err := auth.GenerateSymmetricKey(testHexKey)
	require.NoError(t, err)
	return key
}
