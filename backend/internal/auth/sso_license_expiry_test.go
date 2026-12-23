// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/matharnica/vakt/internal/config"
	"github.com/matharnica/vakt/internal/license"
)

// A key parsed while still valid carries Expired == false for the rest of the
// process. Once its ExpiresAt is in the past, SSO must be closed all the same —
// before the fix, a running instance kept SSO open until the next restart.
func TestSSOLicensed_KeyRanOutWhileRunning(t *testing.T) {
	cfg := &config.Config{}
	future := time.Now().Add(time.Hour)
	past := time.Now().Add(-time.Second)
	live := &license.License{Tier: "pro", Features: []string{license.FeatureSSO, license.FeatureSAMLAuth}, ExpiresAt: &future}
	ranOut := &license.License{Tier: "pro", Features: []string{license.FeatureSSO, license.FeatureSAMLAuth}, ExpiresAt: &past}

	assert.True(t, ssoLicensed(cfg, live), "control: valid key opens OIDC")
	assert.True(t, samlLicensed(cfg, live), "control: valid key opens SAML")
	assert.False(t, ranOut.Expired, "precondition: field as parse() set it before expiry")
	assert.False(t, ssoLicensed(cfg, ranOut), "OIDC gesperrt nach Ablauf")
	assert.False(t, samlLicensed(cfg, ranOut), "SAML gesperrt nach Ablauf")
}
