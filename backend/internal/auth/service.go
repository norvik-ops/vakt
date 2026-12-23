// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"aidanwoods.dev/go-paseto"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/matharnica/vakt/internal/config"
	"github.com/matharnica/vakt/internal/license"
	"github.com/matharnica/vakt/internal/shared/logsafe"
	"github.com/matharnica/vakt/internal/shared/password"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog/log"
	"golang.org/x/crypto/bcrypt"
)

// ErrWeakPassword is returned when a supplied password does not satisfy the
// platform complexity requirements. Aliased to the canonical sentinel in
// internal/shared/password so `errors.Is(err, ErrWeakPassword)` in this package
// keeps matching after the policy check moved to the shared package (R1-W7C-N2).
var ErrWeakPassword = password.ErrWeakPassword

// validatePasswordStrength checks that password meets the Vakt minimum
// complexity policy. It delegates to the canonical, shared policy so all
// entry-points (auth, setup, admin, usermgmt) enforce identical rules.
func validatePasswordStrength(pw string) error {
	return password.ValidateStrength(pw)
}

// Service handles authentication business logic: registration, login, and token refresh.
type Service struct {
	db       *pgxpool.Pool
	redis    *redis.Client
	key      paseto.V4SymmetricKey
	denyFall *denyListFallback // PostgreSQL fallback when Redis is unavailable
	// failOpenOnRedisOutage controls how lockout checks behave when Redis is
	// unreachable. Default false (= fail closed): if we cannot read the
	// counter we treat the request as locked and return a 503-shaped error
	// to the handler, denying the login attempt. This closes the brute-force
	// window that the audit flagged. Operators who would rather accept the
	// risk to stay available during a Redis outage can flip the flag by
	// setting VAKT_AUTH_FAIL_OPEN_ON_REDIS_OUTAGE=true and calling
	// svc.WithFailOpenOnRedisOutage(true).
	failOpenOnRedisOutage bool
	// ipLockoutMax is the secondary pure-IP lockout threshold (across any email).
	// Configurable via WithIPLockoutMax; defaults to ipLockoutSecondaryFailMax.
	ipLockoutMax int
	// dummyBcryptHash is a precomputed bcrypt hash (cost 12) of a random value.
	// Login() compares against it when the e-mail is unknown so the bcrypt work
	// is constant-time regardless of whether the user exists — closing the
	// timing side-channel that allowed user enumeration (S87-3, F-05, CWE-208).
	dummyBcryptHash []byte
	// resetMailer delivers the password-reset mail. It defaults to
	// sendPasswordResetEmail; tests swap it for a recorder so the async
	// delivery path can be verified without an SMTP server.
	resetMailer resetMailerFunc
	// resetLookups and resetSends bound the background password-reset work,
	// split by phase so pool capacity reveals nothing about accounts (see
	// StartPasswordReset). resetTimeout bounds one request end to end.
	resetLookups chan struct{}
	resetSends   chan struct{}
	resetTimeout time.Duration
	// resetLookupOverride replaces resetLookup when set. Test seam only, used
	// to prove that a panicking lookup still releases its pool slot.
	resetLookupOverride func(ctx context.Context, email string) (userID string, send bool, err error)
	// invitationClaimer accepts an open invitation for an SSO login without an
	// account (F6, sso.go). nil = SSO behaves as if there were no invitation.
	invitationClaimer InvitationClaimer
	// oidcConfigSource loads the OIDC configuration of the user interface
	// (org_oidc_configs, Teil B). nil = CASDOOR_* is the only source.
	oidcConfigSource OIDCConfigSource
	// oidcMethodsSource answers GET /auth/sso/methods (WithOIDCMethodsSource);
	// nil = ask oidcConfigSource.
	oidcMethodsSource OIDCConfigSource
	// totpKey opens totp_secrets.secret for the re-authentication of a
	// sensitive admin change (VerifyReauth, B-10). The same HKDF sub-key
	// ("vakt-totp-v1") RegisterTOTP encrypts with. nil = TOTP cannot confirm.
	totpKey []byte
}

// WithTOTPKey wires the key that opens stored TOTP secrets for VerifyReauth.
// Call once at startup with the key RegisterTOTP gets.
func (s *Service) WithTOTPKey(key []byte) *Service {
	s.totpKey = key
	return s
}

// WithFailOpenOnRedisOutage flips the lockout-check behaviour to "fail
// open" — i.e., let requests through when Redis is unreachable. Use only
// when the deployment explicitly accepts the brute-force-during-outage
// trade-off in favour of availability. See ADR-0044.
func (s *Service) WithFailOpenOnRedisOutage(b bool) *Service {
	s.failOpenOnRedisOutage = b
	return s
}

// WithIPLockoutMax sets the secondary pure-IP lockout threshold (across any email).
// Default is 50. Lower values block aggressive spraying faster; higher values
// are safer on shared NAT (corporate VPN, school networks) where many users
// share one IP.
func (s *Service) WithIPLockoutMax(n int) *Service {
	s.ipLockoutMax = n
	return s
}

// ErrLockoutCheckUnavailable is returned by the lockout helpers when Redis
// is unreachable AND the service is configured to fail closed. The login
// handler maps this to HTTP 503 to surface the dependency outage to the
// caller instead of letting them brute-force during it.
var ErrLockoutCheckUnavailable = errors.New("auth: lockout check unavailable (redis outage, fail-closed)")

// RegisterInput holds validated data for the registration endpoint.
type RegisterInput struct {
	Email    string `json:"email"         validate:"required,email"`
	Password string `json:"password"      validate:"required,min=10,max=72"`
	Name     string `json:"display_name"`
}

// AuthResponse is returned on successful authentication.
//
// Das Frontend (Login.tsx → useAuthStore.setAuth) erwartet das User-Objekt,
// um es im Zustand abzulegen und Rolle/Anzeigenamen darzustellen — fehlt es,
// crasht das Login mit "can't access property id".
type AuthResponse struct {
	AccessToken  string   `json:"access_token"`
	RefreshToken string   `json:"refresh_token"`
	ExpiresIn    int      `json:"expires_in"` // seconds
	User         AuthUser `json:"user"`
	// SessionID ist die UUID der refresh_sessions-Row. Frontend speichert sie,
	// damit die SessionsPage die "diese hier"-Session markieren kann.
	SessionID string `json:"session_id,omitempty"`
	// CSRFToken spiegelt den csrf_token-Cookie-Wert im Response-Body.
	// Grund: Reverse Proxies/CDNs vor der Instanz können Set-Cookie-Header
	// umschreiben (z.B. HttpOnly nachträglich setzen), wodurch das Frontend
	// den Cookie nicht mehr per document.cookie lesen kann, obwohl der Browser
	// ihn weiterhin korrekt mitsendet. Der Body-Wert ist von sowas unberührt
	// und dient dem Frontend als zuverlässiger Fallback (client.ts).
	CSRFToken string `json:"csrf_token,omitempty"`
	// MFARequired signals the two-stage login (S124-1): the password was correct
	// but the user has TOTP enabled, so no access/refresh token is issued yet.
	// The client must POST MFAToken + a TOTP/backup code to /auth/2fa/login-verify.
	MFARequired bool `json:"mfa_required,omitempty"`
	// MFAToken is the short-lived mfa_pending token (only set when MFARequired).
	MFAToken string `json:"mfa_token,omitempty"`
}

// AuthUser ist die minimal nötige User-Repräsentation für Frontend-State.
type AuthUser struct {
	ID          string   `json:"id"`
	Email       string   `json:"email"`
	DisplayName string   `json:"display_name"`
	Roles       []string `json:"roles"`
}

// refreshPayload is stored in Redis as JSON under key refresh:<sha256>.
type refreshPayload struct {
	UserID string   `json:"user_id"`
	OrgID  string   `json:"org_id"`
	Roles  []string `json:"roles"`
	// MFA carries the proven-second-factor bit across refreshes so a session that
	// completed MFA login keeps mfa=true after the 1h access token rotates (S124-1).
	MFA bool `json:"mfa"`
	// AuthTimeMS is the session start (Claims.AuthTime) in Unix milliseconds,
	// carried across refreshes. Missing in payloads written before it existed.
	AuthTimeMS int64 `json:"auth_time_ms,omitempty"`
}

// NewService constructs an auth Service.
func NewService(db *pgxpool.Pool, redisClient *redis.Client, key paseto.V4SymmetricKey) *Service {
	return &Service{
		db:              db,
		redis:           redisClient,
		key:             key,
		denyFall:        &denyListFallback{db: db},
		dummyBcryptHash: newDummyBcryptHash(),
		ipLockoutMax:    ipLockoutSecondaryFailMax,
		resetMailer:     sendPasswordResetEmail,
		resetLookups:    make(chan struct{}, resetMaxLookups),
		resetSends:      make(chan struct{}, resetMaxSends),
		resetTimeout:    resetDeliveryTimeout,
	}
}

// defaultDummyBcryptCost is the production cost factor of the dummy hash. It
// MUST equal the cost used for real password hashes (12, OWASP 2025) — the
// whole point of the dummy compare is that it is indistinguishable in duration
// from a real one, and cost is what determines that duration.
const defaultDummyBcryptCost = 12

// dummyBcryptCost is the cost factor actually used by newDummyBcryptHash.
// var (not const) for the same reason as recoveryCodeBcryptCost/
// backupCodeBcryptCost: a cost-12 bcrypt op costs ~2.4s under -race, and this
// package builds one on every NewService call. Tests lower it to
// bcrypt.MinCost via TestMain; the tests that actually assert the timing
// defense restore defaultDummyBcryptCost for themselves (see
// login_timing_test.go). Production never changes it.
var dummyBcryptCost = defaultDummyBcryptCost

// newDummyBcryptHash precomputes a bcrypt hash of a cryptographically random
// value at dummyBcryptCost (production: 12). It is compared against during
// failed logins for unknown e-mails so the bcrypt cost is paid on every
// attempt, eliminating the timing oracle.
func newDummyBcryptHash() []byte {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		// crypto/rand failure is fatal-grade, but Login must still leave constant
		// work; fall back to a fixed value so CompareHashAndPassword still runs.
		secret = []byte("vakt-dummy-timing-defense-fallback")
	}
	h, err := bcrypt.GenerateFromPassword(secret, dummyBcryptCost)
	if err != nil {
		// Should never happen; return a static valid-cost-12 hash so the compare
		// path stays non-nil. ("invalid" placeholder is never the right password.)
		return []byte("$2a$12$abcdefghijklmnopqrstuuJ9z7yXqj8c.0xZ3o9kF1m2n3o4p5q6r")
	}
	return h
}

// ErrRegistrationDisabled is returned when a registration attempt is made
// after the initial setup org has already been created.
var ErrRegistrationDisabled = errors.New("registration is disabled — this instance is already set up")

// Register creates a new user account and personal organisation, then issues tokens.
// deviceHint is the caller's User-Agent header (truncated to 120 chars) used for
// per-device session tracking; pass "" when not available.
//
// Registration is only allowed when no organisation exists yet (bootstrap).
// Once the first org is created, this endpoint returns ErrRegistrationDisabled
// so that publicly reachable instances cannot be used to create arbitrary tenants.
func (s *Service) Register(ctx context.Context, input RegisterInput, deviceHint string) (*AuthResponse, error) {
	// Guard: allow only the very first registration (bootstrap).
	// Demo orgs created via RunEphemeral() bypass this path entirely.
	var orgCount int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM organizations`).Scan(&orgCount); err != nil {
		return nil, fmt.Errorf("registration check: %w", err)
	}
	if orgCount > 0 {
		return nil, ErrRegistrationDisabled
	}

	// Enforce password complexity before doing any DB work.
	if err := validatePasswordStrength(input.Password); err != nil {
		return nil, err
	}

	// Use cost 12 per OWASP 2025 bcrypt recommendation (DefaultCost is 10).
	hash, err := bcrypt.GenerateFromPassword([]byte(input.Password), 12)
	if err != nil {
		return nil, fmt.Errorf("hash password: %w", err)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback(ctx)
		}
	}()

	// Insert user. role='admin' explicitly: self-registration founds a brand-new org
	// and makes this user its Admin (Admin org_members role below). The users.role
	// default is 'viewer' since migration 249, so relying on it would leave the org
	// founder unable to reach the admin surface (usermgmt.requireAdmin reads
	// users.role) — the D24-1 split-brain.
	var userID string
	err = tx.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, display_name, role)
		VALUES ($1, $2, $3, 'admin')
		RETURNING id::text`,
		input.Email, string(hash), input.Name,
	).Scan(&userID)
	if err != nil {
		return nil, fmt.Errorf("insert user: %w", err)
	}

	// Derive org slug from display name; fall back to email local part.
	orgName := input.Name
	if orgName == "" {
		orgName = strings.SplitN(input.Email, "@", 2)[0]
	}
	orgSlug := slugify(orgName)
	if orgSlug == "" {
		// slugify returned empty (e.g. name contained only non-ASCII chars).
		// Use a random 8-byte hex string to guarantee a unique, URL-safe slug.
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		orgSlug = hex.EncodeToString(b)
	}

	// Insert organisation.
	var orgID string
	err = tx.QueryRow(ctx, `
		INSERT INTO organizations (name, slug)
		VALUES ($1, $2)
		RETURNING id::text`,
		orgName, orgSlug,
	).Scan(&orgID)
	if err != nil {
		return nil, fmt.Errorf("insert organization: %w", err)
	}

	// Lookup Admin role id.
	var roleID string
	err = tx.QueryRow(ctx, `SELECT id::text FROM roles WHERE name = 'Admin'`).Scan(&roleID)
	if err != nil {
		return nil, fmt.Errorf("lookup admin role: %w", err)
	}

	// Link user to org as Admin.
	_, err = tx.Exec(ctx, `
		INSERT INTO org_members (org_id, user_id, role_id)
		VALUES ($1::uuid, $2::uuid, $3::uuid)`,
		orgID, userID, roleID,
	)
	if err != nil {
		return nil, fmt.Errorf("insert org member: %w", err)
	}

	if err = tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit transaction: %w", err)
	}

	roles := []string{"Admin"}
	resp, tokErr := s.issueTokenPair(ctx, userID, orgID, roles, deviceHint, false, time.Now())
	if tokErr == nil {
		// S22-3: Register-Flow = erfolgreicher Erst-Login.
		s.recordLogin(ctx, orgID, userID, input.Email, deviceHint, "register", "ok")
	}
	return resp, tokErr
}

// Login validates credentials and returns tokens on success.
// deviceHint is the caller's User-Agent header (truncated to 120 chars).
//
// Sprint 20 / S20-6: pro Versuch (Erfolg oder Fehlschlag) ein Eintrag in
// login_history. Best-Effort, Fehler blockieren den Login nie.
func (s *Service) Login(ctx context.Context, email, password, deviceHint string) (*AuthResponse, error) {
	var userID, passwordHash, displayName string
	err := s.db.QueryRow(ctx, `
		SELECT id::text, password_hash, COALESCE(display_name, email)
		FROM users
		WHERE email = $1 AND is_active = TRUE`,
		email,
	).Scan(&userID, &passwordHash, &displayName)

	// S87-3 (F-05, CWE-208): always run bcrypt.CompareHashAndPassword, even for
	// unknown e-mails, so the response latency does not reveal whether the user
	// exists. On a DB miss we compare against a precomputed dummy hash. The error
	// text + code are identical in both failure branches (no enumeration signal).
	if err != nil {
		hashToCheck := s.dummyBcryptHash
		if len(hashToCheck) == 0 {
			hashToCheck = newDummyBcryptHash()
		}
		_ = bcrypt.CompareHashAndPassword(hashToCheck, []byte(password))
		// Failed-attempt-Record: kein user_id, nur email + IP-Spur.
		s.recordLogin(ctx, "", "", email, deviceHint, "password", "bad_password")
		// Return a generic error to avoid user-enumeration.
		return nil, fmt.Errorf("invalid credentials")
	}

	if err := bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(password)); err != nil {
		s.recordLogin(ctx, "", userID, email, deviceHint, "password", "bad_password")
		return nil, fmt.Errorf("invalid credentials")
	}

	// S13-6 Cost-Upgrade-on-Login: ueberprueft den Cost-Faktor des gespeicherten
	// Hashes. Wenn er unter dem aktuellen Pflicht-Cost (12) liegt, re-hashen wir
	// das gerade verifizierte Klartext-Passwort und schreiben den neuen Hash
	// zurueck. So bekommen Legacy-User (z.B. aus Tests mit MinCost) ohne
	// Passwort-Reset einen aktuellen Hash. Fehler beim Re-Hash brechen den
	// Login NICHT ab — nur Warn-Log, der Cost-Upgrade-Versuch ist Best-Effort.
	if cost, costErr := bcrypt.Cost([]byte(passwordHash)); costErr == nil && cost < 12 {
		if newHash, rehashErr := bcrypt.GenerateFromPassword([]byte(password), 12); rehashErr == nil {
			if _, updErr := s.db.Exec(ctx,
				`UPDATE users SET password_hash = $1 WHERE id = $2::uuid`,
				string(newHash), userID,
			); updErr != nil {
				log.Warn().Err(updErr).Str("user_id", userID).
					Int("old_cost", cost).Msg("bcrypt cost-upgrade: DB update failed")
			} else {
				log.Info().Str("user_id", userID).
					Int("old_cost", cost).Int("new_cost", 12).
					Msg("bcrypt cost-upgrade applied on login")
			}
		} else {
			log.Warn().Err(rehashErr).Str("user_id", userID).
				Msg("bcrypt cost-upgrade: GenerateFromPassword failed")
		}
	}

	// Fetch the user's role in their primary (first-joined) org.
	var orgID, roleName string
	err = s.db.QueryRow(ctx, `
		SELECT om.org_id::text, r.name
		FROM org_members om
		JOIN roles r ON r.id = om.role_id
		WHERE om.user_id = $1::uuid
		ORDER BY om.joined_at ASC
		LIMIT 1`,
		userID,
	).Scan(&orgID, &roleName)
	if err != nil {
		return nil, fmt.Errorf("fetch org membership: %w", err)
	}

	// Update last_login_at.
	//
	// S90-8 (#8): this and the success-path recordLogin below run synchronously
	// and on purpose. Login is rate-limited (10/min per IP) and not a latency-hot
	// path, so the two tiny best-effort writes add no meaningful tail latency.
	// Keeping them synchronous avoids a context.WithoutCancel detach that could
	// race with pool teardown in tests and would obscure write failures — the
	// marginal speedup is not worth that complexity.
	if _, updateErr := s.db.Exec(ctx,
		`UPDATE users SET last_login_at = NOW() WHERE id = $1::uuid`, userID,
	); updateErr != nil {
		log.Warn().Err(updateErr).Str("user_id", userID).Msg("failed to update last_login_at")
	}

	// S124-1 (SA14-01): if the user has TOTP enabled, the correct password is only
	// the FIRST factor. Do NOT issue a session yet — return a short-lived pending
	// token; the client must complete /auth/2fa/login-verify with a TOTP/backup
	// code to obtain a real (mfa=true) token pair. This is what makes a stolen
	// password insufficient even when the account has MFA.
	if enabled, mfaErr := s.userHasMFAEnabled(ctx, userID); mfaErr == nil && enabled {
		pending, ptErr := IssueMFAPendingToken(s.key, userID, orgID)
		if ptErr != nil {
			return nil, fmt.Errorf("issue mfa pending token: %w", ptErr)
		}
		s.recordLogin(ctx, orgID, userID, email, deviceHint, "password", "mfa_pending")
		// R1-14cA-13: no user object before the second factor. This response used
		// to carry id, email, display name and role — so whoever held the password
		// alone learned the account's name and its role in the organisation, which
		// is exactly what the second factor is there to keep out of reach. The
		// mfa_pending token carries the subject internally; the client needs
		// nothing else until /auth/2fa/login-verify hands back a real session.
		return &AuthResponse{
			MFARequired: true,
			MFAToken:    pending,
		}, nil
	}

	resp, err := s.issueTokenPair(ctx, userID, orgID, []string{roleName}, deviceHint, false, time.Now())
	if err != nil {
		return nil, err
	}
	resp.User = AuthUser{
		ID:          userID,
		Email:       email,
		DisplayName: displayName,
		Roles:       []string{roleName},
	}
	// Sprint 20 S20-6: Erfolgreichen Login persistieren.
	s.recordLogin(ctx, orgID, userID, email, deviceHint, "password", "ok")
	return resp, nil
}

// userHasMFAEnabled reports whether the user has a confirmed TOTP secret.
func (s *Service) userHasMFAEnabled(ctx context.Context, userID string) (bool, error) {
	var enabled bool
	err := s.db.QueryRow(ctx,
		`SELECT enabled FROM totp_secrets WHERE user_id = $1::uuid`, userID,
	).Scan(&enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return enabled, nil
}

// CompleteMFALogin finishes the two-stage login (S124-1): it validates the
// mfa_pending token and issues a full, mfa=true token pair for that user. The
// caller (TotpHandler.LoginVerify) is responsible for validating the TOTP/backup
// code BEFORE calling this. deviceHint carries into the new session.
func (s *Service) CompleteMFALogin(ctx context.Context, userID, orgID, deviceHint string) (*AuthResponse, error) {
	var roleName string
	err := s.db.QueryRow(ctx, `
		SELECT r.name FROM org_members om
		JOIN roles r ON r.id = om.role_id
		WHERE om.user_id = $1::uuid AND om.org_id = $2::uuid
		ORDER BY om.joined_at ASC LIMIT 1`,
		userID, orgID,
	).Scan(&roleName)
	if err != nil {
		return nil, fmt.Errorf("mfa login: role lookup: %w", err)
	}
	var email, displayName string
	_ = s.db.QueryRow(ctx,
		`SELECT email, COALESCE(display_name, email) FROM users WHERE id = $1::uuid`, userID,
	).Scan(&email, &displayName)

	resp, err := s.issueTokenPair(ctx, userID, orgID, []string{roleName}, deviceHint, true, time.Now())
	if err != nil {
		return nil, err
	}
	resp.User = AuthUser{ID: userID, Email: email, DisplayName: displayName, Roles: []string{roleName}}
	s.recordLogin(ctx, orgID, userID, email, deviceHint, "mfa", "ok")
	return resp, nil
}

// ParseMFAPending validates an mfa_pending token using the service key.
func (s *Service) ParseMFAPending(tokenStr string) (userID, orgID string, err error) {
	return ParseMFAPendingToken(s.key, tokenStr)
}

// recordLogin schreibt einen login_history-Eintrag. Best-Effort — Fehler
// werden nicht propagiert, weil sie den Login-Pfad nicht blockieren dürfen.
// Sprint 20 S20-6.
func (s *Service) recordLogin(ctx context.Context, orgID, userID, email, userAgent, source, result string) {
	_, _ = s.db.Exec(ctx, `
		INSERT INTO login_history (org_id, user_id, email, user_agent, source, result)
		VALUES (NULLIF($1, '')::uuid, NULLIF($2, '')::uuid, NULLIF($3, ''),
		        NULLIF($4, ''), $5, $6)`,
		orgID, userID, email, userAgent, source, result,
	)
}

// Refresh validates the given refresh token, rotates it, and returns a new token pair.
// Roles are loaded fresh from the DB on every refresh so that demotions and removals
// take effect at the next token rotation (AUTH-007).
func (s *Service) Refresh(ctx context.Context, refreshToken string) (*AuthResponse, error) {
	redisKey := refreshRedisKey(refreshToken)

	val, err := s.redis.Get(ctx, redisKey).Result()
	if err != nil {
		return nil, fmt.Errorf("invalid or expired refresh token")
	}

	var payload refreshPayload
	if err := json.Unmarshal([]byte(val), &payload); err != nil {
		return nil, fmt.Errorf("corrupt refresh token payload: %w", err)
	}

	// Verify the user is still active and belongs to the org; load role fresh from DB.
	var isActive bool
	var roleName string
	err = s.db.QueryRow(ctx, `
		SELECT u.is_active, r.name
		FROM users u
		JOIN org_members om ON om.user_id = u.id
		JOIN roles r ON r.id = om.role_id
		WHERE u.id = $1::uuid AND om.org_id = $2::uuid`,
		payload.UserID, payload.OrgID,
	).Scan(&isActive, &roleName)
	if err != nil {
		// User removed from org or deleted — invalidate token.
		return nil, fmt.Errorf("invalid or expired refresh token")
	}
	if !isActive {
		return nil, fmt.Errorf("invalid or expired refresh token")
	}

	// Look up device hint from the session row so it carries forward to the new token.
	oldHash := sha256Hex(refreshToken)
	var deviceHint string
	// orgid-lint: global — scoped by token_hash, a globally-unique auth credential
	_ = s.db.QueryRow(ctx,
		`SELECT device_hint FROM refresh_sessions WHERE token_hash = $1`, oldHash,
	).Scan(&deviceHint)

	// Rotate: delete old token before issuing new one.
	if err := s.redis.Del(ctx, redisKey).Err(); err != nil {
		log.Warn().Err(err).Msg("failed to delete old refresh token")
	}
	// Remove old session row; the new one will be inserted by issueTokenPair.
	// orgid-lint: global — scoped by token_hash, a globally-unique auth credential
	_, _ = s.db.Exec(ctx, `DELETE FROM refresh_sessions WHERE token_hash = $1`, oldHash)

	// The session start stays where the sign-in put it: a refresh is not a sign-in.
	var authTime time.Time
	if payload.AuthTimeMS > 0 {
		authTime = time.UnixMilli(payload.AuthTimeMS)
	}
	return s.issueTokenPair(ctx, payload.UserID, payload.OrgID, []string{roleName}, deviceHint, payload.MFA, authTime)
}

// pwVersionKey returns the Redis key used to track a user's password version.
func pwVersionKey(userID string) string {
	return "user_pw_version:" + userID
}

// currentPwVersion returns the current password version for a user from Redis.
// If the key does not yet exist (user predates the feature), 0 is returned.
// If Redis is not wired (integration tests that pass nil for the client),
// also fall back to 0 — the password-version invalidation is best-effort
// anyway, not a correctness guarantee.
// currentPwVersion liefert die pw_version, die beim Anmelden in den Token gestempelt
// wird. Sie MUSS dieselbe Quelle lesen wie checkPwVersion in der Middleware, sonst
// stempelt die Anmeldung einen Wert, den die Zugangspruefung anschliessend ablehnt.
//
// Die frueher Fassung las ausschliesslich Redis und nahm bei JEDEM Fehlschlag 0 an.
// Das ausgelieferte Redis laeuft mit `allkeys-lru`, Verdraengung ist also eingeplant:
// Nach dem Verlust des Schluessels stempelte die Anmeldung 0, die Middleware las die
// echte Version aus PostgreSQL und verlangte Gleichheit — der Betroffene kam herein
// und bekam danach auf JEDE Anfrage dauerhaft 401. Zwei Quellen fuer dieselbe Frage
// laufen immer irgendwann auseinander; hier war es nur eine Frage der Zeit.
func (s *Service) currentPwVersion(ctx context.Context, userID string) int64 {
	if s.redis != nil {
		val, err := s.redis.Get(ctx, pwVersionKey(userID)).Int64()
		if err == nil {
			return val
		}
	}
	// Redis fehlt, ist ausgefallen oder der Schluessel wurde verdraengt: PostgreSQL
	// ist die Quelle der Wahrheit — dieselbe, aus der checkPwVersion liest.
	if v, ok := pwVersionFromDB(ctx, s.db, userID); ok {
		return v
	}
	// Auch PG nicht verfuegbar: die alte Regel "abwesend heisst 0" gilt weiter, und
	// checkPwVersion faellt im selben Fall auf dieselbe Regel zurueck. Damit bleiben
	// beide Seiten auch im Ausfall einig.
	return 0
}

// sha256Hex returns the hex-encoded SHA-256 hash of s.
func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// issueTokenPair generates an access + refresh token pair, stores the refresh
// token in Redis, and records the session in refresh_sessions for per-device
// revocation. deviceHint should be the User-Agent header truncated to 120 chars.
//
// authTime is the session start (Claims.AuthTime) and every caller states it:
// a real sign-in (password, password+TOTP, SSO, registration) passes
// time.Now(); anything that continues an existing session — Refresh, the
// recovery-code exchange — passes that session's start, zero if unknown.
// A hidden "now" here would let any in-session token exchange reset the start
// and make a TOTP enrolled in the same session look older than the sign-in.
func (s *Service) issueTokenPair(ctx context.Context, userID, orgID string, roles []string, deviceHint string, mfa bool, authTime time.Time) (*AuthResponse, error) {
	pwVersion := s.currentPwVersion(ctx, userID)
	claims := Claims{UserID: userID, OrgID: orgID, Roles: roles, PwVersion: pwVersion, MFA: mfa, AuthTime: authTime}

	accessToken, err := IssueAccessToken(s.key, claims)
	if err != nil {
		return nil, fmt.Errorf("issue access token: %w", err)
	}

	refreshToken, err := IssueRefreshToken()
	if err != nil {
		return nil, fmt.Errorf("issue refresh token: %w", err)
	}

	payload := refreshPayload{UserID: userID, OrgID: orgID, Roles: roles, MFA: mfa}
	if !authTime.IsZero() {
		payload.AuthTimeMS = authTime.UnixMilli()
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal refresh payload: %w", err)
	}

	if s.redis != nil {
		redisKey := refreshRedisKey(refreshToken)
		if err := s.redis.Set(ctx, redisKey, payloadJSON, RefreshTokenTTL).Err(); err != nil {
			return nil, fmt.Errorf("store refresh token: %w", err)
		}
	}

	// Persist session row for per-device listing and revocation.
	tokenHash := sha256Hex(refreshToken)
	expiresAt := time.Now().Add(RefreshTokenTTL)
	if len(deviceHint) > 120 {
		deviceHint = deviceHint[:120]
	}
	var sessionID string
	dbErr := s.db.QueryRow(ctx, `
		INSERT INTO refresh_sessions (user_id, org_id, token_hash, device_hint, expires_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5)
		ON CONFLICT (token_hash) DO UPDATE SET last_used = NOW()
		RETURNING id::text`,
		userID, orgID, tokenHash, deviceHint, expiresAt,
	).Scan(&sessionID)
	if dbErr != nil {
		// Non-fatal: Redis is the source of truth for token validity.
		log.Warn().Err(dbErr).Str("user_id", userID).Msg("issueTokenPair: failed to persist refresh session")
	}

	return &AuthResponse{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		ExpiresIn:    int(AccessTokenTTL / time.Second),
		SessionID:    sessionID,
	}, nil
}

const (
	// S121-F4 (F1-Auth): a pure per-email lockout (loginFailMax = 5, keyed only on
	// the address) used to live here. Because it ignored the source IP, ANY caller
	// could lock ANY account out of the product with five wrong passwords — a
	// trivial targeted denial of service, and never part of the documented design.
	// It has been removed; the two lockouts below are the whole scheme
	// (S107 / ADR-0044) and neither lets an attacker lock out a third party.

	// ipEmailLockoutFailMax is the number of failed login attempts for a specific
	// (IP, email) pair that trigger a per-pair lockout. Primary protection: stops
	// a single attacker from brute-forcing one account without affecting other
	// users behind the same NAT.
	ipEmailLockoutFailMax = 10
	// ipLockoutSecondaryFailMax is the secondary pure-IP lockout threshold
	// (across any email). Blocks broad credential-spraying attacks. Configurable
	// via WithIPLockoutMax / VAKT_RATELIMIT_IP_MAX; default 50.
	ipLockoutSecondaryFailMax = 50
	// ipLockoutTTL is the lockout duration for both IP-level lockouts.
	ipLockoutTTL = 15 * time.Minute
)

// loginIPFailKey returns the Redis key for counting per-IP login failures.
func loginIPFailKey(ip string) string {
	return "login_fail_ip:" + ip
}

// loginIPEmailFailKey returns the Redis key for counting per-(IP, email) failures.
// Using email directly is acceptable here — same exposure level as loginFailKey.
func loginIPEmailFailKey(ip, email string) string {
	return "login_fail_ip_email:" + ip + ":" + email
}

// checkIPEmailLocked returns true if the (IP, email) pair has exceeded the
// per-pair failure threshold. This is the primary NAT-safe lockout: only the
// specific account being targeted gets blocked, not the entire IP.
func (s *Service) checkIPEmailLocked(ctx context.Context, ip, email string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	val, err := s.redis.Get(ctx, loginIPEmailFailKey(ip, email)).Int64()
	if err == redis.Nil {
		return false, nil
	}
	if err != nil {
		log.Warn().Err(err).Str("ip", ip).Bool("fail_open", s.failOpenOnRedisOutage).Msg("ip+email lockout check: Redis unavailable")
		if s.failOpenOnRedisOutage {
			return false, nil
		}
		return true, ErrLockoutCheckUnavailable
	}
	return val >= ipEmailLockoutFailMax, nil
}

// recordIPEmailLoginFailure increments the per-(IP, email) failure counter.
func (s *Service) recordIPEmailLoginFailure(ctx context.Context, ip, email string) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	key := loginIPEmailFailKey(ip, email)
	pipe := s.redis.Pipeline()
	incrCmd := pipe.Incr(ctx, key)
	pipe.ExpireNX(ctx, key, ipLockoutTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		log.Warn().Err(err).Str("ip", ip).Msg("login: failed to record IP+email login failure")
		return
	}
	log.Debug().Str("ip", ip).Str("email_redacted", logsafe.RedactEmail(email)).Int64("count", incrCmd.Val()).Msg("login: recorded IP+email failure")
}

// clearLoginFailures deletes this user's (IP, email) failure counter after a
// successful login, so their own typos don't count against them next time.
//
// S121-F4: this used to clear the pure per-email counter, which meant the
// (IP, email) counter survived a successful login — a user who mistyped a few
// times and then signed in could still be locked out by a single further typo.
// The per-IP counter is deliberately left alone (see the call site).
func (s *Service) clearLoginFailures(ctx context.Context, ip, email string) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := s.redis.Del(ctx, loginIPEmailFailKey(ip, email)).Err(); err != nil && err != redis.Nil {
		log.Warn().Err(err).Str("ip", ip).Str("email_redacted", logsafe.RedactEmail(email)).Msg("login: failed to clear login failures")
	}
}

// checkIPLocked returns true if the originating IP has exceeded the per-IP
// failure threshold, regardless of which email address was targeted.
func (s *Service) checkIPLocked(ctx context.Context, ip string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	val, err := s.redis.Get(ctx, loginIPFailKey(ip)).Int64()
	if err == redis.Nil {
		return false, nil
	}
	if err != nil {
		log.Warn().Err(err).Str("ip", ip).Bool("fail_open", s.failOpenOnRedisOutage).Msg("ip lockout check: Redis unavailable")
		if s.failOpenOnRedisOutage {
			return false, nil
		}
		return true, ErrLockoutCheckUnavailable
	}
	return val >= int64(s.ipLockoutMax), nil
}

// recordIPLoginFailure increments the per-IP failure counter.
func (s *Service) recordIPLoginFailure(ctx context.Context, ip string) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	key := loginIPFailKey(ip)
	// ExpireNX: set TTL only on the first increment so the lockout window is
	// anchored to the first failure, not extended by each subsequent attempt.
	pipe := s.redis.Pipeline()
	incrCmd := pipe.Incr(ctx, key)
	pipe.ExpireNX(ctx, key, ipLockoutTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		log.Warn().Err(err).Str("ip", ip).Msg("login: failed to record IP login failure")
		return
	}
	log.Debug().Str("ip", ip).Int64("count", incrCmd.Val()).Msg("login: recorded IP failure")
}

// RevokeToken blacklists an access token so AuthMiddleware rejects it for the
// remainder of its natural lifetime (AccessTokenTTL).
//
// S124-5 (SA14-02): the revocation is ALWAYS dual-written to Redis AND the
// PostgreSQL fallback table — not only to PG when the Redis write fails. The old
// behaviour left a fail-open window: if Redis accepted the write at logout but
// was then unavailable when the token was later presented, checkDenyList fell
// back to a PG table that had no record, so the revoked token was accepted for
// up to AccessTokenTTL. Dual-writing closes that window; the PG write is
// best-effort (revokeInFallback logs its own errors and no-ops without a db).
//
// R1-W7A-N3: it used to return a hard nil even though BOTH sinks can fail. The
// caller — the logout handler — answered 200 either way, so a user could be told
// "logged out" while the access token stayed valid for the rest of its hour.
// The return value now states what happened:
//
//	both sinks accepted    → nil
//	exactly one accepted   → nil, logged at ERROR
//	neither accepted       → error
//
// The middle case is deliberately a success, not a half-failure: one live sink
// is enough for checkDenyList to reject the token on the very next request, so
// the revocation IS in effect and telling the user otherwise would be false in
// the alarming direction. It is logged loudly all the same, because the S124-5
// dual-write exists to survive a LATER outage of the other sink, and a partial
// write quietly reopens exactly that window.
func (s *Service) RevokeToken(ctx context.Context, rawToken string) error {
	key := tokenDenyKey(rawToken)
	expiresAt := time.Now().Add(AccessTokenTTL)

	// Always persist to the PG fallback so a later Redis outage cannot resurrect
	// the token.
	pgErr := s.denyFall.revokeInFallback(ctx, key, expiresAt)

	redisErr := errors.New("no redis client configured")
	if s.redis != nil {
		rCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		redisErr = s.redis.Set(rCtx, key, "1", AccessTokenTTL).Err()
	}

	switch {
	case redisErr == nil && pgErr == nil:
		return nil
	case redisErr != nil && pgErr != nil:
		return fmt.Errorf("revoke token: no sink accepted the revocation (redis: %v; fallback: %w)", redisErr, pgErr)
	case redisErr != nil:
		log.Error().Err(redisErr).Msg("RevokeToken: Redis write failed — revocation holds in the PG fallback only, the dual-write window is open")
	default:
		log.Error().Err(pgErr).Msg("RevokeToken: PG fallback write failed — revocation holds in Redis only, a Redis outage would resurrect this token")
	}
	return nil
}

// RevokeAllSessions deletes all refresh sessions for the user from both the
// refresh_sessions table and the corresponding Redis keys, ensuring that a
// stolen refresh token cannot be used after the user logs out (AUTH-001), AND
// bumps the user's pw_version so the stateless Paseto access tokens are rejected
// on the very next request.
//
// S131-C1 (R-H21/D21-01): deleting refresh sessions alone left the access token
// valid until natural expiry (TTL 1h) — so a role downgrade, RemoveUser, or SCIM
// deprovision did not actually revoke access for up to an hour. The pw_version
// bump is the only mechanism that invalidates the stateless access token; it is
// checked per-request by AuthMiddleware / PasetoMiddleware (checkPwVersion) and
// was previously wired only into password reset. Bumping here fixes ALL callers
// (logout, UpdateUserRole, RemoveUser, SCIM) at the root and future-proofs any
// new offboarding path. Logout already deletes every refresh session (logout
// everywhere), so making the access-token kill immediate is consistent, not a
// regression.
func (s *Service) RevokeAllSessions(ctx context.Context, userID string) error {
	if s.db == nil {
		return fmt.Errorf("revoke sessions: db not available")
	}
	// orgid-lint: global — scoped by user_id (global users table); "logout everywhere" is
	// intentionally cross-org (see comment above)
	rows, err := s.db.Query(ctx,
		`DELETE FROM refresh_sessions WHERE user_id = $1::uuid RETURNING token_hash`,
		userID,
	)
	if err != nil {
		return fmt.Errorf("revoke sessions: %w", err)
	}
	defer rows.Close()

	var keys []string
	for rows.Next() {
		var h string
		if scanErr := rows.Scan(&h); scanErr == nil {
			keys = append(keys, "refresh:"+h)
		}
	}
	// Return the pooled connection before bumpPwVersion acquires another (avoids
	// holding one conn while checking out a second). pgx auto-closes on drained
	// Next(), so this is defensive hygiene; rows.Err() surfaces a mid-iteration
	// failure instead of silently skipping the revoke.
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("revoke sessions: %w", err)
	}

	if s.redis != nil && len(keys) > 0 {
		rCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_ = s.redis.Del(rCtx, keys...) // best-effort
	}

	if err := s.bumpPwVersion(ctx, userID); err != nil {
		// R1-W7A-N3: the pw_version bump is the ONLY mechanism that invalidates
		// the stateless Paseto access tokens already handed out. Swallowing its
		// failure made "sessions revoked" mean "the refresh rows are gone, the
		// access tokens live on" — which is the half that matters within the
		// first hour.
		return fmt.Errorf("revoke sessions: %w", err)
	}
	return nil
}

// bumpPwVersion increments the user's password-version counter in PostgreSQL
// (durable source of truth) and mirrors it into Redis (hot path). Every access
// token carrying a stale pw_version is rejected per-request by AuthMiddleware /
// PasetoMiddleware (checkPwVersion) — this is the only way to invalidate the
// stateless Paseto access tokens. Best-effort with logging, matching the password
// reset path (S87-6): PG is the durable truth, checkPwVersion falls back to the PG
// value if the Redis mirror is stale, so a Redis outage does not un-revoke a token.
func (s *Service) bumpPwVersion(ctx context.Context, userID string) error {
	return bumpPwVersionWith(ctx, s.db, s.redis, userID)
}

// bumpPwVersionWith is the pool-level form of bumpPwVersion. It exists so the
// session handler — which holds the same two connections but no Service — can
// invalidate access tokens without a wiring change (R1-21-A06).
// R1-W7A-N3 — it now REPORTS its outcome instead of only logging it. Which
// failures count, read off checkPwVersion rather than guessed:
//
//   - PG write failed, Redis increment also failed → nothing moved anywhere.
//     Every token already issued stays valid. Error.
//   - PG write succeeded, Redis MIRROR failed → the durable truth is right and
//     the hot path is wrong, and the hot path is what decides: checkPwVersion
//     reads Redis first and only consults PG when Redis is *unreachable* or the
//     key is *absent*. A reachable Redis holding the stale old number therefore
//     answers "matches" and waves the revoked token straight through. Error —
//     this is the quiet one, and it looks like success from every angle except
//     this return value.
//   - PG write failed, legacy Redis increment succeeded → enforced on the hot
//     path, not durable. Not an error; logged.
//   - rdb == nil → there is no hot path to fall out of step with (checkPwVersion
//     is only reached when a Redis client is wired), so PG alone is the whole
//     truth. Not an error.
func bumpPwVersionWith(ctx context.Context, db *pgxpool.Pool, rdb *redis.Client, userID string) error {
	if db == nil {
		return fmt.Errorf("bump pw_version: db not available")
	}
	pgCtx, pgCancel := context.WithTimeout(ctx, 2*time.Second)
	defer pgCancel()
	var newPwVersion int64
	pgErr := db.QueryRow(pgCtx,
		`UPDATE users SET pw_version = pw_version + 1 WHERE id = $1::uuid RETURNING pw_version`,
		userID,
	).Scan(&newPwVersion)
	if pgErr != nil {
		log.Error().Err(pgErr).Str("user_id", userID).Msg("bump pw_version: PostgreSQL update failed")
	}
	if rdb == nil {
		if pgErr != nil {
			return fmt.Errorf("bump pw_version: %w", pgErr)
		}
		return nil
	}
	incrCtx, incrCancel := context.WithTimeout(ctx, 2*time.Second)
	defer incrCancel()
	if newPwVersion > 0 {
		// Keep Redis in lockstep with PG so the hot path returns the same value.
		if setErr := rdb.Set(incrCtx, pwVersionKey(userID), newPwVersion, 0).Err(); setErr != nil {
			log.Error().Err(setErr).Str("user_id", userID).Msg("bump pw_version: Redis mirror failed")
			return fmt.Errorf("bump pw_version: redis mirror out of step with pg, revocation not enforced on the hot path: %w", setErr)
		}
		return nil
	}
	// PG update failed — fall back to the legacy Redis-only increment so the
	// revocation still invalidates tokens on the hot path.
	if incrErr := rdb.Incr(incrCtx, pwVersionKey(userID)).Err(); incrErr != nil {
		log.Error().Err(incrErr).Str("user_id", userID).Msg("bump pw_version: Redis increment failed")
		return fmt.Errorf("bump pw_version: neither pg nor redis accepted the bump (pg: %v; redis: %w)", pgErr, incrErr)
	}
	log.Error().Err(pgErr).Str("user_id", userID).Msg("bump pw_version: PG unavailable — bump holds in Redis only, it will not survive an eviction")
	return nil
}

// tokenDenyKey returns the Redis key used to blacklist an access token.
func tokenDenyKey(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return "revoked:" + hex.EncodeToString(sum[:])
}

// refreshRedisKey returns the Redis key for storing a refresh token,
// using a SHA-256 hash of the raw token.
func refreshRedisKey(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return "refresh:" + hex.EncodeToString(sum[:])
}

// SSOMethods reports which SSO ways the login page offers (GET
// /auth/sso/methods, story 5.1). See ResolveSSOMethods for the rules.
func (s *Service) SSOMethods(ctx context.Context, cfg *config.Config, lic *license.License) SSOMethods {
	src := s.oidcMethodsSource
	if src == nil {
		src = s.oidcConfigSource
	}
	return ResolveSSOMethods(ctx, cfg, lic, s.db, src)
}

// slugify converts a string to a URL-safe slug (lowercase, hyphens).
func slugify(s string) string {
	s = strings.ToLower(s)
	s = strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			return r
		}
		if r == ' ' || r == '_' {
			return '-'
		}
		return -1
	}, s)
	// Collapse consecutive hyphens.
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	return strings.Trim(s, "-")
}

// Re-authentication for a sensitive admin change (story sso-lauffaehig B-10).
var (
	// ErrReauthRequired: the factor the account must use was not given, or the
	// one given is wrong. Nothing may be saved.
	ErrReauthRequired = errors.New("auth: re-authentication required")
	// ErrReauthNoFactor: the account has neither a password nor confirmed TOTP
	// (a pure SSO admin). It cannot confirm a change until it sets up TOTP.
	ErrReauthNoFactor = errors.New("auth: account has no password and no TOTP — set up TOTP first")
	// ErrReauthSessionTooOld: the account (no password) has TOTP, but it was set
	// up inside the current session — or the session predates the session-start
	// claim. A TOTP enrolled with the very session that now asks to be trusted
	// proves nothing (a stolen session could enrol its own). Sign in again.
	ErrReauthSessionTooOld = errors.New("auth: TOTP was set up after this session began — sign in again")
	// ErrReauthLocked: the login lockout for this IP or (IP, e-mail) is reached.
	// Re-authentication failures count into the same counters as the login.
	ErrReauthLocked = errors.New("auth: too many failed attempts")
)

// VerifyReauth confirms that the signed-in user is present again before a
// sensitive change (OIDC configuration, B-10).
//
// Which factor counts depends on the account, not on what the caller sends:
//   - An account with a password must give the password (bcrypt, like Login).
//     A TOTP code does not replace it: TOTP can be enrolled with nothing but the
//     session (/auth/2fa/setup + /confirm), so accepting it would let a stolen
//     session enrol its own authenticator and pass this check with it.
//   - An account without a password (pure SSO) gives a TOTP code (with replay
//     protection) — but only a TOTP that was set up before sessionStart, the
//     moment this session's sign-in happened (Claims.AuthTime). Otherwise
//     ErrReauthSessionTooOld: sign in again, then the TOTP counts.
//
// Failed attempts count into the login lockout of ip — the same per-IP and
// per-(IP, e-mail) counters POST /auth/login uses — so a stolen session cannot
// guess here faster than at the login. A request that sends no value for the
// required factor is not an attempt and counts nothing. A locked IP or account
// is refused before anything is compared (ErrReauthLocked); a Redis outage
// while the service fails closed is ErrLockoutCheckUnavailable.
func (s *Service) VerifyReauth(ctx context.Context, userID, ip string, sessionStart time.Time, password, totpCode string) error {
	var email string
	var hash *string
	var active bool
	err := s.db.QueryRow(ctx,
		`SELECT email, password_hash, is_active FROM users WHERE id = $1::uuid`, userID,
	).Scan(&email, &hash, &active)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !active) {
		return ErrReauthRequired
	}
	if err != nil {
		return fmt.Errorf("reauth: load user: %w", err)
	}

	if hash != nil && *hash != "" {
		if password == "" {
			return ErrReauthRequired
		}
		if lerr := s.reauthLockout(ctx, ip, email); lerr != nil {
			return lerr
		}
		if bcrypt.CompareHashAndPassword([]byte(*hash), []byte(password)) == nil {
			return nil
		}
		return s.reauthFailed(ctx, userID, ip, email)
	}

	// No password: only a TOTP older than this session counts.
	var totpSince time.Time
	err = s.db.QueryRow(ctx,
		// enrolled_at, not updated_at: a used backup code or rotate-key also
		// touches updated_at, and neither is a new enrolment.
		`SELECT COALESCE(enrolled_at, updated_at) FROM totp_secrets WHERE user_id = $1::uuid AND enabled = TRUE`, userID,
	).Scan(&totpSince)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrReauthNoFactor
	}
	if err != nil {
		return fmt.Errorf("reauth: load TOTP state: %w", err)
	}
	if sessionStart.IsZero() || !totpSince.Before(sessionStart) {
		return ErrReauthSessionTooOld
	}
	if totpCode == "" {
		return ErrReauthRequired
	}
	if lerr := s.reauthLockout(ctx, ip, email); lerr != nil {
		return lerr
	}
	ok, terr := s.verifyTOTPCode(ctx, userID, totpCode)
	if terr != nil {
		return terr
	}
	if ok {
		return nil
	}
	return s.reauthFailed(ctx, userID, ip, email)
}

// reauthLockout refuses a re-authentication from a locked IP or (IP, e-mail)
// before anything is compared — the same counters as POST /auth/login.
func (s *Service) reauthLockout(ctx context.Context, ip, email string) error {
	if s.redis == nil {
		return nil
	}
	if locked, lerr := s.checkIPLocked(ctx, ip); errors.Is(lerr, ErrLockoutCheckUnavailable) {
		return lerr
	} else if locked {
		return ErrReauthLocked
	}
	if locked, lerr := s.checkIPEmailLocked(ctx, ip, email); errors.Is(lerr, ErrLockoutCheckUnavailable) {
		return lerr
	} else if locked {
		return ErrReauthLocked
	}
	return nil
}

// reauthFailed counts a wrong password or TOTP code into the login lockout.
func (s *Service) reauthFailed(ctx context.Context, userID, ip, email string) error {
	if s.redis != nil {
		s.recordIPEmailLoginFailure(ctx, ip, email)
		s.recordIPLoginFailure(ctx, ip)
	}
	log.Warn().Str("user_id", userID).Str("ip", ip).Msg("reauth: wrong password or TOTP code")
	return ErrReauthRequired
}

// verifyTOTPCode checks a TOTP code against the user's stored secret and marks
// it used (replay protection, same Redis key as the login's second factor). A
// replayed code is false, not an error. A replay store outage is an error
// (fail closed, unless VAKT_AUTH_FAIL_OPEN_ON_REDIS_OUTAGE).
func (s *Service) verifyTOTPCode(ctx context.Context, userID, code string) (bool, error) {
	if len(s.totpKey) == 0 {
		return false, errors.New("reauth: TOTP key not wired")
	}
	var cipherhex string
	if err := s.db.QueryRow(ctx,
		`SELECT secret FROM totp_secrets WHERE user_id = $1::uuid AND enabled = TRUE`, userID,
	).Scan(&cipherhex); err != nil {
		return false, fmt.Errorf("reauth: load TOTP secret: %w", err)
	}
	h := &TotpHandler{db: s.db, masterKey: s.totpKey, svc: s}
	secret, err := h.decryptSecret(cipherhex)
	if err != nil {
		return false, fmt.Errorf("reauth: %w", err)
	}
	if !ValidateTOTP(secret, code) {
		return false, nil
	}
	if err := h.checkAndMarkTOTPCode(ctx, userID, code); err != nil {
		if errors.Is(err, ErrTOTPCodeReplayed) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
