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
