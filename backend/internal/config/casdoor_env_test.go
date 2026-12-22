// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package config

import (
	"reflect"
	"testing"
)

// A-10 (story sso-lauffaehig): OIDC via CASDOOR_* is either complete or off.
// A partial set names exactly the missing variables; none set is not a
// misconfiguration (SSO simply not used) and must not warn.
func TestCasdoorEnvMissing(t *testing.T) {
	full := Config{CasdoorURL: "https://auth.example.test", CasdoorClientID: "id", CasdoorClientSecret: "s"}
	cases := []struct {
		name string
		cfg  Config
		want []string
	}{
		{"alle gesetzt", full, nil},
		{"keine gesetzt", Config{}, nil},
		{"nur Leerzeichen zählt als fehlend", Config{CasdoorURL: "  ", CasdoorClientID: "id", CasdoorClientSecret: "s"}, []string{"CASDOOR_URL"}},
		{"ohne Client-ID", Config{CasdoorURL: full.CasdoorURL, CasdoorClientSecret: "s"}, []string{"CASDOOR_CLIENT_ID"}},
		{"ohne Secret", Config{CasdoorURL: full.CasdoorURL, CasdoorClientID: "id"}, []string{"CASDOOR_CLIENT_SECRET"}},
		{"nur URL", Config{CasdoorURL: full.CasdoorURL}, []string{"CASDOOR_CLIENT_ID", "CASDOOR_CLIENT_SECRET"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.CasdoorEnvMissing(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("CasdoorEnvMissing() = %v, want %v", got, tc.want)
			}
		})
	}
}

// A-12: JIT provisioning is off unless CASDOOR_JIT_PROVISIONING is exactly "true".
func TestLoad_casdoorJITDefaultsOff(t *testing.T) {
	t.Setenv("VAKT_DB_URL", "postgres://u:p@localhost:5432/db?sslmode=disable")
	t.Setenv("VAKT_SECRET_KEY", "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2")
	for value, want := range map[string]bool{"": false, "false": false, "1": false, "yes": false, "true": true} {
		t.Setenv("CASDOOR_JIT_PROVISIONING", value)
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.CasdoorJITProvisioning != want {
			t.Errorf("CASDOOR_JIT_PROVISIONING=%q → %v, want %v", value, cfg.CasdoorJITProvisioning, want)
		}
	}
}
