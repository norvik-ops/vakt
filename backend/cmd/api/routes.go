// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package main

import (
	"context"
	"encoding/hex"
	"net/http"
	httppprof "net/http/pprof" // #nosec G108 -- S98-4: handlers only on a dedicated mux in registerRoutes (opt-in VAKT_PPROF_ENABLED, bound to 127.0.0.1:6060); DefaultServeMux is never served
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"

	"github.com/matharnica/vakt/internal/admin"
	"github.com/matharnica/vakt/internal/auth"
	"github.com/matharnica/vakt/internal/config"
	"github.com/matharnica/vakt/internal/license"
	"github.com/matharnica/vakt/internal/modules/vaktcomply"
	"github.com/matharnica/vakt/internal/modules/vaktcomply/assets"
	"github.com/matharnica/vakt/internal/services/ai"
	"github.com/matharnica/vakt/internal/services/alerting"
	"github.com/matharnica/vakt/internal/services/evidence_auto"
	scimSvc "github.com/matharnica/vakt/internal/services/scim"
	"github.com/matharnica/vakt/internal/shared/account"
	"github.com/matharnica/vakt/internal/shared/apidocs"
	"github.com/matharnica/vakt/internal/shared/apikeys"
	"github.com/matharnica/vakt/internal/shared/audit"
	"github.com/matharnica/vakt/internal/shared/clienterrors"
	"github.com/matharnica/vakt/internal/shared/comments"
	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
	"github.com/matharnica/vakt/internal/shared/dashboard"
	"github.com/matharnica/vakt/internal/shared/dataexport"
	shareddb "github.com/matharnica/vakt/internal/shared/db"
	"github.com/matharnica/vakt/internal/shared/demo"
	"github.com/matharnica/vakt/internal/shared/feedback"
	"github.com/matharnica/vakt/internal/shared/metrics"
	sharedmw "github.com/matharnica/vakt/internal/shared/middleware"
	"github.com/matharnica/vakt/internal/shared/nis2wizard"
	"github.com/matharnica/vakt/internal/shared/notifications"
	"github.com/matharnica/vakt/internal/shared/notify"
	"github.com/matharnica/vakt/internal/shared/onboarding"
	"github.com/matharnica/vakt/internal/shared/platform/auditor"
	cloudintegration "github.com/matharnica/vakt/internal/shared/platform/integrations/cloud"
	ghintegration "github.com/matharnica/vakt/internal/shared/platform/integrations/github"
	"github.com/matharnica/vakt/internal/shared/platform/ldap"
	"github.com/matharnica/vakt/internal/shared/platform/trustcenter"
	sharedwebhooks "github.com/matharnica/vakt/internal/shared/platform/webhooks"
	"github.com/matharnica/vakt/internal/shared/retention"
	"github.com/matharnica/vakt/internal/shared/scheduledreports"
	"github.com/matharnica/vakt/internal/shared/search"
	"github.com/matharnica/vakt/internal/shared/setup"
	"github.com/matharnica/vakt/internal/shared/updatecheck"
	"github.com/matharnica/vakt/internal/shared/usermgmt"
)

// readinessDBPinger / readinessRedisPinger are the minimal surfaces the
// readiness handler needs, so it can be unit-tested with fakes (S87-4).
// *pgxpool.Pool and *redis.Client satisfy them in production.
type readinessDBPinger interface {
	Ping(ctx context.Context) error
}
type readinessRedisPinger interface {
	Ping(ctx context.Context) *redis.StatusCmd
}

// readinessHandler returns the /health/ready handler. On a DB or Redis failure
// it returns a generic component status (503) — never the raw err.Error(),
// which could leak internal hostnames/ports/driver details to an
// unauthenticated client (S87-4, F-08). The detail is logged for Ops.
func readinessHandler(db readinessDBPinger, rdb readinessRedisPinger, ver string, logger zerolog.Logger) echo.HandlerFunc {
	return func(c echo.Context) error {
		ctx := c.Request().Context()
		dbStart := time.Now()
		if err := db.Ping(ctx); err != nil {
			logger.Error().Err(err).Msg("health/ready: database ping failed")
			return c.JSON(http.StatusServiceUnavailable, map[string]string{
				"status": "unavailable", "component": "database", "error": "database unavailable",
			})
		}
		dbLatencyMs := time.Since(dbStart).Milliseconds()
		redisStart := time.Now()
		if err := rdb.Ping(ctx).Err(); err != nil {
			logger.Error().Err(err).Msg("health/ready: redis ping failed")
			return c.JSON(http.StatusServiceUnavailable, map[string]string{
				"status": "unavailable", "component": "redis", "error": "redis unavailable",
			})
		}
		redisLatencyMs := time.Since(redisStart).Milliseconds()
		return c.JSON(http.StatusOK, map[string]any{
			"status":           "ready",
			"db_latency_ms":    dbLatencyMs,
			"redis_latency_ms": redisLatencyMs,
			"version":          ver,
		})
	}
}

// registerRoutes connects to the database and registers all DB-dependent
// routes — public wizards, auth, module endpoints, admin, webhooks, metrics,
// and pprof. It returns early (without error) when the DB, Redis, or secret
// key prerequisites are not met; the caller's Echo instance is left with only
// the routes that were successfully registered.
func registerRoutes(lifecycleCtx context.Context, e *echo.Echo, internal *echo.Echo, cfg *config.Config, log zerolog.Logger, licInst *license.Instance) {
	ctx := context.Background()
	pool, err := shareddb.Connect(ctx, cfg.DBUrl)
	if err != nil {
		log.Warn().Err(err).Msg("DB unavailable — all routes disabled")
		return
	}

	// A licence activated through the UI lives in license_keys, not in
	// VAKT_LICENSE_KEY. Without this the instance would come back as Community
	// after every restart on exactly the routes that have no org context —
	// GET /license, the SSO login entry points, SCIM. No-op when an env key or
	// the demo seed already supplied a Pro licence.
	license.AdoptActivatedKey(ctx, pool, licInst)

	api := e.Group("/api/v1")

	// R1-B1-N1: readiness must reflect the API's REAL state. The early returns
	// below (missing/invalid VAKT_REDIS_URL or VAKT_SECRET_KEY) skip every auth
	// and module route, leaving an API that serves only public paths — yet a
	// DB-only probe stayed 200, so a typo in VAKT_REDIS_URL produced a container
	// Docker reported healthy while every authenticated route 404'd. This flag is
	// set at those returns so /health/ready reports 503 instead of a false green.
	var authRoutesDisabled atomic.Bool

	// Readiness — checks DB connectivity (registered after pool is available).
	e.GET("/health/ready", func(c echo.Context) error {
		if authRoutesDisabled.Load() {
			log.Error().Msg("health/ready: auth/module routes disabled (check VAKT_REDIS_URL / VAKT_SECRET_KEY)")
			return c.JSON(http.StatusServiceUnavailable, map[string]string{
				"status": "unavailable", "component": "routes", "error": "service not fully initialised",
			})
		}
		if err := pool.Ping(c.Request().Context()); err != nil {
			log.Error().Err(err).Msg("health/ready: database ping failed")
			return c.JSON(http.StatusServiceUnavailable, map[string]string{
				"status": "unavailable", "component": "database", "error": "database unavailable",
			})
		}
		return c.JSON(http.StatusOK, map[string]string{"status": "ready"})
	})

	// Trust Center — public, no auth
	trustcenter.Register(api, pool)
	log.Info().Msg("trust center routes registered")

	// Early Redis init — used by pre-auth rate limiters (nis2/setup) via IPRateLimitRedis
	// which fails open when rdb is nil, so public routes stay up even without Redis.
	var rdb *redis.Client
	var redisOpt *redis.Options
	if cfg.RedisUrl != "" {
		if parsedOpt, parseErr := redis.ParseURL(cfg.RedisUrl); parseErr == nil {
			redisOpt = parsedOpt
			rdb = redis.NewClient(redisOpt)
		}
	}
	// S98-5: let notify.Send push SSE wakeups via Redis Pub/Sub (no-op if rdb nil).
	notify.SetPublisher(rdb)

	// Sprint 19 / S19-1: NIS2-Self-Assessment-Wizard — public, no auth.
	// Rate-limited against abuse (5 req/min/IP). Redis-backed via IPRateLimitRedis
	// (fails open when Redis is unavailable, so the wizard stays reachable).
	nis2RateLimiter := sharedmw.IPRateLimitRedis(rdb, "nis2", 5, 5*time.Minute, true)
	nis2wizardHandler := nis2wizard.NewHandler(nis2wizard.NewService(pool), cfg.SecretKey)
	nis2wizard.Register(api.Group("/public/nis2-assessment", nis2RateLimiter), nis2wizardHandler)
	log.Info().Msg("nis2 wizard public routes registered")

	// S28-1: NIS2 Embedded-Mode — override the global X-Frame-Options: DENY and
	// CSP frame-ancestors 'none' for paths that must be embeddable in partner iframes.
	// Applies to both the API endpoints and the frontend SPA route (/nis2-check).
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			p := c.Request().URL.Path
			isNIS2Public := strings.HasPrefix(p, "/nis2-check") ||
				strings.HasPrefix(p, "/api/v1/public/nis2-assessment")
			if isNIS2Public {
				// Remove the restrictive X-Frame-Options set by the global Secure middleware.
				c.Response().Header().Del("X-Frame-Options")
				// Override the CSP to allow framing from any origin (see ADR-0028).
				c.Response().Header().Set("Content-Security-Policy",
					"default-src 'self'; script-src 'self'; style-src-elem 'self'; style-src-attr 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; frame-ancestors *; object-src 'none'; base-uri 'self'")
				// Minimize hostname leakage when navigating from the embedded iframe.
				c.Response().Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
			}
			return next(c)
		}
	})

	// Setup wizard — rate-limited, no auth (only works before first org exists).
	//
	// Two limits, not one (R1-SA18-03). The strict 5/5min limiter guards the POST
	// that creates the first org — an abuse-sensitive write. GET /status is polled
	// by the frontend on every page load; behind the strict limiter it ran into
	// 429s that the frontend swallowed, silently disabling the setup switch. It
	// gets its own generous read limiter (fail-open) so a real operator setting up
	// the instance is never locked out, while the write stays tightly bounded.
	setupPostLimiter := sharedmw.IPRateLimitRedis(rdb, "setup", 5, 5*time.Minute, true)
	setupStatusLimiter := sharedmw.IPRateLimitRedis(rdb, "setup_status", 60, time.Minute, false)
	setupHandler := setup.NewHandler(pool).WithDemoMode(cfg.DemoSeed)
	setup.Register(api.Group("/setup", setupStatusLimiter), setupHandler, setupPostLimiter)
	log.Info().Msg("setup routes registered")

	if cfg.RedisUrl == "" || cfg.SecretKey == "" {
		log.Warn().Msg("VAKT_REDIS_URL or VAKT_SECRET_KEY not set — auth/module routes disabled")
		authRoutesDisabled.Store(true) // R1-B1-N1: make /health/ready report 503, not a false green
		return
	}

	if redisOpt == nil {
		log.Warn().Msg("invalid Redis URL — auth/module routes disabled")
		authRoutesDisabled.Store(true) // R1-B1-N1: a typo in VAKT_REDIS_URL must fail the readiness probe
		return
	}

	// Decode the raw master key once and derive purpose-specific sub-keys via HKDF.
	// This ensures a compromise of one derived key cannot be extended to others.
	//
	// HISTORY (ADR-0058, S90-1): every service key below is derived — vault, TOTP,
	// alert, GitHub, cloud, webhook AND paseto. Before commit 2f06da9f (v0.25–0.29)
	// these services used the RAW master key directly; that commit switched them to
	// derived keys WITHOUT a re-encryption migration. This was a breaking change for
	// any instance that had persisted raw-key-encrypted secrets, but it is safe in
	// practice because the install base is demo-ephemeral + pentest-local only (no
	// long-lived instance carried pre-2f06da9f ciphertext across the upgrade). See
	// ADR-0058 for the verify result and the documented emergency lazy-upgrade path.
	rawMasterKey, err := hex.DecodeString(cfg.SecretKey)
	if err != nil {
		log.Warn().Err(err).Msg("invalid secret key (hex decode) — auth/module routes disabled")
		return
	}

	// Derive per-service keys via HKDF-SHA256.  Each service gets a unique 32-byte
	// sub-key so a compromise of one cannot be extended to others.
	deriveKey := func(purpose string) []byte {
		k, kErr := sharedcrypto.DeriveServiceKey(rawMasterKey, purpose)
		if kErr != nil {
			log.Fatal().Err(kErr).Str("purpose", purpose).Msg("HKDF key derivation failed")
		}
		return k
	}
	totpKey := deriveKey("vakt-totp-v1")
	alertKey := deriveKey("vakt-alert-v1")
	ghKey := deriveKey("vakt-github-v1")
	cloudKey := deriveKey("vakt-cloud-v1")
	webhookKey := deriveKey("vakt-webhook-v1")

	pasetoKeyBytes := deriveKey("vakt-paseto-v1")
	pasetoKey, err := auth.GenerateSymmetricKeyFromBytes(pasetoKeyBytes)
	if err != nil {
		log.Warn().Err(err).Msg("invalid derived PASETO key — auth/module routes disabled")
		return
	}

	// Auth routes — rate-limited (see authRateLimiter below), no token middleware (they issue tokens).

	// S46-3 / S90-8 (#9): re-register /health now that pool + rdb exist. This
	// intentionally overrides the nil-db/rdb fallback registered earlier (search
	// "fallback /health registration"); Echo uses the last handler for the route.
	// Overriding here gives us DB + Redis + AI component statuses.
	//
	// The admin service is built here, ahead of its routes, because it owns
	// org_oidc_configs and its sealed secret: its OIDCClientConfig is the OIDC
	// source of the user interface, which /health.sso_enabled, GET
	// /auth/sso/methods and the login read alike (story sso-lauffaehig 5.4, G-3).
	adminSvc := admin.NewService(pool, cfg.ModulesEnabled)
	adminSvc.WithNotifyService(notify.NewService(pool, cfg))
	adminSvc.WithMasterKey(rawMasterKey)
	adminSvc.WithOIDCEnvironment(cfg)
	uiOIDCSource := auth.OIDCConfigSource(adminSvc.OIDCClientConfig)
	// /health and GET /auth/sso/methods only ask whether the row is usable; this
	// source answers that without the secret and decrypts only after a change.
	uiOIDCAvailability := auth.OIDCConfigSource(adminSvc.OIDCAvailability)
	e.GET("/health", func(c echo.Context) error {
		return healthHandler(c, cfg, pool, rdb, uiOIDCAvailability)
	})

	// Extend readiness check to include Redis now that rdb is available.
	e.GET("/health/ready", readinessHandler(pool, rdb, version, log))

	// Auth routes — Redis-backed limits on the four credential-submission
	// endpoints (redisAuthRL: login 5/min per (IP, e-mail) + 30/min per IP,
	// register and password reset 5/min per IP — R1-KW-4, S45-5), plus a per-IP
	// Redis limiter on the full auth group for burst protection on the other
	// endpoints (S78-6d). The group limiter skips the routes with their own
	// limiter (sharedmw.OwnLimitAuthRoutes): POST /auth/login brings its own
	// per-IP cap, and 5/min per IP on top would lock a whole office NAT out
	// again from the 6th login of the minute; the SSO routes have their own pots
	// below (story sso-lauffaehig 5.7).
	authRateLimiter := sharedmw.SkipPaths(sharedmw.IPRateLimitRedis(rdb, "auth", 5, time.Minute, false), sharedmw.OwnLimitAuthRoutes...)
	redisAuthRL := sharedmw.AuthRateLimit(rdb)
	ssoLimiters := auth.NewSSOLimiters(rdb) // own pots for the SSO routes, story sso-lauffaehig 5.7
	authSvc := auth.NewService(pool, rdb, pasetoKey)
	// ADR-0044: default fail-closed on Redis outage. Operators can opt back
	// into the legacy fail-open behaviour by setting
	// VAKT_AUTH_FAIL_OPEN_ON_REDIS_OUTAGE=true. This accepts a short
	// brute-force window during a Redis outage in exchange for availability.
	if os.Getenv("VAKT_AUTH_FAIL_OPEN_ON_REDIS_OUTAGE") == "true" {
		authSvc = authSvc.WithFailOpenOnRedisOutage(true)
		log.Warn().Msg("auth: VAKT_AUTH_FAIL_OPEN_ON_REDIS_OUTAGE=true — lockout checks will fail open during Redis outages (audit-relevant choice)")
	}
	if raw := os.Getenv("VAKT_RATELIMIT_IP_MAX"); raw != "" {
		if ipMax, err := strconv.Atoi(raw); err == nil && ipMax > 0 {
			authSvc = authSvc.WithIPLockoutMax(ipMax)
			log.Info().Int("ip_max", ipMax).Msg("auth: custom VAKT_RATELIMIT_IP_MAX configured")
		}
	}
	// Teil B (story sso-lauffaehig 5.4): the login takes the OIDC configuration
	// of the user interface first; every save there re-authenticates the admin
	// with password or TOTP (B-10), which needs the TOTP key.
	authSvc.WithOIDCConfigSource(uiOIDCSource).WithOIDCMethodsSource(uiOIDCAvailability).WithTOTPKey(totpKey)
	adminSvc.WithReauthVerifier(authSvc.VerifyReauth)
	authHandler := auth.NewHandler(authSvc, cfg)

	// An admin issuing a password reset for another member is break-glass, the
	// same class as the MFA reset and the role change next to it, and it has to
	// leave a trace. The auth package cannot call audit.Write itself — audit
	// imports auth for its route registration, so the direct call would be an
	// import cycle — hence the injection seam. This is the composition root, the
	// one place that imports both; wired here it stays a single line instead of a
	// dependency inversion nobody can follow.
	//
	// Unwired, the seam is silent: the reset keeps working and simply records
	// nothing, which is the worst shape a missing audit entry can have. The
	// regression test cmd/api/admin_reset_audit_wiring_test.go asserts the entry
	// actually lands.
	//
	// Shape follows the sibling break-glass entry in usermgmt (action reset_mfa):
	// the target is identified by its user id, not by its address. `delivered`
	// records whether the reset mail actually went out — an admin-issued reset
	// that never reached the user is a different event to an auditor than one
	// that did, and the handler already knows which happened.
	auth.SetAdminResetAuditWriter(func(ctx context.Context, e auth.AdminResetAuditEntry) {
		audit.Write(ctx, pool, audit.WriteEntry{
			OrgID:        e.OrgID,
			UserID:       e.ActorUserID,
			Action:       "admin_password_reset",
			ResourceType: "auth/password",
			ResourceID:   e.TargetUserID,
			Details:      map[string]string{"delivered": strconv.FormatBool(e.Delivered)},
			IPAddress:    e.IP,
		})
	})

	// Same seam for SSO identity events: an OIDC account re-linked to a new
	// issuer by its confirmed e-mail (IdP switch, story sso-lauffaehig I-3).
	// Issuers only — never the subject, never a secret.
	auth.SetSSOAuditWriter(func(ctx context.Context, e auth.SSOAuditEntry) {
		audit.Write(ctx, pool, audit.WriteEntry{
			OrgID:        e.OrgID,
			UserID:       e.UserID,
			Action:       e.Action,
			ResourceType: "auth/sso",
			ResourceID:   e.UserID,
			Details:      map[string]string{"old_issuer": e.OldIssuer, "new_issuer": e.NewIssuer},
		})
	})

	// The four credential routes carry the Redis-backed lockout (redisAuthRL) ON
	// TOP of the group's IP rate limiter (authRateLimiter). redisAuthRL is passed
	// into Register so it lands as per-route middleware inside the group and each
	// route is registered exactly once. The previous shape registered these four
	// a second time directly on `api` — that duplicate silently won in Echo's
	// router and dropped authRateLimiter for login/register/password-reset
	// (R1-SA08-01, regression test internal/auth/register_dedup_test.go).
	authGroup := api.Group("/auth", authRateLimiter)
	auth.Register(authGroup, authHandler, redisAuthRL, ssoLimiters)
	log.Info().Msg("auth routes registered")

	// All subsequent routes require a valid Paseto token
	// ValidateUUIDParams sits on the whole protected tree, not on individual module
	// groups: a malformed UUID path param otherwise reaches a ::uuid cast and
	// Postgres 22P02 turns into a 500. Mounting per-group left admin/alerting/
	// account/integrations/webhooks unguarded — one choke point cannot drift.
	// OrgIPAllowlist runs after AuthMiddleware (needs org_id) and enforces the
	// org's admin IP allowlist — mounted once here so every /admin route, across
	// all ~6 admin sub-groups and any added later, is covered without a variant-miss
	// (S131-C2/R-H17). The middleware itself no-ops for non-/admin paths.
	//
	// AdminIPAllowlist is the env-configured twin (VAKT_ADMIN_ALLOWED_IPS) and now
	// sits on the same single mount, for the same reason. It used to be mounted per
	// /admin sub-group and reached only 48 of 59 admin routes — the eleven it missed
	// included the role change, the MFA break-glass reset and the admin
	// password-reset-token generator. The reference documentation described it as
	// covering "Admin-Endpunkte" without qualification, so an operator who
	// configured it believed the whole admin surface was restricted (Codeaudit v5b,
	// R1-10-V01/ESK-8; gate: cmd/api/admin_ip_allowlist_coverage_test.go).
	//
	// It is deliberately the FIRST middleware of the chain — ahead of auth, CSRF and
	// the role checks. A request from an IP that is not allowed to touch the admin
	// surface must be turned away before anything else looks at it; otherwise the
	// blocked client still learns from the differing error codes which admin routes
	// exist, whether its token is valid and whether it holds the Admin role. Ordering
	// it first is also what makes the coverage gate meaningful: while CSRF answered
	// first, 33 admin write routes returned CSRF_MISSING and no test could tell
	// whether an IP guard sat behind it at all.
	protected := api.Group("",
		sharedmw.AdminIPAllowlist(),
		auth.AuthMiddleware(pasetoKey, pool, rdb),
		sharedmw.ValidateUUIDParams(),
		sharedmw.OrgIPAllowlist(pool),
	)

	// CSRF protection: double-submit-cookie pattern on state-changing methods.
	// API-key requests (Bearer sk_/vakt_) are exempt because they are not
	// browser-driven. Webhook deliveries from external systems are also exempt
	// (they authenticate via HMAC signature, not cookie). Auth routes that
	// establish a session sit outside `protected` and therefore aren't gated.
	// S131-R-L05: the former "/api/v1/webhooks/receive" exemption was dead — no
	// such route exists (outbound webhook management lives under /api/v1/webhooks
	// and DOES need CSRF; the inbound HMAC-verified Personio webhook is mounted on
	// a public group without this middleware). Removed to close the prefix trap.
	protected.Use(auth.CSRFMiddleware())

	// Org-wide MFA enforcement: if the org has require_mfa=true and the user has
	// not completed TOTP setup, return 403 MFA_REQUIRED on all protected routes
	// except the 2FA setup/confirm flow and logout.
	protected.Use(auth.MFAEnforceMiddleware(pool))

	// Per-request license resolution: load DB key / check revocation blocklist after auth sets org_id.
	// rdb is passed for optional Redis caching (60 s TTL) to avoid 2 DB queries per request.
	protected.Use(license.DBMiddleware(pool, licInst, rdb))

	// Global per-org rate limiting: 300 req/min, keyed by org_id from Paseto claims.
	// Must be applied after auth middleware has populated org_id in the context.
	// Redis-backed variant is multi-replica safe; in-memory fallback is only used
	// when Redis is not configured (rare — auth itself requires Redis).
	if rdb != nil {
		protected.Use(sharedmw.OrgRateLimitRedis(rdb))
	} else {
		log.Warn().Msg("Redis not configured — using in-memory per-org rate limiter. This is NOT multi-replica safe: the effective limit scales with replica count. Configure VAKT_REDIS_URL for production deployments.")
		protected.Use(sharedmw.OrgRateLimit())
	}

	// /auth/me is registered after CSRF and MFA middleware so it inherits the full
	// protected chain. It is also listed in mfaExemptPaths (auth/middleware.go) so
	// users can retrieve their own profile during the MFA setup flow.
	protected.GET("/auth/me", authHandler.Me)

	// Licence auto-renewal.
	//
	// ON BY DEFAULT for a Pro instance since 2026-07-12, and the word "default" is
	// doing a lot of work there, so be precise about what it means:
	//
	// The instance contacts api.norvikops.de ONLY in the last quarter of its key's
	// life (capped at a month) — a yearly customer roughly ONCE A YEAR, a monthly one
	// a handful of times per renewal. Outside that window it makes no outbound call to
	// us at all. It sends the licence's renewal token and nothing else: no org data,
	// no user count, no compliance content, no instance identifier.
	//
	// That is a licence renewal, not a heartbeat, and the distinction is not
	// wordplay — it is the difference between one call a year and 365. A daily
	// check-in would have been telemetry wearing a different name, and no self-hosting
	// buyer would have believed otherwise. Rightly.
	//
	// VAKT_LICENSE_AUTORENEW=false switches it off. Then Norvik mails the next key and
	// the instance never speaks to us — a supported path, not a trap. The Community
	// Edition has no key and never calls at all.
	licHandler := license.RegisterRoutes(api, licInst, auth.AuthMiddleware(pasetoKey, pool, rdb), pool, rdb)
	licHandler.WithEnvRenewalToken(cfg.LicenseToken)
	if cfg.LicenseAutoRenew {
		licHandler.WithAutoRenewal()
		refresher := license.NewAutoRefresher(cfg.LicenseToken, cfg.LicenseRefreshURL, true, licHandler, pool, rdb)
		go refresher.Start(lifecycleCtx)
	} else {
		log.Info().Msg("license: auto-renewal disabled (VAKT_LICENSE_AUTORENEW=false) — this instance will never contact Norvik")
	}
	log.Info().Msg("license routes registered")

	// Update check service (opt-in, no phone-home)
	updateSvc := updatecheck.NewService(cfg.UpdateCheck, cfg.Version, rdb)
	updatecheck.Register(protected, updateSvc)
	updateSvc.StartBackgroundRefresh(lifecycleCtx)
	log.Info().Msg("update check routes registered")

	// S131-R-H24: step-up MFA for sensitive WRITE routes. The middleware is a
	// no-op unless the org set require_mfa_sensitive_calls=true; it skips safe
	// methods (reads never demand a TOTP) and exempts the toggle-off path. Mounted
	// on the three "keys to the kingdom" owners (org security config, user
	// management, API keys) — before this it existed with ZERO mounts (D15-04:
	// config stored, never enforced = security theater).
	//
	// The TOTP secret is encrypted at enrol time with deriveKey("vakt-totp-v1")
	// (see RegisterTOTP below, totpKey) — NOT the raw master key. The middleware
	// MUST decrypt with the same derived key, or every decryption fails and the
	// org is locked out of all sensitive writes while the toggle is on.
	mfaSensitive := sharedmw.RequireMFASensitive(pool, totpKey, auth.ValidateTOTP)

	// Admin routes (also require Admin role)
	// adminSvc is built further up (before /health), because its OIDC source
	// feeds /health.sso_enabled and the login (story sso-lauffaehig Teil B).
	adminHealth := admin.NewHealthHandler(pool, rdb, cfg)
	adminHandler := admin.NewHandler(adminSvc)
	// S90-4: wire Redis so permission changes invalidate the module-permission cache.
	adminHandler.Permissions.WithRedis(rdb)
	admin.Register(protected, adminHandler, adminHealth, pool, rdb, mfaSensitive)
	internal.GET("/api/v1/internal/backup-config", adminHandler.GetInternalBackupConfig)
	// Job queue stats — admin-only, same auth guard as other admin routes.
	// The IP allowlist is NOT repeated here: it hangs once on `protected` as
	// AdminIPAllowlist. Repeating it per route is what made the guard's coverage
	// drift in the first place — a repetition looks like coverage and is really a
	// second place that has to be kept in sync.
	jobsHandler := admin.NewJobsHandler(redisOpt)
	protected.GET("/admin/jobs", jobsHandler.GetQueueStats, auth.RequireRole("Admin"))
	// Admin-scoped auth management routes (password reset token generation without SMTP).
	auth.RegisterAdminRoutes(protected, authHandler)
	log.Info().Msg("admin routes registered")

	if cfg.Staging {
		admin.RegisterStaging(protected, admin.NewStagingHandler(cfg.PromoteURL, cfg.PromoteSecret))
		log.Info().Msg("staging routes registered")
	}

	// SCIM 2.0 provisioning — uses its own Bearer token auth (not Paseto).
	// Mounted on the plain api group; SCIMAuthMiddleware + feature gate are
	// applied inside scimSvc.Register. authSvc is wired as SessionRevoker so
	// that SCIM-driven deactivations immediately invalidate active tokens (S78-1).
	// R1-SA13-05/W0D-N1: SCIM lives on the plain api group, not the protected
	// tree, so it did not inherit ValidateUUIDParams — a malformed /Users/:id or
	// /Groups/:id reached the ::uuid cast → 22P02 → 500. Mount the guard here so
	// a bad id is a 400 like everywhere else.
	scimSvc.Register(api.Group("/scim/v2", sharedmw.ValidateUUIDParams()), pool, authSvc)
	log.Info().Msg("scim routes registered")

	// Outgoing webhooks — created before modules so event triggers can be wired in.
	// The webhookSvc is also registered as routes below (after module routes).
	webhookSvc := sharedwebhooks.NewWebhookService(pool, webhookKey)
	// One-time, idempotent migration of legacy plaintext secrets to the
	// enc:v1: format.  See ADR-0043 — sprint 58 closure on the
	// "webhooks.secret stored as plaintext" audit subnote.
	if migrated, err := webhookSvc.MigrateLegacyPlaintextSecrets(lifecycleCtx); err != nil {
		log.Warn().Err(err).Msg("webhooks: legacy plaintext migration encountered errors")
	} else if migrated > 0 {
		log.Info().Int("migrated", migrated).Msg("webhooks: legacy plaintext secrets upgraded to enc:v1:")
	}

	// GET /modules: the active modules for every signed-in user. The frontend
	// builds navigation, routes and dashboard from it, so VAKT_MODULES_ENABLED
	// is the only switch — there is no second list in the UI.
	protected.GET("/modules", func(c echo.Context) error {
		return c.JSON(http.StatusOK, map[string][]string{"modules": cfg.EnabledModules()})
	})

	// Asset inventory: ISMS core (vaktcomply/assets), always mounted. The old
	// /vaktscan/assets paths stay as a compatibility alias with the same vaktcomply
	// guard for API clients of earlier versions; the Scan module itself is archived
	// (tag archiv/module-vollstaendig, docs/stories/module-archivieren.md).
	assetHandler := assets.NewHandler(assets.NewService(pool))
	assets.Register(protected.Group("/vaktcomply", auth.RequireModuleAccess(pool, "vaktcomply", rdb)), assetHandler)
	assets.Register(protected.Group("/vaktscan", auth.RequireModuleAccess(pool, "vaktcomply", rdb)), assetHandler)

	// S78-6d: Redis-backed rate limiters (multi-replica safe).
	auditorRateLimiter := sharedmw.IPRateLimitRedis(rdb, "auditor", 30, time.Minute, false)
	auditorAcceptRateLimiter := sharedmw.IPRateLimitRedis(rdb, "auditor_accept", 10, time.Minute, false)

	// The bridges below connect other modules to vaktcomply without a direct import
	// and are assigned in the vaktcomply block.
	// cloudEvidence: cloud integration → vaktcomply evidence.
	var cloudEvidence cloudintegration.EvidenceWriter

	// vaktcomply is the core module (config.CoreModule) and always registered; the
	// block only scopes its local variables.
	{
		ckSvc := vaktcomply.NewService(pool)
		ckSvc.WithRedis(rdb)
		ckSvc.WithNotifyService(notify.NewService(pool, cfg))
		ckSvc.WithWebhooks(webhookSvc)
		// Reverse protection_need_id link on vb_assets is owned by vaktscan
		// (module isolation, ADR-0079); vaktcomply writes it via this linker
		// instead of the vb_ prefix directly. Wired unconditionally — vb_assets
		// exists regardless of whether vaktscan is enabled.
		ckSvc.WithAssetProtectionLinker(assets.NewAssetProtectionLinker(pool))
		if cfg.AIProvider != "disabled" && cfg.AIProvider != "" && cfg.AIBaseURL != "" {
			aiClient := ai.NewAIClient(cfg.AIBaseURL, cfg.AIAPIKey, cfg.AIModel)
			if cfg.AIReportTimeoutSeconds > 0 {
				aiClient.WithTimeout(time.Duration(cfg.AIReportTimeoutSeconds) * time.Second)
			}
			ckSvc.WithAIClient(aiClient)
		}
		cloudEvidence = vaktcomply.NewCloudEvidenceWriter(ckSvc.Repo())
		ckSvc.ReseedBuiltinControls(ctx)
		ckSvc.SeedBuiltinMeasures(ctx)
		// Writes the whole mapping catalogue (one statement); framework activation no longer
		// seeds mappings. A failure keeps the API up — the cross-reference view degrades,
		// the ISMS does not. The service logs a failure itself at error level (with the
		// catalogue size), so it shows in Loki; logging it here again would double it.
		_ = ckSvc.SeedFrameworkMappings(ctx)
		// S69-1: Seed prerequisite chains (global, org-agnostic).
		if err := ckSvc.SeedPrerequisiteChains(ctx); err != nil {
			log.Warn().Err(err).Msg("seed prerequisite chains failed (non-critical)")
		}
		// ADR-0102: no SeedPolicyTemplates any more — GET /templates reads the
		// compiled-in catalog. ck_policy_templates stays in the schema, unread.
		ckHandler := vaktcomply.NewHandler(ckSvc).WithDB(pool)
		// R1-SEC-14: POST /policies/generate-draft calls the AI client from the
		// policy service; it gets the same rate-limit/quota gate as /ai/*.
		ckHandler.WithAILoadGate(ai.NewLoadGate(pool, cfg.AIModel, ai.RegisterOptions{
			Redis:            rdb,
			RateLimitRPM:     cfg.AIRateLimitRPM,
			DailyTokenLimit:  cfg.AIDailyTokenLimit,
			CostPerMTokenIn:  cfg.AICostPerMTokenIn,
			CostPerMTokenOut: cfg.AICostPerMTokenOut,
			FailOpenOnOutage: os.Getenv("VAKT_AI_FAIL_OPEN_ON_OUTAGE") == "true",
		}))
		ckHandler.WithPolicyAcceptanceConfig(vaktcomply.PolicyAcceptanceHandlerConfig{
			SMTPHost:    cfg.SMTPHost,
			SMTPPort:    cfg.SMTPPort,
			SMTPUser:    cfg.SMTPUser,
			SMTPPass:    cfg.SMTPPass,
			SMTPFrom:    cfg.SMTPFrom,
			FrontendURL: cfg.FrontendURL,
		})
		// Evidence file uploads — ensure upload directory exists at startup.
		if err := os.MkdirAll(filepath.Join(cfg.UploadDir, "evidence"), 0o755); err != nil {
			log.Warn().Err(err).Msg("could not create evidence upload dir")
		}
		efSvc := vaktcomply.NewEvidenceFileService(ckSvc.Repo(), cfg.UploadDir)
		ckHandler.WithEvidenceFileService(efSvc)
		vaktcomply.Register(protected.Group("/vaktcomply", auth.RequireModuleAccess(pool, "vaktcomply", rdb)), ckHandler)
		// Sprint 22 / S22-6: authentifizierter NIS2-Wizard-Migrate-Endpoint
		// (POST /vaktcomply/nis2-assessment/migrate-from-anonymous).
		nis2wizard.RegisterAuthenticated(protected.Group("/vaktcomply", auth.RequireModuleAccess(pool, "vaktcomply", rdb)), nis2wizardHandler)
		// Auditor portal uses URL token — exempt from Bearer auth; rate-limited to 30 req/min per IP
		portalRateLimiter := sharedmw.IPRateLimitRedis(rdb, "portal", 30, time.Minute, false)
		vaktcomply.RegisterPublic(api.Group("/vaktcomply"), ckHandler, portalRateLimiter)
		// Policy acceptance — public token routes (no Bearer auth), rate-limited
		vaktcomply.RegisterPolicyAcceptPublic(api.Group(""), ckHandler, portalRateLimiter)
		// Audit package export
		audit.RegisterExport(protected.Group("/vaktcomply", auth.RequireModuleAccess(pool, "vaktcomply", rdb)), pool)
		// One-click audit report PDF
		audit.RegisterReport(protected.Group("/vaktcomply", auth.RequireModuleAccess(pool, "vaktcomply", rdb)), pool, vaktcomply.NewDashboardReadiness(pool))
		// AI-generated reports via OpenAI-compatible provider.
		// Sprint 15 (S15-1/2/3/5): Rate-Limit + Daily-Quota + Response-Cache
		// + Streaming-SSE-Endpoint laufen über RegisterWithOptions, sofern
		// Redis verfügbar ist.
		aiFailOpen := os.Getenv("VAKT_AI_FAIL_OPEN_ON_OUTAGE") == "true"
		if aiFailOpen {
			log.Warn().Msg("ai: VAKT_AI_FAIL_OPEN_ON_OUTAGE=true — rate-limit + quota checks will fail open during Redis/Postgres outages (audit-relevant choice)")
		}
		ai.RegisterWithOptions(protected.Group("/vaktcomply", auth.RequireModuleAccess(pool, "vaktcomply", rdb)), pool, cfg.AIProvider, cfg.AIBaseURL, cfg.AIAPIKey, cfg.AIModel, ai.RegisterOptions{
			Redis:            rdb,
			RateLimitRPM:     cfg.AIRateLimitRPM,
			DailyTokenLimit:  cfg.AIDailyTokenLimit,
			CacheTTLSeconds:  cfg.AICacheTTLSeconds,
			CostPerMTokenIn:  cfg.AICostPerMTokenIn,
			CostPerMTokenOut: cfg.AICostPerMTokenOut,
			FailOpenOnOutage: aiFailOpen,
		})
		// Auditor portal — read-only vaktcomply access via session token (no Bearer auth).
		// license.DBMiddleware is added so feature gates (FeatureAuditPDF etc.) resolve
		// correctly for the auditor's org without a Paseto token in the request (S78-6c).
		// R1-SA13-05/W0D-N1: the auditor DATA routes hang on the plain api group
		// (not protected), so /auditor/vaktcomply/frameworks/:id skipped
		// ValidateUUIDParams → 22P02 → 500 on a malformed id. Add the guard.
		vaktcomply.RegisterAuditor(api.Group("/auditor/vaktcomply", auditorRateLimiter, auditor.AuditorAuth(pool), license.DBMiddleware(pool, licInst, rdb), sharedmw.ValidateUUIDParams()), ckHandler)
		// Auto-evidence inbox — GitHub
		evidence_auto.RegisterRoutes(protected.Group("/vaktcomply", auth.RequireModuleAccess(pool, "vaktcomply", rdb)), pool)
		log.Info().Msg("vaktcomply routes registered")
	}

	// External alerting channels (Slack, Teams, mail, …).
	if cfg.SecretKey != "" {
		// S121-B5 (R6): mounted on `protected` for CSRF; channel writes Admin-gated inside Register.
		alerting.Register(protected, pool, alertKey, alerting.SMTPConfig{
			Host: cfg.SMTPHost, Port: cfg.SMTPPort,
			User: cfg.SMTPUser, Pass: cfg.SMTPPass, From: cfg.SMTPFrom,
		})
		log.Info().Msg("alerting routes registered")
	}

	// Account self-service: DSGVO Art. 17 (delete) and Art. 20 (export).
	accountHandler := account.NewHandler(account.NewService(pool))
	account.Register(protected, accountHandler)
	// Sprint 22 S22-11: Login-History-Endpoint.
	account.RegisterLoginHistory(protected, account.NewLoginHistoryHandler(pool))
	log.Info().Msg("account routes registered")

	// GitHub integration — branch protection, PR review, dependency alert compliance checks.
	// S122-B1 (MA-02): Admin-only. Creating an integration stores a GitHub PAT; a
	// SecurityAnalyst was able to POST one and wire a repo to the org. Gate at the group
	// mount, Admin-only (NOT Admin,SecurityAnalyst — the live PoC used a SecurityAnalyst).
	if cfg.SecretKey != "" {
		ghintegration.RegisterRoutes(protected.Group("/integrations/github", auth.RequireRole("Admin")), pool, ghKey)
		log.Info().Msg("github integration routes registered")
	}

	// Cloud integrations — AWS + Azure automated evidence collection.
	// S122-B1 (MA-01): Admin-only. These routes write cloud provider credentials
	// (13 providers × PUT /config). A SecurityAnalyst could store AWS keys. Admin-only.
	if cfg.SecretKey != "" {
		cloudintegration.RegisterRoutes(protected.Group("/integrations/cloud", auth.RequireRole("Admin")), pool, cloudKey, cloudEvidence)
		log.Info().Msg("cloud integration routes registered")
	}

	// Outgoing webhooks — org-scoped event delivery (cross-module).
	// webhookSvc was created before the module section; register routes here.
	webhookHandler := sharedwebhooks.NewHandler(webhookSvc)
	sharedwebhooks.Register(protected.Group("/webhooks"), webhookHandler)
	log.Info().Msg("webhook routes registered")

	// Scheduled reports — automated compliance/findings/risk report delivery via email
	srSvc := scheduledreports.NewService(pool, scheduledreports.SMTPConfig{
		Host: cfg.SMTPHost,
		Port: cfg.SMTPPort,
		User: cfg.SMTPUser,
		Pass: cfg.SMTPPass,
		From: cfg.SMTPFrom,
	})
	scheduledreports.Register(protected.Group("/reports"), scheduledreports.NewHandler(srSvc))
	log.Info().Msg("scheduled reports routes registered")

	// API key management — personal keys for programmatic access (Pro feature)
	apikeys.Register(protected, pool, mfaSensitive)
	log.Info().Msg("api key routes registered")

	// Shared comments — threaded discussion on findings and controls
	comments.Register(protected, pool)
	log.Info().Msg("comments routes registered")

	// Notification preferences — per-user email and in-app opt-in/out settings
	notifPrefsSvc := notifications.NewPreferencesService(pool)
	notifPrefsHandler := notifications.NewPreferencesHandler(notifPrefsSvc)
	notifications.RegisterPreferences(protected.Group("/notifications"), notifPrefsHandler)
	log.Info().Msg("notification preferences routes registered")

	// Audit log — compliance event history
	// Read access: Admin and the two auditor roles only (audit.ReadRoles); the
	// handler checks again. Before, any org member could read the whole log.
	audit.RegisterRoutes(protected.Group("/audit-log", auth.RequireRole(audit.ReadRoles...)), pool)
	log.Info().Msg("audit log routes registered")

	// Full data export — DSGVO Art. 20 portability + migration safety.
	// Admin-only: the archive holds the full audit log and the raw personal data
	// of the archived modules. Before, any org member (also Viewer/Auditor) could
	// pull it. The handler checks the role again (dataexport.ExportRole).
	dataexport.RegisterRoutes(protected.Group("/export", auth.RequireRole(dataexport.ExportRole)), pool, cfg.Version)
	log.Info().Msg("data export routes registered")

	// Auditor portal — invite management (admin) + public accept route
	// Public auditor accept route rate-limited to 30 req/min per IP.
	// S122-B1 (MA-03): Admin-only. POST /auditor/invites issues an external magic-link
	// granting read access to the whole org; a SecurityAnalyst could mint one. Admin-only.
	auditor.RegisterRoutes(protected.Group("/auditor", auth.RequireRole("Admin")), pool)
	auditor.RegisterPublicRoutes(api.Group("/auditor", auditorAcceptRateLimiter), pool)
	log.Info().Msg("auditor routes registered")

	// User management & team invitations
	// Public invite accept route rate-limited to 10 req/min per IP (same as auth).
	inviteRateLimiter := sharedmw.IPRateLimitRedis(rdb, "invite", 10, time.Minute, false)
	umSvc := usermgmt.NewService(pool, usermgmt.SMTPConfig{
		Host: cfg.SMTPHost, Port: cfg.SMTPPort,
		User: cfg.SMTPUser, Pass: cfg.SMTPPass, From: cfg.SMTPFrom,
	}, cfg.FrontendURL).WithSessionRevoker(authSvc) // S78-1: revoke sessions on remove/demote
	// F6 (story sso-lauffaehig 5.12): an SSO login without an account accepts an
	// open invitation. auth cannot import usermgmt (cycle), so it is injected.
	authSvc.WithInvitationClaimer(umSvc.ClaimInvitationForSSO)
	usermgmt.RegisterRoutes(protected.Group("/admin"), api.Group("/invite", inviteRateLimiter), umSvc, pool, mfaSensitive)
	log.Info().Msg("user management routes registered")

	// Onboarding wizard status and dismiss
	onboarding.RegisterRoutes(protected.Group("/onboarding"), pool)
	log.Info().Msg("onboarding routes registered")

	// Trust Center admin — configure public trust page
	trustcenter.RegisterAdmin(protected, pool)
	log.Info().Msg("trust center admin routes registered")

	// Dashboard — shared cross-module score endpoint (aggregate cached in Redis for 60 s).
	// S121-B3 (R3): mounted on `protected` (not bare `api`) so state-changing routes
	// get CSRF/MFA/OrgRL; UpdateScoreConfig is additionally Admin-gated inside Register.
	dashboard.Register(protected.Group("/dashboard"), pool, rdb, vaktcomply.NewDashboardReadiness(pool))
	log.Info().Msg("dashboard routes registered")

	// Global search — cross-module text search
	// S131-C2 (R-H22): mount on `protected`, not the bare `api` group, so /search
	// inherits org-wide MFA enforcement (and auth/allowlist) instead of bypassing it.
	search.Register(protected, pool)

	// Retention config API — data-pruning settings per org.
	// S121-B5 (R5): mounted on `protected` for CSRF; UpdateConfig is Admin-gated.
	retention.Register(protected, pool)
	log.Info().Msg("retention routes registered")

	// 2FA/TOTP — local account second factor
	if cfg.SecretKey != "" {
		// Redis-backed rate limiter (5 attempts / 5 min per IP) — shared across
		// replicas and survives restarts, unlike the Echo in-memory store.
		totpRateLimiter := sharedmw.TOTPRateLimit(rdb)
		auth.RegisterTOTP(api.Group("/auth"), pool, totpKey, auth.AuthMiddleware(pasetoKey, pool, rdb), authSvc, totpRateLimiter)
		log.Info().Msg("2FA/TOTP routes registered")
	}

	// Session management — list and revoke active sessions
	auth.RegisterSessions(protected.Group("/auth/sessions"), pool, rdb)
	log.Info().Msg("session routes registered")

	// LDAP/AD sync — available when VAKT_LDAP_URL is configured
	ldapCfg := ldap.Config{
		URL:         cfg.LDAPUrl,
		BindDN:      cfg.LDAPBindDN,
		BindPass:    cfg.LDAPBindPass,
		BaseDN:      cfg.LDAPBaseDN,
		UserFilter:  cfg.LDAPUserFilter,
		GroupFilter: cfg.LDAPGroupFilter,
		TLS:         cfg.LDAPTLS,
	}
	ldap.Register(protected.Group(""), ldapCfg, auth.AuthMiddleware(pasetoKey, pool, rdb))
	log.Info().Msg("ldap routes registered")

	// Demo routes — only active in demo mode
	if cfg.DemoSeed {
		feedback.Register(api, pool, auth.AuthMiddleware(pasetoKey, pool, rdb))
		log.Info().Msg("demo feedback routes registered")

		// Rate-limit POST /demo/start to 10 req per 5 min per IP to prevent DB flood.
		// Uses Redis so the limit is shared across all replicas — an in-memory store
		// would let a client bypass the limit by hitting different pods (SCALE-007).
		// Fails open when Redis is unavailable to keep the demo accessible.
		demoStartRateLimiter := sharedmw.DemoStartRateLimiter(rdb)
		demoLifetime := demo.SessionLifetimeFromHours(cfg.DemoSessionHours)
		demoStartHandler := demo.NewStartHandler(pool, cfg.SecretKey, authSvc, cfg.DemoMaxOrgs, demoLifetime)
		demo.RegisterStart(api.Group("/demo", demoStartRateLimiter), demoStartHandler)
		log.Info().Int("max_orgs", cfg.DemoMaxOrgs).Dur("session_lifetime", demoLifetime).Msg("demo start route registered")

		// Expired demo sessions are removed here, in the API process, because only
		// `api` mounts the upload volume — the worker could delete the rows but
		// not the files (docker-compose.yml, uploads_data).
		go demo.RunCleanupLoop(lifecycleCtx, pool, cfg.UploadDir, demoLifetime)
	}

	// Billing lives in its own process now (cmd/billing).
	//
	// It was here until 2026-07-12, which meant VAKT_LICENSE_PRIVATE_KEY sat in the
	// environment of THIS process — the one with ~919 routes. Anyone who can sign
	// with that key can mint unlimited valid Pro licences, and they cannot be
	// revoked: Vakt has no phone-home, by design. A single authorisation slip in any
	// one of those routes would have made the product free, permanently, invisibly.
	//
	// So the key moved to a process with six routes. Caddy sends /api/v1/billing/*
	// to it; nothing else about the URL changed, because api.norvikops.de is
	// compiled into every shipped instance (license/autorefresh.go) and can never
	// move.

	// S46-1: Prometheus metrics — IP-allowlisted (loopback + Docker-internal only).
	// Optionally also token-gated via VAKT_METRICS_TOKEN.
	if cfg.MetricsEnabled {
		metricsToken := os.Getenv("VAKT_METRICS_TOKEN")
		metrics.RegisterWithOptions(e, pool, metrics.RegisterOptions{
			// S121-C3 (I1): auth for --requirepass Redis. R1-14b-01: die vollen
			// Optionen statt zwei Strings — durch zwei Strings passt die
			// Datenbanknummer per Konstruktion nicht hindurch, und der
			// Queue-Depth-Inspector zaehlte deshalb Warteschlangen in DB 0,
			// waehrend der Worker in DB N arbeitete.
			Redis:        redisOpt,
			MetricsToken: metricsToken,
		})
		log.Info().Msg("metrics endpoint registered")
	}

	// S98-4: pprof — only when VAKT_PPROF_ENABLED=true.
	// Handlers go on a DEDICATED mux (never DefaultServeMux, so nothing is
	// auto-exposed on the main API server) and the server is bound to
	// 127.0.0.1:6060 only, so it is unreachable from outside the host.
	if os.Getenv("VAKT_PPROF_ENABLED") == "true" {
		pprofMux := http.NewServeMux()
		pprofMux.HandleFunc("/debug/pprof/", httppprof.Index) // serves heap/goroutine/allocs/... by name
		pprofMux.HandleFunc("/debug/pprof/cmdline", httppprof.Cmdline)
		pprofMux.HandleFunc("/debug/pprof/profile", httppprof.Profile)
		pprofMux.HandleFunc("/debug/pprof/symbol", httppprof.Symbol)
		pprofMux.HandleFunc("/debug/pprof/trace", httppprof.Trace)
		pprofSrv := &http.Server{
			Addr:              "127.0.0.1:6060",
			Handler:           pprofMux,
			ReadHeaderTimeout: 5 * time.Second,
		}
		go func() {
			log.Warn().Str("addr", pprofSrv.Addr).Msg("pprof server started — localhost only")
			// nosemgrep: go.lang.security.audit.net.use-tls.use-tls -- loopback-only (127.0.0.1) diagnostic endpoint; TLS unnecessary and adds no security on the local interface
			if err := pprofSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Error().Err(err).Msg("pprof server error")
			}
		}()
	}

	// API documentation — Swagger UI + OpenAPI spec
	apidocs.Register(e)
	log.Info().Msg("api docs registered")

	// Client-side error reporting — unauthenticated, rate-limited, best-effort.
	// Receives structured errors from the React ErrorBoundary for ops visibility.
	// S78-6d: Redis-backed; 5 req/min per IP, fail-open on Redis outage.
	// S90-2: persistence + admin view moved behind clienterrors.Repository/Handler
	// so main.go no longer executes raw SQL.
	clientErrRL := sharedmw.IPRateLimitRedis(rdb, "client_err", 5, time.Minute, false)
	ce := clienterrors.NewHandler(clienterrors.NewRepository(pool))
	api.POST("/errors", ce.Record, clientErrRL)
	protected.GET("/admin/client-errors", ce.List, auth.RequireRole("Admin"))
	log.Info().Msg("client error endpoint registered")
}
