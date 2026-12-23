// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package middleware

import (
	"context"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"

	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
)

// mfaSensitiveExemptSuffixes are write routes that MUST stay reachable without a
// TOTP step-up even when require_mfa_sensitive_calls is on — otherwise an admin
// who enabled the toggle (or lost their authenticator) could never turn it off.
// Break-glass, cf. the D15-03 self-lockout lesson: fail open on the disable path.
var mfaSensitiveExemptSuffixes = []string{
	"/admin/org/mfa-sensitive", // the toggle itself — always allow disabling it
}

// RequireMFASensitive returns middleware that enforces TOTP validation for sensitive
// endpoints when the org has require_mfa_sensitive_calls = true.
//
// The caller must pass:
//   - db: database pool for looking up org settings and encrypted TOTP secrets
//   - masterKey: platform master key ([]byte) used to decrypt the stored TOTP secret.
//     TOTP secrets are stored AES-256-GCM encrypted; passing the wrong or nil key
//     will cause the middleware to block all requests as if MFA is not configured.
//   - validateTOTP: func(plaintextSecret, code string) bool — avoids importing
//     the auth package from shared/middleware (would create an import cycle).
//
// When MFA is not configured for the user or the org setting is off, the request
// passes through without any TOTP check.
func RequireMFASensitive(db *pgxpool.Pool, masterKey []byte, validateTOTP func(secret, code string) bool) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			// Safe methods never change state — reading the admin panel must not
			// demand a fresh TOTP on every page load. Step-up applies to writes only.
			switch c.Request().Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				return next(c)
			}

			// Break-glass: the disable path stays open (see exempt list above).
			for _, suffix := range mfaSensitiveExemptSuffixes {
				if strings.HasSuffix(c.Path(), suffix) {
					return next(c)
				}
			}

			orgID, _ := c.Get("org_id").(string)
			userID, _ := c.Get("user_id").(string)
			if orgID == "" || userID == "" {
				// Invariant: this middleware is only ever mounted UNDER the
				// authenticated `protected` chain, where AuthMiddleware has
				// already populated org_id/user_id. Reaching here with either
				// empty means a misconfiguration, not an anonymous caller —
				// but there is no identity to challenge, so pass through. Do
				// NOT mount this middleware outside the authenticated chain.
				return next(c)
			}

			// Check org setting. On a DB error we must NOT fail open (wave the
			// write through) — that is the exact "config stored, never enforced"
			// defect this closes. We also must not fail closed by forcing MFA on
			// orgs that never opted in. So a lookup error is a 503: the request
			// needs the DB anyway, and neither wrong direction is silently taken.
			required, err := isMFARequiredForSensitiveCalls(c.Request().Context(), db, orgID)
			if err != nil {
				log.Error().Err(err).Str("org_id", orgID).Msg("mfa_sensitive: org setting lookup failed")
				return c.JSON(http.StatusServiceUnavailable, map[string]string{
					"error": "could not verify security policy — please retry",
					"code":  "MFA_POLICY_UNAVAILABLE",
				})
			}
			if !required {
				return next(c)
			}

			// Load user's encrypted TOTP secret and decrypt it.
			secret, since := loadAndDecryptUserTOTPSecret(c.Request().Context(), db, masterKey, userID)
			if secret == "" {
				// User has no MFA configured — block rather than silently allow,
				// since the org policy requires MFA for sensitive calls.
				log.Warn().Str("user_id", userID).Msg("mfa_sensitive: user has no TOTP configured but org requires MFA")
				return c.JSON(http.StatusForbidden, map[string]string{
					"error": "MFA required for this action. Please configure TOTP first.",
					"code":  "MFA_NOT_CONFIGURED",
				})
			}

			// A TOTP enrolled after the credential was issued proves nothing:
			// enrolment (/auth/2fa/setup + /confirm) needs only the session, so a
			// stolen session could set up its own authenticator and then pass this
			// step-up with it.
			//   - Signed-in session: the TOTP must predate the sign-in (auth_time,
			//     set by AuthMiddleware); unknown counts as too new.
			//   - API key: the TOTP must predate the key (created_at, or rotated_at
			//     after a rotation). Keys cannot enrol TOTP (auth.RequireSession),
			//     and a key issued after the TOTP keeps working — refusing keys on
			//     every step-up route would break integrations that work today.
			if method, _ := c.Get("auth_method").(string); method == "api_key" {
				// The secret from before a rotation, still accepted in its grace
				// period, has no issue time of its own: rotated_at belongs to the
				// new secret. Such a key may be the one that leaked — refuse.
				if previous, _ := c.Get("api_key_previous").(bool); previous {
					return c.JSON(http.StatusForbidden, map[string]string{
						"error": "This API key was rotated; the previous secret is not accepted for this action. Use the new key.",
						"code":  "MFA_ROTATED_KEY_NOT_ACCEPTED",
					})
				}
				keyID, _ := c.Get("api_key_id").(string)
				issued, ok := apiKeyIssuedAt(c.Request().Context(), db, orgID, keyID)
				if !ok || !since.Before(issued) {
					return c.JSON(http.StatusForbidden, map[string]string{
						"error": "Your two-factor authentication was set up after this API key was issued. Create a new API key for this action.",
						"code":  "MFA_TOTP_NEWER_THAN_KEY",
					})
				}
			} else {
				start, _ := c.Get("auth_time").(time.Time)
				if start.IsZero() || !since.Before(start) {
					return c.JSON(http.StatusForbidden, map[string]string{
						"error": "Your two-factor authentication applies to this action only after a new sign-in. Please sign out and sign in again.",
						"code":  "MFA_RELOGIN_REQUIRED",
					})
				}
			}

			code := c.Request().Header.Get("X-MFA-Token")
			if code == "" {
				return c.JSON(http.StatusUnauthorized, map[string]string{
					"error": "X-MFA-Token header required for this action",
					"code":  "MFA_TOKEN_REQUIRED",
				})
			}
			if !validateTOTP(secret, code) {
				log.Warn().Str("user_id", userID).Msg("mfa_sensitive: invalid TOTP code")
				return c.JSON(http.StatusUnauthorized, map[string]string{
					"error": "Invalid or expired MFA token",
					"code":  "MFA_TOKEN_INVALID",
				})
			}
			return next(c)
		}
	}
}

// apiKeyIssuedAt returns when the API key's current secret was issued: its
// rotation time, else its creation time. ok is false if it cannot be read —
// the caller then refuses (an unknown issue time proves nothing).
func apiKeyIssuedAt(ctx context.Context, db *pgxpool.Pool, orgID, keyID string) (time.Time, bool) {
	if db == nil || keyID == "" {
		return time.Time{}, false
	}
	var issued time.Time
	if err := db.QueryRow(ctx,
		`SELECT COALESCE(rotated_at, created_at) FROM api_keys WHERE id = $1::uuid AND org_id = $2::uuid`, keyID, orgID,
	).Scan(&issued); err != nil {
		log.Warn().Err(err).Str("api_key_id", keyID).Msg("mfa_sensitive: could not load api key issue time")
		return time.Time{}, false
	}
	return issued, true
}

// isMFARequiredForSensitiveCalls reports whether the org enforces step-up MFA.
// It returns the error rather than swallowing it: the caller decides the safe
// direction (503), because silently returning false on a DB error would fail
// OPEN — the very security-theater defect (D15-04) this middleware closes.
func isMFARequiredForSensitiveCalls(ctx context.Context, db *pgxpool.Pool, orgID string) (bool, error) {
	if db == nil {
		return false, nil
	}
	var required bool
	if err := db.QueryRow(ctx,
		`SELECT require_mfa_sensitive_calls FROM organizations WHERE id = $1::uuid`, orgID,
	).Scan(&required); err != nil {
		return false, err
	}
	return required, nil
}

// loadAndDecryptUserTOTPSecret reads the AES-256-GCM encrypted TOTP secret from
// the database and decrypts it using masterKey. Returns the plaintext TOTP secret
// and when it was enrolled (enrolled_at, set only by /auth/2fa/confirm — not
// updated_at, which a used backup code or rotate-key also changes),
// or an empty string if the user has no TOTP configured or decryption fails.
func loadAndDecryptUserTOTPSecret(ctx context.Context, db *pgxpool.Pool, masterKey []byte, userID string) (string, time.Time) {
	if db == nil {
		return "", time.Time{}
	}
	var cipherhex string
	var since time.Time
	if err := db.QueryRow(ctx,
		`SELECT secret, COALESCE(enrolled_at, updated_at) FROM totp_secrets WHERE user_id = $1::uuid AND enabled = true`, userID,
	).Scan(&cipherhex, &since); err != nil {
		log.Warn().Err(err).Str("user_id", userID).Msg("mfa_sensitive: could not load TOTP secret")
		return "", time.Time{}
	}
	if cipherhex == "" {
		return "", time.Time{}
	}
	ct, err := hex.DecodeString(cipherhex)
	if err != nil {
		log.Error().Err(err).Str("user_id", userID).Msg("mfa_sensitive: could not hex-decode TOTP secret ciphertext")
		return "", time.Time{}
	}
	plain, err := sharedcrypto.Decrypt(masterKey, ct)
	if err != nil {
		log.Error().Err(err).Str("user_id", userID).Msg("mfa_sensitive: could not decrypt TOTP secret")
		return "", time.Time{}
	}
	return string(plain), since
}
