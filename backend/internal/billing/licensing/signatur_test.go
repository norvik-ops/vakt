// Copyright (c) 2026 NorvikOps. All rights reserved.

package licensing

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMailSignaturSchreibweise stellt sicher, dass keine Kunden-Mail dieses
// Pakets die Signatur in der falschen Schreibweise "Norvik Ops" trägt.
// Entscheid 2026-12-29: Der Name wird zusammengeschrieben ("NorvikOps").
// Geprüft wird der Quelltext aller Nicht-Test-Dateien, weil die Mail-Texte
// dort als String-Literale stehen.
func TestMailSignaturSchreibweise(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	geprueft := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		geprueft++
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "Norvik Ops") {
				t.Errorf("%s:%d: \"Norvik Ops\" statt \"NorvikOps\": %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
	if geprueft == 0 {
		t.Fatal("keine Quelldateien gefunden")
	}
}
