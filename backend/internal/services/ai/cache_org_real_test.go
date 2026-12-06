//go:build integration

// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package ai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/license"
)

func countingLLM(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

// Der KI-Antwort-Cache darf keine Organisationsgrenze überschreiten.
//
// Bis 2026-12-06 bestand der Cache-Schlüssel nur aus Modell und Prompt. Stellte
// Organisation B dieselbe Anfrage wie Organisation A, bekam sie A's Antwort aus
// dem Cache — erzeugt womöglich von A's eigenem KI-Endpunkt (Org-Override) und
// ohne dass B's Anfrage den Anbieter erreichte. Der Schlüssel trägt jetzt
// Organisation, effektive Basis-URL und Modell (R1-SEC-15).
//
// Geprüft an gateAndGenerate direkt mit bytegleichem Prompt: Über die Routen
// unterscheiden sich die Prompts zweier Organisationen meist schon durch ihre
// Daten, ein Routentest bliebe dann auch ohne Fix grün.
func TestKICache_KeinTrefferUeberOrgGrenze(t *testing.T) {
	ctx := context.Background()
	rdb := realRedisForAI(ctx, t)
	llm, calls := countingLLM(t)

	svc := NewService(nil, llm.URL+"/v1", "", "test-model").
		WithUsageTracker(NewUsageTracker(rdb, nil, UsageTrackerConfig{CacheTTLSeconds: 300}))

	const orgA, orgB = "00000000-0000-0000-0000-00000000000a", "00000000-0000-0000-0000-00000000000b"
	for i := 0; i < 2; i++ {
		_, err := svc.gateAndGenerate(ctx, orgA, "advice", "System", "gleicher Prompt", true)
		require.NoError(t, err)
	}
	assert.Equal(t, int32(1), calls.Load(), "innerhalb derselben Organisation greift der Cache")

	_, err := svc.gateAndGenerate(ctx, orgB, "advice", "System", "gleicher Prompt", true)
	require.NoError(t, err)
	assert.Equal(t, int32(2), calls.Load(),
		"Organisation B darf keinen Cache-Treffer aus Organisation A bekommen")
}

// Richtlinien-Entwurf, Vorfall-Leitfaden und Risiko-Narrativ umgehen den
// Antwort-Cache: „Neu erzeugen" muss einen neuen Text liefern, und das
// Narrativ wird gespeichert. Vor diesem PR riefen die drei den Client direkt;
// über gateAndGenerate kamen sie sonst eine Stunde lang aus dem Cache.
// Rate-Limit, Quote und Nutzungserfassung (mit Tokens) bleiben.
func TestKICache_NeuErzeugenRoutenUmgehenCache(t *testing.T) {
	pool, orgID, cleanup := bootPostgresForAgentAudit(t)
	defer cleanup()
	ctx := context.Background()
	rdb := realRedisForAI(ctx, t)
	var riskID string
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO ck_risks (org_id, title, likelihood, impact) VALUES ($1::uuid, 'Ransomware', 3, 4)
		RETURNING id::text`, orgID).Scan(&riskID))
	llm, calls := countingLLM(t)

	e := echo.New()
	g := communityGroupFor(e, &license.License{Tier: "community", Features: []string{}, IssuedAt: time.Now()}, orgID)
	RegisterWithOptions(g, pool, "ollama", llm.URL+"/v1", "", "test-model", RegisterOptions{
		Redis:           rdb,
		CacheTTLSeconds: 3600,
	})

	for _, r := range []struct{ path, body string }{
		{"/ai/draft-policy", `{"topic":"Backup"}`},
		{"/ai/incident-guide", `{"summary":"Phishing"}`},
		{"/ai/risks/" + riskID + "/narrative", `{}`},
	} {
		before := calls.Load()
		require.Equal(t, http.StatusOK, postKI(e, r.path, r.body).Code, r.path)
		require.Equal(t, http.StatusOK, postKI(e, r.path, r.body).Code, r.path)
		assert.Equal(t, int32(2), calls.Load()-before, "%s: zwei Aufrufe müssen zwei Generierungen sein", r.path)
	}
	var tokens int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(tokens_in + tokens_out), 0)::int FROM ai_usage WHERE org_id = $1::uuid`, orgID).Scan(&tokens))
	assert.Equal(t, 30, tokens, "alle sechs Aufrufe erfasst, je 5 Tokens")
}
