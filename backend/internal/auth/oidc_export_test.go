// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

//go:build !integration

package auth

import (
	"context"

	"github.com/matharnica/vakt/internal/config"
)

// OIDCLoginForTest reaches the provisioning part of the OIDC login without
// licence, state and browser binding. Test-only: production code goes through
// BeginOIDCLogin/CompleteOIDCLogin. With -tags integration the same helper
// comes from oidc_testhook_integration.go instead.
func (s *Service) OIDCLoginForTest(ctx context.Context, cfg *config.Config, code, deviceHint string) (*AuthResponse, error) {
	return s.oidcLoginEnv(ctx, cfg, code, deviceHint)
}
