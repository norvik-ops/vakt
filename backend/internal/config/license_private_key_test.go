// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matharnica/vakt/internal/config"
)

// Nur ein Erkennungsmuster, kein Schlüssel: Die Tests prüfen, dass der Inhalt
// durchgereicht wird und in keiner Fehlermeldung auftaucht.
const keyMarker = "TEST-SIGNING-KEY-MATERIAL"

func writeKeyFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "license_private_key")
	if err := os.WriteFile(p, []byte(content), 0o400); err != nil {
		t.Fatal(err)
	}
	return p
}

// Der Signaturschlüssel soll als Datei in den Container kommen (R1-SA22-07):
// als Umgebungsvariable steht er in `docker inspect` und in config.v2.json.
func TestLoadLicensePrivateKey(t *testing.T) {
	tests := []struct {
		name    string
		env     string
		file    func(t *testing.T) string
		want    string
		wantErr string
	}{
		{
			name: "nur Datei: Inhalt ohne umgebende Leerzeichen",
			file: func(t *testing.T) string { return writeKeyFile(t, "\n"+keyMarker+"\n") },
			want: keyMarker,
		},
		{
			name: "nur Variable: bisheriges Verhalten",
			env:  keyMarker,
			want: keyMarker,
		},
		{
			name: "keins von beiden: leer, kein Fehler (api und worker brauchen keinen Schlüssel)",
			want: "",
		},
		{
			name:    "beide gesetzt: Fehler statt stiller Wahl",
			env:     keyMarker,
			file:    func(t *testing.T) string { return writeKeyFile(t, keyMarker) },
			wantErr: "both VAKT_LICENSE_PRIVATE_KEY and VAKT_LICENSE_PRIVATE_KEY_FILE are set",
		},
		{
			name:    "Datei leer: Fehler",
			file:    func(t *testing.T) string { return writeKeyFile(t, " \n") },
			wantErr: "is empty",
		},
		{
			name:    "Datei fehlt: Fehler",
			file:    func(t *testing.T) string { return filepath.Join(t.TempDir(), "fehlt") },
			wantErr: "cannot read VAKT_LICENSE_PRIVATE_KEY_FILE",
		},
		{
			name:    "relativer Pfad: Fehler",
			file:    func(t *testing.T) string { return "secrets/license_private_key" },
			wantErr: "must be an absolute path",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := ""
			if tc.file != nil {
				path = tc.file(t)
			}
			t.Setenv("VAKT_LICENSE_PRIVATE_KEY", tc.env)
			t.Setenv("VAKT_LICENSE_PRIVATE_KEY_FILE", path)

			got, err := config.LoadLicensePrivateKey()
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("want error containing %q, got nil (value len %d)", tc.wantErr, len(got))
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %q, want it to contain %q", err, tc.wantErr)
				}
				if strings.Contains(err.Error(), keyMarker) {
					t.Fatalf("error message leaks key material: %q", err)
				}
				if got != "" {
					t.Fatalf("on error the key must be empty, got len %d", len(got))
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("key = %q, want %q", got, tc.want)
			}
		})
	}
}

// Load() muss denselben Weg nehmen — sonst liest billing die Datei nie.
func TestLoad_LicensePrivateKeyFromFile(t *testing.T) {
	t.Setenv("VAKT_DB_URL", "postgres://localhost/vakt")
	t.Setenv("VAKT_SECRET_KEY", "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")
	t.Setenv("VAKT_LICENSE_PRIVATE_KEY", "")
	t.Setenv("VAKT_LICENSE_PRIVATE_KEY_FILE", writeKeyFile(t, keyMarker+"\n"))

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() returned error: %v", err)
	}
	if cfg.LicensePrivateKey != keyMarker {
		t.Fatalf("LicensePrivateKey = %q, want %q", cfg.LicensePrivateKey, keyMarker)
	}
}

func TestLoad_LicensePrivateKeyBothSetFails(t *testing.T) {
	t.Setenv("VAKT_DB_URL", "postgres://localhost/vakt")
	t.Setenv("VAKT_SECRET_KEY", "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")
	t.Setenv("VAKT_LICENSE_PRIVATE_KEY", keyMarker)
	t.Setenv("VAKT_LICENSE_PRIVATE_KEY_FILE", writeKeyFile(t, keyMarker))

	if _, err := config.Load(); err == nil {
		t.Fatal("Load() must fail when the key is configured twice")
	} else if strings.Contains(err.Error(), keyMarker) {
		t.Fatalf("error message leaks key material: %q", err)
	}
}
