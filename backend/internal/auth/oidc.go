package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/config"
	"github.com/matharnica/vakt/internal/license"
	"github.com/matharnica/vakt/internal/shared/apperr"
	shareddb "github.com/matharnica/vakt/internal/shared/db"
)

// SAMLCallbackInput carries the SAML response from the IdP.
type SAMLCallbackInput struct {
	SAMLResponse string `json:"saml_response" validate:"required"`
	RelayState   string `json:"relay_state"`
}

// ErrCasdoorNotConfigured is returned when CASDOOR_URL is not set.
var ErrCasdoorNotConfigured = errors.New("OIDC: configure CASDOOR_URL env var")

// ErrEmailNotVerified is returned when an OIDC provider hands back an email
// that has NOT been verified by the upstream IdP and a local user with that
// email already exists. Linking would let an attacker take over the local
// account by registering with the victim's email at any unverified-email-
// accepting IdP. See ADR-0033.
var ErrEmailNotVerified = errors.New("OIDC: email not verified by identity provider; refusing to link to existing account")

// ErrSAMLUserNotProvisioned is returned when JIT provisioning is disabled and
// the SAML user has no pre-existing account.
var ErrSAMLUserNotProvisioned = errors.New("SAML: user not found and JIT provisioning is disabled")

// providerSAMLDirect marks accounts provisioned by the direct SAML SP. Their
// oidc_subject is org-qualified (directSAMLSubject), so it can never equal a
// Casdoor subject or the NameID another organisation's IdP chose (R1-SEC-01).
const providerSAMLDirect = "saml_direct"

// directSAMLSubject is the stored identity of a direct-SAML account: provider,
// organisation and NameID together. The NameID alone is chosen by the customer
// IdP and is only unique within that IdP.
func directSAMLSubject(orgID, nameID string) string {
	return "saml:" + orgID + ":" + nameID
}

// ErrOIDCNoEmail is returned when the identity provider hands back a profile
// without an email address.
//
// The login has to fail here, and fail loudly. users.email is UNIQUE and NOT
// NULL, so provisioning such a profile stores an empty email — and that row
// then collides with every further email-less login (SQLSTATE 23505), turning a
// mapping error at ONE login into a permanent lock-out for all of them. That is
// the shape R1-07-B07-1 took live.
var ErrOIDCNoEmail = errors.New("OIDC: identity provider returned no email address")

// ErrNoOrganization is returned when an SSO login would have to provision a user
// but the instance carries no organisation yet.
//
// Vakt runs one customer per server and the organisation is founded once, by
// first-run setup. An SSO login is not a founding act — Service.Register refuses
// for the same reason once an organisation exists (ErrRegistrationDisabled).
var ErrNoOrganization = errors.New("SSO: instance has no organisation yet — run first-run setup before signing in via SSO")

// ErrSSOAccountInactive is returned when an SSO login matches an account that
// is deactivated (users.is_active = FALSE, e.g. SCIM PATCH active=false) or has
// no membership in the organisation. No session is issued.
//
// E1 (R1-KW-205): the password login and /auth/refresh refused inactive
// accounts, the SSO paths did not — a deactivated user still got a session.
// A missing membership surfaced as HTTP 500. Both now end here.
var ErrSSOAccountInactive = errors.New("SSO: account is deactivated or not a member of the organisation")

// identityConflict reports whether linking an account found by e-mail to
// (provider, subject) would move an identity that is already bound:
//   - same provider, other subject (story 3.3 Hinweis, PR #361);
//   - a direct-SAML account met by any other path (Casdoor proxy, OIDC): those
//     never re-hang an account bound to a customer IdP (R1-SEC-01);
//   - a direct-SAML login meeting a legacy "saml" binding (raw NameID from
//     before 2026-11-09) with another NameID.
//
// No stored identity, or one of another issuer, is a relink (I-3), not a conflict.
func identityConflict(provider, subject, legacySubject, oldProvider, oldSubject string) bool {
	switch {
	case oldProvider == "" && oldSubject == "":
		return false
	case oldProvider == provider:
		return oldSubject != "" && oldSubject != subject
	case oldProvider == providerSAMLDirect:
		return true
	case provider == providerSAMLDirect && oldProvider == "saml":
		return oldSubject != "" && oldSubject != legacySubject
	}
	return false
}

// relinkAuditOrg is the organisation a relink audit entry is filed under: the
// direct-SAML org, else the instance organisation (Casdoor paths pass "").
func (s *Service) relinkAuditOrg(ctx context.Context, targetOrgID string) string {
	if targetOrgID != "" {
		return targetOrgID
	}
	orgID, err := s.resolveInstanceOrg(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("SSO: relink audit without organisation")
		return ""
	}
	return orgID
}

// ssoFailureResult maps an SSO provisioning error to the login_history result.
func ssoFailureResult(err error, fallback string) string {
	if errors.Is(err, ErrSSOAccountInactive) {
		return "inactive"
	}
	return fallback
}

// casdoorTokenResponse is the JSON response from Casdoor's token endpoint.
type casdoorTokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	Error       string `json:"error"`
}

// casdoorUserProfile is the JSON response from Casdoor's get-account endpoint.
//
// EmailVerified maps Casdoor's `emailVerified` field. If the field is missing
// from the response the zero-value (false) is used — we treat that as
// "unverified" and refuse to link the OIDC subject to an existing local
// account. See ADR-0033 (OIDC email-verification gate).
type casdoorUserProfile struct {
	Sub           string `json:"sub"`
	Name          string `json:"name"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"emailVerified"`
	Avatar        string `json:"avatar"`
	Provider      string `json:"provider"`
}

// casdoorSAMLResponse is the JSON response from Casdoor's SAML login endpoint.
type casdoorSAMLResponse struct {
	Sub   string `json:"sub"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Error string `json:"error"`
}

// casdoorEnvelope is the response Casdoor's own API controllers return:
// status/msg/sub/name at the top level, the account object nested under data.
//
// R1-07-B07-1: /api/get-account answers in exactly this shape, and email plus
// emailVerified exist ONLY inside data. Reading the body with a flat struct
// picked up sub (top level, so the "empty profile" guard stayed silent) and left
// email empty. Measured live against a real Casdoor.
//
// Data is deliberately a RawMessage: the field is absent from a plain OIDC
// userinfo body and carries something other than an account object on Casdoor's
// error responses, and neither may make the parse fail.
type casdoorEnvelope struct {
	Status string          `json:"status"`
	Msg    string          `json:"msg"`
	Data   json.RawMessage `json:"data"`
}

// casdoorAccount is the subset of Casdoor's user object this code consumes, as
// it appears inside the envelope's data field.
type casdoorAccount struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	DisplayName   string `json:"displayName"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"emailVerified"`
	Avatar        string `json:"avatar"`
}

// parseCasdoorProfile reads a profile out of a Casdoor response body, whether it
// arrives wrapped in the controller envelope (/api/get-account) or flat (an
// OIDC-standard userinfo body). Flat values win; the nested account fills in
// what the top level does not carry — which for get-account is everything except
// sub and name.
//
// It stays tolerant of both shapes on purpose rather than switching to
// /api/userinfo: get-account returns the full account regardless of which scopes
// the OAuth client was granted, and the same function then also serves a
// non-Casdoor provider answering in the flat OIDC shape.
func parseCasdoorProfile(body []byte) (casdoorUserProfile, error) {
	var profile casdoorUserProfile
	if err := json.Unmarshal(body, &profile); err != nil {
		return casdoorUserProfile{}, err
	}

	var env casdoorEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return casdoorUserProfile{}, err
	}
	if env.Status == "error" {
		msg := env.Msg
		if msg == "" {
			msg = "unknown error"
		}
		return casdoorUserProfile{}, fmt.Errorf("Casdoor: %s", msg)
	}
	if len(env.Data) == 0 {
		return profile, nil
	}

	var account casdoorAccount
	if err := json.Unmarshal(env.Data, &account); err != nil {
		// data carries something that is not an account object (Casdoor puts
		// varying payloads there). The flat read above is then all there is.
		return profile, nil //nolint:nilerr // a non-account data field is not a parse failure
	}

	if profile.Sub == "" {
		profile.Sub = account.ID
	}
	if profile.Email == "" {
		profile.Email = account.Email
	}
	if !profile.EmailVerified {
		profile.EmailVerified = account.EmailVerified
	}
	if profile.Avatar == "" {
		profile.Avatar = account.Avatar
	}
	// The envelope's top-level name is the account's user name; data.displayName
	// is the human-readable one. Prefer the latter for the profile's Name, which
	// becomes display_name and the org name at JIT provisioning.
	if account.DisplayName != "" {
		profile.Name = account.DisplayName
	} else if profile.Name == "" {
		profile.Name = account.Name
	}
	return profile, nil
}

// BeginOIDCLogin starts an OIDC login for GET /auth/oidc/initiate. It returns
// the Casdoor authorization URL and the state the handler binds to the browser
// with the oidc_state cookie (E2, A-2, A-3).
//
// Refused with ErrSSOUnavailable — before anything is stored — when the
// licence or demo mode forbids SSO, no OIDC source is complete (A-10), the
// instance has no organisation yet, or Redis cannot store the state (G-20).
func (s *Service) BeginOIDCLogin(ctx context.Context, cfg *config.Config, lic *license.License) (authorizeURL, state string, err error) {
	if !ssoLicensed(cfg, lic) {
		return "", "", ErrSSOUnavailable
	}
	if s.redis == nil {
		return "", "", fmt.Errorf("%w: no Redis for the OIDC state", ErrSSOUnavailable)
	}
	orgID, err := s.resolveInstanceOrg(ctx)
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", ErrSSOUnavailable, err)
	}
	conf, source := s.oidcSource(cfg)
	if conf == nil {
		return "", "", fmt.Errorf("%w: OIDC not configured", ErrSSOUnavailable)
	}

	raw := make([]byte, 16) // 128 bit (story 5.7)
	if _, err := rand.Read(raw); err != nil {
		return "", "", fmt.Errorf("OIDC: state generation: %w", err)
	}
	state = hex.EncodeToString(raw)

	record, err := json.Marshal(oidcStateRecord{OrgID: orgID, Source: source, Version: conf.Version})
	if err != nil {
		return "", "", fmt.Errorf("OIDC: marshal state: %w", err)
	}
	if err := s.redis.Set(ctx, oidcStateKeyPrefix+state, record, oidcStateTTL).Err(); err != nil {
		return "", "", fmt.Errorf("%w: store OIDC state: %w", ErrSSOUnavailable, err)
	}

	q := url.Values{}
	q.Set("client_id", conf.ClientID)
	q.Set("response_type", "code")
	q.Set("redirect_uri", oidcRedirectURI(cfg))
	q.Set("scope", "openid profile email")
	q.Set("state", state)
	return strings.TrimRight(conf.ProviderURL, "/") + "/login/oauth/authorize?" + q.Encode(), state, nil
}

// OIDCCallbackParams is what GET /auth/oidc/callback hands to
// CompleteOIDCLogin: the query parameters from the identity provider and the
// state cookie of the browser.
type OIDCCallbackParams struct {
	State       string // query "state"
	CookieState string // cookie oidc_state
	Code        string // query "code"
	IdPError    string // query "error" (e.g. access_denied)
	DeviceHint  string // User-Agent, truncated
}

// CompleteOIDCLogin finishes an OIDC login for GET /auth/oidc/callback.
// Order of the checks (story 5.8): licence → Redis/state → cancelled at the
// IdP → token exchange → e-mail → account (is_active, membership, e-mail
// verification) → JIT. The first failing check decides the error; map it to a
// code with SSOErrorCode.
//
// Casdoor is never asked before the state is proven: the query state must
// equal the browser's oidc_state cookie (A-6, login CSRF) and must exist in
// Redis, where it is consumed atomically with GETDEL (A-5: a replay with the
// original cookie finds nothing). The stored tuple (organisation, source,
// version) must still be current (B-4).
func (s *Service) CompleteOIDCLogin(ctx context.Context, cfg *config.Config, lic *license.License, p OIDCCallbackParams) (*AuthResponse, error) {
	// G-21: the licence may have expired between entry and return. Checked
	// here as well as on the route, before Redis or Casdoor are touched.
	if !ssoLicensed(cfg, lic) {
		return nil, ErrSSOUnavailable
	}
	if s.redis == nil {
		return nil, fmt.Errorf("%w: no Redis for the OIDC state", ErrSSOUnavailable)
	}
	if p.State == "" || p.CookieState == "" ||
		subtle.ConstantTimeCompare([]byte(p.State), []byte(p.CookieState)) != 1 {
		return nil, fmt.Errorf("%w: state does not match the browser cookie", ErrSSOStateInvalid)
	}

	raw, err := s.redis.GetDel(ctx, oidcStateKeyPrefix+p.State).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, fmt.Errorf("%w: unknown, used or expired state", ErrSSOStateInvalid)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: read OIDC state: %w", ErrSSOUnavailable, err)
	}
	var rec oidcStateRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("%w: unreadable state record", ErrSSOStateInvalid)
	}

	orgID, err := s.resolveInstanceOrg(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSSOUnavailable, err)
	}
	conf, source := s.oidcSource(cfg)
	if conf == nil || rec.OrgID != orgID || rec.Source != source || rec.Version != conf.Version {
		return nil, fmt.Errorf("%w: OIDC configuration changed during the login", ErrSSOStateInvalid)
	}

	// A-8: the state is used up; the user can start again right away.
	if p.IdPError != "" {
		return nil, ErrSSOCancelled
	}
	if p.Code == "" {
		return nil, errors.New("OIDC: callback without code")
	}
	return s.oidcLogin(ctx, cfg, conf, orgID, p.Code, p.DeviceHint)
}

// oidcSource returns the OIDC source the login uses and its name. Until Teil B
// the environment is the only source.
func (s *Service) oidcSource(cfg *config.Config) (*OIDCClientConfig, string) {
	if conf := envOIDCConfig(cfg); conf != nil {
		return conf, oidcSourceEnv
	}
	return nil, ""
}

// oidcRedirectURI is the redirect URI to register in Casdoor. The return route
// lives in the backend (story 5.2), so it is the API path, not an SPA page.
func oidcRedirectURI(cfg *config.Config) string {
	return strings.TrimRight(cfg.FrontendURL, "/") + oidcCallbackPath
}

// oidcLoginEnv exchanges an authorization code at the CASDOOR_* source and
// signs the user in to the instance organisation. It is the part of
// CompleteOIDCLogin after the state is proven and bypasses licence, state and
// browser binding, so it is unexported; tests reach it through
// OIDCLoginForTest (oidc_export_test.go, oidc_testhook_integration.go).
// Returns ErrCasdoorNotConfigured when the environment source is incomplete.
func (s *Service) oidcLoginEnv(ctx context.Context, cfg *config.Config, code, deviceHint string) (*AuthResponse, error) {
	conf := envOIDCConfig(cfg)
	if conf == nil {
		return nil, ErrCasdoorNotConfigured
	}
	orgID, err := s.resolveInstanceOrg(ctx)
	if err != nil {
		return nil, err
	}
	return s.oidcLogin(ctx, cfg, conf, orgID, code, deviceHint)
}

func (s *Service) oidcLogin(ctx context.Context, cfg *config.Config, conf *OIDCClientConfig, orgID, code, deviceHint string) (*AuthResponse, error) {
	profile, err := fetchCasdoorProfile(ctx, conf, code, oidcRedirectURI(cfg))
	if err != nil {
		// G-19: token exchange or account lookup failed — no account, no
		// session, but a trace in login_history.
		s.recordLogin(ctx, orgID, "", "", deviceHint, "oidc", "oidc_failed")
		return nil, err
	}
	// I-2: no subject, no login. The e-mail is never the subject: it would let
	// whoever controls an address at another IdP claim the account.
	if profile.Sub == "" {
		s.recordLogin(ctx, orgID, "", profile.Email, deviceHint, "oidc", "oidc_failed")
		return nil, ErrOIDCNoSubject
	}

	issuer := oidcIssuer(conf.ProviderURL)
	userID, roles, err := s.provisionCasdoorOIDCUser(ctx, orgID, issuer, profile, conf.JIT)
	if err != nil {
		s.recordLogin(ctx, orgID, "", profile.Email, deviceHint, "oidc", ssoFailureResult(err, "oidc_failed"))
		return nil, fmt.Errorf("OIDC: provision user: %w", err)
	}

	// G-18: an SSO login counts as MFA-checked — the second factor is the
	// identity provider's job.
	authResp, err := s.issueTokenPair(ctx, userID, orgID, roles, deviceHint, true)
	if err != nil {
		return nil, err
	}
	s.recordLogin(ctx, orgID, userID, profile.Email, deviceHint, "oidc", "ok")
	return authResp, nil
}

// fetchCasdoorProfile exchanges the code for an access token at Casdoor and
// reads the account. Every failure — timeout, 5xx, Casdoor error envelope,
// empty token — is an error; the caller maps it to sso_failed (G-19).
func fetchCasdoorProfile(ctx context.Context, conf *OIDCClientConfig, code, redirectURI string) (casdoorUserProfile, error) {
	tokenBodyJSON, err := json.Marshal(map[string]string{
		"grant_type":    "authorization_code",
		"client_id":     conf.ClientID,
		"client_secret": conf.ClientSecret,
		"code":          code,
		"redirect_uri":  redirectURI,
	})
	if err != nil {
		return casdoorUserProfile{}, fmt.Errorf("OIDC: marshal token request: %w", err)
	}

	base := strings.TrimRight(conf.ProviderURL, "/")
	httpClient := &http.Client{Timeout: oidcHTTPTimeout}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/login/oauth/access_token", bytes.NewReader(tokenBodyJSON))
	if err != nil {
		return casdoorUserProfile{}, fmt.Errorf("OIDC: create token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	respBody, err := doCasdoor(httpClient, req)
	if err != nil {
		return casdoorUserProfile{}, fmt.Errorf("OIDC: token exchange: %w", err)
	}
	var tokenResp casdoorTokenResponse
	if err := json.Unmarshal(respBody, &tokenResp); err != nil {
		return casdoorUserProfile{}, fmt.Errorf("OIDC: parse token response: %w", err)
	}
	if tokenResp.Error != "" {
		return casdoorUserProfile{}, fmt.Errorf("OIDC: token exchange error: %s", tokenResp.Error)
	}
	if tokenResp.AccessToken == "" {
		return casdoorUserProfile{}, errors.New("OIDC: empty access token from Casdoor")
	}

	profileReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/get-account", nil)
	if err != nil {
		return casdoorUserProfile{}, fmt.Errorf("OIDC: create profile request: %w", err)
	}
	profileReq.Header.Set("Authorization", "Bearer "+tokenResp.AccessToken)
	profileBody, err := doCasdoor(httpClient, profileReq)
	if err != nil {
		return casdoorUserProfile{}, fmt.Errorf("OIDC: profile request: %w", err)
	}
	profile, err := parseCasdoorProfile(profileBody)
	if err != nil {
		return casdoorUserProfile{}, fmt.Errorf("OIDC: parse profile response: %w", err)
	}
	return profile, nil
}

// doCasdoor sends req and returns the body of a 2xx answer. Any other status
// is an error, so a 5xx page is never parsed as a profile.
func doCasdoor(client *http.Client, req *http.Request) ([]byte, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("Casdoor answered HTTP %d", resp.StatusCode)
	}
	return body, nil
}

// provisionCasdoorOIDCUser finds or creates the account for an OIDC login
// through a Casdoor source and returns its role in orgID, the instance
// organisation (story 5.5).
//
// Order (story 5.8): account by subject AND issuer (I-1), else by e-mail →
// is_active → membership in orgID → e-mail verification (only for the e-mail
// match, ADR-0033) → else an open invitation (F6) → else JIT.
//
//   - A deactivated account or one without a membership in orgID — including an
//     account that only belongs to another organisation (A-9) — is refused with
//     ErrSSOAccountInactive. The answer does not reveal another organisation.
//   - An account found by e-mail is (re)linked to this issuer and subject. If
//     it carried another issuer before (IdP switch, or an account from before
//     the issuer binding), the audit trail gets sso_identity_relinked (I-3).
//   - Unknown user with an open invitation of orgID (story 5.12, G-6a): the
//     invitation is accepted, its role wins over JIT, also when JIT is off.
//     With emailVerified = false → ErrEmailNotVerified, no JIT fallback.
//   - Unknown user: JIT on → Viewer in orgID (G-8); off → ErrOIDCUserNotProvisioned (G-9).
//
// A concurrent login of the same person that created the account first (unique
// users.email, G-6d) is retried once; the retry finds that account by subject.
func (s *Service) provisionCasdoorOIDCUser(ctx context.Context, orgID, issuer string, p casdoorUserProfile, jit bool) (string, []string, error) {
	userID, roles, err := s.provisionCasdoorOIDCUserOnce(ctx, orgID, issuer, p, jit)
	if retryAfterRace(err) || lostInvitationRace(err) {
		return s.provisionCasdoorOIDCUserOnce(ctx, orgID, issuer, p, jit)
	}
	return userID, roles, err
}

func (s *Service) provisionCasdoorOIDCUserOnce(ctx context.Context, orgID, issuer string, p casdoorUserProfile, jit bool) (string, []string, error) {
	if p.Email == "" {
		log.Warn().Str("issuer", issuer).Msg("OIDC: identity provider returned no email address")
		return "", nil, ErrOIDCNoEmail
	}

	var userID string
	var isActive bool
	// orgid-lint: global — identity lookup before an org is known for the user; bound to the issuer (I-1), membership in orgID is checked below.
	err := s.db.QueryRow(ctx, `
		SELECT id::text, is_active FROM users
		WHERE oidc_subject = $1 AND oidc_provider = $2`,
		p.Sub, issuer,
	).Scan(&userID, &isActive)
	switch {
	case err == nil:
		if !isActive {
			return "", nil, ErrSSOAccountInactive
		}
		role, err := s.ssoMembershipRole(ctx, userID, orgID)
		if err != nil {
			return "", nil, err
		}
		//idempotent: last_login_at is a best-effort timestamp; a missed row only skips the update
		if _, err := s.db.Exec(ctx, `UPDATE users SET last_login_at = NOW() WHERE id = $1::uuid`, userID); err != nil {
			log.Warn().Err(err).Str("user_id", userID).Msg("OIDC: failed to update last_login_at")
		}
		return userID, []string{role}, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return "", nil, fmt.Errorf("OIDC: subject lookup: %w", err)
	}

	var oldIssuer, oldSubject string
	// orgid-lint: global — users.email is unique per instance; membership in orgID is checked below.
	err = s.db.QueryRow(ctx, `
		SELECT id::text, is_active, COALESCE(oidc_provider, ''), COALESCE(oidc_subject, '')
		FROM users WHERE email = $1`,
		p.Email,
	).Scan(&userID, &isActive, &oldIssuer, &oldSubject)
	switch {
	case err == nil:
		if !isActive {
			return "", nil, ErrSSOAccountInactive
		}
		role, err := s.ssoMembershipRole(ctx, userID, orgID)
		if err != nil {
			return "", nil, err
		}
		if !p.EmailVerified {
			log.Warn().Str("issuer", issuer).Msg("OIDC: refusing to link unverified email to existing account")
			return "", nil, ErrEmailNotVerified
		}
		// Same issuer, different subject: the account already belongs to another
		// identity at THIS IdP. A second IdP account that claims the same
		// (verified) e-mail must not take it over. Only a change of issuer (IdP
		// switch, I-3) or an account without a stored identity is relinked.
		// An account bound to a direct-SAML IdP is never re-hung by an OIDC
		// login either (identityConflict, same rule for every provider).
		if identityConflict(issuer, p.Sub, "", oldIssuer, oldSubject) {
			log.Warn().Str("user_id", userID).Str("issuer", issuer).
				Msg("OIDC: refusing to relink an account already bound to another subject of the same issuer")
			return "", nil, ErrSSOIdentityConflict
		}
		// Exactly one row: the account was read by e-mail just above. Zero rows
		// (deleted in between) counts as "not linked", so no relink audit is
		// written for a write that never happened.
		if err := shareddb.MustAffect(s.db.Exec(ctx, `
			UPDATE users SET oidc_subject = $1, oidc_provider = $2,
			       avatar_url = COALESCE(NULLIF($3,''), avatar_url), last_login_at = NOW()
			WHERE id = $4::uuid`,
			p.Sub, issuer, p.Avatar, userID,
		)); err != nil {
			// The login stays in the e-mail-matched account; it just is not linked.
			log.Warn().Err(err).Str("user_id", userID).Msg("OIDC: failed to link subject to existing user")
		} else if (oldIssuer != "" || oldSubject != "") && ssoAuditFn != nil {
			// An existing identity was replaced (IdP switch or legacy value).
			// A same-issuer conflict was refused above, so this is always a relink.
			ssoAuditFn(ctx, SSOAuditEntry{
				OrgID: orgID, UserID: userID, Action: "sso_identity_relinked",
				OldIssuer: oldIssuer, NewIssuer: issuer,
			})
		}
		return userID, []string{role}, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return "", nil, fmt.Errorf("OIDC: email lookup: %w", err)
	}

	// F6 (story 5.12): no account. A real open invitation of this organisation
	// comes before JIT. An unverified e-mail with a valid invitation ends here
	// (ErrEmailNotVerified from the claimer) and never falls back to JIT.
	userID, _, err = s.claimInvitation(ctx, orgID, SSOIdentity{
		Subject: p.Sub, Issuer: issuer, Email: p.Email, DisplayName: p.Name, EmailVerified: p.EmailVerified,
	})
	switch {
	case err == nil:
		role, err := s.ssoMembershipRole(ctx, userID, orgID)
		if err != nil {
			return "", nil, err
		}
		return userID, []string{role}, nil
	case !errors.Is(err, ErrNoInvitation):
		return "", nil, err
	}

	if !jit {
		return "", nil, ErrOIDCUserNotProvisioned
	}
	userID, err = s.createOIDCUser(ctx, orgID, p.Sub, issuer, p.Email, p.Name, p.Avatar)
	if err != nil {
		return "", nil, err
	}
	role, err := s.ssoMembershipRole(ctx, userID, orgID)
	if err != nil {
		return "", nil, err
	}
	return userID, []string{role}, nil
}

// ssoMembershipRole returns the user's role in orgID. No membership is a
// refusal (ErrSSOAccountInactive), never a server error (G-7, A-9).
func (s *Service) ssoMembershipRole(ctx context.Context, userID, orgID string) (string, error) {
	var role string
	err := s.db.QueryRow(ctx, `
		SELECT r.name FROM org_members om
		JOIN roles r ON r.id = om.role_id
		WHERE om.user_id = $1::uuid AND om.org_id = $2::uuid`,
		userID, orgID,
	).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrSSOAccountInactive
	}
	if err != nil {
		return "", fmt.Errorf("fetch org membership: %w", err)
	}
	return role, nil
}

// SAMLLogin processes a SAML assertion consumer response proxied via Casdoor.
// deviceHint is the caller's User-Agent header (truncated to 120 chars).
func (s *Service) SAMLLogin(ctx context.Context, cfg *config.Config, samlResponse, relayState, deviceHint string) (*AuthResponse, error) {
	if cfg.CasdoorURL == "" {
		return nil, ErrCasdoorNotConfigured
	}

	samlURL := strings.TrimRight(cfg.CasdoorURL, "/") + "/api/saml/login"
	samlBody := map[string]string{
		"saml_response": samlResponse,
		"relay_state":   relayState,
	}
	samlBodyJSON, err := json.Marshal(samlBody)
	if err != nil {
		return nil, fmt.Errorf("SAML: marshal request: %w", err)
	}

	httpClient := &http.Client{Timeout: 10 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, samlURL, bytes.NewReader(samlBodyJSON))
	if err != nil {
		return nil, fmt.Errorf("SAML: create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("SAML: request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("SAML: read response: %w", err)
	}

	var samlResp casdoorSAMLResponse
	if err := json.Unmarshal(respBody, &samlResp); err != nil {
		return nil, fmt.Errorf("SAML: parse response: %w", err)
	}
	if samlResp.Error != "" {
		return nil, fmt.Errorf("SAML: Casdoor error: %s", samlResp.Error)
	}
	// Read the profile through the same envelope-tolerant parse as the OIDC path.
	// This endpoint is a Casdoor controller too, so the flat struct above has the
	// shape R1-07-B07-1 broke on. Unlike the OIDC path this is NOT measured — no
	// SAML flow was driven against a real Casdoor (SA-07 V07r-1) — the parse is
	// simply tolerant of both shapes, and a flat body still lands in samlResp.
	profile, err := parseCasdoorProfile(respBody)
	if err != nil {
		return nil, fmt.Errorf("SAML: parse response: %w", err)
	}
	if profile.Sub != "" {
		samlResp.Sub = profile.Sub
	}
	if profile.Email != "" {
		samlResp.Email = profile.Email
	}
	if profile.Name != "" {
		samlResp.Name = profile.Name
	}
	if samlResp.Sub == "" && samlResp.Email == "" {
		return nil, fmt.Errorf("SAML: received empty user profile from Casdoor")
	}
	// I-2, as on the OIDC path: no subject, no login. The e-mail used to become
	// the subject here, so the subject lookup matched an account bound to
	// oidc_subject = e-mail without any e-mail confirmation (security review F6).
	if samlResp.Sub == "" {
		s.recordLogin(ctx, "", "", samlResp.Email, deviceHint, "saml", "oidc_failed")
		return nil, ErrOIDCNoSubject
	}

	// This path never sees the SAML assertion itself, only Casdoor's answer, so
	// the e-mail counts as confirmed only when Casdoor states emailVerified =
	// true; a missing field is unconfirmed, as on the OIDC path (ADR-0033). It
	// gates both linking an existing account by e-mail and accepting an
	// invitation (security review F6). Before, linking was hard-wired to true,
	// so a Casdoor account claiming someone else's e-mail could take over that
	// Vakt account. An account already bound by subject is unaffected.
	// JIT follows CASDOOR_JIT_PROVISIONING like the OIDC path (default off);
	// it used to be hard-wired on here (security review F6).
	userID, orgID, roles, err := s.provisionOIDCUser(ctx, samlResp.Sub, "", "saml", samlResp.Email, samlResp.Name, "", "", profile.EmailVerified, cfg.CasdoorJITProvisioning)
	if err != nil {
		// S22-3: failed SAML auch persistieren.
		s.recordLogin(ctx, "", "", samlResp.Email, deviceHint, "saml", ssoFailureResult(err, "oidc_failed"))
		return nil, fmt.Errorf("SAML: provision user: %w", err)
	}

	authResp, tokErr := s.issueTokenPair(ctx, userID, orgID, roles, deviceHint, true /* SSO: IdP-authenticated */)
	if tokErr == nil {
		// S22-3: erfolgreicher SAML-Login.
		s.recordLogin(ctx, orgID, userID, samlResp.Email, deviceHint, "saml", "ok")
	}
	return authResp, tokErr
}

// provisionSAMLUser provisions a user from a direct SAML assertion (S21-1).
// When jitEnabled=false, a missing user causes ErrSAMLUserNotProvisioned.
func (s *Service) provisionSAMLUser(ctx context.Context, orgID, nameID, email, displayName, deviceHint string, jitEnabled bool) (*AuthResponse, error) {
	// Direct SAML assertions are signature-verified by saml_direct.go before
	// this code path is reached, so the email is treated as IdP-verified.
	//
	// orgID comes from the org_saml_configs row the assertion was matched
	// against — the organisation that configured this IdP. It used to be read
	// here and then dropped, and JIT provisioning founded a personal org
	// instead (R1-W2FIX-SSO-01); it is now the org the new user joins.
	subject := directSAMLSubject(orgID, nameID)

	// Accounts provisioned before 2026-11-09 carry the raw NameID with provider
	// "saml". Upgrade the one that belongs to THIS organisation in place, so its
	// user keeps the account. A row of another organisation is never touched.
	// If ANY account already carries the qualified subject, nothing is upgraded:
	// a second row with the same subject would leave it to row order which
	// account the next login lands in. The existing holder wins. The check is
	// deliberately not bound to org membership: the subject already names the
	// org, and a holder that left the org still holds it. Migration 271 enforces
	// the same rule with a partial UNIQUE index.
	// The legacy row is also bound to the e-mail of the assertion (review PR
	// #366): a Casdoor-proxy account carries provider "saml" too, and its
	// subject can be any value (also an e-mail), so a NameID equal to that
	// subject alone must not take the account over (GO-2026-6909).
	// orgid-lint: global — the legacy row is bound to orgID via org_members; the
	// holder check is global on purpose (the subject embeds orgID).
	// Zero rows is the normal case (no legacy row), so the CommandTag is not checked.
	//idempotent: legacy-subject upgrade, 0 or 1 row by design
	if _, err := s.db.Exec(ctx, `
		UPDATE users SET oidc_subject = $1, oidc_provider = $2
		WHERE id = (
			SELECT u.id FROM users u
			WHERE u.oidc_subject = $3 AND u.oidc_provider = 'saml'
			  AND lower(u.email) = lower($5)
			  AND EXISTS (SELECT 1 FROM org_members om
			              WHERE om.user_id = u.id AND om.org_id::text = $4)
			  AND NOT EXISTS (
			        SELECT 1 FROM users h
			        WHERE h.oidc_subject = $1 AND h.oidc_provider = $2)
			ORDER BY u.created_at ASC
			LIMIT 1)`,
		subject, providerSAMLDirect, nameID, orgID, email,
	); err != nil {
		// A concurrent login can win the race between NOT EXISTS and the write;
		// the unique index (migration 271) then refuses the second holder. That
		// is the "existing holder wins" case, not a failed login.
		if !apperr.IsConflict(err) {
			return nil, fmt.Errorf("upgrade legacy SAML subject: %w", err)
		}
		log.Warn().Str("org_id", orgID).Msg("saml_acs: legacy subject not upgraded, another account already holds it")
	}

	userID, resolvedOrgID, roles, err := s.provisionOIDCUser(ctx, subject, nameID, providerSAMLDirect, email, displayName, "", orgID, true, jitEnabled)
	if err != nil {
		s.recordLogin(ctx, orgID, "", email, deviceHint, "saml_direct", ssoFailureResult(err, "provision_failed"))
		return nil, err
	}
	authResp, tokErr := s.issueTokenPair(ctx, userID, resolvedOrgID, roles, deviceHint, true /* SSO: IdP-authenticated */)
	if tokErr == nil {
		s.recordLogin(ctx, resolvedOrgID, userID, email, deviceHint, "saml_direct", "ok")
	}
	return authResp, tokErr
}

// provisionOIDCUser looks up or creates a user based on their OIDC subject.
// It returns the userID, their primary orgID, and the list of role names.
//
// emailVerified must reflect whether the upstream IdP has confirmed ownership
// of the email address. When false, the function refuses to link the OIDC
// subject to a pre-existing local account that happens to share the email —
// this would otherwise allow a trivial account-takeover (ADR-0033).
//
// createIfNotFound controls JIT provisioning: when false, a missing user
// causes ErrSAMLUserNotProvisioned instead of auto-creating an account.
//
// targetOrgID names the organisation a newly provisioned user joins. The direct
// SAML SP path knows it from the org's SAML config; the Casdoor-proxied paths
// pass "" and the instance's organisation is resolved instead. It is never a
// NEW organisation — see resolveInstanceOrg.
//
// legacySubject is the raw NameID on the direct-SAML path (the subject form
// accounts carried with provider "saml" before 2026-11-09), "" elsewhere. It
// lets the identity-conflict check compare a legacy binding.
//
// Identity binding, the same rule for every provider (story sso-lauffaehig
// 3.3/I-1, ADR-0103): the subject lookup matches only the same provider. An
// account found by e-mail is relinked only if it has no stored identity or one
// of ANOTHER issuer (audit sso_identity_relinked, I-3); see identityConflict.
//
// An unknown user with an open invitation of the organisation accepts it (F6,
// story 5.12) before JIT, also when createIfNotFound is false. A concurrent
// login that created the account first (unique users.email, G-6d) is retried
// once; the retry finds that account by subject.
func (s *Service) provisionOIDCUser(ctx context.Context, oidcSubject, legacySubject, provider, email, displayName, avatarURL, targetOrgID string, emailVerified, createIfNotFound bool) (string, string, []string, error) {
	userID, orgID, roles, err := s.provisionOIDCUserOnce(ctx, oidcSubject, legacySubject, provider, email, displayName, avatarURL, targetOrgID, emailVerified, createIfNotFound)
	if retryAfterRace(err) || lostInvitationRace(err) {
		return s.provisionOIDCUserOnce(ctx, oidcSubject, legacySubject, provider, email, displayName, avatarURL, targetOrgID, emailVerified, createIfNotFound)
	}
	return userID, orgID, roles, err
}

func (s *Service) provisionOIDCUserOnce(ctx context.Context, oidcSubject, legacySubject, provider, email, displayName, avatarURL, targetOrgID string, emailVerified, createIfNotFound bool) (string, string, []string, error) {
	// Fail closed on a profile without an email — for every SSO path, since all
	// of them (OIDC, SAML via Casdoor, direct SAML) provision through here.
	// The old behaviour was to create the account with an empty email, which the
	// UNIQUE index then turned into a permanent lock-out for every further
	// email-less login (R1-07-B07-1).
	if email == "" {
		log.Warn().Str("provider", provider).Msg("OIDC: identity provider returned no email address")
		return "", "", nil, ErrOIDCNoEmail
	}

	// R1-SEC-01: a direct-SAML login (targetOrgID set) is bound to the
	// organisation whose IdP signed the assertion. Its subject arrives
	// org-qualified (directSAMLSubject) and must additionally match the provider
	// and an org membership; the e-mail match below is bound the same way.
	// The Casdoor-proxied paths pass targetOrgID "" and are not bound to an
	// organisation. Since story sso-lauffaehig Teil C their subject lookup is
	// bound to the provider like every other path (I-1): the same subject from
	// another provider matches no account. A second provider reaches an
	// account only through the verified e-mail below.
	// orgid-lint: global — targetOrgID == "" only on the Casdoor paths (see above).
	var userID string
	var isActive bool
	err := s.db.QueryRow(ctx, `
		SELECT u.id::text, u.is_active FROM users u
		WHERE u.oidc_subject = $1
		  AND u.oidc_provider = $3
		  AND ($2::text = '' OR EXISTS (
		        SELECT 1 FROM org_members om
		        WHERE om.user_id = u.id AND om.org_id::text = $2))`,
		oidcSubject, targetOrgID, provider,
	).Scan(&userID, &isActive)

	if err != nil {
		// No existing user by subject — try to find by email (may already have a local account).
		// orgid-lint: global — bound to targetOrgID for direct SAML, unbound only on the Casdoor paths.
		var oldProvider, oldSubject string
		emailErr := s.db.QueryRow(ctx, `
			SELECT u.id::text, u.is_active, COALESCE(u.oidc_provider, ''), COALESCE(u.oidc_subject, '')
			FROM users u
			WHERE u.email = $1
			  AND ($2::text = '' OR EXISTS (
			        SELECT 1 FROM org_members om
			        WHERE om.user_id = u.id AND om.org_id::text = $2))`,
			email, targetOrgID,
		).Scan(&userID, &isActive, &oldProvider, &oldSubject)
		if emailErr == nil {
			// E1: a deactivated account is refused before anything is linked —
			// is_active wins over every other check (story sso-lauffaehig 5.8).
			if !isActive {
				return "", "", nil, ErrSSOAccountInactive
			}
			// Linking would let an unverified-email IdP take over an existing local
			// account.  Refuse unless the IdP has confirmed ownership.
			if !emailVerified {
				log.Warn().Str("provider", provider).Msg("OIDC: refusing to link unverified email to existing account")
				return "", "", nil, ErrEmailNotVerified
			}
			// Same rule as the OIDC path (provisionCasdoorOIDCUser): a second IdP
			// account that claims the same e-mail must not take over an account
			// that is already bound — refuse, write nothing, issue no session.
			if identityConflict(provider, oidcSubject, legacySubject, oldProvider, oldSubject) {
				log.Warn().Str("user_id", userID).Str("provider", provider).Str("old_provider", oldProvider).
					Msg("SSO: refusing to relink an account already bound to another identity")
				return "", "", nil, ErrSSOIdentityConflict
			}
			// Link existing user to this OIDC subject.
			if tag, updateErr := s.db.Exec(ctx,
				`UPDATE users SET oidc_subject = $1, oidc_provider = $2, avatar_url = COALESCE(NULLIF($3,''), avatar_url), last_login_at = NOW() WHERE id = $4::uuid`,
				oidcSubject, provider, avatarURL, userID,
			); updateErr == nil {
				// I-3: an existing identity of another issuer was replaced. Only
				// when the row was really written.
				if tag.RowsAffected() == 1 && (oldProvider != "" || oldSubject != "") && ssoAuditFn != nil {
					ssoAuditFn(ctx, SSOAuditEntry{
						OrgID: s.relinkAuditOrg(ctx, targetOrgID), UserID: userID, Action: "sso_identity_relinked",
						OldIssuer: oldProvider, NewIssuer: provider,
					})
				}
			} else {
				if apperr.IsConflict(updateErr) {
					// Another account holds this direct-SAML subject (unique index,
					// migration 271). The login stays in the e-mail-matched account;
					// the subject is not moved.
					log.Warn().Str("user_id", userID).Str("provider", provider).Msg("OIDC subject already held by another account, not linked")
				} else {
					log.Warn().Err(updateErr).Str("user_id", userID).Msg("failed to link OIDC subject to existing user")
				}
			}
		} else {
			// Truly new user — the account belongs to the organisation that
			// already exists (direct SAML: the one whose IdP signed; Casdoor
			// paths: the instance organisation). Never a fresh one (R1-W2FIX-SSO-01).
			orgID := targetOrgID
			if orgID == "" {
				orgID, err = s.resolveInstanceOrg(ctx)
				if err != nil {
					return "", "", nil, err
				}
			}
			// F6 (story 5.12): a real open invitation of this organisation comes
			// before JIT and also applies when JIT is off. Its role wins.
			claimedID, _, claimErr := s.claimInvitation(ctx, orgID, SSOIdentity{
				Subject: oidcSubject, Issuer: provider, Email: email, DisplayName: displayName, EmailVerified: emailVerified,
			})
			switch {
			case claimErr == nil:
				userID = claimedID
			case !errors.Is(claimErr, ErrNoInvitation):
				return "", "", nil, claimErr
			case !createIfNotFound:
				return "", "", nil, ErrSAMLUserNotProvisioned
			default:
				userID, err = s.createOIDCUser(ctx, orgID, oidcSubject, provider, email, displayName, avatarURL)
				if err != nil {
					return "", "", nil, err
				}
			}
		}
	} else {
		if !isActive {
			return "", "", nil, ErrSSOAccountInactive
		}
		// Update last_login_at for existing user.
		if _, updateErr := s.db.Exec(ctx,
			`UPDATE users SET last_login_at = NOW() WHERE id = $1::uuid`, userID,
		); updateErr != nil {
			log.Warn().Err(updateErr).Str("user_id", userID).Msg("failed to update last_login_at")
		}
	}

	// Load org membership.
	var orgID, roleName string
	err = s.db.QueryRow(ctx, `
		SELECT om.org_id::text, r.name
		FROM org_members om
		JOIN roles r ON r.id = om.role_id
		WHERE om.user_id = $1::uuid
		  AND ($2::text = '' OR om.org_id::text = $2)
		ORDER BY om.joined_at ASC
		LIMIT 1`,
		userID, targetOrgID,
	).Scan(&orgID, &roleName)
	if errors.Is(err, pgx.ErrNoRows) {
		// E1: no membership (SCIM DELETE, removed by an admin) is a refusal,
		// not a server error.
		return "", "", nil, ErrSSOAccountInactive
	}
	if err != nil {
		return "", "", nil, fmt.Errorf("fetch org membership: %w", err)
	}

	return userID, orgID, []string{roleName}, nil
}

// resolveInstanceOrg returns the organisation an SSO user joins when the caller
// does not name one: the oldest, which is the one first-run setup created.
//
// One customer per server, one organisation, one shared ISMS — setup refuses to
// run a second time (setup.IsSetupComplete counts organisations), so the oldest
// row IS the customer's. Additional organisations only exist in demo mode
// (VAKT_DEMO=true), which is not a customer deployment.
//
// A missing organisation is refused, not created: founding the instance is
// first-run setup's job, and letting an IdP login do it is exactly the defect
// this function exists to close.
func (s *Service) resolveInstanceOrg(ctx context.Context) (string, error) {
	var orgID string
	err := s.db.QueryRow(ctx, `
		SELECT id::text FROM organizations
		ORDER BY created_at ASC, id ASC
		LIMIT 1`).Scan(&orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNoOrganization
	}
	if err != nil {
		return "", fmt.Errorf("resolve instance organisation: %w", err)
	}
	return orgID, nil
}

// createOIDCUser inserts a new user and joins them to orgID as Viewer.
//
// R1-W2FIX-SSO-01: this used to INSERT a fresh organisation per user, so every SSO
// colleague after the first landed in their own empty management system instead
// of the customer's. Vakt is one customer per server with one shared ISMS; an
// IdP login joins that organisation, it does not found another one.
func (s *Service) createOIDCUser(ctx context.Context, orgID, oidcSubject, provider, email, displayName, avatarURL string) (string, error) {
	if orgID == "" {
		return "", ErrNoOrganization
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback(ctx)
		}
	}()

	// users.email is unique but case-sensitive. The lookups before JIT compare
	// exactly, so "kim@x" from the IdP misses a deactivated "Kim@x" — and JIT
	// would hand out an active twin next to it, bypassing the deactivation
	// (same class as the F6 security review). Any spelling of the address
	// already taken is refused; normalising stored e-mails stays R1-KW-210.
	var taken bool
	// orgid-lint: global — users.email is unique per instance; the check must see every account.
	if err = tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM users WHERE lower(email) = lower($1))`, email,
	).Scan(&taken); err != nil {
		return "", fmt.Errorf("check existing account: %w", err)
	}
	if taken {
		err = errJITEmailTaken
		return "", err
	}

	var userID string
	// role is set to the least-privilege 'viewer' explicitly (V24-a): SSO users get
	// the Viewer org_members role below, and users.role must match — the default is
	// 'viewer' since migration 249, but relying on the default is the exact D24-1
	// trap, so every insert states the role.
	err = tx.QueryRow(ctx, `
		INSERT INTO users (email, display_name, avatar_url, oidc_subject, oidc_provider, is_active, role)
		VALUES ($1, $2, NULLIF($3,''), $4, $5, TRUE, 'viewer')
		RETURNING id::text`,
		email, displayName, avatarURL, oidcSubject, provider,
	).Scan(&userID)
	if err != nil {
		return "", fmt.Errorf("insert OIDC user: %w", err)
	}

	// Assign Viewer role by default for SSO users.
	var roleID string
	err = tx.QueryRow(ctx, `SELECT id::text FROM roles WHERE name = 'Viewer'`).Scan(&roleID)
	if err != nil {
		return "", fmt.Errorf("lookup viewer role: %w", err)
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO org_members (org_id, user_id, role_id)
		VALUES ($1::uuid, $2::uuid, $3::uuid)`,
		orgID, userID, roleID,
	)
	if err != nil {
		return "", fmt.Errorf("insert org member: %w", err)
	}

	if err = tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit transaction: %w", err)
	}

	return userID, nil
}

// errJITEmailTaken refuses a JIT account because the e-mail is already taken in
// some spelling. It is also what a concurrent login of the same person sees
// once the other one committed — so the provisioning retries once and then
// finds the account by subject (G-6d).
//
// Deliberately NOT an ErrSSOAccountInactive: on the direct-SAML path an
// account outside the organisation must keep ending as the generic
// saml_provision_failed (C-7, it must not reveal another organisation). The
// Casdoor paths map it to sso_account_inactive (SSOErrorCode, SAMLCallback).
var errJITEmailTaken = errors.New("SSO: an account with this e-mail already exists")

// retryAfterRace reports whether a provisioning attempt lost a race against a
// concurrent login of the same person and is worth one more run: a unique
// violation on users.email (23505), the JIT e-mail check, or — defensively,
// the lock order in usermgmt should rule it out — a deadlock (40P01), which
// would otherwise end as a 500 (code review F6).
func retryAfterRace(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
		return true
	}
	return apperr.IsConflict(err) || errors.Is(err, errJITEmailTaken)
}

// lostInvitationRace reports a "not provisioned" refusal with JIT off. With an
// invitation, a concurrent login of the same person may have accepted it a
// moment ago: this login waited on the invitation lock, then found nothing
// open. One more run finds the new account by subject instead of refusing
// (code review F6). Without an invitation the second run refuses the same way.
func lostInvitationRace(err error) bool {
	return errors.Is(err, ErrOIDCUserNotProvisioned) || errors.Is(err, ErrSAMLUserNotProvisioned)
}
