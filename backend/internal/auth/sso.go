// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/matharnica/vakt/internal/config"
	"github.com/matharnica/vakt/internal/license"
)

// SSO error codes the browser routes put on /login?error=… (story
// sso-lauffaehig 5.8). The login page translates each of them; an unknown code
// shows the text of SSOErrFailed. The saml_* codes of the direct SAML SP stay
// as they are (saml_direct.go) because the wiki documents them.
const (
	SSOErrRateLimited        = "sso_rate_limited"
	SSOErrUnavailable        = "sso_unavailable"
	SSOErrStateInvalid       = "sso_state_invalid"
	SSOErrCancelled          = "sso_cancelled"
	SSOErrNoEmail            = "sso_no_email"
	SSOErrAccountInactive    = "sso_account_inactive"
	SSOErrEmailNotVerified   = "sso_email_not_verified"
	SSOErrUserNotProvisioned = "sso_user_not_provisioned"
	SSOErrFailed             = "sso_failed"
)

// SSOCompletePath is the static SPA page a successful SSO login lands on. It
// loads /auth/me and fills the auth store (story 5.3). The server sets the
// session cookies on the redirect to it and checks nothing when it is loaded.
const SSOCompletePath = "/auth/sso-complete"

// SSOLoginErrorURL is the relative redirect target for an SSO failure. Relative
// on purpose: it does not depend on VAKT_FRONTEND_URL, like the existing direct
// SAML redirects.
func SSOLoginErrorURL(code string) string {
	return "/login?error=" + code
}

// ssoErrorRedirect answers a browser route with 302 /login?error=code. The four
// SSO browser routes never answer a browser with JSON or a 4xx/5xx (G-15).
func ssoErrorRedirect(c echo.Context, code string) error {
	return c.Redirect(http.StatusFound, SSOLoginErrorURL(code))
}

const (
	// oidcStateTTL bounds how long an OIDC login may take between the entry and
	// the identity provider's redirect back (A-7). The oidc_state cookie lives
	// exactly as long.
	oidcStateTTL = 10 * time.Minute
	// oidcStateCookie binds the state to the browser that started the login
	// (E2, A-3, A-6). SameSite=Lax because it must arrive on the cross-site
	// top-level GET from the identity provider (cookie PoC 2026-12-21).
	oidcStateCookie     = "oidc_state"
	oidcStateCookiePath = "/api/v1/auth/oidc"
	// oidcStateKeyPrefix is the Redis key prefix of a pending OIDC login.
	oidcStateKeyPrefix = "oidc_state:"
	// oidcCallbackPath is the redirect URI path registered in Casdoor
	// (<VAKT_FRONTEND_URL>/api/v1/auth/oidc/callback).
	oidcCallbackPath = "/api/v1/auth/oidc/callback"
	// oidcSourceEnv names the CASDOOR_* environment as the OIDC source,
	// oidcSourceUI the active row in org_oidc_configs (Teil B). The state
	// records the source so that a switch between entry and return is detected.
	oidcSourceEnv = "env"
	oidcSourceUI  = "ui"
)

// oidcHTTPTimeoutDefault bounds each call to Casdoor (token exchange, account
// lookup). G-19: at most 10 s.
const oidcHTTPTimeoutDefault = 10 * time.Second

// oidcHTTPTimeout is the timeout in use. A variable only so the timeout test
// does not have to wait ten seconds; production never changes it.
var oidcHTTPTimeout = oidcHTTPTimeoutDefault

// ErrSSOUnavailable is returned when SSO cannot run at all: no licence, demo
// mode, OIDC not configured, Redis unreachable, no organisation yet.
var ErrSSOUnavailable = errors.New("SSO: not available on this instance")

// ErrSSOStateInvalid is returned when the OIDC state is missing, does not match
// the browser's cookie, is used up or expired, or the configuration changed
// between entry and return.
var ErrSSOStateInvalid = errors.New("SSO: state invalid")

// ErrSSOCancelled is returned when the identity provider reports that the user
// cancelled or was refused there (OAuth2 error parameter).
var ErrSSOCancelled = errors.New("SSO: cancelled at the identity provider")

// ErrOIDCUserNotProvisioned is returned when an unknown user signs in, JIT is
// off and no account exists (G-9).
var ErrOIDCUserNotProvisioned = errors.New("OIDC: user not found and JIT provisioning is disabled")

// ErrOIDCNoSubject is returned when the identity provider hands back a profile
// without a subject. The e-mail is never used as the subject instead (I-2).
var ErrOIDCNoSubject = errors.New("OIDC: identity provider returned no subject")

// SSOErrorCode maps an SSO login error to the code on /login?error=….
// Anything not listed is SSOErrFailed — the generic text, no detail.
func SSOErrorCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrSSOUnavailable), errors.Is(err, ErrNoOrganization), errors.Is(err, ErrCasdoorNotConfigured):
		return SSOErrUnavailable
	case errors.Is(err, ErrSSOStateInvalid):
		return SSOErrStateInvalid
	case errors.Is(err, ErrSSOCancelled):
		return SSOErrCancelled
	case errors.Is(err, ErrOIDCNoEmail):
		return SSOErrNoEmail
	case errors.Is(err, ErrSSOAccountInactive), errors.Is(err, errJITEmailTaken):
		return SSOErrAccountInactive
	case errors.Is(err, ErrEmailNotVerified):
		return SSOErrEmailNotVerified
	case errors.Is(err, ErrOIDCUserNotProvisioned):
		return SSOErrUserNotProvisioned
	default:
		return SSOErrFailed
	}
}

// SSOMethods tells the login page which SSO buttons to show
// (GET /auth/sso/methods, story 5.1). It carries no secret, URL, client ID or
// organisation ID (G-1).
type SSOMethods struct {
	OIDC bool `json:"oidc"`
	SAML bool `json:"saml"`
}

// Any reports whether at least one SSO way is usable. /health.sso_enabled is
// this value (G-3).
func (m SSOMethods) Any() bool { return m.OIDC || m.SAML }

// ResolveSSOMethods decides which SSO ways the login page offers.
//
//   - Demo mode: none (G-16) — a demo instance has many organisations.
//   - OIDC: licence grants FeatureSSO as a write (an expired key does not, G-21)
//     AND an OIDC source is complete (A-10).
//   - SAML: licence grants FeatureSAMLAuth as a write AND the direct SAML SP of
//     the instance organisation is configured, enabled and loads (C-11) —
//     private key decrypts, certificate and IdP metadata parse.
//
// db may be nil (/health before the pool exists): SAML is then false. The
// database is only asked when the licence allows SAML.
//
// uiSource is the OIDC source of the user interface (Teil B, may be nil). An
// active row that cannot be loaded — secret does not decrypt, database error —
// makes OIDC false; it never falls back to CASDOOR_* (B-9).
func ResolveSSOMethods(ctx context.Context, cfg *config.Config, lic *license.License, db *pgxpool.Pool, uiSource OIDCConfigSource) SSOMethods {
	oidc := false
	if ssoLicensed(cfg, lic) {
		conf, _, err := selectOIDCSource(ctx, cfg, db, uiSource)
		oidc = err == nil && conf != nil
	}
	return SSOMethods{
		OIDC: oidc,
		SAML: samlLicensed(cfg, lic) && directSAMLUsable(ctx, db, cfg),
	}
}

// ssoLicensed reports whether an SSO login may run: licence grants FeatureSSO
// for a session-issuing request, and the instance is not in demo mode.
func ssoLicensed(cfg *config.Config, lic *license.License) bool {
	if cfg == nil || cfg.DemoSeed {
		return false
	}
	return license.Allows(lic, http.MethodPost, license.FeatureSSO)
}

// OIDCClientConfig is one complete OIDC source: where Casdoor lives, the
// client credentials, the JIT switch for this source and a version that
// changes whenever any of the three values changes (story 5.4).
type OIDCClientConfig struct {
	ProviderURL  string
	ClientID     string
	ClientSecret string
	JIT          bool
	Version      int64
}

// OIDCConfigSource loads the OIDC source configured in the user interface for
// an organisation (org_oidc_configs, story 5.4). nil, nil means no active row.
// An error means an active row exists but cannot be used (secret does not
// decrypt, database error); the login then refuses with sso_unavailable and
// does NOT fall back to CASDOOR_* (B-9) — a fallback would hide a broken key.
//
// admin.Service.OIDCClientConfig implements it: the secret is sealed with the
// admin sub-key, and auth must not import admin (admin imports auth). The
// composition root wires it with Service.WithOIDCConfigSource.
type OIDCConfigSource func(ctx context.Context, orgID string) (*OIDCClientConfig, error)

// WithOIDCConfigSource wires the user-interface OIDC source (Teil B). Call once
// at startup from the composition root. Without it, CASDOOR_* is the only source.
func (s *Service) WithOIDCConfigSource(src OIDCConfigSource) *Service {
	s.oidcConfigSource = src
	return s
}

// WithOIDCMethodsSource wires the source GET /auth/sso/methods asks instead of
// the login source: same answer, no secret, no decryption per call
// (admin.Service.OIDCAvailability). Without it, the login source is asked.
func (s *Service) WithOIDCMethodsSource(src OIDCConfigSource) *Service {
	s.oidcMethodsSource = src
	return s
}

// OIDCConfigSource returns the wired user-interface source (nil when unwired).
// /health passes it to ResolveSSOMethods so sso_enabled follows the same rule
// as GET /auth/sso/methods (G-3).
func (s *Service) OIDCConfigSource() OIDCConfigSource { return s.oidcConfigSource }

// selectOIDCSource picks the one OIDC source a login uses (story 5.4): an
// active user-interface row of the instance organisation first, else a complete
// CASDOOR_* environment, else none (nil, "", nil). Fields are never mixed (B-2).
// A user-interface row that exists but cannot be loaded is an error — no
// fallback to the environment (B-9).
func selectOIDCSource(ctx context.Context, cfg *config.Config, db *pgxpool.Pool, uiSource OIDCConfigSource) (*OIDCClientConfig, string, error) {
	if uiSource != nil && db != nil {
		orgID, err := (&Service{db: db}).resolveInstanceOrg(ctx)
		if err != nil && !errors.Is(err, ErrNoOrganization) {
			return nil, "", fmt.Errorf("OIDC source: %w", err)
		}
		if orgID != "" {
			conf, err := uiSource(ctx, orgID)
			if err != nil {
				return nil, "", fmt.Errorf("OIDC source %q of organisation %s: %w", oidcSourceUI, orgID, err)
			}
			if conf != nil {
				return conf, oidcSourceUI, nil
			}
		}
	}
	if conf := envOIDCConfig(cfg); conf != nil {
		return conf, oidcSourceEnv, nil
	}
	return nil, "", nil
}

// EnvOIDCSummary reports whether the CASDOOR_* source is complete and, if so,
// its provider URL. The admin page shows it (B-5 env_configured, B-14 text);
// it carries neither client ID nor secret.
func EnvOIDCSummary(cfg *config.Config) (configured bool, providerURL string) {
	conf := envOIDCConfig(cfg)
	if conf == nil {
		return false, ""
	}
	return true, conf.ProviderURL
}

// OIDCRedirectURI is the redirect URI to register in Casdoor for either OIDC
// source: <VAKT_FRONTEND_URL>/api/v1/auth/oidc/callback (B-5).
func OIDCRedirectURI(cfg *config.Config) string { return oidcRedirectURI(cfg) }

// Names of the OIDC sources (story 5.4) as the admin page reports them in
// effective_source; OIDCSourceNone when neither is active.
const (
	OIDCSourceUI   = oidcSourceUI
	OIDCSourceEnv  = oidcSourceEnv
	OIDCSourceNone = "none"
)

// SSOIdentity is what an SSO login knows about the person when no account
// matched: the subject and the issuer tag it is bound to (stored in
// users.oidc_subject / users.oidc_provider), the e-mail and the display name.
// EmailVerified is true when the identity provider confirmed the e-mail (OIDC
// emailVerified; on direct SAML the signed assertion counts as confirmed).
type SSOIdentity struct {
	Subject       string
	Issuer        string
	Email         string
	DisplayName   string
	EmailVerified bool
}

// InvitationClaimer accepts an open invitation for an SSO login (story
// sso-lauffaehig 5.12, F6). Only a real row in user_invitations of orgID counts:
// same e-mail ignoring case, accepted_at IS NULL, expires_at > NOW().
//
// On success the account (without password, bound to Subject/Issuer), the
// membership with the invitation's role and accepted_at are written in ONE
// transaction, and the new user ID and the role name (roles.name) come back.
// Errors:
//   - ErrNoInvitation: no valid invitation — the caller goes on to JIT.
//   - ErrEmailNotVerified: a valid invitation exists, but EmailVerified is
//     false. The invitation stays open, the caller must NOT fall back to JIT.
//   - ErrSSOAccountInactive: an account with this e-mail exists after all
//     (other spelling, deactivated). users.is_active = FALSE is never an
//     invitation; the invitation stays open.
//
// The function lives in shared/usermgmt (it owns user_invitations and the role
// mapping) and is injected by the composition root, because usermgmt imports
// auth and not the other way round.
type InvitationClaimer func(ctx context.Context, orgID string, id SSOIdentity) (userID, roleName string, err error)

// ErrNoInvitation is returned by an InvitationClaimer when there is no valid
// open invitation for the identity.
var ErrNoInvitation = errors.New("SSO: no valid open invitation")

// WithInvitationClaimer wires the invitation acceptance for SSO logins (F6).
// Call once at startup from the composition root.
func (s *Service) WithInvitationClaimer(c InvitationClaimer) *Service {
	s.invitationClaimer = c
	return s
}

// claimInvitation runs the injected claimer. Without one there is never an
// invitation (ErrNoInvitation).
func (s *Service) claimInvitation(ctx context.Context, orgID string, id SSOIdentity) (string, string, error) {
	if s.invitationClaimer == nil {
		return "", "", ErrNoInvitation
	}
	return s.invitationClaimer(ctx, orgID, id)
}

// envOIDCConfig returns the OIDC source from CASDOOR_*, or nil when any of
// URL, client ID or secret is missing (A-10: only complete counts).
func envOIDCConfig(cfg *config.Config) *OIDCClientConfig {
	if cfg == nil {
		return nil
	}
	u := strings.TrimSpace(cfg.CasdoorURL)
	id := strings.TrimSpace(cfg.CasdoorClientID)
	secret := strings.TrimSpace(cfg.CasdoorClientSecret)
	if u == "" || id == "" || secret == "" {
		return nil
	}
	return &OIDCClientConfig{
		ProviderURL:  u,
		ClientID:     id,
		ClientSecret: secret,
		JIT:          cfg.CasdoorJITProvisioning,
		Version:      envConfigVersion(u, id, secret),
	}
}

// envConfigVersion is the version of the environment source: a hash over URL,
// client ID and secret, kept only in memory and in the Redis state record
// (never logged). A changed value yields another version, so a login started
// before a restart with new values ends with sso_state_invalid (B-13).
func envConfigVersion(providerURL, clientID, secret string) int64 {
	sum := sha256.Sum256([]byte(providerURL + "\x00" + clientID + "\x00" + secret))
	return int64(binary.BigEndian.Uint64(sum[:8]) &^ (1 << 63))
}

// oidcIssuer is the issuer tag stored in users.oidc_provider for an account
// linked through a Casdoor OIDC source: "casdoor:" plus the normalised URL —
// scheme and host lower case, default port dropped, no trailing slash
// (story 3.3). The subject lookup only matches accounts with this tag (I-1).
func oidcIssuer(providerURL string) string {
	raw := strings.TrimSpace(providerURL)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "casdoor:" + strings.TrimRight(strings.ToLower(raw), "/")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]" // IPv6 literal without port
	}
	return "casdoor:" + scheme + "://" + host + strings.TrimRight(u.EscapedPath(), "/")
}

// oidcStateRecord is what Redis keeps for a pending OIDC login: the tuple the
// return route compares before it exchanges the code (story 5.4, B-4).
type oidcStateRecord struct {
	OrgID   string `json:"org_id"`
	Source  string `json:"source"`
	Version int64  `json:"version"`
}

// SSOAuditEntry describes an SSO identity event for the audit trail. A local
// type for the same reason as AdminResetAuditEntry: auth cannot import the
// audit package (cycle). Never carries a subject or a secret.
type SSOAuditEntry struct {
	OrgID     string
	UserID    string
	Action    string
	OldIssuer string
	NewIssuer string
}

// ssoAuditFn records SSO identity events (sso_identity_relinked, I-3). Wired by
// the composition root via SetSSOAuditWriter; nil = no sink.
var ssoAuditFn func(ctx context.Context, e SSOAuditEntry)

// SetSSOAuditWriter injects the audit sink for SSO identity events. Call once
// at startup from the composition root.
func SetSSOAuditWriter(fn func(ctx context.Context, e SSOAuditEntry)) {
	ssoAuditFn = fn
}

// ErrSSOIdentityConflict is returned when the e-mail matches an account that is
// already bound to a DIFFERENT subject of the SAME issuer. Relinking would let a
// second account at that IdP with the same (verified) e-mail take the Vakt
// account over. It maps to sso_failed; nothing is written, no session issued.
var ErrSSOIdentityConflict = errors.New("OIDC: account is bound to another subject of this issuer")
