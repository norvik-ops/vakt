package admin

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/auth"
	"github.com/matharnica/vakt/internal/shared/httputil"
)

// ─── S21-1: SAML Direct SP Config ────────────────────────────────────────────

// GetOrgSAMLConfigResponse is the public view of OrgSAMLConfig (key PEM omitted).
type GetOrgSAMLConfigResponse struct {
	OrgID           string `json:"org_id"`
	EntityID        string `json:"entity_id"`
	ACSURL          string `json:"acs_url"`
	IDPMetadata     string `json:"idp_metadata"`
	CertPEM         string `json:"cert_pem"` // public cert only — private key never returned
	Enabled         bool   `json:"enabled"`
	JITProvisioning bool   `json:"jit_provisioning"`
}

// GetOrgSAMLConfig handles GET /api/v1/admin/org/saml-config.
func (h *Handler) GetOrgSAMLConfig(c echo.Context) error {
	orgID, _ := c.Get("org_id").(string)
	cfg, err := h.service.repo.GetOrgSAMLConfigPublic(c.Request().Context(), orgID)
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("get org saml config failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "failed to retrieve SAML config",
			"code":  "ADMIN_SAML_ERROR",
		})
	}
	if cfg == nil {
		return c.JSON(http.StatusOK, GetOrgSAMLConfigResponse{OrgID: orgID, Enabled: false, JITProvisioning: true})
	}
	return c.JSON(http.StatusOK, GetOrgSAMLConfigResponse{
		OrgID:           cfg.OrgID,
		EntityID:        cfg.EntityID,
		ACSURL:          cfg.ACSURL,
		IDPMetadata:     cfg.IDPMetadata,
		CertPEM:         cfg.CertPEM,
		Enabled:         cfg.Enabled,
		JITProvisioning: cfg.JITProvisioning,
	})
}

// UpdateOrgSAMLConfigInput is the request body for PUT /api/v1/admin/org/saml-config.
type UpdateOrgSAMLConfigInput struct {
	EntityID        string `json:"entity_id"        validate:"required,url"`
	ACSURL          string `json:"acs_url"          validate:"required,url"`
	IDPMetadata     string `json:"idp_metadata"     validate:"required"`
	Enabled         bool   `json:"enabled"`
	JITProvisioning bool   `json:"jit_provisioning"`
}

// UpdateOrgSAMLConfig handles PUT /api/v1/admin/org/saml-config.
// If no cert/key exists, a new self-signed cert is generated automatically.
func (h *Handler) UpdateOrgSAMLConfig(c echo.Context) error {
	orgID, _ := c.Get("org_id").(string)
	var in UpdateOrgSAMLConfigInput
	if err := c.Bind(&in); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid input", "code": "ADMIN_BAD_REQUEST"})
	}
	if err := h.validate.Struct(in); err != nil {
		return c.JSON(http.StatusUnprocessableEntity, map[string]string{"error": err.Error(), "code": "ADMIN_VALIDATION_ERROR"})
	}
	if err := h.service.UpsertOrgSAMLConfig(c.Request().Context(), orgID, in.EntityID, in.ACSURL, in.IDPMetadata, in.Enabled, in.JITProvisioning); err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("update org saml config failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": "failed to update SAML config", "code": "ADMIN_SAML_ERROR"})
	}
	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

// RegenerateSAMLCert handles POST /api/v1/admin/org/saml-config/regenerate-cert.
func (h *Handler) RegenerateSAMLCert(c echo.Context) error {
	orgID, _ := c.Get("org_id").(string)
	certPEM, err := h.service.RegenerateSAMLCert(c.Request().Context(), orgID)
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("regenerate saml cert failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": "cert generation failed", "code": "ADMIN_SAML_CERT_ERROR"})
	}
	return c.JSON(http.StatusOK, map[string]string{"cert_pem": certPEM, "status": "ok"})
}

// ─── S21-4: SCIM Token Management ────────────────────────────────────────────

// ListSCIMTokens handles GET /api/v1/admin/scim/tokens.
// Returns all tokens for the org.  Raw token values are never returned.
func (h *Handler) ListSCIMTokens(c echo.Context) error {
	orgID, _ := c.Get("org_id").(string)

	tokens, err := h.service.repo.ListSCIMTokens(c.Request().Context(), orgID)
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("list scim tokens failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "failed to list SCIM tokens",
			"code":  "SCIM_TOKEN_LIST_ERROR",
		})
	}
	if tokens == nil {
		tokens = []SCIMToken{}
	}
	return c.JSON(http.StatusOK, map[string]any{"data": tokens})
}

// createSCIMTokenInput is the request body for POST /api/v1/admin/scim/tokens.
type createSCIMTokenInput struct {
	Name          string `json:"name"            validate:"required,min=1,max=128"`
	ExpiresInDays int    `json:"expires_in_days" validate:"min=0,max=3650"` // 0 = never expire
}

// CreateSCIMToken handles POST /api/v1/admin/scim/tokens.
// Generates a random 32-byte token, returns it ONCE in the response (plain text),
// and stores only the sha256 hex digest.
func (h *Handler) CreateSCIMToken(c echo.Context) error {
	orgID, _ := c.Get("org_id").(string)

	var input createSCIMTokenInput
	if err := c.Bind(&input); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{
			"error": "invalid request body",
			"code":  "SCIM_TOKEN_BAD_REQUEST",
		})
	}
	if err := h.validate.Struct(input); err != nil {
		return c.JSON(http.StatusUnprocessableEntity, map[string]string{
			"error": err.Error(),
			"code":  "SCIM_TOKEN_VALIDATION_ERROR",
		})
	}

	// Generate a cryptographically random 32-byte token.
	rawBytes := make([]byte, 32)
	if _, err := rand.Read(rawBytes); err != nil {
		log.Error().Err(err).Msg("generate scim token entropy failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "failed to generate token",
			"code":  "SCIM_TOKEN_ENTROPY_ERROR",
		})
	}
	rawToken := hex.EncodeToString(rawBytes) // 64-char hex string

	sum := sha256.Sum256([]byte(rawToken))
	tokenHash := hex.EncodeToString(sum[:])

	var expiresAt *time.Time
	if input.ExpiresInDays > 0 {
		t := time.Now().UTC().AddDate(0, 0, input.ExpiresInDays)
		expiresAt = &t
	}

	tok, err := h.service.repo.CreateSCIMToken(c.Request().Context(), orgID, input.Name, tokenHash, expiresAt)
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("create scim token failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "failed to create SCIM token",
			"code":  "SCIM_TOKEN_CREATE_ERROR",
		})
	}

	// Return the raw token exactly ONCE.  It will never be retrievable again.
	return c.JSON(http.StatusCreated, map[string]any{
		"id":         tok.ID,
		"name":       tok.Name,
		"token":      rawToken, // shown only once
		"created_at": tok.CreatedAt,
		"expires_at": tok.ExpiresAt,
	})
}

// RevokeSCIMToken handles DELETE /api/v1/admin/scim/tokens/:id.
func (h *Handler) RevokeSCIMToken(c echo.Context) error {
	orgID, _ := c.Get("org_id").(string)
	tokenID := c.Param("id")

	if err := h.service.repo.RevokeSCIMToken(c.Request().Context(), orgID, tokenID); err != nil {
		log.Error().Err(err).Str("token_id", tokenID).Msg("revoke scim token failed")
		return c.JSON(http.StatusNotFound, map[string]string{
			"error": "SCIM token not found or already revoked",
			"code":  "SCIM_TOKEN_NOT_FOUND",
		})
	}
	return c.JSON(http.StatusOK, map[string]string{"status": "revoked"})
}

// ─── S105-2 / Teil B: OIDC/Casdoor Config ────────────────────────────────────

// GetOrgOIDCConfig handles GET /api/v1/admin/org/oidc-config (B-5). The secret
// is never part of the answer.
func (h *Handler) GetOrgOIDCConfig(c echo.Context) error {
	orgID, _ := c.Get("org_id").(string)
	view, err := h.service.GetOIDCConfigView(c.Request().Context(), orgID)
	if err != nil {
		log.Error().Err(err).Str("org_id", orgID).Msg("get oidc config failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "failed to retrieve OIDC config",
			"code":  "ADMIN_OIDC_ERROR",
		})
	}
	return c.JSON(http.StatusOK, view)
}

// UpdateOrgOIDCConfigInput is the request body for PUT /api/v1/admin/org/oidc-config.
// client_secret may be empty when a configuration exists (the stored one stays).
// current_password or totp_code confirm the admin (B-10); neither is stored.
type UpdateOrgOIDCConfigInput struct {
	ProviderURL     string `json:"provider_url"     validate:"required,max=2048"`
	ClientID        string `json:"client_id"        validate:"required,max=512"`
	ClientSecret    string `json:"client_secret"    validate:"max=4096"`
	Enabled         bool   `json:"enabled"`
	JITProvisioning bool   `json:"jit_provisioning"`
	CurrentPassword string `json:"current_password" validate:"max=72"`
	TOTPCode        string `json:"totp_code"        validate:"max=16"`
}

// UpdateOrgOIDCConfig handles PUT /api/v1/admin/org/oidc-config — the only
// write path (create, change, enable, disable). Every call re-authenticates.
func (h *Handler) UpdateOrgOIDCConfig(c echo.Context) error {
	orgID, _ := c.Get("org_id").(string)
	userID, _ := c.Get("user_id").(string)
	var in UpdateOrgOIDCConfigInput
	if err := c.Bind(&in); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid input", "code": "ADMIN_BAD_REQUEST"})
	}
	if err := h.validate.Struct(in); err != nil {
		return c.JSON(http.StatusUnprocessableEntity, map[string]string{"error": httputil.HumanValidationError(err), "code": "ADMIN_VALIDATION_ERROR"})
	}
	view, err := h.service.SaveOIDCConfig(c.Request().Context(), orgID,
		OIDCActor{UserID: userID, IP: c.RealIP(), SessionStart: sessionStart(c)},
		// Same fields as the service input; only the tags differ.
		OIDCConfigInput(in))
	if err != nil {
		return oidcSaveError(c, orgID, err)
	}
	return c.JSON(http.StatusOK, view)
}

// sessionStart is the sign-in time of the calling session (auth.Claims.AuthTime,
// set by AuthMiddleware). Zero if unknown — re-authentication then accepts no
// TOTP, only a password.
func sessionStart(c echo.Context) time.Time {
	t, _ := c.Get("auth_time").(time.Time)
	return t
}

// oidcSaveError maps a SaveOIDCConfig error to the answer. Internal details go
// to the log only.
func oidcSaveError(c echo.Context, orgID string, err error) error {
	switch {
	case errors.Is(err, auth.ErrReauthNoFactor):
		return c.JSON(http.StatusForbidden, map[string]string{
			"error": "Ihr Konto hat kein Passwort. Richten Sie zuerst TOTP ein (Konto → Zwei-Faktor-Authentifizierung), dann können Sie diese Änderung bestätigen.",
			"code":  "reauth_totp_setup_required",
		})
	case errors.Is(err, auth.ErrReauthSessionTooOld):
		return c.JSON(http.StatusForbidden, map[string]string{
			"error": "Ihre Zwei-Faktor-Authentifizierung gilt für diese Bestätigung erst nach einer neuen Anmeldung. Bitte melden Sie sich ab und wieder an.",
			"code":  "reauth_relogin_required",
		})
	case errors.Is(err, auth.ErrReauthRequired):
		return c.JSON(http.StatusForbidden, map[string]string{
			"error": "Bitte bestätigen Sie die Änderung mit Ihrem aktuellen Passwort (Konten ohne Passwort: mit einem TOTP-Code).",
			"code":  "reauth_required",
		})
	case errors.Is(err, auth.ErrReauthLocked):
		// Same window as the login lockout (15 min); the client turns a 429
		// into "bitte N Sekunden warten" from this header.
		c.Response().Header().Set("Retry-After", "900")
		return c.JSON(http.StatusTooManyRequests, map[string]string{
			"error": "Zu viele Fehlversuche. Bitte in 15 Minuten erneut versuchen.",
			"code":  "reauth_locked",
		})
	case errors.Is(err, auth.ErrLockoutCheckUnavailable):
		return c.JSON(http.StatusServiceUnavailable, map[string]string{
			"error": "Bestätigung vorübergehend nicht möglich. Bitte gleich erneut versuchen.",
			"code":  "reauth_unavailable",
		})
	case errors.Is(err, ErrOIDCSecretRequired):
		return c.JSON(http.StatusUnprocessableEntity, map[string]string{
			"error": "Bei einer neuen Konfiguration oder geänderter Casdoor-URL muss das Client-Secret neu eingegeben werden.",
			"code":  "oidc_secret_required",
		})
	case errors.Is(err, ErrOIDCConcurrentCreate):
		return c.JSON(http.StatusConflict, map[string]string{
			"error": "Die Konfiguration wurde gerade gleichzeitig angelegt. Bitte die Seite neu laden und die Eingaben prüfen.",
			"code":  "oidc_config_conflict",
		})
	case errors.Is(err, ErrOIDCInvalidProviderURL):
		return c.JSON(http.StatusUnprocessableEntity, map[string]string{
			"error": "Die Casdoor-URL muss mit https:// beginnen (http:// nur für Adressen im eigenen Netz), einen Host haben und darf weder Zugangsdaten noch Parameter enthalten.",
			"code":  "ADMIN_VALIDATION_ERROR",
		})
	default:
		log.Error().Err(err).Str("org_id", orgID).Msg("update oidc config failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": "failed to update OIDC config", "code": "ADMIN_OIDC_ERROR"})
	}
}

// ─── S105-3: SAML Metadata URL fetch ─────────────────────────────────────────

// FetchSAMLMetadataInput is the request body for POST /admin/org/saml-config/fetch-metadata.
type FetchSAMLMetadataInput struct {
	URL string `json:"url" validate:"required,url"`
}

// FetchSAMLMetadata handles POST /api/v1/admin/org/saml-config/fetch-metadata.
// Fetches IdP metadata XML from a URL (max 512 KB, 10s timeout).
func (h *Handler) FetchSAMLMetadata(c echo.Context) error {
	var in FetchSAMLMetadataInput
	if err := c.Bind(&in); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "invalid input", "code": "ADMIN_BAD_REQUEST"})
	}
	if err := h.validate.Struct(in); err != nil {
		return c.JSON(http.StatusUnprocessableEntity, map[string]string{"error": err.Error(), "code": "ADMIN_VALIDATION_ERROR"})
	}

	xml, err := fetchMetadataFromURL(c.Request().Context(), in.URL)
	if err != nil {
		log.Error().Err(err).Msg("saml metadata fetch failed")
		// SA14-06: an unreachable/invalid IdP metadata URL is the admin's input
		// problem → 422, not 502; the raw fetch error (which may carry the
		// resolved internal IP the SSRF guard rejected) is never echoed.
		return c.JSON(http.StatusUnprocessableEntity, map[string]string{
			"error": "IdP-Metadaten konnten nicht geladen werden — URL prüfen (Details im Server-Log)",
			"code":  "ADMIN_SAML_FETCH_ERROR",
		})
	}
	return c.JSON(http.StatusOK, map[string]string{"metadata": xml})
}
