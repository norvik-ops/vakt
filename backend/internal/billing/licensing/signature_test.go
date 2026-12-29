// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package licensing

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// stubSignatures ist eine SignatureSource für die Tests.
type stubSignatures struct {
	sig   string
	ok    bool
	err   error
	sleep bool // wartet, bis der Kontext abläuft
}

func (s stubSignatures) CurrentSignature(ctx context.Context) (string, bool, error) {
	if s.sleep {
		<-ctx.Done()
		return "", false, ctx.Err()
	}
	return s.sig, s.ok, s.err
}

const customSig = "Beste Grüße\nTest"

// Standard laut Entscheid 2026-12-29: zusammengeschrieben, mit Kontaktzeile.
func TestDefaultSignatureWording(t *testing.T) {
	want := "Viele Grüße\nStefan\nNorvikOps\nvakt.norvikops.de · hello@norvikops.de"
	if DefaultSignature != want {
		t.Fatalf("DefaultSignature = %q, erwartet %q", DefaultSignature, want)
	}
	if strings.Contains(DefaultSignature, "Norvik Ops") {
		t.Fatal("Standardsignatur in alter Schreibweise")
	}
}

func TestSignedAppendsAfterOneBlankLine(t *testing.T) {
	for _, text := range []string{"Hallo,\n\nText.\n", "Hallo,\n\nText.", "Hallo,\n\nText.\n\n\n", "Hallo,\r\n\r\nText.\r\n"} {
		got := Signed(text, customSig)
		if !strings.HasSuffix(got, "Text.\n\n"+customSig+"\n") {
			t.Errorf("Signed(%q) = %q", text, got)
		}
		if strings.Contains(got, "\n\n\n") {
			t.Errorf("Signed(%q) hat eine doppelte Leerzeile: %q", text, got)
		}
	}
}

// AK 5: Der Versand scheitert nie an der Signatur. Jede Störung der Quelle ergibt
// die Standardsignatur, und das Log nennt den gespeicherten Text nicht.
func TestSignatureFallsBackToDefault(t *testing.T) {
	old := signatureTimeout
	signatureTimeout = 50 * time.Millisecond
	t.Cleanup(func() { signatureTimeout = old })

	var buf bytes.Buffer
	oldLog := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = oldLog })

	for name, tc := range map[string]struct {
		iss  *Issuer
		want string
		warn bool
	}{
		"nil Issuer":           {nil, DefaultSignature, false},
		"ohne Quelle":          {NewIssuer("", SMTPConfig{}), DefaultSignature, false},
		"nichts gespeichert":   {withSource(stubSignatures{}), DefaultSignature, false},
		"zurückgesetzt/leer":   {withSource(stubSignatures{sig: "  ", ok: true}), DefaultSignature, false},
		"Lesefehler":           {withSource(stubSignatures{sig: "GEHEIM-SIGNATUR", err: errors.New("conn closed")}), DefaultSignature, true},
		"Datenbank hängt":      {withSource(stubSignatures{sleep: true}), DefaultSignature, true},
		"eigene Signatur gilt": {withSource(stubSignatures{sig: customSig, ok: true}), customSig, false},
	} {
		t.Run(name, func(t *testing.T) {
			buf.Reset()
			start := time.Now()
			if got := tc.iss.Signature(); got != tc.want {
				t.Fatalf("Signature() = %q, erwartet %q", got, tc.want)
			}
			if time.Since(start) > time.Second {
				t.Fatal("Signature() wartet zu lange auf die Quelle")
			}
			out := buf.String()
			if tc.warn && !strings.Contains(out, `"level":"warn"`) {
				t.Errorf("keine Warnung im Log: %s", out)
			}
			if strings.Contains(out, "GEHEIM-SIGNATUR") {
				t.Errorf("Signaturtext im Log: %s", out)
			}
		})
	}
}

func withSource(s SignatureSource) *Issuer {
	i := NewIssuer("", SMTPConfig{})
	i.SetSignatureSource(s)
	return i
}

// AK 3 und 4 für die Mails 1–3: ohne gespeicherte Signatur der Standard, mit
// gespeicherter genau diese — und Schlüssel, Token und Datum unverändert.
func TestLicenceMailsEndWithTheSignature(t *testing.T) {
	expires := time.Date(2027, 3, 4, 12, 0, 0, 0, time.UTC)
	const token = "bb2e9d02-0000-4000-8000-00000000abcd"
	base := ForLicence(token, "Beispiel GmbH", "k@example.com", "year")
	for name, l := range map[string]LicenceRequest{
		"1 first_invoice": base.AsTrial(),
		"2 full_key":      base,
		"3 seat_key":      base.ForSeat(),
	} {
		for _, sig := range []string{DefaultSignature, customSig} {
			_, body := licenseMailSigned(l.r, "vakt_KEY123", expires, sig)
			if !strings.HasSuffix(body, "\n\n"+sig+"\n") {
				t.Errorf("%s: endet nicht mit der Signatur %q:\n%s", name, sig, body)
			}
			if strings.Count(body, "Viele Grüße") > 1 || (sig == customSig && strings.Contains(body, "Viele Grüße")) {
				t.Errorf("%s: Signatur doppelt oder Standard neben eigener:\n%s", name, body)
			}
			for _, must := range []string{"vakt_KEY123", "VAKT_LICENSE_TOKEN=" + token, "04.03.2027"} {
				if !strings.Contains(body, must) {
					t.Errorf("%s: %q fehlt:\n%s", name, must, body)
				}
			}
			if strings.Contains(body, "\n\n\n") {
				t.Errorf("%s: doppelte Leerzeile:\n%s", name, body)
			}
		}
	}
	// Der Wrapper für die Inhaltstests nutzt den Standard.
	_, def := licenseMail(base.r, "k", expires)
	if !strings.HasSuffix(def, DefaultSignature+"\n") {
		t.Error("licenseMail nutzt nicht die Standardsignatur")
	}
}

// AK 7: Die Vorschau trägt nur Beispielwerte.
func TestPreviewFullKeyMail(t *testing.T) {
	subject, body := PreviewFullKeyMail(customSig)
	if !strings.Contains(subject, "Zahlung eingegangen") {
		t.Errorf("Vorschau ist nicht Mail 2: %q", subject)
	}
	for _, must := range []string{PreviewKey, PreviewToken, "\n\n" + customSig + "\n"} {
		if !strings.Contains(body, must) {
			t.Errorf("Vorschau ohne %q:\n%s", must, body)
		}
	}
}

// Die Signatur steht an genau einer Stelle im Code. Eine Grußformel als Literal in
// einer anderen Datei hieße: Diese Mail ignoriert den Editor.
func TestNoSignatureLiteralOutsideSignatureGo(t *testing.T) {
	files, err := filepath.Glob("../*/*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || strings.HasSuffix(f, "licensing/signature.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		for _, bad := range []string{"Viele Grüße", "Norvik Ops", "\nStefan\n"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s enthält %q — Signatur gehört nach licensing/signature.go", f, bad)
			}
		}
	}
	if checked < 10 {
		t.Fatalf("nur %d Dateien geprüft — Glob passt nicht mehr", checked)
	}
}
