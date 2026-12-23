// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package main

import (
	"context"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/matharnica/vakt/internal/admin"
	"github.com/matharnica/vakt/internal/auth"
	"github.com/matharnica/vakt/internal/config"
	"github.com/matharnica/vakt/internal/license"
	"github.com/matharnica/vakt/internal/services/ai"
)

// ── S46-3: /health response types ────────────────────────────────────────────

// componentStatus is the per-subsystem health entry.
type componentStatus struct {
	Status    string `json:"status"` // "ok" | "error" | "disabled"
	LatencyMs int64  `json:"latency_ms,omitempty"`
}

// healthComponents groups all subsystem statuses.
type healthComponents struct {
	DB    componentStatus `json:"db"`
	Redis componentStatus `json:"redis"`
	AI    componentStatus `json:"ai"`
}

// healthResponse is the canonical /health response.
// CRITICAL fields (demo, sso_enabled, version) must always be present.
type healthResponse struct {
	Status     string           `json:"status"` // "ok" | "degraded" | "down"
	Version    string           `json:"version"`
	Demo       bool             `json:"demo"`
	SSOEnabled bool             `json:"sso_enabled"`
	Components healthComponents `json:"components"`
}

// aiHealthCache memoises the AI-provider probe. /health is public and scraped every
// 30s; without the cache a flood of /health hits would each open a (guarded, 3s)
// outbound connection to the AI provider — a mild amplification surface (R-H09-review).
// The cache bounds it to at most one probe per aiHealthTTL regardless of request rate.
var (
	aiHealthMu  sync.Mutex
	aiHealthAt  time.Time
	aiHealthRes componentStatus
)

const aiHealthTTL = 10 * time.Second

func cachedAIHealth(ctx context.Context, cfg *config.Config) componentStatus {
	aiHealthMu.Lock()
	if !aiHealthAt.IsZero() && time.Since(aiHealthAt) < aiHealthTTL {
		res := aiHealthRes
		aiHealthMu.Unlock()
		return res
	}
	aiHealthMu.Unlock()

	aiCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	start := time.Now()
	ok := ai.NewAIClient(cfg.AIBaseURL, cfg.AIAPIKey, cfg.AIModel).IsAvailable(aiCtx)
	cancel()
	res := componentStatus{Status: "error", LatencyMs: time.Since(start).Milliseconds()}
	if ok {
		res.Status = "ok"
	}

	aiHealthMu.Lock()
	aiHealthAt, aiHealthRes = time.Now(), res
	aiHealthMu.Unlock()
	return res
}

// healthHandler builds the /health response. db and rdb may be nil when called
// before the DB/Redis connections are established (early startup).
func healthHandler(c echo.Context, cfg *config.Config, db *pgxpool.Pool, rdb *redis.Client, uiOIDC auth.OIDCConfigSource) error {
	// sso_enabled is true exactly when GET /auth/sso/methods offers a way
	// (story sso-lauffaehig G-3): same function, licence included (N5). It used
	// to also read org_oidc_configs, which the login never read — the button
	// then ended in 501 (R1-KW-188). Since Teil B the login does read it: uiOIDC
	// is the same source the login uses (nil before the pool exists).
	lic, _ := c.Get("license").(*license.License)
	ssoEnabled := auth.ResolveSSOMethods(c.Request().Context(), cfg, lic, db, uiOIDC).Any()
	resp := healthResponse{
		Status:     "ok",
		Version:    cfg.Version,
		Demo:       cfg.DemoSeed,
		SSOEnabled: ssoEnabled,
	}

	// DB component check
	if db != nil {
		ctx, cancel := context.WithTimeout(c.Request().Context(), 2*time.Second)
		defer cancel()
		start := time.Now()
		err := db.Ping(ctx)
		resp.Components.DB = componentStatus{
			Status:    "ok",
			LatencyMs: time.Since(start).Milliseconds(),
		}
		if err != nil {
			resp.Components.DB.Status = "error"
			resp.Status = "down"
		}
	} else {
		resp.Components.DB = componentStatus{Status: "disabled"}
	}

	// Redis component check
	if rdb != nil {
		ctx, cancel := context.WithTimeout(c.Request().Context(), 1*time.Second)
		defer cancel()
		start := time.Now()
		err := rdb.Ping(ctx).Err()
		resp.Components.Redis = componentStatus{
			Status:    "ok",
			LatencyMs: time.Since(start).Milliseconds(),
		}
		if err != nil {
			resp.Components.Redis.Status = "error"
			if resp.Status != "down" {
				resp.Status = "degraded"
			}
		}
	} else {
		resp.Components.Redis = componentStatus{Status: "disabled"}
	}

	// AI component check. ai:ok must mean the provider actually answers, not merely
	// that one is configured (R-C01/G13/S131-A4): the egress-null network made the
	// model un-pullable while /health still reported "ok". IsAvailable probes the
	// provider's /v1/models via the SSRF-guarded client. AI is optional, so a failure
	// marks only this component "error" — it does not degrade the overall status.
	if cfg.AIProvider == "" || cfg.AIProvider == "disabled" {
		resp.Components.AI = componentStatus{Status: "disabled"}
	} else {
		resp.Components.AI = cachedAIHealth(c.Request().Context(), cfg)
	}

	// Determine HTTP status code
	httpStatus := http.StatusOK
	if resp.Status == "degraded" || resp.Status == "down" {
		httpStatus = http.StatusServiceUnavailable
	}
	return c.JSON(httpStatus, resp)
}

func setupEcho(lifecycleCtx context.Context, cfg *config.Config) (*echo.Echo, *echo.Echo) {
	log := zerolog.New(os.Stdout).With().Timestamp().Logger()

	e := echo.New()
	e.HideBanner = true
	e.HidePort = true

	// Trust X-Forwarded-For from the reverse proxy (nginx in the compose stack).
	// VAKT_TRUSTED_PROXIES is a comma-separated CIDR list — each range becomes
	// an echo.TrustIPRange so XFF entries originating from outside the trusted
	// set are ignored. Echo's bare ExtractIPFromXFFHeader() with no options
	// trusts every hop in the chain, which lets an external client spoof a
	// trusted IP by sending its own XFF header. Audit finding "XFF without
	// TrustOption" — see docs/market-readiness-strategy.md.
	if trustedProxies := os.Getenv("VAKT_TRUSTED_PROXIES"); trustedProxies != "" {
		opts := buildXFFTrustOptions(trustedProxies, &log)
		e.IPExtractor = echo.ExtractIPFromXFFHeader(opts...)
		log.Info().Str("trusted_proxies", trustedProxies).Int("trust_options", len(opts)).Msg("IPExtractor configured for reverse proxy with explicit trust options")
	} else {
		e.IPExtractor = echo.ExtractIPDirect()
		log.Warn().Msg("VAKT_TRUSTED_PROXIES not set — running in direct IP mode. If this instance is behind a reverse proxy, IP-based rate limits and admin allowlists will see the proxy IP instead of the client IP. Set VAKT_TRUSTED_PROXIES to the proxy CIDR to fix.")
	}

	// The instance licence is a holder, not a value: POST /license/activate and
	// the auto-renewal must be able to replace it while the process runs. A
	// captured *License meant an activated key never reached the routes outside
	// `protected` (R1-17-L04/L05).
	licInst := license.NewInstance(license.Load(cfg.LicenseKey, cfg.DemoSeed))

	// Apply the global middleware chain (request-id, OTel, security headers,
	// logging, CORS, body limit, timeout, demo guard, license context).
	applyMiddleware(e, cfg, log, licInst)
	warnIncompleteCasdoorEnv(log, cfg)

	// Liveness — always responds while the process is up.
	// Enthält flags die das Frontend braucht (siehe useDemoMode, Login.tsx):
	//   demo         — schaltet die Login-Page in den Ephemeral-Demo-Flow
	//   sso_enabled  — blendet den SSO-Button ein/aus
	//   version      — wird im Footer angezeigt
	//
	// S46-3: response extended with `components` for operational visibility.
	// CRITICAL: demo, sso_enabled, version must never be removed — they are
	// used by the frontend and the release smoke-test (api-contract-checklist.md).
	//
	// S90-8 (#9): this is the *fallback* /health registration. It runs with nil
	// db/rdb so that /health still answers when VAKT_DB_URL is unset and we take
	// the early return below (line ~322). When a DB IS available, the same route
	// is deliberately re-registered further down (search "re-register /health")
	// with live pool+rdb so the response gains DB/Redis/AI component statuses —
	// Echo keeps the last registration for a given method+path. The duplication
	// is intentional: removing either breaks one of the two startup paths.
	e.GET("/health", func(c echo.Context) error {
		return healthHandler(c, cfg, nil, nil, nil)
	})

	// security.txt — public, no auth, RFC 9116.
	e.GET("/.well-known/security.txt", admin.HandleSecurityTXT)

	// Internal server — binds on all interfaces but port 8081 is NOT published
	// in docker-compose.yml (no ports: entry), so it is only reachable from
	// containers in the same Docker network (e.g. backup-cron). Auth is still
	// required (master-key bearer token). Never add a ports: mapping for 8081.
	internal := echo.New()
	internal.HideBanner = true
	internal.HidePort = true

	if cfg.DBUrl == "" {
		log.Warn().Msg("VAKT_DB_URL not set — all routes disabled")
		return e, internal
	}

	// Register all DB-dependent routes (auth, modules, admin, etc.). Returns
	// early-and-silently inside registerRoutes if the DB/Redis/secret-key
	// prerequisites are not met; the partially configured Echo instance is
	// still returned so /health stays reachable.
	registerRoutes(lifecycleCtx, e, internal, cfg, log, licInst)

	return e, internal
}

// warnIncompleteCasdoorEnv logs which CASDOOR_* variable is missing when the
// OIDC source from the environment is only partly set (story sso-lauffaehig
// A-10). Only names, never values. Such a source does not count: the login
// page shows no SSO button, and the entry redirects to sso_unavailable.
func warnIncompleteCasdoorEnv(l zerolog.Logger, cfg *config.Config) {
	if missing := cfg.CasdoorEnvMissing(); len(missing) > 0 {
		l.Warn().Strs("missing", missing).
			Msg("OIDC via CASDOOR_* is incomplete and therefore off — set CASDOOR_URL, CASDOOR_CLIENT_ID and CASDOOR_CLIENT_SECRET together")
	}
}
