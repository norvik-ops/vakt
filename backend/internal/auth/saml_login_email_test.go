// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"errors"
	"testing"

	"github.com/crewjam/saml"
)

// GO-2026-6909 (Teil 2): crewjam/saml prüft den Namespace der NameID nicht.
// Eine NameID kann wie die E-Mail eines fremden Kontos aussehen. Deshalb zählt
// für den Login nur das E-Mail-Attribut, nie die NameID.
func TestSAMLLoginEmail(t *testing.T) {
	withNameID := func(attrs ...saml.Attribute) *saml.Assertion {
		a := &saml.Assertion{
			Subject: &saml.Subject{NameID: &saml.NameID{
				Format: "urn:oasis:names:tc:SAML:2.0:nameid-format:persistent",
				Value:  "admin@victim.example",
			}},
		}
		if len(attrs) > 0 {
			a.AttributeStatements = []saml.AttributeStatement{{Attributes: attrs}}
		}
		return a
	}
	attr := func(name, value string) saml.Attribute {
		return saml.Attribute{Name: name, Values: []saml.AttributeValue{{Value: value}}}
	}

	tests := []struct {
		name string
		a    *saml.Assertion
		want string
	}{
		{"kein E-Mail-Attribut: NameID wird nicht als E-Mail genommen", withNameID(), ""},
		{"Attribut email gewinnt", withNameID(attr("email", "alice@corp.example")), "alice@corp.example"},
		{"Azure-Claim-URI", withNameID(attr("http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress", "bob@corp.example")), "bob@corp.example"},
		{"leerer Attributwert zählt als fehlend", withNameID(saml.Attribute{Name: "email"}), ""},
		// Story sso-lauffaehig C-9: ohne Rücksicht auf Groß- und Kleinschreibung,
		// Casdoor sendet „Email“ (Standard-Attribute).
		{"Casdoor-Standard Email", withNameID(attr("Email", "casdoor@corp.example")), "casdoor@corp.example"},
		{"EMAIL in Großbuchstaben", withNameID(attr("EMAIL", "upper@corp.example")), "upper@corp.example"},
		{"mail", withNameID(attr("mail", "mail@corp.example")), "mail@corp.example"},
		{"xmlsoap-Claim in anderer Schreibweise", withNameID(attr("http://schemas.xmlsoap.org/ws/2005/05/identity/claims/EmailAddress", "claim@corp.example")), "claim@corp.example"},
		{"OID urn:oid:0.9.2342.19200300.100.1.3", withNameID(attr("urn:oid:0.9.2342.19200300.100.1.3", "oid@corp.example")), "oid@corp.example"},
		// Security-Review: FriendlyName zählt für die E-Mail nicht — ein fremdes Attribut
		// mit FriendlyName „mail“ darf nicht die Anmelde-E-Mail werden.
		{"FriendlyName mail bei fremdem Namen zählt nicht", withNameID(saml.Attribute{Name: "urn:x:anders", FriendlyName: "Mail", Values: []saml.AttributeValue{{Value: "friendly@corp.example"}}}), ""},
		{"gleiche E-Mail in zwei Attributen ist eindeutig", withNameID(attr("Email", "same@corp.example"), attr("mail", "SAME@corp.example")), "same@corp.example"},
		{"ähnlicher Name zählt nicht", withNameID(attr("emailVerified", "true"), attr("e-mail-alias", "x@corp.example")), ""},
		{"ohne Subject kein Panic", &saml.Assertion{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := samlLoginEmail(tt.a)
			if err != nil {
				t.Fatalf("samlLoginEmail() error %v", err)
			}
			if got != tt.want {
				t.Fatalf("samlLoginEmail() = %q, want %q", got, tt.want)
			}
		})
	}
}

// Security-Review (MED): tragen mehrere erkannte E-Mail-Attribute verschiedene
// Werte, entscheidet nicht die Reihenfolge — der Login wird abgelehnt.
func TestSAMLLoginEmail_AmbiguousIsRefused(t *testing.T) {
	val := func(name string, values ...string) saml.Attribute {
		a := saml.Attribute{Name: name}
		for _, v := range values {
			a.Values = append(a.Values, saml.AttributeValue{Value: v})
		}
		return a
	}
	for name, attrs := range map[string][]saml.Attribute{
		"email und mail verschieden":             {val("email", "alice@corp.example"), val("mail", "admin@corp.example")},
		"Claim und OID verschieden":              {val("http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress", "a@corp.example"), val("urn:oid:0.9.2342.19200300.100.1.3", "b@corp.example")},
		"ein Attribut mit zwei Werten":           {val("Email", "a@corp.example", "b@corp.example")},
		"gleiches Attribut zweimal":              {val("email", "a@corp.example"), val("EMAIL", "b@corp.example")},
		"leerer Wert stört nicht, zweiter schon": {val("email", "", "a@corp.example"), val("mail", "b@corp.example")},
	} {
		t.Run(name, func(t *testing.T) {
			a := &saml.Assertion{AttributeStatements: []saml.AttributeStatement{{Attributes: attrs}}}
			got, err := samlLoginEmail(a)
			if !errors.Is(err, errSAMLAmbiguousEmail) || got != "" {
				t.Fatalf("samlLoginEmail() = %q, %v; want errSAMLAmbiguousEmail", got, err)
			}
		})
	}
}

// samlAttr (Anzeigename): die Namensliste ist eine Rangfolge, und FriendlyName
// zählt erst, wenn kein Attribut-Name passt.
func TestSAMLAttr_PriorityAndFriendlyNameFallback(t *testing.T) {
	a := &saml.Assertion{AttributeStatements: []saml.AttributeStatement{{Attributes: []saml.Attribute{
		{Name: "urn:x:anders", FriendlyName: "displayName", Values: []saml.AttributeValue{{Value: "Friendly"}}},
		{Name: "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/givenname", Values: []saml.AttributeValue{{Value: "Given"}}},
		{Name: "DisplayName", Values: []saml.AttributeValue{{Value: "Display"}}},
	}}}}
	if got := samlAttr(a, samlDisplayNameAttrs...); got != "Display" {
		t.Fatalf("Rangfolge: got %q, want Display", got)
	}
	b := &saml.Assertion{AttributeStatements: []saml.AttributeStatement{{Attributes: []saml.Attribute{
		{Name: "urn:x:anders", FriendlyName: "displayName", Values: []saml.AttributeValue{{Value: "Friendly"}}},
	}}}}
	if got := samlAttr(b, samlDisplayNameAttrs...); got != "Friendly" {
		t.Fatalf("FriendlyName-Rückfall: got %q, want Friendly", got)
	}
}
