// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package admin

import (
	"context"
	"fmt"

	"github.com/matharnica/vakt/internal/auth"
)

// The SP private key in org_saml_configs.key_pem is sealed with
// auth.SealSAMLKey before it reaches the repository — the same helper the
// login path (auth.LoadOrgSAMLConfig) opens it with. Until 2026-12-21 this
// path stored the PEM in plaintext; the login path could not open it, so SAML
// configured in the UI never started.

// UpsertOrgSAMLConfig saves the SAML SP settings. An existing keypair is kept
// (a legacy plaintext key is sealed on the way); without one a new self-signed
// keypair is generated. Without a master key nothing is written.
func (s *Service) UpsertOrgSAMLConfig(ctx context.Context, orgID, entityID, acsURL, idpMetadata string, enabled, jitProvisioning bool) error {
	if len(s.masterKey) != 32 {
		return auth.ErrSAMLKeyNoMasterKey
	}
	existingCert, existingKey, err := s.repo.GetSAMLKeyMaterial(ctx, orgID)
	if err != nil {
		return fmt.Errorf("upsert saml config: %w", err)
	}

	certPEM := string(existingCert)
	var keyEnc []byte
	if certPEM != "" && len(existingKey) > 0 {
		plain, legacyPlain, openErr := auth.OpenSAMLKey(s.masterKey, existingKey)
		if openErr != nil {
			// Do not silently replace a key we cannot read — the IdP trusts
			// the current cert. The admin regenerates explicitly instead.
			return fmt.Errorf("upsert saml config: existing key: %w", openErr)
		}
		keyEnc = existingKey
		if legacyPlain {
			if keyEnc, err = auth.SealSAMLKey(s.masterKey, plain); err != nil {
				return fmt.Errorf("upsert saml config: %w", err)
			}
		}
	} else {
		var keyPEM string
		certPEM, keyPEM, err = generateSAMLCertForRepo(orgID)
		if err != nil {
			return fmt.Errorf("upsert saml config: generate cert: %w", err)
		}
		if keyEnc, err = auth.SealSAMLKey(s.masterKey, keyPEM); err != nil {
			return fmt.Errorf("upsert saml config: %w", err)
		}
	}

	return s.repo.UpsertOrgSAMLConfig(ctx, orgID, entityID, acsURL, idpMetadata, certPEM, keyEnc, enabled, jitProvisioning)
}

// RegenerateSAMLCert generates a new self-signed keypair, stores the sealed
// key and returns only the public cert PEM for the admin UI.
func (s *Service) RegenerateSAMLCert(ctx context.Context, orgID string) (string, error) {
	if len(s.masterKey) != 32 {
		return "", auth.ErrSAMLKeyNoMasterKey
	}
	certPEM, keyPEM, err := generateSAMLCertForRepo(orgID)
	if err != nil {
		return "", err
	}
	keyEnc, err := auth.SealSAMLKey(s.masterKey, keyPEM)
	if err != nil {
		return "", err
	}
	if err := s.repo.UpdateSAMLCert(ctx, orgID, certPEM, keyEnc); err != nil {
		return "", err
	}
	return certPEM, nil
}
