// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package licensing

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// AK 31 und 32 (Mails 1–3): zehn Varianten, jede Byte für Byte gleich dem, was
// licenseMailSigned — die Funktion des Versands — mit denselben Beispielwerten baut.
// Die erwarteten Anfragen stehen hier unabhängig von PreviewLicenceMails.
func TestPreviewLicenceMailsEqualSendFunction(t *testing.T) {
	const sig = "Beste Grüße\nVorschau"
	exp := time.Date(2027, 12, 31, 12, 0, 0, 0, time.UTC)
	want := []struct {
		kind string
		r    Request
	}{
		{"first_invoice", Request{Trial: true, Interval: "year", renewalToken: "BEISPIEL-TOKEN"}},
		{"first_invoice", Request{Trial: true, Interval: "year"}},
		{"first_invoice", Request{Trial: true, Interval: "month", renewalToken: "BEISPIEL-TOKEN"}},
		{"first_invoice", Request{Trial: true, Interval: "month"}},
		{"full_key", Request{Interval: "year", renewalToken: "BEISPIEL-TOKEN"}},
		{"full_key", Request{Interval: "year"}},
		{"full_key", Request{Interval: "month", renewalToken: "BEISPIEL-TOKEN"}},
		{"full_key", Request{Interval: "month"}},
		{"seat_key", Request{seat: true, Interval: "year", renewalToken: "BEISPIEL-TOKEN"}},
		{"seat_key", Request{seat: true, Interval: "year"}},
	}
	got := PreviewLicenceMails(sig)
	if len(got) != len(want) {
		t.Fatalf("%d Varianten, erwartet %d", len(got), len(want))
	}
	for i, w := range want {
		w.r.OrgName, w.r.Email = "Beispiel GmbH", "kunde@example.invalid"
		subject, body := licenseMailSigned(w.r, "BEISPIEL-SCHLUESSEL", exp, sig)
		g := got[i]
		if g.Kind != w.kind || g.Subject != subject || g.Body != body {
			t.Errorf("Variante %d (%s/%s) weicht vom Versandtext ab:\n%q\n%q", i, g.Kind, g.Variant, g.Body, body)
		}
		if !strings.HasSuffix(g.Body, "\n\n"+sig+"\n") {
			t.Errorf("Variante %d ohne die übergebene Signatur", i)
		}
		if strings.Contains(g.Body, "BEISPIEL-TOKEN") != (w.r.renewalToken != "") {
			t.Errorf("Variante %d (%s): Token-Zeile passt nicht zur Variante", i, g.Variant)
		}
		if (g.Attachment != "") != (w.kind == "first_invoice") {
			t.Errorf("Variante %d: Anhang %q", i, g.Attachment)
		}
	}
}

// SignatureFrom ist dieselbe Regel wie Issuer.Signature — die Vorschau zeigt also die
// Signatur, die die nächste Mail trägt, mit demselben Rückfall.
func TestSignatureFromMatchesIssuer(t *testing.T) {
	for name, src := range map[string]SignatureSource{
		"keine Quelle": nil,
		"gespeichert":  stubSignatures{sig: customSig, ok: true},
		"Standard":     stubSignatures{},
		"leer":         stubSignatures{sig: "  ", ok: true},
		"Fehler":       stubSignatures{err: errTest},
	} {
		iss := NewIssuer("", SMTPConfig{})
		iss.SetSignatureSource(src)
		if got, want := SignatureFrom(src), iss.Signature(); got != want {
			t.Errorf("%s: SignatureFrom %q, Issuer %q", name, got, want)
		}
	}
	if SignatureFrom(stubSignatures{sig: customSig, ok: true}) != customSig {
		t.Error("gespeicherte Signatur nicht übernommen")
	}
}

var errTest = errors.New("nicht lesbar")
