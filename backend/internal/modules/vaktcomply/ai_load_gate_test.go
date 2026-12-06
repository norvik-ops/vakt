// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package vaktcomply

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
)

// POST /vaktcomply/policies/generate-draft erzeugt KI-Text und lief bis
// 2026-12-06 ohne Rate-Limit und Tages-Quote (R1-SEC-14). Das Gate kommt von
// außen (cmd/api: ai.NewLoadGate) — dieses Paket importiert services/ai nicht.
// Der Test prüft die Verdrahtung: Ein Gate, das immer 429 antwortet, muss die
// Route erreichen, und zwar nach der Rollenprüfung.
func TestGeneratePolicyDraft_HatKILastGate(t *testing.T) {
	gateHit := false
	gate := func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			gateHit = true
			return c.JSON(http.StatusTooManyRequests, map[string]string{"code": "AI_RATE_LIMITED"})
		}
	}
	serve := func(role string) *httptest.ResponseRecorder {
		e := echo.New()
		g := e.Group("/vaktcomply", func(next echo.HandlerFunc) echo.HandlerFunc {
			return func(c echo.Context) error {
				c.Set("org_id", "00000000-0000-0000-0000-000000000001")
				c.Set("roles", []string{role})
				return next(c)
			}
		})
		Register(g, (&Handler{}).WithAILoadGate(gate))
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/vaktcomply/policies/generate-draft", strings.NewReader(`{}`))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		e.ServeHTTP(rec, req)
		return rec
	}

	if rec := serve("Admin"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("generate-draft läuft ohne KI-Last-Gate: %d %s", rec.Code, rec.Body.String())
	}

	gateHit = false
	if rec := serve("Viewer"); rec.Code != http.StatusForbidden {
		t.Fatalf("Viewer muss vor dem Gate an der Rolle scheitern: %d", rec.Code)
	}
	if gateHit {
		t.Fatal("eine Rolle ohne Schreibrecht darf keine KI-Quote verbrauchen")
	}
}
