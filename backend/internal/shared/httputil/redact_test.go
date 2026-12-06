// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package httputil

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// Zugangsdaten in einer vom Admin eingetragenen Adresse dürfen nie im Log oder
// in einer Fehlermeldung landen (CWE-532). Eine Adresse kann sie an drei
// Stellen tragen: als userinfo (https://nutzer:geheim@host), als
// Query-Parameter (?api_key=geheim) und im Pfad (Webhook-URLs). Übrig bleiben
// nur Schema und Host.

const geheim = "s3cr3t-nicht-loggen"

func TestRedactURL_NurSchemaUndHost(t *testing.T) {
	cases := map[string]string{
		"https://nutzer:" + geheim + "@api.example.com/v1?api_key=" + geheim: "https://api.example.com",
		"http://10.0.0.5:11434/v1":                     "http://10.0.0.5:11434",
		"https://hooks.example.com/services/" + geheim: "https://hooks.example.com",
		"kein url %%%" + geheim:                        "[ungültige URL]",
		"":                                             "",
	}
	for in, want := range cases {
		if got := RedactURL(in); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidateOutboundURL_FehlerOhneRohAdresse(t *testing.T) {
	// Ungültige Adresse mit Zugangsdaten: der Parse-Fehler darf sie nicht zitieren.
	err := ValidateOutboundURL("ht tp://nutzer:"+geheim+"@host/v1?api_key="+geheim, false)
	if err == nil {
		t.Fatal("ungültige URL muss abgelehnt werden")
	}
	if strings.Contains(err.Error(), geheim) {
		t.Fatalf("Fehlermeldung enthält Zugangsdaten: %v", err)
	}
}

func TestValidateOutboundURL_PrivatLogOhneZugangsdaten(t *testing.T) {
	var buf bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = old })

	if err := ValidateOutboundURL("http://nutzer:"+geheim+"@127.0.0.1:9090/api?token="+geheim, true); err != nil {
		t.Fatalf("private Adresse mit allowPrivate muss durchgehen: %v", err)
	}
	if strings.Contains(buf.String(), geheim) {
		t.Fatalf("Warn-Log enthält Zugangsdaten: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "127.0.0.1") {
		t.Fatalf("Warn-Log soll den Host weiter nennen: %s", buf.String())
	}
}
