// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"bytes"
	"crypto/rand"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
)

func testMasterKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, 32)
	_, err := rand.Read(k)
	require.NoError(t, err)
	return k
}

func testSAMLKeyPEM(t *testing.T) string {
	t.Helper()
	_, keyPEM, err := GenerateSAMLCert("test-org")
	require.NoError(t, err)
	return keyPEM
}

func TestSealSAMLKey_roundTripIsNotPlaintext(t *testing.T) {
	master := testMasterKey(t)
	keyPEM := testSAMLKeyPEM(t)

	sealed, err := SealSAMLKey(master, keyPEM)
	require.NoError(t, err)
	assert.False(t, bytes.Contains(sealed, []byte("PRIVATE KEY")), "sealed value must not contain the PEM")
	assert.False(t, bytes.HasPrefix(sealed, []byte("-----BEGIN")), "sealed value must not be a PEM")

	got, legacy, err := OpenSAMLKey(master, sealed)
	require.NoError(t, err)
	assert.False(t, legacy)
	assert.Equal(t, keyPEM, got)
}

func TestOpenSAMLKey_legacyPlaintextIsRecognised(t *testing.T) {
	master := testMasterKey(t)
	keyPEM := testSAMLKeyPEM(t)

	got, legacy, err := OpenSAMLKey(master, []byte(keyPEM))
	require.NoError(t, err)
	assert.True(t, legacy, "a plaintext PEM row must be flagged for re-sealing")
	assert.Equal(t, keyPEM, got)
}

func TestOpenSAMLKey_wrongMasterKeyIsAnError(t *testing.T) {
	keyPEM := testSAMLKeyPEM(t)
	sealed, err := SealSAMLKey(testMasterKey(t), keyPEM)
	require.NoError(t, err)

	got, legacy, err := OpenSAMLKey(testMasterKey(t), sealed)
	require.Error(t, err)
	assert.False(t, legacy)
	assert.Empty(t, got, "a wrong key must never yield a value")
}

func TestOpenSAMLKey_garbageIsAnErrorNotPlaintext(t *testing.T) {
	// A non-PEM value that no key opens must not be passed through.
	_, legacy, err := OpenSAMLKey(testMasterKey(t), []byte("-----BEGIN not a pem block"))
	require.Error(t, err)
	assert.False(t, legacy)
}

func TestOpenSAMLKey_rawMasterLegacyCiphertextStillOpens(t *testing.T) {
	master := testMasterKey(t)
	keyPEM := testSAMLKeyPEM(t)
	ct, err := sharedcrypto.Encrypt(master, []byte(keyPEM)) // pre-ADR-0038 format
	require.NoError(t, err)

	got, legacy, err := OpenSAMLKey(master, ct)
	require.NoError(t, err)
	assert.False(t, legacy)
	assert.Equal(t, keyPEM, got)
}

func TestSealSAMLKey_noMasterKeyRefusesInsteadOfPlaintext(t *testing.T) {
	_, err := SealSAMLKey(nil, testSAMLKeyPEM(t))
	require.ErrorIs(t, err, ErrSAMLKeyNoMasterKey)
	_, err = SealSAMLKey(make([]byte, 16), testSAMLKeyPEM(t))
	require.ErrorIs(t, err, ErrSAMLKeyNoMasterKey)
}

func TestOpenSAMLKey_emptyIsUnconfigured(t *testing.T) {
	got, legacy, err := OpenSAMLKey(testMasterKey(t), nil)
	require.NoError(t, err)
	assert.False(t, legacy)
	assert.Empty(t, got)
}
