// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

//go:build integration

package auth

import (
	"context"

	"github.com/matharnica/vakt/internal/config"
)

// OIDCLoginForTest is the integration-test twin of the helper in
// oidc_export_test.go: internal/integration_test lives in another package and
// cannot see _test.go files. Compiled only with -tags integration, never into
// the production binary. It bypasses licence, state and browser binding.
func (s *Service) OIDCLoginForTest(ctx context.Context, cfg *config.Config, code, deviceHint string) (*AuthResponse, error) {
	return s.oidcLoginEnv(ctx, cfg, code, deviceHint)
}

// DirectSAMLLoginForTest reaches the direct-SAML provisioning as it runs after
// the assertion's signature, audience and request binding were verified
// (saml_direct.go). orgID is the organisation whose SAML config matched.
// Integration-test only (-tags integration), never in the production binary.
func (s *Service) DirectSAMLLoginForTest(ctx context.Context, orgID, nameID, email, displayName string, jit bool) (*AuthResponse, error) {
	return s.provisionSAMLUser(ctx, orgID, nameID, email, displayName, "ua", jit)
}
