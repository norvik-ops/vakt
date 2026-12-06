// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"
)

func privatePEM(t *testing.T, priv *ecdsa.PrivateKey) string {
	t.Helper()
	der, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))
}

// The billing process checks its signing key at startup. A key that does not
// parse, or that belongs to a different public key than the one built into the
// release, signs licences no customer instance accepts — and nobody notices
// until the first sale. Moving the key from an env var into a file (R1-SA22-07)
// is exactly the step where that can go wrong (quotes, wrong file).
func TestCheckSigningKey(t *testing.T) {
	priv, restore := setupTestKeys(t)
	defer restore()

	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	good := privatePEM(t, priv)

	tests := []struct {
		name    string
		pem     string
		wantErr string
	}{
		{name: "matching key, real newlines", pem: good},
		{name: "matching key, literal \\n as stored in .env", pem: strings.ReplaceAll(good, "\n", `\n`)},
		{name: "matching key without trailing newline", pem: strings.TrimSpace(good)},
		{name: "foreign key", pem: privatePEM(t, other), wantErr: "does not match"},
		{name: "no PEM at all", pem: "not a key", wantErr: "no PEM block"},
		{name: "empty", pem: "", wantErr: "no PEM block"},
		{name: "public key instead of private key", pem: publicKeyPEM, wantErr: "parse private key"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckSigningKey(tc.pem)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("want error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), "PRIVATE KEY") {
				t.Fatalf("error message echoes key material: %q", err)
			}
		})
	}
}

// A broken build key must not be reported as a matching signing key.
func TestCheckSigningKey_BrokenBuildKey(t *testing.T) {
	priv, restore := setupTestKeys(t)
	defer restore()
	good := privatePEM(t, priv)

	old := publicKeyPEM
	publicKeyPEM = "not-a-pem"
	defer func() { publicKeyPEM = old }()

	if err := CheckSigningKey(good); err == nil {
		t.Fatal("want error when the built-in public key cannot be loaded")
	}
}
