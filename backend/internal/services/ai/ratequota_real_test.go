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

	"github.com/matharnica/vakt/internal/shared/tclocal"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcwait "github.com/testcontainers/testcontainers-go/wait"

	"github.com/labstack/echo/v4"

	"github.com/matharnica/vakt/internal/license"
)

// Rate-Limit je Minute gegen echtes Redis und Postgres: Auf jeder der sieben
// LLM-Routen wird die (n+1)-te Anfrage im selben Minutenfenster mit 429
// AI_RATE_LIMITED abgelehnt — für Community und Pro gleich. Vor 2026-12-06
// liefen draft-policy, incident-guide, explain und narrative ungebremst.

func realRedisForAI(ctx context.Context, t *testing.T) *redis.Client {
	t.Helper()
	ctr, err := testcontainers.GenericContainer(ctx, tclocal.Request(testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "redis:7.4.10-alpine@sha256:e7723ff73d963f5cc6d9c4643ea3d989527a402a319239054e9472a7fb9219a2",
			ExposedPorts: []string{"6379/tcp"},
			WaitingFor:   tcwait.ForListeningPort("6379/tcp").WithStartupTimeout(60 * time.Second),
		},
		Started: true,
	}))
	if err != nil {
		if strings.Contains(err.Error(), "permission denied") ||
			strings.Contains(err.Error(), "Cannot connect to the Docker daemon") {
			t.Skipf("integration: Docker unavailable (%v)", err)
		}
		t.Fatalf("redis container: %v", err)
	}
	host, err := ctr.Host(ctx)
	require.NoError(t, err)
	port, err := ctr.MappedPort(ctx, "6379/tcp")
	require.NoError(t, err)
	rdb := redis.NewClient(&redis.Options{Addr: host + ":" + port.Port()})
	t.Cleanup(func() {
		_ = rdb.Close()
		_ = ctr.Terminate(context.Background())
	})
	return rdb
}

func TestJedeLLMRoute_NPlus1teAnfrageImFenster429(t *testing.T) {
	pool, orgID, cleanup := bootPostgresForAgentAudit(t)
	defer cleanup()
	ctx := context.Background()
	rdb := realRedisForAI(ctx, t)
	llm := stubLLM(t)

	const rpm = 2
	for _, lic := range []*license.License{
		{Tier: "community", Features: []string{}, IssuedAt: time.Now()},
		{Tier: "pro", Features: []string{"agent_write_tools", "ai_advisor"}, IssuedAt: time.Now()},
	} {
		e := echo.New()
		g := communityGroupFor(e, lic, orgID)
		RegisterWithOptions(g, pool, "ollama", llm.URL+"/v1", "", "test-model", RegisterOptions{
			Redis:        rdb,
			RateLimitRPM: rpm,
		})
		for _, r := range communityKIRouten {
			t.Run(lic.Tier+r.path, func(t *testing.T) {
				// Frisches Fenster je Route: der Zähler gilt je Organisation
				// über alle Routen.
				require.NoError(t, rdb.FlushDB(ctx).Err())
				for i := 1; i <= rpm; i++ {
					rec := postKI(e, r.path, r.body)
					assert.NotEqual(t, http.StatusTooManyRequests, rec.Code,
						"Anfrage %d von %d darf nicht am Rate-Limit scheitern: %s", i, rpm, rec.Body.String())
				}
				rec := postKI(e, r.path, r.body)
				assert.Equal(t, http.StatusTooManyRequests, rec.Code, "Anfrage %d: %s", rpm+1, rec.Body.String())
				assert.Contains(t, rec.Body.String(), "AI_RATE_LIMITED")
				assert.NotEmpty(t, rec.Header().Get("Retry-After"))
			})
		}
	}
}

// Tages-Quote auf einer Route, die bis 2026-12-06 weder geprüft noch mit
// Tokens erfasst wurde: draft-policy zählt jetzt Tokens, die zweite Anfrage
// über der Quote wird abgelehnt.
func TestDraftPolicy_ZaehltTokensUndTagesQuoteGreift(t *testing.T) {
	pool, orgID, cleanup := bootPostgresForAgentAudit(t)
	defer cleanup()
	llm := stubLLM(t)

	e := echo.New()
	g := communityGroupFor(e, &license.License{Tier: "community", Features: []string{}, IssuedAt: time.Now()}, orgID)
	RegisterWithOptions(g, pool, "ollama", llm.URL+"/v1", "", "test-model", RegisterOptions{
		Redis:           deadRedis(t),
		DailyTokenLimit: 1,
	})

	rec := postKI(e, "/ai/draft-policy", `{"topic":"Backup"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var tokens int
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT COALESCE(SUM(tokens_in + tokens_out), 0)::int FROM ai_usage WHERE org_id = $1::uuid`, orgID).Scan(&tokens))
	assert.Equal(t, 5, tokens, "draft-policy muss Tokens erfassen")

	rec = postKI(e, "/ai/draft-policy", `{"topic":"Backup 2"}`)
	assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "AI_QUOTA_EXCEEDED")
}

// NewLoadGate (für POST /vaktcomply/policies/generate-draft, R1-SEC-14):
// die (n+1)-te Anfrage im Fenster bekommt 429, jede erfolgreiche Anfrage
// landet als Zeile in ai_usage.
func TestNewLoadGate_NPlus1te429UndNutzungErfasst(t *testing.T) {
	pool, orgID, cleanup := bootPostgresForAgentAudit(t)
	defer cleanup()
	ctx := context.Background()
	rdb := realRedisForAI(ctx, t)

	const rpm = 2
	gate := NewLoadGate(pool, "test-model", RegisterOptions{Redis: rdb, RateLimitRPM: rpm})
	e := echo.New()
	e.POST("/vaktcomply/policies/generate-draft", func(c echo.Context) error {
		return c.JSON(http.StatusOK, map[string]string{"draft": "x"})
	}, func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("org_id", orgID)
			return next(c)
		}
	}, gate)

	do := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/vaktcomply/policies/generate-draft", nil))
		return rec
	}
	for i := 1; i <= rpm; i++ {
		require.Equal(t, http.StatusOK, do().Code, "Anfrage %d", i)
	}
	rec := do()
	assert.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "AI_RATE_LIMITED")

	var ok int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FROM ai_usage WHERE org_id = $1::uuid AND status = 'ok'`, orgID).Scan(&ok))
	assert.Equal(t, rpm, ok, "jede erfolgreiche Generierung wird erfasst")
}
