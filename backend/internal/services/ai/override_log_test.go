// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package ai

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// Sicherheitsprüfung aus dem Advisor-Gate zum Zuschnitt (2026-12-06): Die
// KI-Adresse je Organisation (ai_base_url_override) wird ohne Formatprüfung
// gespeichert. Der Kommentar in gateAndGenerate sieht ausdrücklich vor, dass
// eine Organisation ihren Schlüssel „über die URL selbst" mitgibt — also als
// userinfo oder Query-Parameter. Scheiterte die SSRF-Prüfung, schrieb der
// Dienst die volle Adresse samt Zugangsdaten bei jeder KI-Anfrage ins Log.
// Scheitert der Aufruf beim Anbieter, zitiert der Fehler des HTTP-Clients die
// Adresse samt Query, und die Handler loggen ihn.

const geheimerSchluessel = "org-key-nicht-loggen"

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })
	return &buf
}

func TestOverrideAbgelehnt_LogOhneZugangsdaten(t *testing.T) {
	buf := captureLog(t)
	llm := stubLLM(t)
	svc := NewService(nil, llm.URL+"/v1", "", "test-model").WithOrgSettings(
		func(ctx context.Context, orgID string) (OrgSettings, error) {
			// Private Adresse → die SSRF-Prüfung lehnt sie ab.
			return OrgSettings{BaseURLOverride: "http://org:" + geheimerSchluessel +
				"@10.0.0.5:11434/v1?api_key=" + geheimerSchluessel}, nil
		})

	if _, err := svc.gateAndGenerate(context.Background(), "org-1", "test", "", "Frage", true); err != nil {
		t.Fatalf("Fallback auf die Systemadresse muss funktionieren: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "rejecting org base_url_override") {
		t.Fatalf("die Ablehnung soll weiter geloggt werden: %s", out)
	}
	if strings.Contains(out, geheimerSchluessel) {
		t.Fatalf("Log enthält Zugangsdaten aus der Override-URL: %s", out)
	}
	if !strings.Contains(out, "10.0.0.5") {
		t.Fatalf("Log soll den Host weiter nennen: %s", out)
	}
}

func TestKIClientFehler_OhneZugangsdaten(t *testing.T) {
	// Niemand lauscht auf Port 1: der HTTP-Client liefert einen *url.Error,
	// der die Adresse zitiert.
	c := NewAIClient("http://org:"+geheimerSchluessel+"@127.0.0.1:1/v1?api_key="+geheimerSchluessel, "", "m")
	if _, err := c.Generate(context.Background(), "Frage"); err == nil {
		t.Fatal("Aufruf gegen einen toten Port muss scheitern")
	} else if strings.Contains(err.Error(), geheimerSchluessel) {
		t.Fatalf("Fehler enthält Zugangsdaten: %v", err)
	}
	if _, err := c.StreamGenerate(context.Background(), "", "Frage", 10); err == nil {
		t.Fatal("Stream gegen einen toten Port muss scheitern")
	} else if strings.Contains(err.Error(), geheimerSchluessel) {
		t.Fatalf("Stream-Fehler enthält Zugangsdaten: %v", err)
	}
}
