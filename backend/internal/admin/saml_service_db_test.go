// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package admin

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/auth"
)

// These tests run against a migrated Postgres (VAKT_DB_URL) and are skipped
// without one. They prove the bug from the SSO live test 2026-12-21: the admin
// path stored the SP private key in plaintext and the login path could not
// open it.

func samlTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dbURL := os.Getenv("VAKT_DB_URL")
	if dbURL == "" {
		t.Skip("VAKT_DB_URL not set — SAML key storage tests need a migrated Postgres")
	}
	pool, err := pgxpool.New(context.Background(), dbURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func samlTestOrg(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	slug := fmt.Sprintf("saml-key-%d-%d", os.Getpid(), time.Now().UnixNano())
	var orgID string
	require.NoError(t, pool.QueryRow(context.Background(),
		`INSERT INTO organizations (name, slug) VALUES ($1, $1) RETURNING id::text`, slug,
	).Scan(&orgID))
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM org_saml_configs WHERE org_id = $1::uuid`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM organizations WHERE id = $1::uuid`, orgID)
	})
	return orgID
}

func samlTestMaster(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, 32)
	_, err := rand.Read(k)
	require.NoError(t, err)
	return k
}

func storedSAMLKey(t *testing.T, pool *pgxpool.Pool, orgID string) []byte {
	t.Helper()
	var b []byte
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT key_pem FROM org_saml_configs WHERE org_id = $1::uuid`, orgID).Scan(&b))
	return b
}

// assertKeyMatchesCert proves the decrypted key belongs to the stored cert —
// i.e. the login path can actually sign with it.
func assertKeyMatchesCert(t *testing.T, cfg *auth.OrgSAMLConfig) {
	t.Helper()
	_, err := tls.X509KeyPair([]byte(cfg.CertPEM), []byte(cfg.KeyPEM))
	require.NoError(t, err, "decrypted key must match the stored cert")
}

func TestSAMLConfig_adminSaveThenLoginLoad_roundTrip(t *testing.T) {
	pool := samlTestPool(t)
	orgID := samlTestOrg(t, pool)
	master := samlTestMaster(t)
	svc := NewService(pool, "vaktcomply").WithMasterKey(master)
	ctx := context.Background()

	require.NoError(t, svc.UpsertOrgSAMLConfig(ctx, orgID, "https://sp.example.test/meta",
		"https://sp.example.test/acs", "<md/>", true, true))

	stored := storedSAMLKey(t, pool, orgID)
	require.NotEmpty(t, stored)
	assert.False(t, bytes.Contains(stored, []byte("PRIVATE KEY")), "key_pem must not be plaintext in the DB")

	cfg, err := auth.LoadOrgSAMLConfig(ctx, pool, orgID, master)
	require.NoError(t, err)
	require.NotNil(t, cfg)
	assertKeyMatchesCert(t, cfg)

	// A second save keeps the same keypair (the IdP trusts this cert).
	require.NoError(t, svc.UpsertOrgSAMLConfig(ctx, orgID, "https://sp.example.test/meta",
		"https://sp.example.test/acs", "<md/>", true, false))
	cfg2, err := auth.LoadOrgSAMLConfig(ctx, pool, orgID, master)
	require.NoError(t, err)
	assert.Equal(t, cfg.KeyPEM, cfg2.KeyPEM)
	assert.Equal(t, cfg.CertPEM, cfg2.CertPEM)
}

func TestSAMLConfig_regenerateStoresSealedKey(t *testing.T) {
	pool := samlTestPool(t)
	orgID := samlTestOrg(t, pool)
	master := samlTestMaster(t)
	svc := NewService(pool, "vaktcomply").WithMasterKey(master)
	ctx := context.Background()

	require.NoError(t, svc.UpsertOrgSAMLConfig(ctx, orgID, "https://sp.example.test/meta",
		"https://sp.example.test/acs", "<md/>", true, true))
	certPEM, err := svc.RegenerateSAMLCert(ctx, orgID)
	require.NoError(t, err)
	assert.NotContains(t, certPEM, "PRIVATE KEY", "only the public cert is returned")

	assert.False(t, bytes.Contains(storedSAMLKey(t, pool, orgID), []byte("PRIVATE KEY")))
	cfg, err := auth.LoadOrgSAMLConfig(ctx, pool, orgID, master)
	require.NoError(t, err)
	assert.Equal(t, certPEM, cfg.CertPEM)
	assertKeyMatchesCert(t, cfg)
}

// seedLegacyPlaintextRow writes a row the way the admin path did before the fix.
func seedLegacyPlaintextRow(t *testing.T, pool *pgxpool.Pool, orgID string) (certPEM, keyPEM string) {
	t.Helper()
	certPEM, keyPEM, err := generateSAMLCertForRepo(orgID)
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO org_saml_configs (org_id, entity_id, acs_url, idp_metadata, cert_pem, key_pem, enabled, jit_provisioning)
		VALUES ($1::uuid, 'https://sp.example.test/meta', 'https://sp.example.test/acs', '<md/>', $2, $3, TRUE, TRUE)`,
		orgID, certPEM, []byte(keyPEM))
	require.NoError(t, err)
	return certPEM, keyPEM
}

func TestSAMLConfig_legacyPlaintextIsSealedOnLoginLoad(t *testing.T) {
	pool := samlTestPool(t)
	orgID := samlTestOrg(t, pool)
	master := samlTestMaster(t)
	_, keyPEM := seedLegacyPlaintextRow(t, pool, orgID)

	cfg, err := auth.LoadOrgSAMLConfig(context.Background(), pool, orgID, master)
	require.NoError(t, err)
	assert.Equal(t, keyPEM, cfg.KeyPEM)
	assertKeyMatchesCert(t, cfg)

	stored := storedSAMLKey(t, pool, orgID)
	assert.False(t, bytes.Contains(stored, []byte("PRIVATE KEY")), "plaintext row must be re-sealed on first read")
	got, legacy, err := auth.OpenSAMLKey(master, stored)
	require.NoError(t, err)
	assert.False(t, legacy)
	assert.Equal(t, keyPEM, got)
}

func TestSAMLConfig_legacyPlaintextIsSealedOnAdminSave(t *testing.T) {
	pool := samlTestPool(t)
	orgID := samlTestOrg(t, pool)
	master := samlTestMaster(t)
	certPEM, keyPEM := seedLegacyPlaintextRow(t, pool, orgID)
	svc := NewService(pool, "vaktcomply").WithMasterKey(master)

	require.NoError(t, svc.UpsertOrgSAMLConfig(context.Background(), orgID, "https://sp.example.test/meta",
		"https://sp.example.test/acs", "<md/>", true, true))

	stored := storedSAMLKey(t, pool, orgID)
	assert.False(t, bytes.Contains(stored, []byte("PRIVATE KEY")))
	got, legacy, err := auth.OpenSAMLKey(master, stored)
	require.NoError(t, err)
	assert.False(t, legacy)
	assert.Equal(t, keyPEM, got, "the existing keypair is kept, only sealed")

	cfg, err := auth.LoadOrgSAMLConfig(context.Background(), pool, orgID, master)
	require.NoError(t, err)
	assert.Equal(t, certPEM, cfg.CertPEM)
}

func TestSAMLConfig_wrongMasterKeyFailsClosed(t *testing.T) {
	pool := samlTestPool(t)
	orgID := samlTestOrg(t, pool)
	svc := NewService(pool, "vaktcomply").WithMasterKey(samlTestMaster(t))
	ctx := context.Background()
	require.NoError(t, svc.UpsertOrgSAMLConfig(ctx, orgID, "https://sp.example.test/meta",
		"https://sp.example.test/acs", "<md/>", true, true))

	cfg, err := auth.LoadOrgSAMLConfig(ctx, pool, orgID, samlTestMaster(t))
	require.Error(t, err)
	assert.Nil(t, cfg)

	// The admin save with a wrong key must not silently replace the keypair.
	other := NewService(pool, "vaktcomply").WithMasterKey(samlTestMaster(t))
	require.Error(t, other.UpsertOrgSAMLConfig(ctx, orgID, "https://sp.example.test/meta",
		"https://sp.example.test/acs", "<md/>", true, true))
}

func TestSAMLConfig_noMasterKeyWritesNothing(t *testing.T) {
	svc := NewService(nil, "vaktcomply")
	err := svc.UpsertOrgSAMLConfig(context.Background(), "00000000-0000-0000-0000-000000000000",
		"https://sp.example.test/meta", "https://sp.example.test/acs", "<md/>", true, true)
	require.ErrorIs(t, err, auth.ErrSAMLKeyNoMasterKey)
	_, err = svc.RegenerateSAMLCert(context.Background(), "00000000-0000-0000-0000-000000000000")
	require.ErrorIs(t, err, auth.ErrSAMLKeyNoMasterKey)
}
