// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package mailtext

import (
	"errors"
	"strings"
	"testing"
)

// AK 9: Ein Test je Ablehnungsgrund, jede Meldung ohne den eingegebenen Text.
func TestNormalizeSignatureRejects(t *testing.T) {
	nine := strings.Repeat("Zeile\n", 8) + "Zeile"
	for name, in := range map[string]string{
		"leer":                "",
		"nur Leerraum":        "  \r\n\t \n ",
		"zu lang":             strings.Repeat("ä", MaxSignatureRunes+1),
		"zu viele Zeilen":     nine,
		"Platzhalter auf":     "Gruß {{schluessel",
		"Platzhalter zu":      "Gruß }}",
		"Template-Code":       "{{printf \"%s\" .}}",
		"Nullbyte":            "Gruß\x00Stefan",
		"Tabulator":           "Gruß\tStefan",
		"Escape":              "Gruß\x1b[31m",
		"C1-Steuerzeichen":    "Gruß\u0085Stefan",
		"Bidi-Umkehr":         "Gruß \u202Esnoitpo",
		"ungültiges UTF-8":    "Gruß \xff",
		"Zeilentrenner U2028": "Gruß\u2028Stefan",
		"MIME-Grenze":         "Gruß\n--vakt-license-boundary-8f3a1c\nStefan",
		"MIME-Ende":           "Gruß\n--vakt-license-boundary-8f3a1c--",
		"-- eingerückt":       "Gruß\n   --x",
		"-- erste Zeile":      "--\nStefan",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NormalizeSignature(in)
			if err == nil {
				t.Fatalf("%q wurde angenommen", in)
			}
			var verr *ValidationError
			if !errors.As(err, &verr) {
				t.Errorf("Fehler ist kein *ValidationError: %T", err)
			}
			if in != "" && strings.TrimSpace(in) != "" && strings.Contains(err.Error(), in) {
				t.Errorf("Meldung enthält die Eingabe: %v", err)
			}
		})
	}
}

// AK 10 und Grenzen: \r\n wird \n, Leerraum am Rand fällt weg, genau an der Grenze
// geht es noch.
func TestNormalizeSignatureAccepts(t *testing.T) {
	for in, want := range map[string]string{
		"Beste Grüße\r\nTest\r\n":        "Beste Grüße\nTest",
		"\r\n\r\nBeste Grüße  \rTest \n": "Beste Grüße\nTest",
		"Grüße\n\nStefan":                "Grüße\n\nStefan",
		"vakt.norvikops.de · hello@x":    "vakt.norvikops.de · hello@x",
		"<script>alert(1)</script>":      "<script>alert(1)</script>",
		"Stefan -- NorvikOps":            "Stefan -- NorvikOps", // „--“ mitten in der Zeile ist harmlos
	} {
		got, err := NormalizeSignature(in)
		if err != nil || got != want {
			t.Errorf("NormalizeSignature(%q) = %q, %v; erwartet %q", in, got, err, want)
		}
	}
	atLimit := strings.Repeat("ä", MaxSignatureRunes)
	if _, err := NormalizeSignature(atLimit); err != nil {
		t.Errorf("%d Zeichen abgelehnt: %v", MaxSignatureRunes, err)
	}
	eight := strings.TrimSuffix(strings.Repeat("Zeile\n", MaxSignatureLines), "\n")
	if _, err := NormalizeSignature(eight); err != nil {
		t.Errorf("%d Zeilen abgelehnt: %v", MaxSignatureLines, err)
	}
}

// Ohne Datenbank ist die Quelle ein Fehler, keine Panik — der Issuer fällt dann auf
// den Standard zurück.
func TestStoreWithoutDB(t *testing.T) {
	var s *Store
	if _, _, err := s.CurrentSignature(t.Context()); err == nil {
		t.Error("nil Store ohne Fehler")
	}
	if _, _, err := NewStore(nil).SaveSignature(t.Context(), nil, "x"); err == nil {
		t.Error("Speichern ohne Datenbank ohne Fehler")
	}
}
