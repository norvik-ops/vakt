// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/matharnica/vakt/internal/billing/portal"
)

// Lese-Vorschau GET /mails gegen echtes Postgres (Slice 2 neu, AK 32 und 34).
//
//	VAKT_DB_URL=postgres://vakt:vakt@127.0.0.1:15432/vakt_test?sslmode=disable \
//	  go test -run TestMailPreviewDB ./internal/billing/admin/
func TestMailPreviewDB_SignatureNoCustomerData(t *testing.T) {
	f := panelDB(t)
	lockSignatureForTest(t, f.pool)
	ctx := context.Background()

	// Echte Geheimnisse in der Datenbank: Schlüssel (fakeKey aus der Fixture),
	// Verlängerungs-Token der Lizenz, ein frischer Portal-Link.
	var token string
	if err := f.pool.QueryRow(ctx, `SELECT renewal_token::text FROM billing_licenses WHERE id = $1::uuid`,
		f.licID).Scan(&token); err != nil || token == "" {
		t.Fatalf("Token der Testlizenz: %q, %v", token, err)
	}
	link, err := portal.NewPortalToken(ctx, f.pool, f.subID, "https://billing.test")
	if err != nil {
		t.Fatal(err)
	}

	// AK 32: Die Vorschau trägt die gespeicherte Signatur, in jeder Variante.
	if rec := f.postForm("/mails/signatur", url.Values{"action": {"save"}, "signature": {"Gruß aus dem Test\nVORSCHAU-SIG"}}, true); rec.Code != http.StatusSeeOther {
		t.Fatalf("save: %d", rec.Code)
	}
	html := f.get(t, "/mails")
	if n := strings.Count(html, "Gruß aus dem Test\nVORSCHAU-SIG\n</pre>"); n != previewVariants {
		t.Errorf("gespeicherte Signatur in %d von %d Vorschauen", n, previewVariants)
	}
	if !strings.Contains(html, "<strong>eigenen Signatur</strong>") {
		t.Error("eigene Signatur nicht benannt")
	}

	// AK 34: kein echter Wert, keine Kunden-Adresse, kein Kundenname.
	for name, secret := range map[string]string{
		"Schlüssel": fakeKey, "Token": token, "Portal-Link": link,
		"Kunden-Adresse": "zzz-panel@example.invalid", "Kunde": "ZZZ Panel-Test GmbH",
	} {
		if strings.Contains(html, secret) {
			t.Errorf("Vorschau enthält %s aus der Datenbank", name)
		}
	}

	// Zurück auf Standard: Die Vorschau folgt sofort.
	if rec := f.postForm("/mails/signatur", url.Values{"action": {"reset"}, "confirm": {"ja"}}, true); rec.Code != http.StatusSeeOther {
		t.Fatalf("reset: %d", rec.Code)
	}
	if html := f.get(t, "/mails"); strings.Contains(html, "VORSCHAU-SIG") || !strings.Contains(html, "<strong>Standard-Signatur</strong>") {
		t.Error("Vorschau zeigt nach dem Zurücksetzen nicht den Standard")
	}
}
