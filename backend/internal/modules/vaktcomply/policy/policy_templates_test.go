// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package policy

import (
	"strings"
	"testing"
)

// templateTexts returns every built-in template body of both catalogs
// (A: BuiltinPolicyTemplates, B: builtinDBTemplates), keyed by a readable name.
func templateTexts() map[string]string {
	out := map[string]string{}
	for _, t := range BuiltinPolicyTemplates() {
		out["A/"+t.ID] = t.Title + "\n" + t.Description + "\n" + t.Content
	}
	for _, t := range builtinDBTemplates {
		out["B/"+t.name] = t.name + "\n" + t.description + "\n" + t.content
	}
	return out
}

// Kein Vorlagentext darf auf etwas verweisen, das es nicht gibt: weder auf eine
// nicht vorhandene „Risikorichtlinie" noch auf seit 2026-10-18 archivierte Module.
func TestPolicyTemplates_NoDeadReferences(t *testing.T) {
	forbidden := []string{
		"Risikorichtlinie",
		"Vakt Scan", "Vakt Vault", "Vakt Aware", "Vakt Privacy", "Vakt HR",
	}
	for name, text := range templateTexts() {
		for _, f := range forbidden {
			if strings.Contains(text, f) {
				t.Errorf("%s nennt %q", name, f)
			}
		}
	}
}

// Passwortwechsel nur anlassbezogen (BSI ORP.4.A23, NIST SP 800-63B-4 3.1.1.2),
// keine Kompositionsregeln, Mindestlänge 15 ohne MFA. Gilt für beide Kataloge.
func TestPolicyTemplates_PasswordRulesCurrent(t *testing.T) {
	var a, b string
	for _, tpl := range BuiltinPolicyTemplates() {
		if tpl.ID == "password-policy" {
			a = tpl.Content
		}
	}
	for _, tpl := range builtinDBTemplates {
		if tpl.name == "Passwort- und Zugangskontrollrichtlinie" {
			b = tpl.content
		}
	}
	if a == "" || b == "" {
		t.Fatalf("Passwort-Vorlage fehlt (A: %t, B: %t)", a != "", b != "")
	}
	for name, text := range map[string]string{"A": a, "B": b} {
		for _, stale := range []string{"90 Tage", "60 Tage", "Mindestlänge: 12 Zeichen", "Kombination aus Groß- und Kleinbuchstaben"} {
			if strings.Contains(text, stale) {
				t.Errorf("Katalog %s enthält veraltete Regel %q", name, stale)
			}
		}
		for _, want := range []string{"Mindestlänge: 15 Zeichen", "Kein anlassloser, zeitgesteuerter Passwortwechsel", "kompromittierter Passwörter"} {
			if !strings.Contains(text, want) {
				t.Errorf("Katalog %s fehlt %q", name, want)
			}
		}
	}

	// A und B müssen dieselben Regeln nennen: Jede Regelzeile aus Abschnitt 1
	// (Mindestanforderungen) steht wörtlich in beiden Katalogen — außer der
	// Zeile zu persönlichen Daten, deren Beispielliste in B länger ist.
	rules := func(text string) []string {
		var out []string
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "- Mindestlänge") ||
				strings.HasPrefix(line, "- Privilegierte und administrative Konten") ||
				strings.HasPrefix(line, "- Lange Passphrasen") ||
				strings.HasPrefix(line, "- Keine erzwungenen Zeichenklassen") ||
				strings.HasPrefix(line, "- Neue Passwörter werden gegen") ||
				strings.HasPrefix(line, "- Kein anlassloser") ||
				strings.HasPrefix(line, "- Gemeinsam genutzte, privilegierte") {
				out = append(out, line)
			}
		}
		return out
	}
	ra, rb := rules(a), rules(b)
	if len(ra) != 7 || len(rb) != 7 {
		t.Fatalf("erwartet 7 gemeinsame Regelzeilen, A hat %d, B hat %d", len(ra), len(rb))
	}
	for i := range ra {
		if ra[i] != rb[i] {
			t.Errorf("Regel weicht ab:\n A: %s\n B: %s", ra[i], rb[i])
		}
	}

	// Privilegierte Konten: strengere Regel muss in beiden stehen (NIST SP 800-63B-4
	// AAL2/3 für Administration, BSI ORP.4).
	for name, text := range map[string]string{"A": a, "B": b} {
		for _, want := range []string{"immer mit MFA", "mindestens 16 Zeichen", "Passkey oder Hardware-Token"} {
			if !strings.Contains(text, want) {
				t.Errorf("Katalog %s: Regel für privilegierte Konten fehlt %q", name, want)
			}
		}
	}
}

// § 26 BDSG trägt seit EuGH C-34/21 nicht mehr pauschal als eigene Rechtsgrundlage.
// Erlaubt bleibt der Verweis auf Abs. 3 (Art. 9) und Abs. 4 (Kollektivvereinbarung).
func TestPolicyTemplates_NoBlanketSection26BDSG(t *testing.T) {
	for name, text := range templateTexts() {
		if strings.Contains(text, "§ 26 BDSG für") || strings.Contains(text, "i.V.m. § 26 BDSG") {
			t.Errorf("%s nennt § 26 BDSG pauschal als Rechtsgrundlage", name)
		}
	}
}
