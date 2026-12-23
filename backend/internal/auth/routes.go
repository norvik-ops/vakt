// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"encoding/hex"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog/log"

	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
	sharedmw "github.com/matharnica/vakt/internal/shared/middleware"
	"github.com/matharnica/vakt/internal/shared/platform/features"
)

// SSOLimiters are the per-route limiters of the SSO routes (story
// sso-lauffaehig 5.7). They replace the auth group's 5-per-minute limit for
// these routes (the group limiter skips them, middleware.OwnLimitAuthRoutes):
//
//   - Methods: GET /auth/sso/methods, 120/min per IP, 429 JSON.
//   - Init:    GET /auth/oidc/initiate and GET /auth/saml/initiate, 60/min per
//     IP, redirect to /login?error=sso_rate_limited; no state is stored.
//   - Return:  GET /auth/oidc/callback and POST /auth/saml/acs, 60/min per IP,
//     same redirect.
//
// A nil limiter mounts the route without it (unit tests).
type SSOLimiters struct {
	Methods echo.MiddlewareFunc
	Init    echo.MiddlewareFunc
	Return  echo.MiddlewareFunc
}

// mws drops nil entries so optional middleware can be listed inline.
func mws(list ...echo.MiddlewareFunc) []echo.MiddlewareFunc {
	out := make([]echo.MiddlewareFunc, 0, len(list))
	for _, m := range list {
		if m != nil {
			out = append(out, m)
		}
	}
	return out
}

// Register mounts the auth routes onto the given echo Group.
//
// credentialLimiter is applied as an extra per-route middleware to the four
// credential routes (register, login, password-reset request+confirm) on top of
// whatever middleware the group already carries. It is registered here, exactly
// once, rather than re-registering the same path on the parent group in the
// composition root: a second POST of an identical path silently wins in Echo's
// router and drops the group's middleware for that route — the login/register/
// password-reset routes then ran WITHOUT the group's IP rate limiter, and any
// middleware later hung on the auth group would silently miss them (R1-SA08-01).
// Pass nil to mount the credential routes with the group middleware only.
//
// sso carries the limiters of the SSO routes, likewise mounted here once per
// route.
//
// The four SSO browser routes (oidc/initiate, oidc/callback, saml/initiate,
// saml/acs) are reached by top-level navigation. Their licence gate is
// features.RequireOrRedirect — 302 /login?error=sso_unavailable instead of 402
// JSON (story 5.10, G-2) — and the rate limiter runs before it (story 5.8:
// rate limit, then licence). The OIDC service re-checks the licence before it
// touches Redis or Casdoor (G-21), so the route gate is not the only one.
func Register(g *echo.Group, h *Handler, credentialLimiter echo.MiddlewareFunc, sso SSOLimiters) {
	cred := mws(credentialLimiter)

	g.POST("/register", h.Register, cred...)
	g.POST("/login", h.Login, cred...)
	g.POST("/refresh", h.Refresh)
	g.POST("/logout", h.Logout)

	// Which SSO buttons the login page shows. Public, not licence-gated (G-2).
	g.GET("/sso/methods", h.SSOMethods, mws(sso.Methods)...)

	ssoUnavailable := SSOLoginErrorURL(SSOErrUnavailable)

	// OIDC (OAuth2 via Casdoor) — SSO Pro feature. The return route is the
	// redirect URI registered in Casdoor; there is deliberately no POST on this
	// path any more (E-3, A-15): a JSON return route would bypass the browser
	// binding of the state.
	oidcGate := features.RequireOrRedirect(features.FeatureSSO, ssoUnavailable)
	noDemo := h.refuseSSOInDemo()
	g.GET("/oidc/initiate", h.OIDCInitiate, mws(sso.Init, oidcGate, noDemo)...)
	g.GET("/oidc/callback", h.OIDCCallback, mws(sso.Return, oidcGate, noDemo)...)

	// SAML 2.0 SP — Pro feature (moved from CE in S105-4; ADR-0022 superseded)
	// initiate and acs are the direct SP (crewjam/saml, org_saml_configs) and
	// browser routes: 302 everywhere (story Teil C). metadata still falls back to
	// the Casdoor proxy without a direct config; the proxy login keeps its own
	// route POST /saml/callback.
	samlGate := features.RequireOrRedirect(features.FeatureSAMLAuth, ssoUnavailable)
	g.GET("/saml/metadata", h.SAMLDirectMetadata, features.Require(features.FeatureSAMLAuth))
	g.GET("/saml/initiate", h.SAMLInitiate, mws(sso.Init, samlGate, noDemo)...)
	g.POST("/saml/callback", h.SAMLCallback, features.Require(features.FeatureSAMLAuth))
	g.POST("/saml/acs", h.SAMLDirectACS, mws(sso.Return, samlGate, noDemo)...)

	// Password reset — local auth only, no auth middleware required.
	g.POST("/password-reset/request", h.RequestPasswordReset, cred...)
	g.POST("/password-reset/confirm", h.ResetPassword, cred...)
}

// RegisterAdminRoutes mounts admin-only auth management routes onto g.
// g must already be behind auth middleware; the Admin role check is applied here.
//
// The password-reset-token route issues a credential (a password reset for
// another member of the org), so it carries the same TOTP step-up as the sibling
// user-management write routes (S131-R-H24): when the org enabled
// require_mfa_sensitive_calls, the caller must present X-MFA-Token. The
// middleware is a no-op for orgs that never opted in and skips safe methods.
//
// mfaSensitive is built here from the handler's own dependencies (DB pool +
// TOTP-derived key from the master secret) rather than being threaded through
// cmd/api/routes.go, so this one route can be gated without touching the shared
// wiring file. If the master key cannot be derived (e.g. no secret configured in
// a stripped-down test), the route still mounts with the org-scoping and
// no-token-in-body fixes — those are enforced unconditionally in the handler.
func RegisterAdminRoutes(g *echo.Group, h *Handler) {
	admin := g.Group("/admin", RequireRole("Admin"))

	mw := buildMFASensitive(h)
	if mw == nil {
		// R1-F3W2A-02: this used to mount the route WITHOUT the step-up and carry
		// on with a log.Warn. A guard whose absence is only logged is not a guard —
		// and this is the route ESK-5 identified as the weakest-protected admin
		// action, one that mints a credential for another member of the org.
		//
		// The route stays registered on purpose rather than disappearing: an
		// unmounted route answers 404, which reads as "this version does not have
		// the feature". 503 with a named code says what actually happened and can
		// be acted on.
		log.Error().Msg("auth admin routes: step-up MFA could not be built — password-reset-token is refused, not mounted unguarded")
		admin.POST("/users/:email/password-reset-token", func(c echo.Context) error {
			return c.JSON(http.StatusServiceUnavailable, map[string]string{
				"error": "step-up MFA is not available on this instance — the admin password reset stays closed until it is",
				"code":  "MFA_STEPUP_UNAVAILABLE",
			})
		})
		return
	}
	admin.POST("/users/:email/password-reset-token", h.AdminGeneratePasswordResetToken, mw)
}

// buildMFASensitive constructs the step-up-MFA middleware for the admin auth
// routes from the handler's dependencies. Returns nil when the dependencies to
// enforce it are unavailable (no DB pool or the TOTP key cannot be derived).
func buildMFASensitive(h *Handler) echo.MiddlewareFunc {
	if h == nil || h.service == nil || h.service.db == nil || h.cfg == nil || h.cfg.SecretKey == "" {
		return nil
	}
	rawMasterKey, err := hex.DecodeString(h.cfg.SecretKey)
	if err != nil {
		log.Warn().Err(err).Msg("auth admin routes: cannot decode master key — mfaSensitive not mounted on password-reset-token")
		return nil
	}
	// Must match the derivation used for the shared mfaSensitive mount
	// (cmd/api/routes.go: deriveKey("vakt-totp-v1")) — the TOTP secret is
	// encrypted with this derived key, not the raw master key.
	totpKey, err := sharedcrypto.DeriveServiceKey(rawMasterKey, "vakt-totp-v1")
	if err != nil {
		log.Warn().Err(err).Msg("auth admin routes: cannot derive TOTP key — mfaSensitive not mounted on password-reset-token")
		return nil
	}
	return sharedmw.RequireMFASensitive(h.service.db, totpKey, ValidateTOTP)
}

// Limits of the SSO pots (story sso-lauffaehig 5.7).
const (
	ssoMethodsLimit = 120
	ssoInitLimit    = 60
	ssoReturnLimit  = 60
	ssoLimitWindow  = time.Minute
)

// NewSSOLimiters builds the production limiters of the SSO routes on Redis.
// The browser routes answer an exceeded limit with a redirect to
// /login?error=sso_rate_limited, never 429 (G-13, G-15); sso/methods answers
// 429 JSON. All three fail open without Redis (G-20). One SSO login costs one
// call per pot, so an office behind one NAT address gets 60 logins a minute.
func NewSSOLimiters(rdb *redis.Client) SSOLimiters {
	rateLimited := SSOLoginErrorURL(SSOErrRateLimited)
	return SSOLimiters{
		Methods: sharedmw.IPRateLimitRedis(rdb, "sso_methods", ssoMethodsLimit, ssoLimitWindow, false),
		Init:    sharedmw.IPRateLimitRedirect(rdb, "sso_init", ssoInitLimit, ssoLimitWindow, rateLimited),
		Return:  sharedmw.IPRateLimitRedirect(rdb, "sso_return", ssoReturnLimit, ssoLimitWindow, rateLimited),
	}
}

// refuseSSOInDemo sends the SSO browser routes to /login?error=sso_unavailable
// on a demo instance (VAKT_DEMO=true, G-16). A demo instance has many
// organisations and a licence that grants every feature, so the licence gate
// alone would let SSO through. The OIDC service checks demo mode as well.
func (h *Handler) refuseSSOInDemo() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if h.cfg != nil && h.cfg.DemoSeed {
				return ssoErrorRedirect(c, SSOErrUnavailable)
			}
			return next(c)
		}
	}
}
