// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
)

// This file pins the two values rotate-key duplicates from the runtime rather
// than importing (the marker and the AAD formula). A duplicate that drifts is
// exactly how the original defect would come back: the rotation would once
// again fail to open context-bound secrets and, before the rewrite, would have
// called that "already rotated".

// TestVaultAADMatchesArchivedModule pins the local AAD formula. The Vault module
// is archived (tag archiv/module-vollstaendig, vaktvault/crypto.go: SecretAAD =
// orgID + ":" + secretID), but its so_secrets rows stay in the database, so key
// rotation must keep re-encrypting them with the same binding — otherwise a
// restored module could not open a single secret after a rotation.
func TestVaultAADMatchesArchivedModule(t *testing.T) {
	const orgID = "11111111-1111-1111-1111-111111111111"
	const secretID = "22222222-2222-2222-2222-222222222222"
	assert.Equal(t, []byte(orgID+":"+secretID), vaultSecretAAD(orgID, secretID))
}

// TestVaultMarkerMatchesCryptoPackage derives the marker from observed
// behaviour rather than from a second copy of the literal: whatever
// EncryptWithAAD prefixes its output with is what rotate-key must recognise.
func TestVaultMarkerMatchesCryptoPackage(t *testing.T) {
	key := randomKey(t)
	ct, err := sharedcrypto.EncryptWithAAD(key, []byte("x"), []byte("aad"))
	require.NoError(t, err)
	require.Greater(t, len(ct), len(vaultAADMarkerV2))
	assert.Equal(t, vaultAADMarkerV2, ct[:len(vaultAADMarkerV2)],
		"rotate-key's marker must match what EncryptWithAAD actually writes")

	plain, err := sharedcrypto.Encrypt(key, []byte("x"))
	require.NoError(t, err)
	assert.NotEqual(t, vaultAADMarkerV2, plain[:len(vaultAADMarkerV2)],
		"a legacy value must NOT carry the marker, or the two paths cannot be told apart")
}

// TestReencryptVaultSecret_BoundValue is the unit-level regression for the
// defect. A context-bound (enc:v2:) secret must rotate. The pre-fix code called
// crypto.Decrypt here, which opens with aad=nil, failed the GCM tag check, and
// reported the row as already rotated.
func TestReencryptVaultSecret_BoundValue(t *testing.T) {
	oldKey, newKey := randomKey(t), randomKey(t)
	aad := vaultSecretAAD("org-1", "secret-1")
	plain := []byte("the very secret password")

	stored, err := sharedcrypto.EncryptWithAAD(oldKey, plain, aad)
	require.NoError(t, err)

	newCT, outcome, err := reencryptVaultSecret(oldKey, newKey, stored, aad)
	require.NoError(t, err)
	require.Equal(t, outcomeRotated, outcome,
		"an enc:v2: secret must rotate — reporting it as already-rotated is the defect")

	// Forwards: readable under the new key with the same AAD.
	got, err := sharedcrypto.DecryptWithAAD(newKey, newCT, aad)
	require.NoError(t, err)
	assert.Equal(t, plain, got)

	// Backwards: NOT readable under the old key. Without this half, a no-op
	// rotation would also pass.
	_, err = sharedcrypto.DecryptWithAAD(oldKey, newCT, aad)
	assert.Error(t, err, "old key must no longer open the rotated value")

	// The context binding must survive rotation, not be silently dropped.
	assert.Equal(t, vaultAADMarkerV2, newCT[:len(vaultAADMarkerV2)])
	_, err = sharedcrypto.DecryptWithAAD(newKey, newCT, vaultSecretAAD("org-1", "other-secret"))
	assert.Error(t, err, "rotated value must stay bound to its own (org, secret) context")
}

// TestReencryptVaultSecret_LegacyIsUpgraded covers the second stored format:
// a marker-less legacy row rotates AND gains the ADR-0059 binding, which is
// that ADR's lazy upgrade ("beim nächsten Write") — a rotation is a full
// rewrite of the row and both identifiers are known here.
func TestReencryptVaultSecret_LegacyIsUpgraded(t *testing.T) {
	oldKey, newKey := randomKey(t), randomKey(t)
	aad := vaultSecretAAD("org-1", "secret-1")
	plain := []byte("legacy secret")

	stored, err := sharedcrypto.Encrypt(oldKey, plain)
	require.NoError(t, err)

	newCT, outcome, err := reencryptVaultSecret(oldKey, newKey, stored, aad)
	require.NoError(t, err)
	require.Equal(t, outcomeRotated, outcome)
	assert.Equal(t, vaultAADMarkerV2, newCT[:len(vaultAADMarkerV2)], "legacy row must be upgraded to enc:v2:")

	got, err := sharedcrypto.DecryptWithAAD(newKey, newCT, aad)
	require.NoError(t, err)
	assert.Equal(t, plain, got)
	_, err = sharedcrypto.Decrypt(oldKey, newCT)
	assert.Error(t, err)
}

// TestReencryptVaultSecret_AlreadyRotated: both formats must be recognised as
// already-carried-across when they open under the NEW key. This is what makes
// re-running an interrupted rotation safe rather than fatal.
func TestReencryptVaultSecret_AlreadyRotated(t *testing.T) {
	oldKey, newKey := randomKey(t), randomKey(t)
	aad := vaultSecretAAD("org-1", "secret-1")

	boundUnderNew, err := sharedcrypto.EncryptWithAAD(newKey, []byte("v"), aad)
	require.NoError(t, err)
	_, outcome, err := reencryptVaultSecret(oldKey, newKey, boundUnderNew, aad)
	require.NoError(t, err)
	assert.Equal(t, outcomeAlreadyNewKey, outcome)

	legacyUnderNew, err := sharedcrypto.Encrypt(newKey, []byte("v"))
	require.NoError(t, err)
	_, outcome, err = reencryptVaultSecret(oldKey, newKey, legacyUnderNew, aad)
	require.NoError(t, err)
	assert.Equal(t, outcomeAlreadyNewKey, outcome)
}

// TestReencryptVaultSecret_UnknownIsUnreadable: a value under a third key, and
// a value bound to a DIFFERENT context, are both unreadable — never silently
// skipped. The wrong-AAD case matters because it is indistinguishable from a
// wrong key at the GCM layer, which is precisely why the old code mistook every
// correctly-bound secret for an already-rotated one.
func TestReencryptVaultSecret_UnknownIsUnreadable(t *testing.T) {
	oldKey, newKey, stranger := randomKey(t), randomKey(t), randomKey(t)
	aad := vaultSecretAAD("org-1", "secret-1")

	underStranger, err := sharedcrypto.EncryptWithAAD(stranger, []byte("v"), aad)
	require.NoError(t, err)
	_, outcome, err := reencryptVaultSecret(oldKey, newKey, underStranger, aad)
	require.NoError(t, err)
	assert.Equal(t, outcomeUnreadable, outcome)

	wrongContext, err := sharedcrypto.EncryptWithAAD(oldKey, []byte("v"), vaultSecretAAD("org-9", "secret-9"))
	require.NoError(t, err)
	_, outcome, err = reencryptVaultSecret(oldKey, newKey, wrongContext, aad)
	require.NoError(t, err)
	assert.Equal(t, outcomeUnreadable, outcome)
}

// TestStageResultBucketsAreExhaustive pins the accounting invariant that makes
// a silent skip structurally impossible: every examined row must land in
// exactly one bucket. main.go fails the run when this does not hold.
func TestStageResultBucketsAreExhaustive(t *testing.T) {
	res := stageResult{Examined: 4, Rotated: 1, AlreadyNewKey: 1, NoCiphertext: 1}
	res.appendUnreadable("row-1")
	assert.True(t, res.balanced())

	lost := stageResult{Examined: 5, Rotated: 1}
	assert.False(t, lost.balanced(), "a stage that drops rows must not look healthy")
}

// TestErrUnreadableRows_NamesRows: the error must name the offending rows.
// "3 rows failed" sends an operator hunting; the ids are the whole point.
func TestErrUnreadableRows_NamesRows(t *testing.T) {
	var res stageResult
	res.Examined = 2
	res.appendUnreadable("row-a")
	res.appendUnreadable("row-b")

	err := res.errUnreadableRows("so_secrets.encrypted_value")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "row-a")
	assert.Contains(t, err.Error(), "row-b")
	assert.Contains(t, err.Error(), "so_secrets.encrypted_value")
	assert.Contains(t, err.Error(), "2 of 2")

	var clean stageResult
	clean.Examined = 3
	clean.Rotated = 3
	assert.NoError(t, clean.errUnreadableRows("t"))
}

// TestErrUnreadableRows_CapsEnumeration keeps the count exact while truncating
// the list, so a mass failure produces a usable message rather than a wall.
func TestErrUnreadableRows_CapsEnumeration(t *testing.T) {
	var res stageResult
	res.Examined = 100
	for i := range 100 {
		res.appendUnreadable(string(rune('a'+i%26)) + string(rune('0'+i%10)))
	}
	assert.Equal(t, 100, res.Unreadable, "the count must stay exact")
	assert.Len(t, res.UnreadableIDs, maxNamedUnreadable)
	assert.Contains(t, res.errUnreadableRows("t").Error(), "80 weitere")
}
