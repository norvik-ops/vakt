//go:build integration

// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package main

import (
	"context"
	"github.com/matharnica/vakt/internal/shared/tclocal"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
	shareddb "github.com/matharnica/vakt/internal/shared/db"
)

// Real-Postgres proof for R1-SA21-D3: `make rotate-key` silently skipped every
// Vault secret.
//
// The secret here was written by the PRODUCTION path (vaktvault.Service.SetSecret)
// until the Vault module was archived (2026-10-18). It is now written by
// putVaultSecret below in exactly that format (enc:v2:, AAD orgID:secretID,
// pinned by vault_format_test.go), because the rows stay in the database and
// rotation must keep them readable for a restored module.
// not by a hand-rolled Encrypt call — that is the whole point. The pre-existing
// integration test seeded so_secrets with plain crypto.Encrypt, i.e. the legacy
// format, and therefore exercised the one code path that still worked while the
// context-bound format every real secret uses was skipped.
//
// Both directions are asserted. "Readable with the new key" alone would also
// pass if the tool had done nothing at all, because before rotation the value is
// readable with the old key and the old key is what the test seeded with.

func TestVaultRotation_BoundSecret_RotatesAndOldKeyStopsWorking(t *testing.T) {
	pool, cleanup := bootPostgresForRotate(t)
	defer cleanup()
	ctx := context.Background()

	oldMaster := mustKey(t, "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20")
	newMaster := mustKey(t, "21222324252627282930313233343536373839404142434445464748494a4b4c")

	orgID, userID, projectID, envID := seedVaultFixture(t, pool)

	// Write through production code so the stored format is whatever the app
	// really writes today.
	oldVaultKey, err := sharedcrypto.DeriveServiceKey(oldMaster, purposeVault)
	require.NoError(t, err)
	const plaintext = "the very secret password"
	secID := putVaultSecret(t, pool, orgID, envID, userID, projectID, oldVaultKey, "API_KEY", plaintext)

	// Guard against a vacuous test: if the product ever stopped writing the
	// context-bound format, everything below would silently degrade into the
	// legacy path — which already worked and would prove nothing.
	stored := readSecretCT(t, pool, secID)
	require.True(t, strings.HasPrefix(string(stored), "enc:v2:"),
		"fixture must be context-bound (ADR-0059), otherwise this test does not cover the defect")

	// ── rotate ──
	res, err := rotateVaultSecretsExec(ctx, pool, oldMaster, newMaster)
	require.NoError(t, err)
	assert.Equal(t, 1, res.Examined, "the denominator must include the secret")
	assert.Equal(t, 1, res.Rotated,
		"the context-bound secret must be rotated — counting it as skipped IS the defect")
	assert.Zero(t, res.Unreadable)
	assert.True(t, res.balanced())

	// ── forwards: the new key opens it ──
	rotated := readSecretCT(t, pool, secID)
	newVaultKey, err := sharedcrypto.DeriveServiceKey(newMaster, purposeVault)
	require.NoError(t, err)
	newProjectKey, err := sharedcrypto.DeriveProjectKey(newVaultKey, projectID)
	require.NoError(t, err)
	aad := vaultvaultAAD(orgID, secID)

	got, err := sharedcrypto.DecryptWithAAD(newProjectKey, rotated, aad)
	require.NoError(t, err, "rotated secret must open under the NEW key")
	assert.Equal(t, plaintext, string(got))

	// ── backwards: the old key must NOT open it ──
	// Without this half the test would pass even if rotate-key did nothing.
	oldProjectKey, err := sharedcrypto.DeriveProjectKey(oldVaultKey, projectID)
	require.NoError(t, err)
	_, err = sharedcrypto.DecryptWithAAD(oldProjectKey, rotated, aad)
	assert.Error(t, err, "OLD key must no longer open the rotated secret — this is the security promise of rotation")
	_, err = sharedcrypto.Decrypt(oldProjectKey, rotated)
	assert.Error(t, err, "OLD key must not open it via the legacy path either")

	// ── and a reader with the new key can still read it ──
	fetched, err := getVaultSecret(t, pool, orgID, secID, projectID, newVaultKey)
	require.NoError(t, err, "the secret must be readable after rotation")
	assert.Equal(t, plaintext, fetched)

	// ── and a reader with the OLD key can no longer read it ──
	_, err = getVaultSecret(t, pool, orgID, secID, projectID, oldVaultKey)
	assert.Error(t, err, "an instance still holding the old key must lose access")

	_ = userID
}

// TestVaultRotation_LegacySecretStillRotates is the baseline abnahme: the
// format that worked before this change must keep working. It also pins the
// deliberate upgrade to enc:v2: (ADR-0059 lazy upgrade on write).
func TestVaultRotation_LegacySecretStillRotates(t *testing.T) {
	pool, cleanup := bootPostgresForRotate(t)
	defer cleanup()
	ctx := context.Background()

	oldMaster := mustKey(t, "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20")
	newMaster := mustKey(t, "21222324252627282930313233343536373839404142434445464748494a4b4c")
	orgID, userID, projectID, envID := seedVaultFixture(t, pool)

	oldVaultKey, _ := sharedcrypto.DeriveServiceKey(oldMaster, purposeVault)
	oldProjectKey, _ := sharedcrypto.DeriveProjectKey(oldVaultKey, projectID)

	// Legacy, marker-less — the shape demoseed writes and pre-S90 rows carry.
	const plaintext = "legacy value"
	legacyCT, err := sharedcrypto.Encrypt(oldProjectKey, []byte(plaintext))
	require.NoError(t, err)
	var secretID string
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO so_secrets (environment_id, org_id, key, encrypted_value, created_by)
		VALUES ($1::uuid, $2::uuid, 'LEGACY_KEY', $3, $4::uuid)
		RETURNING id::text`, envID, orgID, legacyCT, userID).Scan(&secretID))

	res, err := rotateVaultSecretsExec(ctx, pool, oldMaster, newMaster)
	require.NoError(t, err)
	assert.Equal(t, 1, res.Rotated, "legacy rows must still rotate — no regression on the old path")

	rotated := readSecretCT(t, pool, secretID)
	assert.True(t, strings.HasPrefix(string(rotated), "enc:v2:"),
		"rotation rewrites the row, which is ADR-0059's lazy-upgrade trigger")

	newVaultKey, _ := sharedcrypto.DeriveServiceKey(newMaster, purposeVault)
	newProjectKey, _ := sharedcrypto.DeriveProjectKey(newVaultKey, projectID)
	got, err := sharedcrypto.DecryptWithAAD(newProjectKey, rotated, vaultvaultAAD(orgID, secretID))
	require.NoError(t, err)
	assert.Equal(t, plaintext, string(got))

	// The upgraded row must stay readable, or the upgrade would be a data-loss
	// bug rather than a hardening step.
	fetched, err := getVaultSecret(t, pool, orgID, secretID, projectID, newVaultKey)
	require.NoError(t, err)
	assert.Equal(t, plaintext, fetched)
}

// TestVaultRotation_RerunIsIdempotent is the interruption/abort abnahme. There
// is no global transaction, so an aborted run leaves the table mixed; the
// documented repair is to re-run with the same key pair. A second run must
// therefore recognise already-rotated rows instead of declaring them corrupt.
func TestVaultRotation_RerunIsIdempotent(t *testing.T) {
	pool, cleanup := bootPostgresForRotate(t)
	defer cleanup()
	ctx := context.Background()

	oldMaster := mustKey(t, "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20")
	newMaster := mustKey(t, "21222324252627282930313233343536373839404142434445464748494a4b4c")
	orgID, userID, projectID, envID := seedVaultFixture(t, pool)

	oldVaultKey, _ := sharedcrypto.DeriveServiceKey(oldMaster, purposeVault)
	idA := putVaultSecret(t, pool, orgID, envID, userID, projectID, oldVaultKey, "A", "value-a")
	putVaultSecret(t, pool, orgID, envID, userID, projectID, oldVaultKey, "B", "value-b")

	first, err := rotateVaultSecretsExec(ctx, pool, oldMaster, newMaster)
	require.NoError(t, err)
	require.Equal(t, 2, first.Rotated)

	second, err := rotateVaultSecretsExec(ctx, pool, oldMaster, newMaster)
	require.NoError(t, err, "re-running after an interruption must not fail")
	assert.Equal(t, 2, second.Examined)
	assert.Equal(t, 0, second.Rotated)
	assert.Equal(t, 2, second.AlreadyNewKey,
		"rows already carried across must be recognised, not re-encrypted and not flagged corrupt")
	assert.Zero(t, second.Unreadable)
	assert.True(t, second.balanced())

	// Double rotation must not have mangled the value.
	newVaultKey, _ := sharedcrypto.DeriveServiceKey(newMaster, purposeVault)
	fetched, err := getVaultSecret(t, pool, orgID, idA, projectID, newVaultKey)
	require.NoError(t, err)
	assert.Equal(t, "value-a", fetched)
}

// TestVaultRotation_UnreadableRowFailsTheRun: a value under a third, unknown
// key must fail the run and be NAMED. Previously it was logged as
// "already rotated?" and the tool exited 0 — reporting success for work it had
// not done.
func TestVaultRotation_UnreadableRowFailsTheRun(t *testing.T) {
	pool, cleanup := bootPostgresForRotate(t)
	defer cleanup()
	ctx := context.Background()

	oldMaster := mustKey(t, "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20")
	newMaster := mustKey(t, "21222324252627282930313233343536373839404142434445464748494a4b4c")
	stranger := mustKey(t, "9999999999999999999999999999999999999999999999999999999999999999")
	orgID, userID, projectID, envID := seedVaultFixture(t, pool)

	// One good secret, so the failure cannot be "the stage found nothing".
	oldVaultKey, _ := sharedcrypto.DeriveServiceKey(oldMaster, purposeVault)
	putVaultSecret(t, pool, orgID, envID, userID, projectID, oldVaultKey, "GOOD", "fine")

	strangerVault, _ := sharedcrypto.DeriveServiceKey(stranger, purposeVault)
	strangerProject, _ := sharedcrypto.DeriveProjectKey(strangerVault, projectID)
	badCT, err := sharedcrypto.Encrypt(strangerProject, []byte("unreadable"))
	require.NoError(t, err)
	var badID string
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO so_secrets (environment_id, org_id, key, encrypted_value, created_by)
		VALUES ($1::uuid, $2::uuid, 'BAD', $3, $4::uuid)
		RETURNING id::text`, envID, orgID, badCT, userID).Scan(&badID))

	res, err := rotateVaultSecretsExec(ctx, pool, oldMaster, newMaster)
	require.Error(t, err, "an unreadable row must fail the run, never be skipped silently")
	assert.Contains(t, err.Error(), badID, "the error must name the offending row")
	assert.Contains(t, err.Error(), "so_secrets.encrypted_value")
	assert.Equal(t, 1, res.Unreadable)
	assert.Equal(t, 2, res.Examined, "the denominator must be reported alongside the failure")
	assert.Equal(t, 1, res.Rotated, "the readable secret is still rotated")
	assert.True(t, res.balanced())
}

// ── helpers ──

// vaultvaultAAD is the archived vaktvault.SecretAAD (pinned by vault_format_test.go).
func vaultvaultAAD(orgID, secretID string) []byte { return vaultSecretAAD(orgID, secretID) }

// putVaultSecret writes one so_secrets row the way the archived Vault module
// did: per-project key from the vault key, context-bound enc:v2: ciphertext
// whose AAD contains the row's own id (hence insert first, then encrypt).
func putVaultSecret(t *testing.T, pool *pgxpool.Pool, orgID, envID, userID, projectID string, vaultKey []byte, key, plaintext string) string {
	t.Helper()
	ctx := context.Background()
	var id string
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO so_secrets (environment_id, org_id, key, encrypted_value, created_by)
		VALUES ($1::uuid, $2::uuid, $3, '\x00', $4::uuid)
		RETURNING id::text`, envID, orgID, key, userID).Scan(&id))
	projectKey, err := sharedcrypto.DeriveProjectKey(vaultKey, projectID)
	require.NoError(t, err)
	ct, err := sharedcrypto.EncryptWithAAD(projectKey, []byte(plaintext), vaultSecretAAD(orgID, id))
	require.NoError(t, err)
	// orgid-lint: global — test updates one row by primary key in a single-tenant test DB
	_, err = pool.Exec(ctx, `UPDATE so_secrets SET encrypted_value = $1 WHERE id = $2::uuid`, ct, id)
	require.NoError(t, err)
	return id
}

// getVaultSecret reads a row back the way the archived module did: context-bound
// rows with their AAD, legacy rows without.
func getVaultSecret(t *testing.T, pool *pgxpool.Pool, orgID, secretID, projectID string, vaultKey []byte) (string, error) {
	t.Helper()
	ct := readSecretCT(t, pool, secretID)
	projectKey, err := sharedcrypto.DeriveProjectKey(vaultKey, projectID)
	require.NoError(t, err)
	var pt []byte
	if strings.HasPrefix(string(ct), "enc:v2:") {
		pt, err = sharedcrypto.DecryptWithAAD(projectKey, ct, vaultSecretAAD(orgID, secretID))
	} else {
		pt, err = sharedcrypto.Decrypt(projectKey, ct)
	}
	return string(pt), err
}

func mustKey(t *testing.T, hexKey string) []byte {
	t.Helper()
	k, err := decodeMasterKey(hexKey)
	require.NoError(t, err)
	return k
}

func readSecretCT(t *testing.T, pool *pgxpool.Pool, secretID string) []byte {
	t.Helper()
	var ct []byte
	// orgid-lint: global — test reads one row by primary key in a single-tenant test DB
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT encrypted_value FROM so_secrets WHERE id = $1::uuid`, secretID).Scan(&ct))
	return ct
}

// seedVaultFixture creates the org/user/project/environment chain so the
// foreign keys on so_secrets resolve.
func seedVaultFixture(t *testing.T, pool *pgxpool.Pool) (orgID, userID, projectID, envID string) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO organizations (name, slug) VALUES ('RotateVault', 'rotatevault')
		RETURNING id::text`).Scan(&orgID))
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, display_name)
		VALUES ('rotate-vault@example.org', '$2a$10$abcdefghijklmnopqrstuv', 'Rotate Vault')
		RETURNING id::text`).Scan(&userID))
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO so_projects (org_id, name, slug, created_by)
		VALUES ($1::uuid, 'P', 'p', $2::uuid) RETURNING id::text`, orgID, userID).Scan(&projectID))
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO so_environments (project_id, org_id, name)
		VALUES ($1::uuid, $2::uuid, 'prod') RETURNING id::text`, projectID, orgID).Scan(&envID))
	return orgID, userID, projectID, envID
}

// bootPostgresForRotate boots Postgres and runs every migration. Local to
// package main: the integration_test helpers live in _test.go files there and
// are not importable from here (same reasoning as cmd/audit-verify).
func bootPostgresForRotate(t *testing.T) (*pgxpool.Pool, func()) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration: -short mode")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	pgC, err := postgres.Run(ctx,
		"postgres:16.14-alpine@sha256:57c72fd2a128e416c7fcc499958864df5301e940bca0a56f58fddf30ffc07777",
		postgres.WithDatabase("vakt_test"),
		postgres.WithUsername("vakt"),
		postgres.WithPassword("vakt"),
		postgres.WithSQLDriver("pgx"),
		postgres.BasicWaitStrategies(),
		tclocal.Loopback(),
	)
	if err != nil {
		if strings.Contains(err.Error(), "permission denied") ||
			strings.Contains(err.Error(), "Cannot connect to the Docker daemon") {
			t.Skipf("integration: Docker unavailable (%v)", err)
		}
		t.Fatalf("postgres container: %v", err)
	}
	dsn, err := pgC.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	_, here, _, ok := runtime.Caller(0)
	require.True(t, ok, "runtime.Caller failed")
	require.NoError(t, shareddb.RunMigrations(dsn,
		filepath.Join(filepath.Dir(here), "..", "..", "db", "migrations")))

	pool, err := pgxpool.New(context.Background(), dsn)
	require.NoError(t, err)

	return pool, func() {
		pool.Close()
		_ = pgC.Terminate(context.Background())
	}
}
