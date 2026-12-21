// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package main

import (
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/admin"
	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
)

// This file pins the two values rotate-key duplicates from internal/admin (the
// marker and the HKDF purpose) and covers the format decisions that the
// re-key's correctness rests on. A drifting duplicate is how the defect comes
// back: the tool would stop recognising the runtime's own ciphertext and would
// then have to call it either "legacy" (re-encrypting an already encrypted
// value) or "unreadable".

// TestAdminSecretConstantsMatchRuntime pins the duplicates against the package
// that owns them.
func TestAdminSecretConstantsMatchRuntime(t *testing.T) {
	assert.Equal(t, admin.SecretMarker, string(adminSecretPrefix),
		"rotate-key's marker must match the one internal/admin writes")
	assert.Equal(t, admin.SecretKeyPurpose, purposeAdmin,
		"rotate-key must derive the same sub-key internal/admin seals with")
}

// TestAdminMarkerDoesNotCollideWithAADMarker: "enc:v2:" is parsed by
// crypto.DecryptWithAAD. If the admin marker were a prefix of it (or vice
// versa) the two formats would be mutually mis-detectable.
func TestAdminMarkerDoesNotCollideWithAADMarker(t *testing.T) {
	key := randomKey(t)
	aadCT, err := sharedcrypto.EncryptWithAAD(key, []byte("x"), []byte("aad"))
	require.NoError(t, err)
	assert.False(t, hasPrefixBytes(aadCT, adminSecretPrefix),
		"an AAD-marked ciphertext must not look like an admin secret")

	adminCT, err := sealAdmin(key, []byte("x"))
	require.NoError(t, err)
	assert.False(t, hasPrefixBytes(adminCT, []byte("enc:v2:")),
		"an admin secret must not be parsed as an AAD-marked ciphertext")
}

func hasPrefixBytes(b, prefix []byte) bool {
	return len(b) >= len(prefix) && string(b[:len(prefix)]) == string(prefix)
}

// TestAdminRoundTripPerLegacyFormat: down must restore the EXACT storage form
// the column had before, per column. Restoring bare ciphertext where an
// enc:v1: wrapper belongs would leave a "rolled back" database the old code
// cannot read — a rollback that silently is not one.
func TestAdminRoundTripPerLegacyFormat(t *testing.T) {
	master := randomKey(t)
	adminKey, err := sharedcrypto.DeriveServiceKey(master, purposeAdmin)
	require.NoError(t, err)

	for _, tc := range []struct {
		name   string
		format legacyFormat
	}{
		{"raw ciphertext", legacyRaw},
		{"enc:v1: + base64", legacyOIDCWrapped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const secret = "hunter-was-never-a-good-example"

			legacy, err := writeLegacy(master, []byte(secret), tc.format)
			require.NoError(t, err)
			if tc.format == legacyOIDCWrapped {
				require.True(t, hasPrefixBytes(legacy, legacyOIDCPrefix))
				_, decErr := base64.URLEncoding.DecodeString(string(legacy[len(legacyOIDCPrefix):]))
				require.NoError(t, decErr, "the legacy OIDC form must stay base64 after the wrapper")
			} else {
				require.False(t, hasPrefixBytes(legacy, legacyOIDCPrefix))
			}

			// up: legacy -> derived
			plain, err := openLegacy(master, legacy, tc.format)
			require.NoError(t, err)
			require.Equal(t, secret, string(plain))
			marked, err := sealAdmin(adminKey, plain)
			require.NoError(t, err)
			require.True(t, hasPrefixBytes(marked, adminSecretPrefix))

			// down: derived -> legacy, and the old reader must open it again.
			back, err := sharedcrypto.Decrypt(adminKey, marked[len(adminSecretPrefix):])
			require.NoError(t, err)
			restored, err := writeLegacy(master, back, tc.format)
			require.NoError(t, err)
			reopened, err := openLegacy(master, restored, tc.format)
			require.NoError(t, err)
			assert.Equal(t, secret, string(reopened))
		})
	}
}

// TestReencryptAdminSecretClassifies covers the three inputs the rotation stage
// must tell apart, plus the one it must refuse to guess at.
func TestReencryptAdminSecretClassifies(t *testing.T) {
	oldMaster, newMaster := randomKey(t), randomKey(t)
	oldAdmin, err := sharedcrypto.DeriveServiceKey(oldMaster, purposeAdmin)
	require.NoError(t, err)
	newAdmin, err := sharedcrypto.DeriveServiceKey(newMaster, purposeAdmin)
	require.NoError(t, err)

	t.Run("marked under the old key rotates", func(t *testing.T) {
		stored, err := sealAdmin(oldAdmin, []byte("s3cret"))
		require.NoError(t, err)
		out, outcome, err := reencryptAdminSecret(oldAdmin, newAdmin, oldMaster, stored, legacyRaw)
		require.NoError(t, err)
		require.Equal(t, outcomeRotated, outcome)
		plain, err := sharedcrypto.Decrypt(newAdmin, out[len(adminSecretPrefix):])
		require.NoError(t, err)
		assert.Equal(t, "s3cret", string(plain))
	})

	t.Run("marked under the new key is already done", func(t *testing.T) {
		stored, err := sealAdmin(newAdmin, []byte("s3cret"))
		require.NoError(t, err)
		_, outcome, err := reencryptAdminSecret(oldAdmin, newAdmin, oldMaster, stored, legacyRaw)
		require.NoError(t, err)
		assert.Equal(t, outcomeAlreadyNewKey, outcome, "re-running must not double-encrypt")
	})

	t.Run("legacy raw-master value is migrated on the way past", func(t *testing.T) {
		stored, err := writeLegacy(oldMaster, []byte("s3cret"), legacyRaw)
		require.NoError(t, err)
		out, outcome, err := reencryptAdminSecret(oldAdmin, newAdmin, oldMaster, stored, legacyRaw)
		require.NoError(t, err)
		require.Equal(t, outcomeRotated, outcome)
		plain, err := sharedcrypto.Decrypt(newAdmin, out[len(adminSecretPrefix):])
		require.NoError(t, err)
		assert.Equal(t, "s3cret", string(plain))
	})

	t.Run("garbage is unreadable, never skipped", func(t *testing.T) {
		_, outcome, err := reencryptAdminSecret(oldAdmin, newAdmin, oldMaster, []byte("not a ciphertext"), legacyRaw)
		require.NoError(t, err)
		assert.Equal(t, outcomeUnreadable, outcome)
	})
}

// TestAdminColumnsCoverAllSix guards the list the stages are generated from:
// a column dropped from here loses BOTH its rotation stage and its re-key,
// which is exactly the state this whole change exists to end.
func TestAdminColumnsCoverAllSix(t *testing.T) {
	want := map[string]bool{
		"org_oidc_configs.client_secret_enc":      false,
		"organizations.smtp_pass_enc":             false,
		"organizations.ldap_bind_pass_enc":        false,
		"organizations.backup_passphrase_enc":     false,
		"organizations.backup_notify_webhook_enc": false,
		"organizations.backup_dest_config_enc":    false,
	}
	for _, spec := range adminColumns() {
		_, known := want[spec.Name]
		require.True(t, known, "unexpected admin column %q — add it to this test and to coverage_test.go", spec.Name)
		want[spec.Name] = true
		assert.NotEmpty(t, spec.SelectSQL, "%s: no SelectSQL", spec.Name)
		assert.NotEmpty(t, spec.UpdateSQL, "%s: no UpdateSQL", spec.Name)
	}
	for name, seen := range want {
		assert.True(t, seen, "%s has no entry in adminColumns() — it would never be rotated", name)
	}
}

// TestAdminStagesAreRegistered: a stage that exists but is not in
// rotationStages() is never run — the "handler without a route" shape, one
// layer down.
func TestAdminStagesAreRegistered(t *testing.T) {
	registered := map[string]bool{}
	for _, st := range rotationStages() {
		registered[st.name] = true
	}
	for _, spec := range adminColumns() {
		assert.True(t, registered[spec.Name], "%s has no registered rotation stage", spec.Name)
	}
}
