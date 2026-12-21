//go:build integration

// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
)

// Migration 266 rewrites encrypted production data, so it is tested against a
// real Postgres and in all three directions an operator can travel — not only
// the happy one:
//
//	up       legacy raw-master stock  -> derived sub-key, and still readable
//	rotate   old master -> new master, and the OLD key must stop working
//	down     derived sub-key -> the exact legacy form the old release reads
//
// A test that only proved the first direction would leave the rollback path —
// the reason this change is allowed to touch encrypted data at all — unproven.

// adminSeed is one column's fixture: where it lives and what its plaintext is.
type adminSeed struct {
	stage  string
	plain  string
	format legacyFormat
}

func adminSeeds() []adminSeed {
	return []adminSeed{
		{"org_oidc_configs.client_secret_enc", "oidc-client-secret", legacyOIDCWrapped},
		{"organizations.smtp_pass_enc", "smtp-mail-password", legacyRaw},
		{"organizations.ldap_bind_pass_enc", "ldap-bind-password", legacyRaw},
		{"organizations.backup_passphrase_enc", "backup-passphrase", legacyRaw},
		{"organizations.backup_notify_webhook_enc", "https://hooks.example.test/abc", legacyRaw},
		{"organizations.backup_dest_config_enc", `{"bucket":"vakt-backups"}`, legacyRaw},
	}
}

// readAdminColumn fetches the stored bytes of one column for the fixture org.
func readAdminColumn(t *testing.T, pool *pgxpool.Pool, stage, orgID string) []byte {
	t.Helper()
	var q string
	switch stage {
	case "org_oidc_configs.client_secret_enc":
		// orgid-lint: global — Testfixture, eine einzelne Org im Wegwerf-Container
		q = `SELECT client_secret_enc FROM org_oidc_configs WHERE org_id = $1::uuid`
	case "organizations.smtp_pass_enc":
		// orgid-lint: global — Testfixture, eine einzelne Org im Wegwerf-Container
		q = `SELECT smtp_pass_enc FROM organizations WHERE id = $1::uuid`
	case "organizations.ldap_bind_pass_enc":
		// orgid-lint: global — Testfixture, eine einzelne Org im Wegwerf-Container
		q = `SELECT ldap_bind_pass_enc FROM organizations WHERE id = $1::uuid`
	case "organizations.backup_passphrase_enc":
		// orgid-lint: global — Testfixture, eine einzelne Org im Wegwerf-Container
		q = `SELECT backup_passphrase_enc FROM organizations WHERE id = $1::uuid`
	case "organizations.backup_notify_webhook_enc":
		// orgid-lint: global — Testfixture, eine einzelne Org im Wegwerf-Container
		q = `SELECT backup_notify_webhook_enc FROM organizations WHERE id = $1::uuid`
	case "organizations.backup_dest_config_enc":
		// orgid-lint: global — Testfixture, eine einzelne Org im Wegwerf-Container
		q = `SELECT backup_dest_config_enc FROM organizations WHERE id = $1::uuid`
	default:
		t.Fatalf("unknown stage %q", stage)
	}
	var v []byte
	require.NoError(t, pool.QueryRow(context.Background(), q, orgID).Scan(&v))
	return v
}

// seedLegacyAdminSecrets creates one org whose six admin secrets are stored the
// pre-266 way: sealed with the RAW master key, in each column's original form.
func seedLegacyAdminSecrets(t *testing.T, pool *pgxpool.Pool, rawMaster []byte) string {
	t.Helper()
	ctx := context.Background()

	var orgID string
	// orgid-lint: global — Testfixture, legt die einzelne Org im Wegwerf-Container an
	require.NoError(t, pool.QueryRow(ctx,
		`INSERT INTO organizations (name, slug) VALUES ('Rekey Fixture', 'rekey-fixture') RETURNING id::text`,
	).Scan(&orgID))

	vals := map[string][]byte{}
	for _, s := range adminSeeds() {
		ct, err := writeLegacy(rawMaster, []byte(s.plain), s.format)
		require.NoError(t, err)
		vals[s.stage] = ct
	}

	// orgid-lint: global — Testfixture, eine einzelne Org im Wegwerf-Container
	_, err := pool.Exec(ctx, `
		UPDATE organizations SET
			smtp_pass_enc             = $2,
			ldap_bind_pass_enc        = $3,
			backup_passphrase_enc     = $4,
			backup_notify_webhook_enc = $5,
			backup_dest_config_enc    = $6
		WHERE id = $1::uuid`,
		orgID,
		vals["organizations.smtp_pass_enc"],
		vals["organizations.ldap_bind_pass_enc"],
		vals["organizations.backup_passphrase_enc"],
		vals["organizations.backup_notify_webhook_enc"],
		vals["organizations.backup_dest_config_enc"])
	require.NoError(t, err)

	// orgid-lint: global — Testfixture, eine einzelne Org im Wegwerf-Container
	_, err = pool.Exec(ctx, `
		INSERT INTO org_oidc_configs (org_id, provider_url, client_id, client_secret_enc)
		VALUES ($1::uuid, 'https://idp.example.test', 'vakt', $2)`,
		orgID, vals["org_oidc_configs.client_secret_enc"])
	require.NoError(t, err)

	return orgID
}

// TestAdminSecretsMigrationRoundTripAgainstPostgres walks the operator's whole
// path on one database, in order.
func TestAdminSecretsMigrationRoundTripAgainstPostgres(t *testing.T) {
	pool, cleanup := bootPostgresForRotate(t)
	defer cleanup()
	ctx := context.Background()

	masterA := randomKey(t)
	masterB := randomKey(t)
	adminA, err := sharedcrypto.DeriveServiceKey(masterA, purposeAdmin)
	require.NoError(t, err)
	adminB, err := sharedcrypto.DeriveServiceKey(masterB, purposeAdmin)
	require.NoError(t, err)

	orgID := seedLegacyAdminSecrets(t, pool, masterA)

	// Pre-condition: nothing carries the marker yet, and the raw master opens
	// everything. Without this the test could pass over an empty fixture.
	for _, s := range adminSeeds() {
		stored := readAdminColumn(t, pool, s.stage, orgID)
		require.False(t, hasPrefixBytes(stored, adminSecretPrefix), "%s: seeded value must be legacy", s.stage)
		plain, err := openLegacy(masterA, stored, s.format)
		require.NoError(t, err, "%s: fixture must be readable the old way", s.stage)
		require.Equal(t, s.plain, string(plain))
	}

	// ── (a) up: legacy stock → derived sub-key, still readable ──────────────
	results, err := runAdminRekey(ctx, pool, masterA, rekeyUp)
	require.NoError(t, err)
	require.Len(t, results, len(adminSeeds()), "every column must be reported, including the ones with nothing to do")
	for _, s := range adminSeeds() {
		res := results[s.stage]
		assert.Equal(t, 1, res.Examined, "%s: examined", s.stage)
		assert.Equal(t, 1, res.Rotated, "%s: converted", s.stage)
		assert.Equal(t, 0, res.Unreadable, "%s: unreadable", s.stage)

		stored := readAdminColumn(t, pool, s.stage, orgID)
		require.True(t, hasPrefixBytes(stored, adminSecretPrefix), "%s: must carry the marker after up", s.stage)
		plain, err := sharedcrypto.Decrypt(adminA, stored[len(adminSecretPrefix):])
		require.NoError(t, err, "%s: must open under the derived sub-key", s.stage)
		assert.Equal(t, s.plain, string(plain), "%s: plaintext must survive the migration", s.stage)
	}

	// Idempotence: a second up must convert nothing and change no byte. Double
	// encryption would be unrecoverable, so this is checked, not assumed.
	before := map[string][]byte{}
	for _, s := range adminSeeds() {
		before[s.stage] = readAdminColumn(t, pool, s.stage, orgID)
	}
	again, err := runAdminRekey(ctx, pool, masterA, rekeyUp)
	require.NoError(t, err)
	for _, s := range adminSeeds() {
		assert.Equal(t, 0, again[s.stage].Rotated, "%s: second run must convert nothing", s.stage)
		assert.Equal(t, 1, again[s.stage].AlreadyNewKey, "%s: second run must recognise the marker", s.stage)
		assert.Equal(t, before[s.stage], readAdminColumn(t, pool, s.stage, orgID),
			"%s: second run must not rewrite the value", s.stage)
	}

	// ── (b) rotation masterA → masterB: new key opens, OLD key must not ─────
	for _, spec := range adminColumns() {
		res, err := rotateAdminSecretColumnExec(ctx, pool, spec, masterA, masterB)
		require.NoError(t, err, "%s: rotation", spec.Name)
		require.Equal(t, 1, res.Rotated, "%s: rotation must move the row", spec.Name)
	}
	for _, s := range adminSeeds() {
		stored := readAdminColumn(t, pool, s.stage, orgID)
		body := stored[len(adminSecretPrefix):]

		plain, err := sharedcrypto.Decrypt(adminB, body)
		require.NoError(t, err, "%s: the NEW key must open the value", s.stage)
		assert.Equal(t, s.plain, string(plain))

		_, err = sharedcrypto.Decrypt(adminA, body)
		assert.Error(t, err, "%s: the OLD key must NOT open the value after rotation", s.stage)
	}

	// ── (c) down: back to the exact legacy form the old release reads ───────
	down, err := runAdminRekey(ctx, pool, masterB, rekeyDown)
	require.NoError(t, err)
	for _, s := range adminSeeds() {
		assert.Equal(t, 1, down[s.stage].Rotated, "%s: down must convert the row", s.stage)

		stored := readAdminColumn(t, pool, s.stage, orgID)
		require.False(t, hasPrefixBytes(stored, adminSecretPrefix), "%s: marker must be gone after down", s.stage)
		if s.format == legacyOIDCWrapped {
			require.True(t, hasPrefixBytes(stored, legacyOIDCPrefix),
				"%s: down must restore the enc:v1: wrapper, not bare ciphertext", s.stage)
		}
		plain, err := openLegacy(masterB, stored, s.format)
		require.NoError(t, err, "%s: the pre-266 reader must open the value again", s.stage)
		assert.Equal(t, s.plain, string(plain), "%s: plaintext must survive the rollback", s.stage)
	}

	// Idempotence of down, same argument as above.
	downAgain, err := runAdminRekey(ctx, pool, masterB, rekeyDown)
	require.NoError(t, err)
	for _, s := range adminSeeds() {
		assert.Equal(t, 0, downAgain[s.stage].Rotated, "%s: second down must convert nothing", s.stage)
	}
}

// TestAdminRekeyAbortsOnUnreadableValue: a value that opens under neither form
// must stop the run and be NAMED. Skipping it silently is the defect the
// rotation tool was rewritten to make impossible, and it matters more here —
// an operator who is told "done" will delete the old key.
func TestAdminRekeyAbortsOnUnreadableValue(t *testing.T) {
	pool, cleanup := bootPostgresForRotate(t)
	defer cleanup()
	ctx := context.Background()

	master := randomKey(t)
	orgID := seedLegacyAdminSecrets(t, pool, master)

	// Corrupt one column: bytes that are neither marked nor valid ciphertext.
	// orgid-lint: global — Testfixture, eine einzelne Org im Wegwerf-Container
	_, err := pool.Exec(ctx,
		`UPDATE organizations SET smtp_pass_enc = $2 WHERE id = $1::uuid`,
		orgID, []byte("this is not a ciphertext"))
	require.NoError(t, err)

	_, err = runAdminRekey(ctx, pool, master, rekeyUp)
	require.Error(t, err, "an unreadable value must fail the run, not be skipped")
	assert.Contains(t, err.Error(), "organizations.smtp_pass_enc", "the error must name the column")
	assert.Contains(t, err.Error(), orgID, "the error must name the offending row")

	// The healthy columns before it were still converted: the run is resumable,
	// and refusing to convert anything would punish the readable rows.
	stored := readAdminColumn(t, pool, "org_oidc_configs.client_secret_enc", orgID)
	assert.True(t, hasPrefixBytes(stored, adminSecretPrefix))

	// The ROTATION stage must abort on the same value. Checked separately
	// because the two paths return the error from two different call sites:
	// patching out one of them left this test green, which is how the gap was
	// found in the first place.
	var smtp adminColumn
	for _, spec := range adminColumns() {
		if spec.Name == "organizations.smtp_pass_enc" {
			smtp = spec
		}
	}
	require.NotEmpty(t, smtp.Name)
	_, err = rotateAdminSecretColumnExec(ctx, pool, smtp, master, randomKey(t))
	require.Error(t, err, "the rotation stage must fail on an unreadable value too")
	assert.Contains(t, err.Error(), orgID, "the rotation error must name the offending row")
}
