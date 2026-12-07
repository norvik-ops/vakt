package setup

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/go-playground/validator/v10"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"
	"golang.org/x/crypto/bcrypt"

	"github.com/matharnica/vakt/internal/shared/httputil"
	"github.com/matharnica/vakt/internal/shared/password"
)

// Handler holds HTTP handler methods for the setup endpoints.
type Handler struct {
	db       *pgxpool.Pool
	validate *validator.Validate
	demoMode bool
}

// WithDemoMode marks the instance as the public demo (VAKT_DEMO=true). There
// the first-run setup never applies: visitors get ephemeral orgs, and POST
// /setup is refused by the demo guard. Without this the login page of a fresh
// demo instance would redirect every visitor to a setup form that cannot be
// submitted.
func (h *Handler) WithDemoMode(on bool) *Handler {
	h.demoMode = on
	return h
}

// NewHandler constructs a setup Handler.
func NewHandler(db *pgxpool.Pool) *Handler {
	return &Handler{
		db:       db,
		validate: validator.New(),
	}
}

// SetupInput is the request body for POST /api/v1/setup.
type SetupInput struct {
	OrgName       string `json:"org_name"        validate:"required,min=2,max=120"`
	AdminEmail    string `json:"admin_email"     validate:"required,email"`
	AdminPassword string `json:"admin_password"  validate:"required,min=10,max=72"`
	SMTPHost      string `json:"smtp_host"`
	SMTPPort      string `json:"smtp_port"`
}

// SetupResponse is returned on successful first-run setup.
type SetupResponse struct {
	OrgID   string `json:"org_id"`
	UserID  string `json:"user_id"`
	Message string `json:"message"`
}

// StatusResponse is returned by GET /api/v1/setup/status.
type StatusResponse struct {
	Complete bool `json:"setup_complete"`
}

// GetStatus handles GET /api/v1/setup/status.
// It returns whether initial setup has been completed, allowing the frontend
// to decide whether to redirect the user to /setup.
func (h *Handler) GetStatus(c echo.Context) error {
	if h.demoMode {
		return c.JSON(http.StatusOK, StatusResponse{Complete: true})
	}
	complete, err := IsSetupComplete(c.Request().Context(), h.db)
	if err != nil {
		log.Error().Err(err).Msg("setup status check failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "failed to check setup status",
			"code":  "SETUP_STATUS_ERROR",
		})
	}
	return c.JSON(http.StatusOK, StatusResponse{Complete: complete})
}

// PostSetup handles POST /api/v1/setup.
// It is idempotent-safe: returns 409 if setup is already complete.
func (h *Handler) PostSetup(c echo.Context) error {
	ctx := c.Request().Context()

	// Guard: reject if already initialised.
	complete, err := IsSetupComplete(ctx, h.db)
	if err != nil {
		log.Error().Err(err).Msg("setup status check failed")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "failed to check setup status",
			"code":  "SETUP_STATUS_ERROR",
		})
	}
	if complete {
		return c.JSON(http.StatusConflict, map[string]string{
			"error": "setup has already been completed",
			"code":  "SETUP_ALREADY_COMPLETE",
		})
	}

	var input SetupInput
	if err := c.Bind(&input); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{
			"error": "invalid request body",
			"code":  "SETUP_BAD_REQUEST",
		})
	}
	if err := h.validate.Struct(input); err != nil {
		return c.JSON(http.StatusUnprocessableEntity, map[string]string{
			"error": httputil.HumanValidationError(err),
			"code":  "SETUP_VALIDATION_ERROR",
		})
	}

	if err := validateSetupPassword(input.AdminPassword); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{
			"error": err.Error(),
			"code":  "AUTH_WEAK_PASSWORD",
		})
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(input.AdminPassword), 12)
	if err != nil {
		log.Error().Err(err).Msg("hash password")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "internal error",
			"code":  "SETUP_INTERNAL_ERROR",
		})
	}

	tx, err := h.db.Begin(ctx)
	if err != nil {
		log.Error().Err(err).Msg("begin transaction")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "internal error",
			"code":  "SETUP_INTERNAL_ERROR",
		})
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback(ctx)
		}
	}()

	// Insert organization.
	slug := slugify(input.OrgName)
	var orgID string
	err = tx.QueryRow(ctx, `
		INSERT INTO organizations (name, slug)
		VALUES ($1, $2)
		RETURNING id::text`,
		input.OrgName, slug,
	).Scan(&orgID)
	if err != nil {
		log.Error().Err(err).Msg("insert organization")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "failed to create organization",
			"code":  "SETUP_ORG_ERROR",
		})
	}

	// Insert admin user. role='admin' explicitly: this is the instance's founding
	// admin (Admin org_members role below). The users.role default is 'viewer' since
	// migration 249, so relying on it here would lock the very first admin out of the
	// admin surface (usermgmt.requireAdmin reads users.role) — the D24-1 split-brain.
	var userID string
	err = tx.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, display_name, role)
		VALUES ($1, $2, 'Admin', 'admin')
		RETURNING id::text`,
		input.AdminEmail, string(hash),
	).Scan(&userID)
	if err != nil {
		log.Error().Err(err).Msg("insert admin user")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "failed to create admin user",
			"code":  "SETUP_USER_ERROR",
		})
	}

	// Lookup Admin role.
	var roleID string
	err = tx.QueryRow(ctx, `SELECT id::text FROM roles WHERE name = 'Admin'`).Scan(&roleID)
	if err != nil {
		log.Error().Err(err).Msg("lookup admin role")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "admin role not found — ensure migrations have run",
			"code":  "SETUP_ROLE_ERROR",
		})
	}

	// Link admin user to org.
	_, err = tx.Exec(ctx, `
		INSERT INTO org_members (org_id, user_id, role_id)
		VALUES ($1::uuid, $2::uuid, $3::uuid)`,
		orgID, userID, roleID,
	)
	if err != nil {
		log.Error().Err(err).Msg("insert org member")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "failed to assign admin role",
			"code":  "SETUP_MEMBER_ERROR",
		})
	}

	if err = tx.Commit(ctx); err != nil {
		log.Error().Err(err).Msg("commit transaction")
		return c.JSON(http.StatusInternalServerError, map[string]string{
			"error": "internal error",
			"code":  "SETUP_INTERNAL_ERROR",
		})
	}

	log.Info().
		Str("org_id", orgID).
		Str("user_id", userID).
		Str("org_name", input.OrgName).
		Msg("first-run setup complete")

	return c.JSON(http.StatusCreated, SetupResponse{
		OrgID:   orgID,
		UserID:  userID,
		Message: fmt.Sprintf("Setup complete. Organization %q created with admin account.", input.OrgName),
	})
}

// Register attaches setup routes to the provided Echo group.
//
// The two routes have very different call patterns and must not share one limit
// (R1-SA18-03): GET /status is polled by the frontend on every page load to
// decide whether to show the setup wizard, while POST is the one-shot org
// creation. The group's limiter is sized for the polling read; the strict
// write limiter is applied to POST only, via postLimiter. Mounting both under a
// single 5/5min limiter starved /status (the frontend swallows its errors with
// an empty .catch), which silently disabled the setup switch. postLimiter may be
// nil (then POST carries the group limiter only).
func Register(g *echo.Group, h *Handler, postLimiter echo.MiddlewareFunc) {
	g.GET("/status", h.GetStatus)
	if postLimiter != nil {
		g.POST("", h.PostSetup, postLimiter)
	} else {
		g.POST("", h.PostSetup)
	}
}

// validateSetupPassword enforces the canonical Vakt password policy. It
// delegates to the shared package so setup, auth, admin and usermgmt all apply
// the identical rule set (R1-W7C-N2). Previously this held a private copy whose
// special-character set diverged from the canonical one.
func validateSetupPassword(pw string) error {
	return password.ValidateStrength(pw)
}

// slugify converts a display name to a URL-safe slug.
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
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	return strings.Trim(s, "-")
}
