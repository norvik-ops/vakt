// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
)

const (
	// samlRequestIDCookieName is the cookie that carries the signed AuthnRequest
	// ID between /api/v1/auth/saml/initiate and /api/v1/auth/saml/acs. It is
	// HttpOnly + SameSite=None (the IdP POSTs back from a foreign origin) and
	// scoped to /api/v1/auth/saml. It always carries Secure (story
	// sso-lauffaehig C-4): a SameSite=None cookie without Secure is dropped by
	// current browsers. On plain HTTP outside localhost the browser drops a
	// Secure cookie as well, so SAML needs HTTPS (wiki enterprise-sso.md).
	samlRequestIDCookieName = "saml_req_id"
	samlRequestIDCookiePath = "/api/v1/auth/saml"

	// samlRequestUsedKeyPrefix marks an AuthnRequest ID as used in Redis
	// (story sso-lauffaehig C-5, supplement to ADR-0036).
	samlRequestUsedKeyPrefix = "saml_req_used:"

	// samlRequestIDTTLSeconds is how long the cookie is valid. SAML round-
	// trips through an IdP login screen typically complete in under a minute,
	// but 10 minutes accommodates 2FA prompts and reauth flows. Longer means
	// a larger replay window after the cookie was set.
	samlRequestIDTTLSeconds = 600

	// samlRequestIDHKDFPurpose is the HKDF info string used to derive a
	// dedicated signing key from the master key.  Reusing the master key
	// directly would let a key compromise extend to PASETO/vault/etc. (see
	// cmd/api/main.go HKDF wiring).
	samlRequestIDHKDFPurpose = "vakt-saml-reqid-v1"
)

// errSAMLRequestIDInvalid is returned when the cookie cannot be decoded or
// the HMAC does not match. We intentionally return the same error for both
// cases so a downstream caller cannot distinguish them — small but real
// timing-channel hygiene.
var errSAMLRequestIDInvalid = errors.New("saml: invalid request_id cookie")

// signSAMLRequestID HMAC-signs the AuthnRequest ID with a per-purpose HKDF-
// derived key from the master key. Output format is "<id>.<base64-hmac>".
//
// The cookie binds the response to the browser that started the login. It does
// not by itself stop a second use of the same ID: a stateless cookie cannot see
// a parallel double submission (story sso-lauffaehig C-5). consumeSAMLRequestID
// adds the one-time use in Redis. The ID is short and not secret (crewjam/saml generates "id-<40-hex>" via
// crypto/rand), so plain-text encoding is fine.
func signSAMLRequestID(masterKey []byte, id string) (string, error) {
	if id == "" {
		return "", fmt.Errorf("saml: empty request id")
	}
	key, err := sharedcrypto.DeriveServiceKey(masterKey, samlRequestIDHKDFPurpose)
	if err != nil {
		return "", fmt.Errorf("saml: derive signing key: %w", err)
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return id + "." + sig, nil
}

// verifySAMLRequestID validates the cookie value and returns the embedded ID.
// Returns errSAMLRequestIDInvalid when the format is wrong or the HMAC does
// not verify — never returns a partial result.
func verifySAMLRequestID(masterKey []byte, signed string) (string, error) {
	idx := strings.LastIndexByte(signed, '.')
	if idx <= 0 || idx == len(signed)-1 {
		return "", errSAMLRequestIDInvalid
	}
	id := signed[:idx]
	sigB64 := signed[idx+1:]

	gotSig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil {
		return "", errSAMLRequestIDInvalid
	}

	key, err := sharedcrypto.DeriveServiceKey(masterKey, samlRequestIDHKDFPurpose)
	if err != nil {
		return "", errSAMLRequestIDInvalid
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id))
	wantSig := mac.Sum(nil)

	if !hmac.Equal(gotSig, wantSig) {
		return "", errSAMLRequestIDInvalid
	}
	return id, nil
}

// errSAMLRequestIDUsed is returned when the AuthnRequest ID was consumed
// before: a replayed or a parallel second submission of the same response.
var errSAMLRequestIDUsed = errors.New("saml: request id already used")

// errSAMLReplayStoreUnavailable is returned when the one-time marker cannot be
// written (Redis missing or unreachable). The ACS then refuses the login
// (G-20): without the marker a replay could not be told apart.
var errSAMLReplayStoreUnavailable = errors.New("saml: replay store unavailable")

// samlRequestUsedTTL is how long the used-marker lives: as long as the cookie.
// crewjam/saml rejects a response whose IssueInstant is older than
// saml.MaxIssueDelay (90 s), so a replay after the marker expired is refused
// by the library.
const samlRequestUsedTTL = samlRequestIDTTLSeconds * time.Second

// consumeSAMLRequestID marks the AuthnRequest ID as used, atomically with
// SET NX (story sso-lauffaehig C-5). Exactly one of any number of concurrent
// calls with the same ID returns nil; every other call, and every later one
// within the TTL, gets errSAMLRequestIDUsed. Without Redis the call fails with
// errSAMLReplayStoreUnavailable — never open.
//
// The key holds a hash of the ID, so its length does not depend on what a
// client put into the cookie.
func consumeSAMLRequestID(ctx context.Context, rdb *redis.Client, id string) error {
	if rdb == nil {
		return errSAMLReplayStoreUnavailable
	}
	sum := sha256.Sum256([]byte(id))
	ok, err := rdb.SetNX(ctx, samlRequestUsedKeyPrefix+hex.EncodeToString(sum[:]), "1", samlRequestUsedTTL).Result()
	if err != nil {
		return fmt.Errorf("%w: %v", errSAMLReplayStoreUnavailable, err)
	}
	if !ok {
		return errSAMLRequestIDUsed
	}
	return nil
}
