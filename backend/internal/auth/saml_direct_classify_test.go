// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"errors"
	"testing"
)

// R1-W8C-N1(c): a genuine load error (config row present but unreadable) must
// fail closed and be told apart from "not configured" — the former is logged as
// an error. Since story sso-lauffaehig Teil C neither falls through to the
// Casdoor proxy any more: both end in sso_unavailable (C-11), the proxy keeps
// its own route POST /auth/saml/callback.
func TestClassifySAMLDirect(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *OrgSAMLConfig
		loadErr error
		want    samlDirectMode
	}{
		{
			name:    "load error must fail closed, not fall through",
			cfg:     nil,
			loadErr: errors.New("decrypt private key: cipher: message authentication failed"),
			want:    samlDirectLoadError,
		},
		{
			name:    "not configured (nil cfg, nil err): SAML not offered",
			cfg:     nil,
			loadErr: nil,
			want:    samlDirectNotConfigured,
		},
		{
			name:    "config present but disabled: SAML not offered",
			cfg:     &OrgSAMLConfig{Enabled: false},
			loadErr: nil,
			want:    samlDirectNotConfigured,
		},
		{
			name:    "enabled config is used locally",
			cfg:     &OrgSAMLConfig{Enabled: true},
			loadErr: nil,
			want:    samlDirectUse,
		},
		{
			name:    "load error wins even if a stale cfg is also present",
			cfg:     &OrgSAMLConfig{Enabled: true},
			loadErr: errors.New("boom"),
			want:    samlDirectLoadError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := classifySAMLDirect(tt.cfg, tt.loadErr); got != tt.want {
				t.Fatalf("classifySAMLDirect() = %v, want %v", got, tt.want)
			}
		})
	}
}
