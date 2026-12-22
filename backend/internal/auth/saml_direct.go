// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

// S21-1: Direct SAML 2.0 SP implementation using crewjam/saml.
// This supplements the Casdoor-based SAML proxy: when an org has a row in
// org_saml_configs, all SAML traffic is handled here without Casdoor.
// Casdoor-based SAML continues to work for orgs that don't configure direct SAML.
package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/crewjam/saml"
	pgx "github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"

	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
	shareddb "github.com/matharnica/vakt/internal/shared/db"
	"github.com/matharnica/vakt/internal/shared/logsafe"
)

// samlMetadataMaxBytes is the maximum allowed size for an IdP metadata XML
// document. This prevents Billion-Laughs-style XML entity expansion (SEC-M03).
const samlMetadataMaxBytes = 512 * 1024 // 512 KiB

// samlAttr extracts the first value of a named attribute from a SAML assertion.
// Tries each candidateName in order; returns "" if none match.
func samlAttr(a *saml.Assertion, names ...string) string {
	for _, stmt := range a.AttributeStatements {
		for _, attr := range stmt.Attributes {
			for _, want := range names {
				if attr.Name == want || attr.FriendlyName == want {
					for _, v := range attr.Values {
						if val := strings.TrimSpace(v.Value); val != "" {
							return val
						}
					}
				}
			}
		}
	}
	return ""
}

// samlLoginEmail returns the login e-mail from the assertion's attribute
// statements only. There is deliberately no fallback to the NameID:
// crewjam/saml v0.5.1 does not check the NameID's namespace (GO-2026-6909),
// so a NameID that looks like another account's e-mail must never pick the
// account. Without an e-mail attribute the login is rejected.
func samlLoginEmail(a *saml.Assertion) string {
	return samlAttr(a, "email", "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress")
}

// OrgSAMLConfig holds the persisted SAML SP configuration for one org.
type OrgSAMLConfig struct {
	OrgID           string
	EntityID        string // SP entity ID URL
	ACSURL          string // Assertion Consumer Service URL
	IDPMetadata     string // IdP metadata XML blob
	CertPEM         string // SP X.509 certificate PEM
	KeyPEM          string `json:"-"` // SP RSA private key PEM (sealed in DB via SealSAMLKey); never serialised
	Enabled         bool
	JITProvisioning bool // S105-3: auto-create user on first SAML login
}

// samlConfigColumns is the SELECT list used when loading org_saml_configs.
const samlConfigColumns = `org_id::text, entity_id, acs_url, idp_metadata, cert_pem, key_pem, enabled, jit_provisioning`

// samlServiceKey returns the HKDF-derived sub-key used to encrypt SAML SP
// private keys at rest.  The same purpose string is used by cmd/rotate-key,
// which can migrate legacy raw-master ciphertext onto this key.  ADR-0038.
func samlServiceKey(masterKey []byte) []byte {
	if len(masterKey) != 32 {
		// Pre-derived key path: caller passed in a 32-byte buffer (test) that
		// is already a service key.  We accept it as-is to preserve the older
		// in-process call sites until they migrate.
		return masterKey
	}
	k, err := sharedcrypto.DeriveServiceKey(masterKey, "vakt-saml-v1")
	if err != nil {
		// HKDF is deterministic and only fails on bad inputs (32-byte key
		// material is the only requirement, already checked above).  Log
		// once and fall back to the raw key — this keeps the SAML flow alive
		// for already-encrypted rows.
		log.Warn().Err(err).Msg("saml: HKDF derive failed — falling back to raw master key")
		return masterKey
	}
	return k
}

// LoadOrgSAMLConfig fetches the SAML config for an org, decrypting the private key.
// Returns nil, nil when no config exists for the org.
func LoadOrgSAMLConfig(ctx context.Context, db *pgxpool.Pool, orgID string, masterKey []byte) (*OrgSAMLConfig, error) {
	if db == nil {
		return nil, nil
	}
	var c OrgSAMLConfig
	var keyEnc []byte
	err := db.QueryRow(ctx,
		`SELECT `+samlConfigColumns+` FROM org_saml_configs WHERE org_id = $1::uuid`,
		orgID,
	).Scan(&c.OrgID, &c.EntityID, &c.ACSURL, &c.IDPMetadata, &c.CertPEM, &keyEnc, &c.Enabled, &c.JITProvisioning)
	if err != nil {
		// pgx returns pgx.ErrNoRows when no row found; treat as unconfigured
		return nil, nil //nolint:nilerr
	}

	if len(masterKey) == 32 && len(keyEnc) > 0 {
		// OpenSAMLKey tries the HKDF-derived saml key, then the pre-ADR-0038
		// raw master key, and only then recognises a legacy plaintext PEM.
		// A value no key opens is an error, never treated as plaintext.
		plain, legacyPlain, err := OpenSAMLKey(masterKey, keyEnc)
		if err != nil {
			return nil, err
		}
		c.KeyPEM = plain
		if legacyPlain {
			resealLegacySAMLKey(ctx, db, orgID, masterKey, keyEnc, plain)
		}
	}
	return &c, nil
}

// resealLegacySAMLKey encrypts a plaintext key_pem the old admin path wrote
// and writes it back. There is no SQL migration for this: the encryption
// happens in Go with VAKT_SECRET_KEY, which the migrate step never sees.
// The UPDATE is compare-and-set on the old value, so a concurrent admin save
// is never overwritten. A failure is logged and the login continues — the row
// is re-sealed on the next read or admin save.
func resealLegacySAMLKey(ctx context.Context, db *pgxpool.Pool, orgID string, masterKey, oldStored []byte, keyPEM string) {
	sealed, err := SealSAMLKey(masterKey, keyPEM)
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("saml: re-seal legacy plaintext private key failed")
		return
	}
	err = shareddb.MustAffect(db.Exec(ctx,
		`UPDATE org_saml_configs SET key_pem = $3, updated_at = NOW()
		 WHERE org_id = $1::uuid AND key_pem = $2`,
		orgID, oldStored, sealed,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		// Compare-and-set lost: a concurrent admin save already replaced the
		// plaintext value (with a sealed one). Nothing left to do.
		log.Info().Str("org_id", orgID).Msg("saml: plaintext private key already replaced concurrently")
		return
	}
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("saml: write back re-sealed private key failed")
		return
	}
	log.Warn().Str("org_id", orgID).Msg("saml: private key was stored in plaintext — encrypted and written back")
}

// UpsertOrgSAMLConfig writes a SAML config row (insert or update).
// keyPEM is encrypted with masterKey before storage.
func UpsertOrgSAMLConfig(ctx context.Context, db *pgxpool.Pool, cfg *OrgSAMLConfig, masterKey []byte) error {
	// Never store the key in plaintext: without a valid master key the write
	// fails instead of falling back (SealSAMLKey, ADR-0038).
	keyEnc, err := SealSAMLKey(masterKey, cfg.KeyPEM)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `
		INSERT INTO org_saml_configs (org_id, entity_id, acs_url, idp_metadata, cert_pem, key_pem, enabled, updated_at)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, NOW())
		ON CONFLICT (org_id) DO UPDATE SET
			entity_id    = EXCLUDED.entity_id,
			acs_url      = EXCLUDED.acs_url,
			idp_metadata = EXCLUDED.idp_metadata,
			cert_pem     = EXCLUDED.cert_pem,
			key_pem      = EXCLUDED.key_pem,
			enabled      = EXCLUDED.enabled,
			updated_at   = NOW()`,
		cfg.OrgID, cfg.EntityID, cfg.ACSURL, cfg.IDPMetadata, cfg.CertPEM, keyEnc, cfg.Enabled,
	)
	return err
}

// GenerateSAMLCert creates a self-signed RSA-2048 certificate valid for 10 years.
// Returns certPEM and keyPEM strings.
func GenerateSAMLCert(orgID string) (certPEM, keyPEM string, err error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", "", fmt.Errorf("saml cert: generate key: %w", err)
	}

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return "", "", fmt.Errorf("saml cert: serial: %w", err)
	}

	template := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "vakt-saml-sp-" + orgID,
			Organization: []string{"Vakt"},
		},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}

	certDER, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return "", "", fmt.Errorf("saml cert: create: %w", err)
	}

	certPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}))
	keyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	return certPEM, keyPEM, nil
}

// buildSAMLSP constructs a crewjam/saml ServiceProvider from an OrgSAMLConfig.
func buildSAMLSP(cfg *OrgSAMLConfig) (*saml.ServiceProvider, error) {
	// Parse private key
	keyBlock, _ := pem.Decode([]byte(cfg.KeyPEM))
	if keyBlock == nil {
		return nil, fmt.Errorf("saml: invalid key PEM")
	}
	key, err := x509.ParsePKCS1PrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("saml: parse private key: %w", err)
	}

	// Parse certificate
	certBlock, _ := pem.Decode([]byte(cfg.CertPEM))
	if certBlock == nil {
		return nil, fmt.Errorf("saml: invalid cert PEM")
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("saml: parse certificate: %w", err)
	}

	// Parse IdP metadata — limit input size before decoding to mitigate
	// Billion-Laughs XML entity expansion attacks (SEC-M03 / CWE-776).
	if len(cfg.IDPMetadata) > samlMetadataMaxBytes {
		return nil, fmt.Errorf("saml: IdP metadata exceeds %d byte limit", samlMetadataMaxBytes)
	}
	var idpMetadata saml.EntityDescriptor
	dec := xml.NewDecoder(bytes.NewReader([]byte(cfg.IDPMetadata)))
	dec.Entity = map[string]string{} // disable entity expansion
	if err := dec.Decode(&idpMetadata); err != nil {
		return nil, fmt.Errorf("saml: parse IdP metadata: %w", err)
	}

	entityURL, err := url.Parse(cfg.EntityID)
	if err != nil {
		return nil, fmt.Errorf("saml: parse entity_id URL: %w", err)
	}
	acsURL, err := url.Parse(cfg.ACSURL)
	if err != nil {
		return nil, fmt.Errorf("saml: parse acs_url: %w", err)
	}

	sp := saml.ServiceProvider{
		Key:         key,
		Certificate: cert,
		MetadataURL: *entityURL,
		AcsURL:      *acsURL,
		IDPMetadata: &idpMetadata,
	}
	return &sp, nil
}

// masterKeyFromCfg returns the raw 32-byte master key from cfg.SecretKey (hex).
// Returns nil when SecretKey is not set (dev mode).
func masterKeyFromHex(hexKey string) []byte {
	if hexKey == "" {
		return nil
	}
	b, _ := hex.DecodeString(hexKey)
	if len(b) != 32 {
		return nil
	}
	return b
}

// samlDB returns the pool the direct SAML SP path reads org_saml_configs from.
//
// R1-21-A03 / R1-10-V04 / R1-07-B03: this used to be h.db alone, filled by
// WithDB("required for direct SAML SP") — and WithDB had no caller anywhere in
// the tree. h.db was always nil, LoadOrgSAMLConfig returns "unconfigured" for a
// nil pool, and so every direct SAML request silently fell back to the Casdoor
// proxy. The whole org_saml_configs path was unreachable.
//
// The service's pool is the one the rest of the package already uses and is
// never nil in a wired server, so reading it here removes the dependency on a
// wiring line somebody has to remember. WithDB stays for tests that build a
// handler without a service.
func (h *Handler) samlDB() *pgxpool.Pool {
	if h.db != nil {
		return h.db
	}
	if h.service != nil {
		return h.service.db
	}
	return nil
}

// samlOrgID resolves the organisation the direct SAML SP acts for.
//
// The three SAML SP handlers are mounted PUBLIC, and they must be: the IdP
// POSTs the assertion to /saml/acs without a Vakt session, and /saml/initiate
// is what creates that session in the first place. They read c.Get("org_id") —
// a value only the auth middleware sets, so on a public mount it is always
// empty. /auth/saml/initiate therefore answered 400 AUTH_SAML_NO_ORG to
// everyone (measured live, R1-07-B03).
//
// One customer per server, one organisation: the instance's organisation is the
// org this SP acts for. A context value still wins if one is ever set, so a
// future authenticated mount keeps working unchanged.
func (h *Handler) samlOrgID(c echo.Context) string {
	if orgID, _ := c.Get("org_id").(string); orgID != "" {
		return orgID
	}
	if h.service == nil || h.service.db == nil {
		return ""
	}
	orgID, err := h.service.resolveInstanceOrg(c.Request().Context())
	if err != nil {
		log.Warn().Err(err).Msg("saml_direct: cannot resolve the instance organisation")
		return ""
	}
	return orgID
}

// SAMLDirectMetadata serves GET /api/v1/auth/saml/metadata using the org's
// direct SAML SP config. Falls back to Casdoor proxy if no direct config.
func (h *Handler) SAMLDirectMetadata(c echo.Context) error {
	orgID := h.samlOrgID(c)
	if orgID == "" {
		// No organisation at all (un-setup instance): Casdoor fallback.
		return h.SAMLMetadata(c)
	}

	masterKey := masterKeyFromHex(h.cfg.SecretKey)
	cfg, err := LoadOrgSAMLConfig(c.Request().Context(), h.samlDB(), orgID, masterKey)
	if err != nil || cfg == nil || !cfg.Enabled {
		return h.SAMLMetadata(c)
	}

	sp, err := buildSAMLSP(cfg)
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("saml_direct: build SP failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "SAML SP configuration error",
			"code":  "AUTH_SAML_CONFIG_ERROR",
		})
	}

	metadataXML, err := xml.MarshalIndent(sp.Metadata(), "", "  ")
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "failed to generate SP metadata",
			"code":  "AUTH_SAML_METADATA_ERROR",
		})
	}

	return c.Blob(http.StatusOK, "application/xml", metadataXML)
}

// SAMLInitiate handles GET /api/v1/auth/saml/initiate — SP-initiated login.
// Generates an AuthnRequest and redirects the user to the IdP.
func (h *Handler) SAMLInitiate(c echo.Context) error {
	orgID := h.samlOrgID(c)
	if orgID == "" {
		return c.JSON(http.StatusBadRequest, map[string]string{
			"error": "org context required",
			"code":  "AUTH_SAML_NO_ORG",
		})
	}

	masterKey := masterKeyFromHex(h.cfg.SecretKey)
	cfg, err := LoadOrgSAMLConfig(c.Request().Context(), h.samlDB(), orgID, masterKey)
	if err != nil || cfg == nil || !cfg.Enabled {
		return c.JSON(http.StatusNotFound, map[string]string{
			"error": "SAML not configured for this organisation",
			"code":  "AUTH_SAML_NOT_CONFIGURED",
		})
	}

	sp, err := buildSAMLSP(cfg)
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("saml_initiate: build SP failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "SAML SP configuration error",
			"code":  "AUTH_SAML_CONFIG_ERROR",
		})
	}

	// Build the AuthnRequest directly so we can capture its ID and bind it to
	// a short-lived cookie. The ID is matched against assertion.InResponseTo
	// in SAMLDirectACS — without this binding, a SAML response captured from
	// one user could be replayed against another's session (ADR-0036).
	authReq, err := sp.MakeAuthenticationRequest(
		sp.GetSSOBindingLocation(saml.HTTPRedirectBinding),
		saml.HTTPRedirectBinding,
		saml.HTTPPostBinding,
	)
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("saml_initiate: make AuthnRequest failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "failed to generate AuthnRequest",
			"code":  "AUTH_SAML_AUTHN_ERROR",
		})
	}
	redirectURL, err := authReq.Redirect("", sp)
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("saml_initiate: redirect URL failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "failed to encode AuthnRequest redirect",
			"code":  "AUTH_SAML_AUTHN_ERROR",
		})
	}

	// Sign the request ID with HMAC derived from the master key, set it as a
	// short-lived HttpOnly cookie. SameSite=None because the SAML IdP will
	// POST back from a foreign origin; Secure flag depends on the request
	// scheme.
	signed, err := signSAMLRequestID(masterKey, authReq.ID)
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("saml_initiate: sign request id failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "internal error", "code": "AUTH_SAML_AUTHN_ERROR",
		})
	}
	secure := CookieSecure(c)
	c.SetCookie(&http.Cookie{ // nosemgrep: cookie-missing-secure -- Secure is set via variable; static analysis can't resolve it
		Name:     samlRequestIDCookieName,
		Value:    signed,
		Path:     "/api/v1/auth/saml",
		MaxAge:   samlRequestIDTTLSeconds,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteNoneMode,
	})

	// Return redirect URL for SPA (frontend handles the redirect)
	return c.JSON(http.StatusOK, map[string]string{"redirect_url": redirectURL.String()})
}

// samlDirectMode is the routing decision for SAMLDirectACS after it tries to
// load the org's direct SAML config.
type samlDirectMode int

const (
	// samlDirectFallthrough: no usable direct config → hand off to Casdoor.
	samlDirectFallthrough samlDirectMode = iota
	// samlDirectUse: an enabled direct config was loaded → validate locally.
	samlDirectUse
	// samlDirectLoadError: the config could not be loaded (row present but
	// unreadable) → fail closed instead of silently downgrading to Casdoor.
	samlDirectLoadError
)

// classifySAMLDirect turns the (cfg, loadErr) result of LoadOrgSAMLConfig into a
// routing decision. A non-nil loadErr is a genuine load failure and must not
// fall through to Casdoor; a nil cfg with nil err is the legitimate
// "not configured" case and does.
func classifySAMLDirect(cfg *OrgSAMLConfig, loadErr error) samlDirectMode {
	if loadErr != nil {
		return samlDirectLoadError
	}
	if cfg == nil || !cfg.Enabled {
		return samlDirectFallthrough
	}
	return samlDirectUse
}

// SAMLDirectACS handles POST /api/v1/auth/saml/acs using crewjam/saml for
// assertion validation. Falls back to Casdoor when no direct config.
func (h *Handler) SAMLDirectACS(c echo.Context) error {
	orgID := h.samlOrgID(c)

	var masterKey []byte
	var cfg *OrgSAMLConfig
	var loadErr error
	if orgID != "" {
		masterKey = masterKeyFromHex(h.cfg.SecretKey)
		cfg, loadErr = LoadOrgSAMLConfig(c.Request().Context(), h.samlDB(), orgID, masterKey)
	}

	switch classifySAMLDirect(cfg, loadErr) {
	case samlDirectLoadError:
		// A genuine load error means the org's direct SAML config row EXISTS but
		// could not be decoded/decrypted. Falling through to Casdoor here would
		// silently downgrade a customer who HAS configured direct SAML onto the
		// proxy path — a security-relevant misroute. Fail closed instead.
		// "Not configured" is a different case (LoadOrgSAMLConfig returns
		// (nil, nil) for a missing row or nil pool) and still falls through below.
		log.Error().Err(loadErr).Str("org_id", orgID).Msg("saml_acs: load config failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "SAML configuration error",
			"code":  "AUTH_SAML_CONFIG_ERROR",
		})
	case samlDirectFallthrough:
		// No direct config (or disabled) — fall through to Casdoor-based handler.
		return h.SAMLCallback(c)
	}

	sp, err := buildSAMLSP(cfg)
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("saml_acs: build SP failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "SAML SP configuration error",
			"code":  "AUTH_SAML_CONFIG_ERROR",
		})
	}

	if err := c.Request().ParseForm(); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{
			"error": "invalid form data",
			"code":  "AUTH_SAML_BAD_REQUEST",
		})
	}

	// Recover the AuthnRequest ID from the signed cookie set at /saml/initiate.
	// The ID is passed to ParseResponse so crewjam/saml can verify the
	// assertion's InResponseTo binding. Without this step any signed assertion
	// from the IdP would be accepted, enabling replay attacks (ADR-0036).
	var allowedRequestIDs []string
	if cookie, cerr := c.Cookie(samlRequestIDCookieName); cerr == nil && cookie.Value != "" {
		masterKey := masterKeyFromHex(h.cfg.SecretKey)
		if id, vErr := verifySAMLRequestID(masterKey, cookie.Value); vErr == nil {
			allowedRequestIDs = []string{id}
		} else {
			log.Warn().Err(vErr).Str("org_id", orgID).Msg("saml_acs: rejecting invalid saml_req_id cookie")
		}
	}
	// Always expire the cookie immediately — it is single-use by design.
	secure := CookieSecure(c)
	c.SetCookie(&http.Cookie{ // nosemgrep: cookie-missing-secure -- Secure is set via variable; static analysis can't resolve it
		Name:     samlRequestIDCookieName,
		Value:    "",
		Path:     "/api/v1/auth/saml",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteNoneMode,
	})

	assertion, err := sp.ParseResponse(c.Request(), allowedRequestIDs)
	if err != nil {
		log.Warn().Err(err).Str("org_id", orgID).Msg("saml_acs: assertion validation failed")
		return c.Redirect(http.StatusFound, "/login?error=saml_assertion_invalid")
	}

	return h.completeSAMLLogin(c, orgID, cfg.JITProvisioning, assertion)
}

// completeSAMLLogin finishes a direct-SAML login once the assertion is
// signature- and InResponseTo-verified. Split out of SAMLDirectACS so it can be
// driven with a hand-built assertion in tests (ParseResponse needs a real
// signing IdP).
func (h *Handler) completeSAMLLogin(c echo.Context, orgID string, jitProvisioning bool, assertion *saml.Assertion) error {
	// Extract user attributes from assertion
	email := samlLoginEmail(assertion)
	name := samlAttr(assertion, "displayName", "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/givenname")

	if email == "" {
		log.Warn().Str("org_id", orgID).Msg("saml_acs: assertion without email attribute rejected")
		return c.Redirect(http.StatusFound, "/login?error=saml_missing_email")
	}

	deviceHint := c.Request().Header.Get("User-Agent")
	if len(deviceHint) > 120 {
		deviceHint = deviceHint[:120]
	}

	// R1-SEC-01: a verified assertion without Subject/NameID used to panic here.
	if assertion.Subject == nil || assertion.Subject.NameID == nil || strings.TrimSpace(assertion.Subject.NameID.Value) == "" {
		log.Warn().Str("org_id", orgID).Msg("saml_acs: assertion without subject rejected")
		return c.Redirect(http.StatusFound, "/login?error=saml_assertion_invalid")
	}

	authResp, err := h.service.provisionSAMLUser(c.Request().Context(), orgID, assertion.Subject.NameID.Value, email, name, deviceHint, jitProvisioning)
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Str("email_redacted", logsafe.RedactEmail(email)).Msg("saml_acs: provision user failed")
		if err == ErrSAMLUserNotProvisioned {
			return c.Redirect(http.StatusFound, "/login?error=saml_user_not_provisioned")
		}
		if errors.Is(err, ErrSSOAccountInactive) {
			return c.Redirect(http.StatusFound, "/login?error=sso_account_inactive")
		}
		return c.Redirect(http.StatusFound, "/login?error=saml_provision_failed")
	}

	return c.JSON(http.StatusOK, authResp)
}
