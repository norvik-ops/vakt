// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package ai

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/license"
)

// Rate-Limit und Tages-Quote müssen an JEDER LLM-erzeugenden Route hängen.
//
// Bis 2026-12-06 prüften nur /ai/report, /ai/advice (über gateAndGenerate) und
// /ai/chat/stream (inline) Rate-Limit und Quote. /ai/draft-policy,
// /ai/incident-guide, /ai/controls/:id/explain und /ai/risks/:id/narrative
// riefen den KI-Client direkt — ohne jede Begrenzung außer der
// Community-Monatsgrenze, die mit dem Zuschnitt entfiel (R1-SEC-14).
//
// Der Test liest die Routen aus Echos Routentabelle, nicht aus einer festen
// Liste: Eine neue POST-Route unter /ai/ ohne Gate wird hier rot. Ausnahme
// sind nur die Agent-Routen, die in AgentRunner selbst prüfen.
//
// Beweis ohne Datenbank: Redis ist unerreichbar, das Rate-Limit ist an, der
// Standard ist fail-closed. Läuft das Gate auf der Route, antwortet sie 503
// AI_USAGE_CHECK_UNAVAILABLE, bevor der Handler startet.
func TestJedeLLMRouteHatRateLimitUndQuote(t *testing.T) {
	llm := stubLLM(t)
	e := echo.New()
	g := communityGroup(e, &license.License{Tier: "community", Features: []string{}, IssuedAt: time.Now()})
	RegisterWithOptions(g, deadPool(t), "ollama", llm.URL+"/v1", "", "test-model", RegisterOptions{
		Redis:        deadRedis(t),
		RateLimitRPM: 10,
	})

	const prefix = "/api/v1/vaktcomply/ai/"
	geprueft := 0
	for _, r := range e.Routes() {
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Path, prefix) {
			continue
		}
		if strings.HasPrefix(r.Path, prefix+"agent/") {
			continue // AgentRunner.Run prüft selbst; ein zweites Gate zählte doppelt
		}
		path := strings.NewReplacer(":id", "00000000-0000-0000-0000-0000000000c1").Replace(r.Path)
		t.Run(r.Path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusServiceUnavailable, rec.Code,
				"%s läuft ohne Rate-Limit/Quote (Body: %s)", r.Path, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "AI_USAGE_CHECK_UNAVAILABLE")
		})
		geprueft++
	}
	// Nenner: die sieben Community-Routen müssen gefunden worden sein, sonst
	// prüft der Test still nichts.
	require.Equal(t, len(communityKIRouten), geprueft, "geprüfte LLM-Routen")
}

// NewLoadGate ist dasselbe Gate für LLM-Aufrufer außerhalb dieses Pakets
// (POST /vaktcomply/policies/generate-draft). Es erfasst die Nutzung nach
// erfolgreichem Aufruf, weil der fremde Handler das nicht selbst tut.
func TestNewLoadGate_FailClosedOhneRedis(t *testing.T) {
	gate := NewLoadGate(nil, "test-model", RegisterOptions{Redis: deadRedis(t), RateLimitRPM: 10})
	e := echo.New()
	e.POST("/x", func(c echo.Context) error { return c.NoContent(http.StatusOK) }, func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("org_id", "00000000-0000-0000-0000-000000000001")
			return next(c)
		}
	}, gate)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", nil))
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())

	// Ohne Redis (Dev/Tests) ist das Gate ein No-op.
	open := NewLoadGate(nil, "test-model", RegisterOptions{})
	e2 := echo.New()
	e2.POST("/x", func(c echo.Context) error { return c.NoContent(http.StatusOK) }, open)
	rec = httptest.NewRecorder()
	e2.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
}
