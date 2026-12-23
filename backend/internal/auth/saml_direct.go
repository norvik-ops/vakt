// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

// S21-1: Direct SAML 2.0 SP implementation using crewjam/saml.
// All SAML traffic is handled here without Casdoor, configured by a row in
// org_saml_configs. The Casdoor-based SAML proxy it once supplemented is
// removed (2026-12-23); accounts it bound keep provider "saml".
package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewjam/saml"
	pgx "github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/config"
	"github.com/matharnica/vakt/internal/license"
	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
	shareddb "github.com/matharnica/vakt/internal/shared/db"
)

// samlMetadataMaxBytes is the maximum allowed size for an IdP metadata XML
// document. This prevents Billion-Laughs-style XML entity expansion (SEC-M03).
const samlMetadataMaxBytes = 512 * 1024 // 512 KiB

// samlAttr extracts the first non-empty value of a named attribute from a SAML
// assertion, for display attributes. names is a priority list: the first name
// that has a value wins, whatever the order of the attributes in the assertion.
// Name is compared without regard to case (IdPs spell "displayName" or
// "DisplayName"); FriendlyName only counts when no attribute Name matches any
// of the names. Returns "" if none match.
func samlAttr(a *saml.Assertion, names ...string) string {
	for _, byFriendly := range []bool{false, true} {
		for _, want := range names {
			for _, attr := range samlAttributes(a) {
				key := attr.Name
				if byFriendly {
					key = attr.FriendlyName
				}
				if key == "" || !strings.EqualFold(key, want) {
					continue
				}
				for _, v := range attr.Values {
					if val := strings.TrimSpace(v.Value); val != "" {
						return val
					}
				}
			}
		}
	}
	return ""
}

func samlAttributes(a *saml.Assertion) []saml.Attribute {
	var out []saml.Attribute
	for _, stmt := range a.AttributeStatements {
		out = append(out, stmt.Attributes...)
	}
	return out
}

// errSAMLAmbiguousEmail: the assertion names more than one distinct e-mail.
// Picking one would let attribute order decide which account logs in.
var errSAMLAmbiguousEmail = errors.New("SAML: assertion carries different e-mail values")

// samlEmailAttrs are the attribute names the login e-mail is read from (C-9):
// the plain names, the xmlsoap claim Entra ID and AD FS send, and the LDAP OID
// for "mail" that Shibboleth and Keycloak use with the URI name format.
var samlEmailAttrs = []string{
	"email",
	"mail",
	"http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress",
	"urn:oid:0.9.2342.19200300.100.1.3",
}

// samlDisplayNameAttrs are the attribute names the display name is read from.
var samlDisplayNameAttrs = []string{
	"displayName",
	"http://schemas.xmlsoap.org/ws/2005/05/identity/claims/givenname",
}

// samlLoginEmail returns the login e-mail from the assertion's attribute
// statements only. There is deliberately no fallback to the NameID:
// crewjam/saml does not check the NameID's namespace (GO-2026-6909), so a
// NameID that looks like another account's e-mail must never pick the
// account. Without an e-mail attribute the login is rejected.
//
// Only the attribute Name counts (case-insensitive, C-9), never FriendlyName:
// a FriendlyName "mail" on an unrelated attribute must not become the login
// e-mail. Every value of every recognised attribute is read; if they disagree
// (case-insensitive), the login is refused with errSAMLAmbiguousEmail instead
// of letting the attribute order pick the account.
func samlLoginEmail(a *saml.Assertion) (string, error) {
	email := ""
	for _, attr := range samlAttributes(a) {
		recognised := false
		for _, want := range samlEmailAttrs {
			if strings.EqualFold(attr.Name, want) {
				recognised = true
				break
			}
		}
		if !recognised {
			continue
		}
		for _, v := range attr.Values {
			val := strings.TrimSpace(v.Value)
			switch {
			case val == "":
			case email == "":
				email = val
			case !strings.EqualFold(email, val):
				return "", errSAMLAmbiguousEmail
			}
		}
	}
	return email, nil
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
	return loadOrgSAMLConfig(ctx, db, orgID, masterKey, true)
}

// loadOrgSAMLConfig reads the config; reseal=false never writes (the public
// probe behind /health and /auth/sso/methods, see directSAMLUsable).
func loadOrgSAMLConfig(ctx context.Context, db *pgxpool.Pool, orgID string, masterKey []byte, reseal bool) (*OrgSAMLConfig, error) {
	if db == nil {
		return nil, nil
	}
	var c OrgSAMLConfig
	var keyEnc []byte
	err := db.QueryRow(ctx,
		`SELECT `+samlConfigColumns+` FROM org_saml_configs WHERE org_id = $1::uuid`,
		orgID,
	).Scan(&c.OrgID, &c.EntityID, &c.ACSURL, &c.IDPMetadata, &c.CertPEM, &keyEnc, &c.Enabled, &c.JITProvisioning)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil // no row: not configured
	}
	if err != nil {
		// A read error (DB down, cancelled context) is NOT "not configured":
		// callers must not take it for a definitive answer (review PR #366).
		return nil, fmt.Errorf("%w: %w", errSAMLConfigRead, err)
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
		if legacyPlain && reseal {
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
		// Never "transient", crewjam's default for an empty value: a transient
		// NameID changes with every login, and the account binding
		// (identityConflict) would then refuse the second login. "unspecified"
		// lets the IdP send its configured, stable identifier. It is preferred
		// over "persistent" because AD FS and Google Workspace answer a
		// persistent request with InvalidNameIDPolicy unless a rule for it
		// exists, while Entra ID, Okta, Keycloak and Casdoor all send their
		// stable default for "unspecified". The wiki asks for a persistent
		// NameID (enterprise-sso.md 1.0).
		AuthnNameIDFormat: saml.UnspecifiedNameIDFormat,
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
//
// ("", nil) means there is no organisation (un-setup instance, or no
// database wired): SAML is not configured. A failed lookup is returned as an
// error and must not be read as "not configured" (review PR #369).
func (h *Handler) samlOrgID(c echo.Context) (string, error) {
	if orgID, _ := c.Get("org_id").(string); orgID != "" {
		return orgID, nil
	}
	if h.service == nil || h.service.db == nil {
		return "", nil
	}
	orgID, err := h.service.resolveInstanceOrg(c.Request().Context())
	if errors.Is(err, ErrNoOrganization) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return orgID, nil
}

// SAMLDirectMetadata serves GET /api/v1/auth/saml/metadata using the org's
// direct SAML SP config.
//
// There is no Casdoor fallback any more (2026-12-23): it served Casdoor's
// metadata for the removed Casdoor SAML proxy, and it also answered a failed
// config read with those wrong metadata (R1-KW-224). Now an un-setup instance
// and a missing or disabled config are 404 AUTH_SAML_NOT_CONFIGURED, a failed
// read (of the instance organisation or of the config) is 503
// AUTH_SAML_UNAVAILABLE, an unusable config 500 AUTH_SAML_CONFIG_ERROR.
func (h *Handler) SAMLDirectMetadata(c echo.Context) error {
	orgID, err := h.samlOrgID(c)
	if err != nil {
		log.Error().Err(err).Msg("saml_direct: metadata: cannot resolve the instance organisation")
		return samlMetadataUnavailable(c)
	}
	if orgID == "" || h.cfg == nil {
		return samlMetadataNotConfigured(c)
	}

	masterKey := masterKeyFromHex(h.cfg.SecretKey)
	cfg, err := LoadOrgSAMLConfig(c.Request().Context(), h.samlDB(), orgID, masterKey)
	switch {
	case errors.Is(err, errSAMLConfigRead):
		log.Error().Err(err).Str("org_id", orgID).Msg("saml_direct: metadata: SAML config not readable")
		return samlMetadataUnavailable(c)
	case err != nil:
		log.Error().Err(err).Str("org_id", orgID).Msg("saml_direct: metadata: SAML config unusable")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "SAML SP configuration error",
			"code":  "AUTH_SAML_CONFIG_ERROR",
		})
	case cfg == nil || !cfg.Enabled:
		return samlMetadataNotConfigured(c)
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

// samlMetadataUnavailable answers GET /auth/saml/metadata when a lookup it
// needs failed (database unreachable, timeout): try again later, not "off".
func samlMetadataUnavailable(c echo.Context) error {
	return c.JSON(http.StatusServiceUnavailable, map[string]string{
		"error": "SAML configuration temporarily unavailable",
		"code":  "AUTH_SAML_UNAVAILABLE",
	})
}

// samlMetadataNotConfigured answers GET /auth/saml/metadata when the instance
// has no enabled direct SAML SP.
func samlMetadataNotConfigured(c echo.Context) error {
	return c.JSON(http.StatusNotFound, map[string]string{
		"error": "SAML is not configured",
		"code":  "AUTH_SAML_NOT_CONFIGURED",
	})
}

// ─── Direct SAML, started by the user (story sso-lauffaehig, Teil C) ────────
//
// GET /auth/saml/initiate answers 302 to the IdP and sets saml_req_id; the IdP
// POSTs the SAMLResponse to /auth/saml/acs, which sets the session cookies and
// answers 302 to /auth/sso-complete. Both are browser routes: every failure is a
// 302 to /login?error=<code>, never JSON (G-15). The logic lives in the Service
// methods below; the handlers read the request and write cookies and redirects.

// Codes of the direct SAML SP on /login?error=…. They stay as the wiki
// documents them; the shared sso_* codes come from sso.go.
const (
	SAMLErrAssertionInvalid   = "saml_assertion_invalid"
	SAMLErrMissingEmail       = "saml_missing_email"
	SAMLErrUserNotProvisioned = "saml_user_not_provisioned"
	SAMLErrProvisionFailed    = "saml_provision_failed"
)

// ErrSAMLAssertionInvalid is returned when the SAMLResponse is not accepted:
// no or a tampered saml_req_id cookie, an ID used before, a bad signature,
// a foreign audience, an InResponseTo that does not match, an expired or
// malformed response, or an assertion without subject. The reason is logged,
// never shown.
var ErrSAMLAssertionInvalid = errors.New("SAML: response invalid or not bound to this browser's request")

// ErrSAMLMissingEmail is returned when a verified assertion carries no e-mail
// attribute. The NameID is never used instead (GO-2026-6909).
var ErrSAMLMissingEmail = errors.New("SAML: assertion carries no e-mail attribute")

// SAMLErrorCode maps a direct SAML login error to the code on /login?error=….
// Anything not listed — a provisioning failure — is saml_provision_failed, as
// before; an account of another organisation also ends there (C-7).
func SAMLErrorCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrSSOUnavailable), errors.Is(err, ErrNoOrganization):
		return SSOErrUnavailable
	case errors.Is(err, ErrSSOCancelled):
		return SSOErrCancelled
	case errors.Is(err, ErrSAMLAssertionInvalid):
		return SAMLErrAssertionInvalid
	case errors.Is(err, ErrSAMLMissingEmail):
		return SAMLErrMissingEmail
	case errors.Is(err, ErrSAMLUserNotProvisioned):
		return SAMLErrUserNotProvisioned
	case errors.Is(err, ErrSSOAccountInactive):
		return SSOErrAccountInactive
	default:
		return SAMLErrProvisionFailed
	}
}

// samlLicensed reports whether a direct SAML login may run: the licence grants
// FeatureSAMLAuth for a session-issuing request (an expired key does not, G-21)
// and the instance is not in demo mode (G-16).
func samlLicensed(cfg *config.Config, lic *license.License) bool {
	if cfg == nil || cfg.DemoSeed {
		return false
	}
	return license.Allows(lic, http.MethodPost, license.FeatureSAMLAuth)
}

// samlDirectMode is the decision after loading the org's direct SAML config.
type samlDirectMode int

const (
	// samlDirectNotConfigured: no row, or the row is disabled. SAML is not
	// offered (C-11). The ACS no longer falls through to the Casdoor proxy: that
	// path answered JSON in the browser (G-15). The proxy itself is removed
	// (2026-12-23).
	samlDirectNotConfigured samlDirectMode = iota
	// samlDirectUse: an enabled direct config was loaded.
	samlDirectUse
	// samlDirectLoadError: the row exists but cannot be read (for example the
	// private key does not decrypt). Fail closed and log — never silently
	// downgrade to another path (R1-W8C-N1).
	samlDirectLoadError
)

// classifySAMLDirect turns the (cfg, loadErr) result of LoadOrgSAMLConfig into
// a decision. A non-nil loadErr is a genuine load failure; a nil cfg with nil
// err is "not configured".
func classifySAMLDirect(cfg *OrgSAMLConfig, loadErr error) samlDirectMode {
	if loadErr != nil {
		return samlDirectLoadError
	}
	if cfg == nil || !cfg.Enabled {
		return samlDirectNotConfigured
	}
	return samlDirectUse
}

// directSAML is the loaded, usable direct SAML SP of the instance organisation.
type directSAML struct {
	orgID string
	cfg   *OrgSAMLConfig
	sp    *saml.ServiceProvider
	key   []byte // master key (HMAC of saml_req_id)
}

// loadDirectSAML loads the direct SAML SP of the instance organisation. Every
// reason it cannot be used — no organisation, no master key, no or a disabled
// row, an unreadable row, an SP that does not build — is ErrSSOUnavailable
// (C-11).
func loadDirectSAML(ctx context.Context, db *pgxpool.Pool, cfg *config.Config) (*directSAML, error) {
	if db == nil || cfg == nil {
		return nil, ErrSSOUnavailable
	}
	// The instance organisation, the same rule as every other SSO way (story
	// 5.5). resolveInstanceOrg only needs the pool.
	orgID, err := (&Service{db: db}).resolveInstanceOrg(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSSOUnavailable, err)
	}
	masterKey := masterKeyFromHex(cfg.SecretKey)
	if masterKey == nil {
		return nil, fmt.Errorf("%w: no master key", ErrSSOUnavailable)
	}
	conf, loadErr := LoadOrgSAMLConfig(ctx, db, orgID, masterKey)
	switch classifySAMLDirect(conf, loadErr) {
	case samlDirectLoadError:
		return nil, fmt.Errorf("%w: load SAML config of org %s: %v", ErrSSOUnavailable, orgID, loadErr)
	case samlDirectNotConfigured:
		return nil, fmt.Errorf("%w: direct SAML not configured or disabled", ErrSSOUnavailable)
	}
	sp, err := buildSAMLSP(conf)
	if err != nil {
		return nil, fmt.Errorf("%w: build SAML SP of org %s: %v", ErrSSOUnavailable, orgID, err)
	}
	return &directSAML{orgID: orgID, cfg: conf, sp: sp, key: masterKey}, nil
}

// directSAMLUsable reports whether GET /auth/sso/methods (and /health) offers
// SAML: the direct SP of the instance organisation is configured, enabled and
// loads (C-11). The licence is checked by the caller.
//
// Both routes are public GETs, so this is a cheap probe (review PR #366): one
// indexed read of enabled/updated_at per call, the expensive part (decrypt
// the SP key, parse the IdP metadata) only when that row changed or the
// cached answer is older than samlProbeTTL. It has its own timeout and never
// writes — the legacy-key reseal stays on the login paths.
func directSAMLUsable(ctx context.Context, db *pgxpool.Pool, cfg *config.Config) bool {
	if db == nil || cfg == nil {
		return false
	}
	// Detached from the request: a client that disconnects must not turn its
	// own cancellation into a cached "SAML off" for everyone (review PR #366).
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), samlProbeTimeout)
	defer cancel()
	orgID, err := (&Service{db: db}).resolveInstanceOrg(ctx)
	if err != nil {
		return false
	}
	var enabled bool
	var updated time.Time
	if err := db.QueryRow(ctx,
		`SELECT enabled, updated_at FROM org_saml_configs WHERE org_id = $1::uuid`, orgID,
	).Scan(&enabled, &updated); err != nil || !enabled {
		return false // nothing cached: the next call reads again
	}
	key := samlProbeKey{db: db, orgID: orgID, updated: updated, secret: cfg.SecretKey}
	samlProbe.mu.Lock()
	if samlProbe.key == key && time.Since(samlProbe.at) < samlProbeTTL {
		ok := samlProbe.ok
		samlProbe.mu.Unlock()
		return ok
	}
	samlProbe.mu.Unlock()

	// One full probe at a time: a caller that waited finds the fresh answer in
	// the cache instead of decrypting again. (singleflight would need `any`,
	// which the project rules exclude.)
	samlProbeRun.Lock()
	defer samlProbeRun.Unlock()
	samlProbe.mu.Lock()
	if samlProbe.key == key && time.Since(samlProbe.at) < samlProbeTTL {
		ok := samlProbe.ok
		samlProbe.mu.Unlock()
		return ok
	}
	samlProbe.mu.Unlock()

	ok, err := probeDirectSAML(ctx, db, cfg, orgID)
	if err != nil {
		// Transient (DB error, timeout): answer false now, cache nothing.
		log.Warn().Err(err).Msg("saml: SSO probe failed, answer not cached")
		return false
	}
	samlProbe.mu.Lock()
	samlProbe.key, samlProbe.ok, samlProbe.at = key, ok, time.Now()
	samlProbe.mu.Unlock()
	return ok
}

const (
	samlProbeTTL     = 10 * time.Second
	samlProbeTimeout = 2 * time.Second
)

type samlProbeKey struct {
	db      *pgxpool.Pool
	orgID   string
	updated time.Time
	secret  string
}

var samlProbe struct {
	mu  sync.Mutex
	key samlProbeKey
	ok  bool
	at  time.Time
}

// samlProbeLoads counts full probes; tests check the cache with it.
var samlProbeLoads atomic.Int64

// probeDirectSAML is loadDirectSAML without the write: decrypt and parse only.
// The bool is the definitive answer; a non-nil error means "could not tell"
// (read error, timeout) and must not be cached.
func probeDirectSAML(ctx context.Context, db *pgxpool.Pool, cfg *config.Config, orgID string) (bool, error) {
	samlProbeLoads.Add(1)
	masterKey := masterKeyFromHex(cfg.SecretKey)
	if masterKey == nil {
		return false, nil
	}
	conf, err := loadOrgSAMLConfig(ctx, db, orgID, masterKey, false)
	if errors.Is(err, errSAMLConfigRead) {
		return false, err
	}
	if classifySAMLDirect(conf, err) != samlDirectUse {
		return false, nil
	}
	_, err = buildSAMLSP(conf)
	return err == nil, nil
}

// errSAMLConfigRead marks a failed read of org_saml_configs (not a missing
// row, not an undecryptable key).
var errSAMLConfigRead = errors.New("saml: read SAML config")

// samlProbeRun serialises full probes (see directSAMLUsable).
var samlProbeRun sync.Mutex

// BeginSAMLLogin builds the AuthnRequest for the instance organisation's IdP
// (HTTP-Redirect binding, response by HTTP-POST). It returns the IdP URL the
// browser is redirected to and the signed request ID for the saml_req_id
// cookie (C-2, ADR-0036).
func (s *Service) BeginSAMLLogin(ctx context.Context, cfg *config.Config, lic *license.License) (redirectURL, signedRequestID string, err error) {
	if !samlLicensed(cfg, lic) {
		return "", "", ErrSSOUnavailable
	}
	d, err := loadDirectSAML(ctx, s.db, cfg)
	if err != nil {
		return "", "", err
	}
	authReq, err := d.sp.MakeAuthenticationRequest(
		d.sp.GetSSOBindingLocation(saml.HTTPRedirectBinding),
		saml.HTTPRedirectBinding,
		saml.HTTPPostBinding,
	)
	if err != nil {
		return "", "", fmt.Errorf("%w: make AuthnRequest: %v", ErrSSOUnavailable, err)
	}
	u, err := authReq.Redirect("", d.sp)
	if err != nil {
		return "", "", fmt.Errorf("%w: encode AuthnRequest redirect: %v", ErrSSOUnavailable, err)
	}
	signed, err := signSAMLRequestID(d.key, authReq.ID)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrSSOUnavailable, err)
	}
	return u.String(), signed, nil
}

// SAMLACSInput is what the ACS reads from the IdP's POST.
type SAMLACSInput struct {
	// RequestCookie is the value of the saml_req_id cookie ("" when missing).
	RequestCookie string
	// SAMLResponse is the base64 form field the IdP posted.
	SAMLResponse string
	// CurrentURL is the URL the response was posted to (Destination check).
	CurrentURL url.URL
	DeviceHint string
}

// parseSAMLResponse verifies a decoded SAMLResponse. A variable only so the
// tests can count whether the signature check ran (C-12); production never
// changes it.
var parseSAMLResponse = func(sp *saml.ServiceProvider, raw []byte, requestIDs []string, current url.URL) (*saml.Assertion, error) {
	return sp.ParseXMLResponse(raw, requestIDs, current)
}

// CompleteSAMLLogin consumes the IdP's response at the ACS. The checks run in
// the order of story 5.8, the first failing one decides the code:
//
//  1. licence and demo mode (G-21: also when the licence expired after the
//     entry) and a usable direct SP (C-11) → sso_unavailable;
//  2. the saml_req_id cookie: missing (also every IdP-started login, C-6) or a
//     wrong HMAC (C-12) → saml_assertion_invalid, before any XML is parsed;
//  3. one-time use of the request ID in Redis (C-5) → a second use is
//     saml_assertion_invalid, Redis unreachable is sso_unavailable (G-20);
//  4. crewjam/saml checks Destination, InResponseTo against the cookie's ID
//     (C-13), issuer and age, and only then the status: a status other than
//     Success is sso_cancelled (C-8). "Bound" means only that InResponseTo,
//     Destination and Issuer match — crewjam evaluates the status BEFORE it
//     acts on the response signature, so an error response is not
//     signature-checked. That is acceptable: it never yields a session, and
//     forging one needs the request ID of this browser. The signature (C-14)
//     and the audience (C-15) are checked for every Success response →
//     saml_assertion_invalid;
//  5. e-mail attribute (C-9), subject, account (is_active, membership, other
//     organisation C-7, JIT C-10).
//
// Step 3 runs before the signature check on purpose: a replay then costs no
// XML signature work, and the ID would be spent anyway — the ACS clears the
// cookie on every answer, so a used ID can never succeed again in this browser.
func (s *Service) CompleteSAMLLogin(ctx context.Context, cfg *config.Config, lic *license.License, in SAMLACSInput) (*AuthResponse, error) {
	if !samlLicensed(cfg, lic) {
		return nil, ErrSSOUnavailable
	}
	d, err := loadDirectSAML(ctx, s.db, cfg)
	if err != nil {
		return nil, err
	}

	if in.RequestCookie == "" {
		return nil, fmt.Errorf("%w: no saml_req_id cookie (no SP-initiated request in this browser)", ErrSAMLAssertionInvalid)
	}
	requestID, err := verifySAMLRequestID(d.key, in.RequestCookie)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSAMLAssertionInvalid, err)
	}

	switch err := consumeSAMLRequestID(ctx, s.redis, requestID); {
	case errors.Is(err, errSAMLRequestIDUsed):
		return nil, fmt.Errorf("%w: %v", ErrSAMLAssertionInvalid, err)
	case err != nil:
		return nil, fmt.Errorf("%w: %v", ErrSSOUnavailable, err)
	}

	raw, err := base64.StdEncoding.DecodeString(in.SAMLResponse)
	if err != nil || len(raw) == 0 {
		return nil, fmt.Errorf("%w: SAMLResponse missing or not base64", ErrSAMLAssertionInvalid)
	}
	assertion, err := parseSAMLResponse(d.sp, raw, []string{requestID}, in.CurrentURL)
	if err != nil {
		if status, bad := samlBadStatus(err); bad {
			// crewjam reports the status only after Destination, InResponseTo
			// and issuer passed: InResponseTo names this request (C-8). The
			// error response itself is not signature-checked — it ends the
			// login without a session, nothing more.
			return nil, fmt.Errorf("%w: IdP status %s", ErrSSOCancelled, status)
		}
		return nil, fmt.Errorf("%w: %v", ErrSAMLAssertionInvalid, samlPrivateErr(err))
	}
	return s.finishSAMLLogin(ctx, d.orgID, d.cfg.JITProvisioning, assertion, in.DeviceHint)
}

// samlBadStatus reports whether crewjam/saml rejected the response only for
// its status code (ErrBadStatus inside InvalidResponseError.PrivateErr).
// crewjam/saml v0.5.2 checks the status after Destination, InResponseTo and
// issuer (service_provider.go parseResponse), so a bad status implies that
// InResponseTo names the request — not that the IdP signed the response.
func samlBadStatus(err error) (string, bool) {
	var bs saml.ErrBadStatus
	if errors.As(samlPrivateErr(err), &bs) {
		return bs.Status, true
	}
	return "", false
}

// samlPrivateErr unwraps crewjam's InvalidResponseError, whose Error() is a
// constant "Authentication failed" and which has no Unwrap. The private error
// goes to the server log only.
func samlPrivateErr(err error) error {
	var ire *saml.InvalidResponseError
	if errors.As(err, &ire) && ire.PrivateErr != nil {
		return ire.PrivateErr
	}
	return err
}

// finishSAMLLogin provisions the user of a verified assertion and issues the
// token pair. Split out so tests can drive it with a hand-built assertion.
func (s *Service) finishSAMLLogin(ctx context.Context, orgID string, jitProvisioning bool, assertion *saml.Assertion, deviceHint string) (*AuthResponse, error) {
	email, err := samlLoginEmail(assertion)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSAMLAssertionInvalid, err)
	}
	if email == "" {
		return nil, ErrSAMLMissingEmail
	}
	// R1-SEC-01: a verified assertion without Subject/NameID used to panic.
	if assertion.Subject == nil || assertion.Subject.NameID == nil || strings.TrimSpace(assertion.Subject.NameID.Value) == "" {
		return nil, fmt.Errorf("%w: assertion without subject", ErrSAMLAssertionInvalid)
	}
	name := samlAttr(assertion, samlDisplayNameAttrs...)
	return s.provisionSAMLUser(ctx, orgID, assertion.Subject.NameID.Value, email, name, deviceHint, jitProvisioning)
}

// SAMLInitiate handles GET /api/v1/auth/saml/initiate: 302 to the IdP with the
// AuthnRequest, and the saml_req_id cookie that binds the answer to this
// browser (C-2). Every failure is a redirect to /login?error=<code>.
func (h *Handler) SAMLInitiate(c echo.Context) error {
	lic, _ := c.Get("license").(*license.License)
	redirectURL, signed, err := h.service.BeginSAMLLogin(c.Request().Context(), h.cfg, lic)
	if err != nil {
		code := SAMLErrorCode(err)
		log.Warn().Err(err).Str("code", code).Msg("saml_initiate refused")
		return ssoErrorRedirect(c, code)
	}
	setSAMLRequestCookie(c, signed, samlRequestIDTTLSeconds)
	return c.Redirect(http.StatusFound, redirectURL)
}

// SAMLDirectACS handles POST /api/v1/auth/saml/acs. On success it sets the
// session cookies (G-4) and redirects to /auth/sso-complete; no token is in the
// body (C-3). Every failure is a redirect to /login?error=<code>. The
// saml_req_id cookie is cleared on every answer — it is single-use.
func (h *Handler) SAMLDirectACS(c echo.Context) error {
	reqCookie := ""
	if ck, err := c.Cookie(samlRequestIDCookieName); err == nil {
		reqCookie = ck.Value
	}
	setSAMLRequestCookie(c, "", -1)

	in := SAMLACSInput{RequestCookie: reqCookie, CurrentURL: *c.Request().URL, DeviceHint: samlDeviceHint(c)}
	if err := c.Request().ParseForm(); err == nil {
		in.SAMLResponse = c.Request().PostForm.Get("SAMLResponse")
	}
	lic, _ := c.Get("license").(*license.License)
	resp, err := h.service.CompleteSAMLLogin(c.Request().Context(), h.cfg, lic, in)
	return h.answerSAMLLogin(c, resp, err)
}

// completeSAMLLogin finishes a login from an assertion that counts as verified
// and answers like the ACS. Tests drive the account rules through it.
func (h *Handler) completeSAMLLogin(c echo.Context, orgID string, jitProvisioning bool, assertion *saml.Assertion) error {
	resp, err := h.service.finishSAMLLogin(c.Request().Context(), orgID, jitProvisioning, assertion, samlDeviceHint(c))
	return h.answerSAMLLogin(c, resp, err)
}

// answerSAMLLogin writes the ACS answer: session cookies and 302 to
// /auth/sso-complete, or 302 to /login?error=<code>.
func (h *Handler) answerSAMLLogin(c echo.Context, resp *AuthResponse, err error) error {
	if err != nil {
		code := SAMLErrorCode(err)
		ev := log.Warn()
		if code == SAMLErrProvisionFailed || code == SSOErrUnavailable {
			ev = log.Error()
		}
		// The error text names reasons and IDs, never an e-mail or a token.
		ev.Err(err).Str("code", code).Msg("saml_acs: login refused")
		return ssoErrorRedirect(c, code)
	}
	h.setSessionCookies(c, resp)
	return c.Redirect(http.StatusFound, SSOCompletePath)
}

// setSAMLRequestCookie sets (maxAge > 0) or clears (maxAge < 0) saml_req_id.
// SameSite=None because the IdP POSTs back from another site; Secure always
// (C-4), since browsers drop a SameSite=None cookie without it.
func setSAMLRequestCookie(c echo.Context, value string, maxAge int) {
	c.SetCookie(&http.Cookie{
		Name:     samlRequestIDCookieName,
		Value:    value,
		Path:     samlRequestIDCookiePath,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteNoneMode,
	})
}

// samlDeviceHint is the shortened User-Agent stored with the session.
func samlDeviceHint(c echo.Context) string {
	hint := c.Request().Header.Get("User-Agent")
	if len(hint) > 120 {
		hint = hint[:120]
	}
	return hint
}
