// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/license"
)

// Zuschnitt Community/Pro, Paket 1 (Story zuschnitt-community-pro, AK 1 und 4):
// Der KI-Berater ist in Community ohne Mengengrenze. Bis 2026-12-06 sperrte
// eine Middleware Community nach 25 Anfragen im Monat mit 402 — und auch dann,
// wenn die Zählung selbst ausfiel (die Zählung gab bei einem DB-Fehler die
// Grenze zurück, fail-closed).
//
// Dieser Test braucht keine Datenbank: Die Zählung zeigt auf eine Adresse, an
// der niemand lauscht. Genau das war der Pfad, auf dem der alte Code 402
// antwortete. Er fährt die echte Routen-Verdrahtung aus RegisterWithOptions,
// nicht nur einen Handler.

// stubLLM bildet die zwei Antwortformen des OpenAI-kompatiblen Endpunkts nach:
// JSON für normale Aufrufe, SSE für stream:true.
func stubLLM(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// deadPool liefert einen Pool, dessen erste Abfrage mit einem echten
// Verbindungsfehler scheitert (pgxpool verbindet erst bei Bedarf).
func deadPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig("postgres://vakt:vakt@127.0.0.1:1/vakt?sslmode=disable&connect_timeout=1")
	require.NoError(t, err)
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// communityGroup baut die Gruppe so, wie AuthMiddleware und die Lizenz-
// Middleware sie in Produktion vorbereiten: Organisation, Rolle und eine
// Community-Lizenz ohne Schlüssel auf dem Kontext.
func communityGroup(e *echo.Echo, lic *license.License) *echo.Group {
	return communityGroupFor(e, lic, "00000000-0000-0000-0000-000000000001")
}

func communityGroupFor(e *echo.Echo, lic *license.License, orgID string) *echo.Group {
	return e.Group("/api/v1/vaktcomply", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("org_id", orgID)
			c.Set("user_id", "00000000-0000-0000-0000-0000000000aa")
			c.Set("roles", []string{"Admin"})
			c.Set("license", lic)
			return next(c)
		}
	})
}

// communityKIRouten sind die sieben Community-Routen, die bis 2026-12-06
// die Monatsgrenze trugen (AK 1). /ai/agent/run ist Pro und gehört nicht dazu.
var communityKIRouten = []struct {
	path string
	body string
	// voll: die Route braucht außer dem KI-Endpunkt nichts aus der Datenbank
	// und muss deshalb hier 200 liefern. Die anderen lesen Kontrollen, Risiken
	// oder den Compliance-Stand; ohne Datenbank antworten sie mit einem
	// eigenen Fehler — aber nie mit 402.
	voll bool
}{
	{"/ai/draft-policy", `{"topic":"Passwortrichtlinie"}`, true},
	{"/ai/incident-guide", `{"summary":"Phishing-Mail geöffnet"}`, true},
	{"/ai/chat/stream", `{"prompt":"Was ist NIS2?"}`, true},
	{"/ai/report", `{"type":"gap_analysis"}`, false},
	{"/ai/advice", `{}`, false},
	{"/ai/controls/00000000-0000-0000-0000-0000000000c1/explain", `{}`, false},
	{"/ai/risks/00000000-0000-0000-0000-0000000000f1/narrative", `{}`, false},
}

func TestCommunity_KIOhneMonatsgrenze_ZaehlungFaelltAus(t *testing.T) {
	llm := stubLLM(t)
	e := echo.New()
	g := communityGroup(e, &license.License{Tier: "community", Features: []string{}, IssuedAt: time.Now()})
	// Redis ist gesetzt, damit RegisterWithOptions die Zählung überhaupt
	// verdrahtet. Rate-Limit und Cache sind aus (0), Redis wird nie gefragt.
	RegisterWithOptions(g, deadPool(t), "ollama", llm.URL+"/v1", "", "test-model", RegisterOptions{
		Redis: deadRedis(t),
	})

	for _, r := range communityKIRouten {
		t.Run(r.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/vaktcomply"+r.path, strings.NewReader(r.body))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)

			assert.NotEqual(t, http.StatusPaymentRequired, rec.Code,
				"Community darf für den KI-Berater nie 402 bekommen (Body: %s)", rec.Body.String())
			assert.NotContains(t, rec.Body.String(), "AI_CE_MONTHLY_LIMIT")
			if r.voll {
				assert.Equal(t, http.StatusOK, rec.Code, "Body: %s", rec.Body.String())
			}
		})
	}
}

// Die Statistik bleibt, die Grenze nicht: /ai/usage meldet limit -1 auch für
// Community. Das Frontend zeigt keinen Zähler „18/25" mehr (AK 3).
func TestCommunity_KIUsageMeldetKeineGrenze(t *testing.T) {
	e := echo.New()
	g := communityGroup(e, &license.License{Tier: "community", Features: []string{}, IssuedAt: time.Now()})
	RegisterWithOptions(g, nil, "ollama", "http://127.0.0.1:1/v1", "", "test-model", RegisterOptions{})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/vaktcomply/ai/usage", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var body struct {
		Used  int `json:"used"`
		Limit int `json:"limit"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, -1, body.Limit, "Community hat keine Monatsgrenze mehr")
}

// AK 6: Der KI-Agent mit Schreibrechten bleibt Pro. Ohne Schlüssel 402 —
// die Entfernung der Monatsgrenze darf dieses Gate nicht mitnehmen.
func TestCommunity_KIAgentBleibtPro(t *testing.T) {
	e := echo.New()
	g := communityGroup(e, &license.License{Tier: "community", Features: []string{}, IssuedAt: time.Now()})
	RegisterWithOptions(g, nil, "ollama", "http://127.0.0.1:1/v1", "", "test-model", RegisterOptions{})

	for _, p := range []string{"/ai/agent/run", "/ai/agent/runs/r1/approve", "/ai/agent/runs/r1/reject"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/vaktcomply"+p, strings.NewReader(`{"goal":"x"}`))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusPaymentRequired, rec.Code, "%s muss Pro bleiben", p)
	}
}
