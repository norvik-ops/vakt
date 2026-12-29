// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/matharnica/vakt/internal/billing/licensing"
)

func sampleSignaturePage() signatureData {
	subj, body := licensing.PreviewFullKeyMail(licensing.DefaultSignature)
	return signatureData{
		page: page{CSRF: "tok", Nav: "mails"}, Text: licensing.DefaultSignature, IsDefault: false,
		MaxRunes: 500, MaxLines: 8, PreviewSubject: subj, PreviewBody: body,
		History: []signatureHistoryRow{{When: "29.12.2026 10:00", By: "stefan@example.invalid", Label: "auf Standard zurückgesetzt"}},
	}
}

// AK 13: Die Routen hängen in der geschützten Gruppe — ohne Access-Token 403, ohne
// oder mit falschem CSRF-Token 403. Die Handler haben keine Datenbank: Käme ein
// Request durch, gäbe es eine Panik statt 403.
func TestSignatureRoutesNeedAccessAndCSRF(t *testing.T) {
	e := echo.New()
	Register(e, NewHandler(nil, nil, nil, "https://billing.test"),
		Config{Mode: ModeCloudflareAccess, CFTeamDomain: "team.example.invalid", CFAudience: "aud"})

	found := map[string]bool{}
	for _, r := range e.Routes() {
		if r.Path == "/mails/signatur" {
			found[r.Method] = true
		}
	}
	if !found[http.MethodGet] || !found[http.MethodPost] {
		t.Fatalf("Routen fehlen: %v", found)
	}

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mails/signatur", nil))
	if rec.Code != http.StatusForbidden {
		t.Errorf("GET ohne Access-Token: %d", rec.Code)
	}
	for _, action := range []string{"save", "reset", "preview"} {
		form := url.Values{"csrf": {"t"}, "action": {action}, "signature": {"X"}, "confirm": {"ja"}}
		req := httptest.NewRequest(http.MethodPost, "/mails/signatur", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: csrfCookie, Value: "t"})
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s ohne Access-Token: %d", action, rec.Code)
		}
	}

	local := echo.New()
	Register(local, NewHandler(nil, nil, nil, "https://billing.test"), Config{Mode: ModeLocal})
	for name, cookie := range map[string]string{"ohne Cookie": "", "falscher Token": "anders"} {
		for _, action := range []string{"save", "reset"} {
			form := url.Values{"csrf": {"t"}, "action": {action}, "signature": {"X"}, "confirm": {"ja"}}
			req := httptest.NewRequest(http.MethodPost, "/mails/signatur", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if cookie != "" {
				req.AddCookie(&http.Cookie{Name: csrfCookie, Value: cookie})
			}
			rec := httptest.NewRecorder()
			local.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("POST %s %s: %d, erwartet 403", action, name, rec.Code)
			}
		}
	}
}

// AK 11: Eine Signatur mit HTML steht maskiert auf der Seite — im Textfeld und in
// der Vorschau.
func TestSignaturePageEscapes(t *testing.T) {
	d := sampleSignaturePage()
	d.Text = "<script>alert(1)</script>"
	d.PreviewSubject, d.PreviewBody = licensing.PreviewFullKeyMail(d.Text)
	html := renderPage(t, "signature.html", d)
	if strings.Contains(html, "<script>alert(1)") {
		t.Fatal("Signatur unmaskiert auf der Seite")
	}
	if strings.Count(html, "&lt;script&gt;alert(1)&lt;/script&gt;") < 2 {
		t.Errorf("maskierte Signatur nicht in Textfeld und Vorschau:\n%s", html)
	}
	for _, must := range []string{`action="/mails/signatur"`, `name="csrf" value="tok"`, `value="reset"`,
		"auf Standard zurückgesetzt", "stefan@example.invalid", licensing.PreviewKey} {
		if !strings.Contains(html, must) {
			t.Errorf("Seite ohne %q", must)
		}
	}
}
