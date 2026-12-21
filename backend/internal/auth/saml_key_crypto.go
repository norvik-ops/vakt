// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"bytes"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"

	"github.com/rs/zerolog/log"

	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
)

// org_saml_configs.key_pem holds the SP's RSA private key. It is sealed with
// the HKDF-derived "vakt-saml-v1" sub-key of VAKT_SECRET_KEY (ADR-0038).
//
// SealSAMLKey and OpenSAMLKey are the ONLY way the key is written and read —
// the admin settings path (admin.Service) and the login path
// (LoadOrgSAMLConfig) both go through them, so the two can never again disagree
// about the storage format. They did until 2026-12-21: the admin repository
// stored the PEM in plaintext while the login path expected ciphertext, so
// SAML configured in the UI never started and the private key sat readable in
// every DB dump and backup.

// ErrSAMLKeyNoMasterKey is returned when no valid 32-byte master key is
// available. The key is then NOT stored — there is no plaintext fallback.
var ErrSAMLKeyNoMasterKey = errors.New("saml: no valid master key — SP private key cannot be stored or read")

// SealSAMLKey encrypts an SP private key PEM for storage in
// org_saml_configs.key_pem.
func SealSAMLKey(masterKey []byte, keyPEM string) ([]byte, error) {
	if len(masterKey) != 32 {
		return nil, ErrSAMLKeyNoMasterKey
	}
	if keyPEM == "" {
		return nil, errors.New("saml: empty private key")
	}
	ct, err := sharedcrypto.Encrypt(samlServiceKey(masterKey), []byte(keyPEM))
	if err != nil {
		return nil, fmt.Errorf("saml: encrypt private key: %w", err)
	}
	return ct, nil
}

// OpenSAMLKey decrypts a stored org_saml_configs.key_pem value.
//
// legacyPlain is true when the stored value is a plaintext PEM private key
// (written by the admin path before 2026-12-21). The caller must re-seal and
// write it back. Ciphertext is always tried first; a value only counts as
// legacy plaintext if no key opens it AND it parses as a PEM private key —
// so a ciphertext under a wrong master key is an error, never "plaintext".
//
// An empty stored value returns "", false, nil (no key yet).
func OpenSAMLKey(masterKey, stored []byte) (keyPEM string, legacyPlain bool, err error) {
	if len(stored) == 0 {
		return "", false, nil
	}
	if len(masterKey) != 32 {
		return "", false, ErrSAMLKeyNoMasterKey
	}
	if plain, decErr := sharedcrypto.Decrypt(samlServiceKey(masterKey), stored); decErr == nil {
		return string(plain), false, nil
	}
	// Pre-ADR-0038 rows were sealed with the raw master key; cmd/rotate-key
	// migrates them. Keep reading them until then.
	if plain, decErr := sharedcrypto.Decrypt(masterKey, stored); decErr == nil {
		log.Warn().Msg("saml: decrypted private key with legacy raw master — run cmd/rotate-key to migrate")
		return string(plain), false, nil
	}
	if isPlainPEMPrivateKey(stored) {
		return string(stored), true, nil
	}
	return "", false, errors.New("saml: decrypt private key: no known key opens the stored value")
}

// isPlainPEMPrivateKey reports whether b is an unencrypted PEM private key
// block — the shape the old admin path stored.
func isPlainPEMPrivateKey(b []byte) bool {
	if !bytes.HasPrefix(bytes.TrimSpace(b), []byte("-----BEGIN")) {
		return false
	}
	block, _ := pem.Decode(b)
	return block != nil && strings.Contains(block.Type, "PRIVATE KEY")
}
