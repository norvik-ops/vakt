// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package main

import (
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
)

// TestReencryptCloudConfig_AWS exercises the AWS-shape (secret_access_key
// is the encrypted sub-field) end-to-end: seed JSONB with ciphertext under
// the old key, rotate, recover plaintext under the new key.
func TestReencryptCloudConfig_AWS(t *testing.T) {
	oldKey := randomKey(t)
	newKey := randomKey(t)
	plain := []byte("AKIAEXAMPLESECRET01234567890")
	ctOld, err := sharedcrypto.Encrypt(oldKey, plain)
	require.NoError(t, err)

	cfgJSON, err := json.Marshal(map[string]any{
		"access_key_id":     "AKIAACCESSKEYIDV1",
		"secret_access_key": hex.EncodeToString(ctOld),
		"region":            "eu-central-1",
		"account_id":        "123456789012",
	})
	require.NoError(t, err)

	out, outcome, err := reencryptCloudConfig(string(cfgJSON), "secret_access_key", oldKey, newKey)
	require.NoError(t, err)
	require.Equal(t, outcomeRotated, outcome)

	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Equal(t, "eu-central-1", got["region"])
	ctNewHex, ok := got["secret_access_key"].(string)
	require.True(t, ok)
	ctNew, err := hex.DecodeString(ctNewHex)
	require.NoError(t, err)
	plainRecovered, err := sharedcrypto.Decrypt(newKey, ctNew)
	require.NoError(t, err)
	assert.Equal(t, plain, plainRecovered)
}

// TestReencryptCloudConfig_MissingFieldHasNoCiphertext: an aws config without a
// secret_access_key carries nothing to rotate. That is PROOF there is no secret,
// which is the opposite of "we could not read it" — the two must not collapse
// into one bucket, or a corrupt row hides among the harmless ones.
func TestReencryptCloudConfig_MissingFieldHasNoCiphertext(t *testing.T) {
	oldKey := randomKey(t)
	newKey := randomKey(t)
	cfgJSON := `{"access_key_id":"X","region":"eu"}`

	out, outcome, err := reencryptCloudConfig(cfgJSON, "secret_access_key", oldKey, newKey)
	require.NoError(t, err)
	assert.Equal(t, outcomeNoCiphertext, outcome)
	assert.NotEqual(t, outcomeUnreadable, outcome, "an absent field is not a corrupt field")
	assert.Empty(t, out)
}

// TestReencryptCloudConfig_AlreadyRotated: ciphertext under the new key (= a
// re-run after an interrupted rotation) is left alone and reported as already
// rotated, NOT as unreadable. This is what makes re-running the tool safe.
func TestReencryptCloudConfig_AlreadyRotated(t *testing.T) {
	oldKey := randomKey(t)
	newKey := randomKey(t)
	ctAlready, err := sharedcrypto.Encrypt(newKey, []byte("foo"))
	require.NoError(t, err)
	cfgJSON, err := json.Marshal(map[string]any{
		"secret_access_key": hex.EncodeToString(ctAlready),
	})
	require.NoError(t, err)

	_, outcome, err := reencryptCloudConfig(string(cfgJSON), "secret_access_key", oldKey, newKey)
	require.NoError(t, err)
	assert.Equal(t, outcomeAlreadyNewKey, outcome, "ciphertext under new key must not be re-encrypted again")
}

// TestReencryptCloudConfig_InvalidHexIsUnreadable: a non-hex value in a field
// documented as hex(ciphertext) is corrupt. It must be reported as UNREADABLE
// (which fails the run and names the row), never as "nothing to do" — that
// conflation is how an unrotated secret used to slip through unnoticed.
func TestReencryptCloudConfig_InvalidHexIsUnreadable(t *testing.T) {
	oldKey := randomKey(t)
	newKey := randomKey(t)
	cfgJSON := `{"secret_access_key":"not-hex!!"}`

	_, outcome, err := reencryptCloudConfig(cfgJSON, "secret_access_key", oldKey, newKey)
	require.NoError(t, err)
	assert.Equal(t, outcomeUnreadable, outcome)
	assert.NotEqual(t, outcomeNoCiphertext, outcome, "corrupt must not be reported as empty")
}

// TestReencryptCloudConfig_PreservesOtherFields makes sure the rotation
// leaves the rest of the JSON untouched — region, account_id, etc.
func TestReencryptCloudConfig_PreservesOtherFields(t *testing.T) {
	oldKey := randomKey(t)
	newKey := randomKey(t)
	plain := []byte("x")
	ctOld, _ := sharedcrypto.Encrypt(oldKey, plain)
	cfgJSON, _ := json.Marshal(map[string]any{
		"secret_access_key": hex.EncodeToString(ctOld),
		"access_key_id":     "AKIA",
		"region":            "ap-south-1",
		"account_id":        "999",
	})

	out, outcome, err := reencryptCloudConfig(string(cfgJSON), "secret_access_key", oldKey, newKey)
	require.NoError(t, err)
	require.Equal(t, outcomeRotated, outcome)

	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Equal(t, "AKIA", got["access_key_id"])
	assert.Equal(t, "ap-south-1", got["region"])
	assert.Equal(t, "999", got["account_id"])
}
