//go:build integration

// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package ai

import (
	"context"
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

// Zuschnitt Community/Pro, Paket 1 gegen echtes Postgres (AK 1 und 5).
//
// Die 26. und die 100. KI-Anfrage im selben Monat laufen in Community ohne
// Schlüssel durch. Bis 2026-12-06 antwortete die Monatsgrenze ab der 26. mit 402.
// Die Zählung (ai_usage) bleibt bestehen — sie ist Statistik und Grundlage der
// Tages-Token-Quote, die weiter greift.

func seedOKUsage(t *testing.T, pool *pgxpool.Pool, orgID string, n int) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO ai_usage (org_id, model, duration_ms, status, request_id)
		SELECT $1::uuid, 'test-model', 1, 'ok', 'seed'
		FROM generate_series(1, $2)`, orgID, n)
	require.NoError(t, err)
}

func countOKUsage(t *testing.T, pool *pgxpool.Pool, orgID string) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT count(*) FROM ai_usage WHERE org_id = $1::uuid AND status = 'ok'`, orgID).Scan(&n))
	return n
}

func postKI(e *echo.Echo, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/vaktcomply"+path, strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func TestCommunity_26teUnd100steKIAnfrageImMonat(t *testing.T) {
	pool, orgID, cleanup := bootPostgresForAgentAudit(t)
	defer cleanup()
	llm := stubLLM(t)

	e := echo.New()
	g := communityGroupFor(e, &license.License{Tier: "community", Features: []string{}, IssuedAt: time.Now()}, orgID)
	RegisterWithOptions(g, pool, "ollama", llm.URL+"/v1", "", "test-model", RegisterOptions{
		Redis: deadRedis(t), // Rate-Limit und Cache aus: Redis wird nie gefragt
	})

	// 25 erfolgreiche Anfragen in diesem Monat — die alte Grenze ist erreicht.
	seedOKUsage(t, pool, orgID, 25)

	rec := postKI(e, "/ai/advice", `{}`)
	require.Equal(t, http.StatusOK, rec.Code, "26. Anfrage: %s", rec.Body.String())
	rec = postKI(e, "/ai/chat/stream", `{"prompt":"Was verlangt NIS2?"}`)
	require.Equal(t, http.StatusOK, rec.Code, "27. Anfrage (Stream): %s", rec.Body.String())
	assert.Equal(t, 27, countOKUsage(t, pool, orgID), "die Zählung bleibt als Statistik bestehen")

	// Weiter bis 99 — die 100. Anfrage läuft ebenfalls.
	seedOKUsage(t, pool, orgID, 99-countOKUsage(t, pool, orgID))
	rec = postKI(e, "/ai/advice", `{}`)
	require.Equal(t, http.StatusOK, rec.Code, "100. Anfrage: %s", rec.Body.String())
	for _, p := range []struct{ path, body string }{
		{"/ai/draft-policy", `{"topic":"Backup"}`},
		{"/ai/incident-guide", `{"summary":"Ransomware"}`},
		{"/ai/report", `{"type":"gap_analysis"}`},
	} {
		rec = postKI(e, p.path, p.body)
		assert.Equal(t, http.StatusOK, rec.Code, "%s nach 100 Anfragen: %s", p.path, rec.Body.String())
	}

	// Die monatliche Statistik meldet die Zahl, aber keine Grenze.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/vaktcomply/ai/usage", nil)
	usage := httptest.NewRecorder()
	e.ServeHTTP(usage, req)
	require.Equal(t, http.StatusOK, usage.Code)
	assert.Contains(t, usage.Body.String(), `"limit":-1`)
}

// AK 5: Die Tages-Token-Quote je Organisation greift weiter. Sie schützt den
// Server des Kunden vor Dauerlast und ist keine Bezahlschranke.
func TestCommunity_TagesTokenQuoteGreiftWeiter(t *testing.T) {
	pool, orgID, cleanup := bootPostgresForAgentAudit(t)
	defer cleanup()
	llm := stubLLM(t)

	e := echo.New()
	g := communityGroupFor(e, &license.License{Tier: "community", Features: []string{}, IssuedAt: time.Now()}, orgID)
	RegisterWithOptions(g, pool, "ollama", llm.URL+"/v1", "", "test-model", RegisterOptions{
		Redis:           deadRedis(t),
		DailyTokenLimit: 1,
	})

	// Erste Anfrage: noch 0 Tokens heute → läuft, der Stub meldet 5 Tokens.
	rec := postKI(e, "/ai/advice", `{}`)
	require.Equal(t, http.StatusOK, rec.Code, "erste Anfrage: %s", rec.Body.String())

	// Zweite Anfrage: Quote (1 Token) überschritten → abgelehnt.
	rec = postKI(e, "/ai/chat/stream", `{"prompt":"noch eine Frage"}`)
	assert.Equal(t, http.StatusForbidden, rec.Code, "Body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "AI_QUOTA_EXCEEDED")
}
