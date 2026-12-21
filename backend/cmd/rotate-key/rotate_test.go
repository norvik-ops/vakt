// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package main

import (
	"crypto/rand"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
)

// randomKey returns 32 random bytes for the rotation tests.
func randomKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, 32)
	_, err := rand.Read(k)
	require.NoError(t, err)
	return k
}

// TestReencryptRow_HappyPath verifies the basic decrypt-with-old / encrypt-
// with-new flow against pure plaintext: re-encryption must yield ciphertext
// that decrypts under newKey to the original plaintext.
func TestReencryptRow_HappyPath(t *testing.T) {
	oldKey := randomKey(t)
	newKey := randomKey(t)
	plain := []byte("super secret payload — Ünicode and 🎉")

	oldCT, err := sharedcrypto.Encrypt(oldKey, plain)
	require.NoError(t, err)

	newCT, outcome, err := reencryptRow(oldKey, newKey, oldCT)
	require.NoError(t, err)
	require.Equal(t, outcomeRotated, outcome)
	require.NotNil(t, newCT)

	recovered, err := sharedcrypto.Decrypt(newKey, newCT)
	require.NoError(t, err)
	assert.Equal(t, plain, recovered)
}

// TestReencryptRow_AlreadyRotated: a row that already decrypts with the NEW key
// was carried across by an earlier, interrupted run. It must be recognised as
// such so that re-running the tool is safe and idempotent.
func TestReencryptRow_AlreadyRotated(t *testing.T) {
	oldKey := randomKey(t)
	newKey := randomKey(t)
	plain := []byte("payload")

	rowCT, err := sharedcrypto.Encrypt(newKey, plain)
	require.NoError(t, err)

	newCT, outcome, err := reencryptRow(oldKey, newKey, rowCT)
	require.NoError(t, err, "already-rotated rows must not be a fatal error")
	assert.Equal(t, outcomeAlreadyNewKey, outcome)
	assert.Nil(t, newCT)
}

// TestReencryptRow_UnknownKeyIsUnreadableNotSkipped is the core regression for
// the silent-skip class. A row that decrypts with NEITHER key must be reported
// as unreadable. Before this change, "old key failed" alone meant "already
// rotated, skip", so a value encrypted under a third, unknown key was counted
// as success and the run exited 0.
func TestReencryptRow_UnknownKeyIsUnreadableNotSkipped(t *testing.T) {
	oldKey := randomKey(t)
	newKey := randomKey(t)
	strangerKey := randomKey(t)

	rowCT, err := sharedcrypto.Encrypt(strangerKey, []byte("data we cannot read"))
	require.NoError(t, err)

	newCT, outcome, err := reencryptRow(oldKey, newKey, rowCT)
	require.NoError(t, err)
	assert.Equal(t, outcomeUnreadable, outcome)
	assert.NotEqual(t, outcomeAlreadyNewKey, outcome,
		"a value under an unknown key must never be mistaken for an already-rotated one")
	assert.Nil(t, newCT)
}

// TestReencryptRow_RotationIsReversibleWithOldKey is a defence-in-depth
// invariant: when we decrypt with newKey after a fresh rotation, we still
// get the original plaintext.  Guards against accidental key truncation,
// off-by-one errors in DeriveServiceKey, etc.
func TestReencryptRow_RotationIsReversibleWithOldKey(t *testing.T) {
	oldKey := randomKey(t)
	newKey := randomKey(t)
	plain := []byte("rotation-roundtrip")

	oldCT, err := sharedcrypto.Encrypt(oldKey, plain)
	require.NoError(t, err)
	newCT, outcome, err := reencryptRow(oldKey, newKey, oldCT)
	require.NoError(t, err)
	require.Equal(t, outcomeRotated, outcome)

	// Now the old key MUST NOT decrypt the new ciphertext.
	_, decErr := sharedcrypto.Decrypt(oldKey, newCT)
	assert.Error(t, decErr, "newCT must not be decryptable with the old key")

	// And the new key MUST.
	recovered, err := sharedcrypto.Decrypt(newKey, newCT)
	require.NoError(t, err)
	assert.Equal(t, plain, recovered)
}

// TestReencryptSAMLRow_HKDFPath verifies the modern SAML row path: a row
// encrypted under the HKDF-derived old-key is re-encrypted under the new
// HKDF-derived key. migrated must be false because no legacy fallback was
// needed.
func TestReencryptSAMLRow_HKDFPath(t *testing.T) {
	oldMaster := randomKey(t)
	newMaster := randomKey(t)
	oldSAMLKey, _ := sharedcrypto.DeriveServiceKey(oldMaster, "vakt-saml-v1")
	newSAMLKey, _ := sharedcrypto.DeriveServiceKey(newMaster, "vakt-saml-v1")

	plain := []byte("-----BEGIN PRIVATE KEY-----\nfake\n-----END PRIVATE KEY-----")
	rowCT, err := sharedcrypto.Encrypt(oldSAMLKey, plain)
	require.NoError(t, err)

	newCT, migrated, err := reencryptSAMLRow(oldSAMLKey, oldMaster, newSAMLKey, rowCT)
	require.NoError(t, err)
	assert.False(t, migrated, "HKDF-source rows must not be flagged as migrated")
	recovered, err := sharedcrypto.Decrypt(newSAMLKey, newCT)
	require.NoError(t, err)
	assert.Equal(t, plain, recovered)
}

// TestReencryptSAMLRow_LegacyMigration covers the pre-ADR-0038 case: a row
// was originally encrypted under the raw master key. rotate-key must detect
// that, migrate it onto the HKDF-derived new saml key, and flag migrated=true.
func TestReencryptSAMLRow_LegacyMigration(t *testing.T) {
	oldMaster := randomKey(t)
	newMaster := randomKey(t)
	oldSAMLKey, _ := sharedcrypto.DeriveServiceKey(oldMaster, "vakt-saml-v1")
	newSAMLKey, _ := sharedcrypto.DeriveServiceKey(newMaster, "vakt-saml-v1")

	plain := []byte("legacy SP private key")
	// Legacy storage: under the RAW old master key.
	rowCT, err := sharedcrypto.Encrypt(oldMaster, plain)
	require.NoError(t, err)

	newCT, migrated, err := reencryptSAMLRow(oldSAMLKey, oldMaster, newSAMLKey, rowCT)
	require.NoError(t, err)
	assert.True(t, migrated, "legacy raw-master rows must be flagged migrated=true")
	recovered, err := sharedcrypto.Decrypt(newSAMLKey, newCT)
	require.NoError(t, err)
	assert.Equal(t, plain, recovered)
}

// TestReencryptSAMLRow_Skipped returns errRowSkipped when neither HKDF nor
// raw decryption succeeds — the row was encrypted under a key not known to
// this rotate-key invocation (corruption, mid-rotation crash, foreign data).
func TestReencryptSAMLRow_Skipped(t *testing.T) {
	oldMaster := randomKey(t)
	newMaster := randomKey(t)
	oldSAMLKey, _ := sharedcrypto.DeriveServiceKey(oldMaster, "vakt-saml-v1")
	newSAMLKey, _ := sharedcrypto.DeriveServiceKey(newMaster, "vakt-saml-v1")

	// Encrypt under a completely unrelated key.
	strangerKey := randomKey(t)
	rowCT, err := sharedcrypto.Encrypt(strangerKey, []byte("data we cannot read"))
	require.NoError(t, err)

	_, _, err = reencryptSAMLRow(oldSAMLKey, oldMaster, newSAMLKey, rowCT)
	require.Error(t, err)
	assert.True(t, errors.Is(err, errRowSkipped))
}

// TestDecodeMasterKey_ChecksLength rejects keys shorter or longer than 32
// bytes — a copy-paste hazard that the audit specifically warned about.
func TestDecodeMasterKey_ChecksLength(t *testing.T) {
	_, err := decodeMasterKey("deadbeef")
	assert.Error(t, err, "8-hex-chars key must fail")
	_, err = decodeMasterKey("not-hex-at-all")
	assert.Error(t, err)
	// 64 hex chars = 32 bytes = valid
	_, err = decodeMasterKey("0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20")
	assert.NoError(t, err)
}
