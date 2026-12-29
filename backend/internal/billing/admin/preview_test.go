// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/matharnica/vakt/internal/billing/lexware"
	"github.com/matharnica/vakt/internal/billing/licensing"
)

// Lese-Vorschau GET /mails, Slice 2 (neu) der Story billing-mail-und-signatur-editor.md.

// previewVariants: fest genannt (AK 31), gleiche Zahl wie in lexware/preview_test.go.
const previewVariants = 16

func samplePreviewPage(sig string) mailPreviewData {
	return mailPreviewData{page: page{CSRF: "tok", Nav: "mails"}, IsDefault: sig == licensing.DefaultSignature,
		Mails: lexware.PreviewMails(sig)}
}

// AK 31 und 33: Jede Mail steht mit Betreff in jeder Variante da, darüber der Hinweis
// auf Beispielwerte.
func TestMailPreviewPageShowsEveryVariant(t *testing.T) {
	d := samplePreviewPage(licensing.DefaultSignature)
	if len(d.Mails) != previewVariants {
		t.Fatalf("%d Varianten, erwartet %d", len(d.Mails), previewVariants)
	}
	html := renderPage(t, "mails.html", d)
	if n := strings.Count(html, `data-mail="`); n != previewVariants {
		t.Errorf("%d Mail-Blöcke auf der Seite, erwartet %d", n, previewVariants)
	}
	for _, m := range d.Mails {
		block := `data-mail="` + m.Kind + `"`
		if !strings.Contains(html, block) {
			t.Errorf("Mail %s fehlt", m.Kind)
		}
		// Betreff und Text stehen maskiert so da, wie die Funktion sie liefert.
		if !strings.Contains(html, "<strong>Betreff:</strong> "+htmlEscape(m.Subject)+"</p>") {
			t.Errorf("Betreff von %s/%s fehlt: %q", m.Kind, m.Variant, m.Subject)
		}
		if !strings.Contains(html, ">"+htmlEscape(m.Body)+"</pre>") {
			t.Errorf("Text von %s/%s fehlt oder weicht ab", m.Kind, m.Variant)
		}
	}
	for _, must := range []string{"Beispielwerte — so sieht die Mail aus, nicht an wen sie ging",
		licensing.PreviewKey, licensing.PreviewToken, licensing.PreviewPortalLink, licensing.PreviewOrg,
		`href="/mails/signatur"`, "<strong>Standard-Signatur</strong>"} {
		if !strings.Contains(html, must) {
			t.Errorf("Seite ohne %q", must)
		}
	}
	// AK 35: nur lesen — im Inhalt kein Formular, kein Knopf. (Der Rahmen trägt die
	// Kundensuche als GET-Formular; sie gehört nicht zur Seite.)
	start, end := strings.Index(html, "<main>"), strings.Index(html, "</main>")
	if start < 0 || end < start {
		t.Fatal("kein <main> auf der Seite")
	}
	content := html[start:end]
	for _, never := range []string{"<form", "<button", "<textarea", "<input", `method="post"`} {
		if strings.Contains(content, never) {
			t.Errorf("Vorschau-Seite enthält %q", never)
		}
	}
}

// AK 36: Eine Signatur mit <script> steht in jeder Vorschau maskiert da.
func TestMailPreviewPageEscapesSignature(t *testing.T) {
	const evil = "<script>alert(1)</script>"
	html := renderPage(t, "mails.html", samplePreviewPage(evil))
	if strings.Contains(html, evil) {
		t.Fatal("Signatur unmaskiert auf der Seite")
	}
	if n := strings.Count(html, "&lt;script&gt;alert(1)&lt;/script&gt;\n</pre>"); n != previewVariants {
		t.Errorf("maskierte Signatur in %d von %d Vorschauen", n, previewVariants)
	}
	if !strings.Contains(html, "<strong>eigenen Signatur</strong>") {
		t.Error("eigene Signatur nicht als solche benannt")
	}
}

// AK 35: GET /mails hängt in der geschützten Gruppe — ohne Access-Token 403. Neu ist
// nur GET; unter /mails gibt es keine POST-Route außer der Signatur aus Slice 1.
func TestMailPreviewRouteReadOnlyAndProtected(t *testing.T) {
	e := echo.New()
	Register(e, NewHandler(nil, nil, nil, "https://billing.test"),
		Config{Mode: ModeCloudflareAccess, CFTeamDomain: "team.example.invalid", CFAudience: "aud"})

	methods := map[string]bool{}
	for _, r := range e.Routes() {
		if r.Path == "/mails" {
			methods[r.Method] = true
		}
		if strings.HasPrefix(r.Path, "/mails") && r.Method != http.MethodGet && r.Path != "/mails/signatur" {
			t.Errorf("unerwartete Route %s %s", r.Method, r.Path)
		}
	}
	if len(methods) != 1 || !methods[http.MethodGet] {
		t.Fatalf("Routen für /mails: %v, erwartet nur GET", methods)
	}

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(method, "/mails", nil))
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s /mails ohne Access-Token: %d, erwartet 403", method, rec.Code)
		}
	}
}

// htmlEscape maskiert wie html/template im Textkontext.
func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;", "+", "&#43;").Replace(s)
}
