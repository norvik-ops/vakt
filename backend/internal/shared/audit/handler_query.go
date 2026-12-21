package audit

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/matharnica/vakt/internal/auth"
)

// ReadRoles are the roles that may read the audit log (decision of the owner,
// 2026-12-21). The log carries e-mail and IP addresses of every user and the
// old/new values of changes, so Viewer and SecurityAnalyst are excluded; the two
// auditor roles need it as audit evidence. cmd/api/routes.go mounts the group
// with auth.RequireRole(ReadRoles...); the handler checks again (authz
// invariant 1). Before, any org member could read it.
var ReadRoles = []string{"Admin", "AuditorReadOnly", "InternalAuditor"}

// MaxListOffset caps the offset of GET /audit-log. Without it a caller can make
// PostgreSQL walk and discard an arbitrary number of rows per request. The
// frontend's complete CSV export reads at most 50,000 entries in pages of
// MaxListLimit (frontend/src/hooks/useAuditLog.ts), so its last offset stays
// below the cap.
const MaxListOffset = 50_000

func callerMayRead(c echo.Context) bool {
	roles, _ := c.Get("roles").([]string)
	for _, r := range roles {
		for _, allowed := range ReadRoles {
			if r == allowed {
				return true
			}
		}
	}
	return false
}

// parseListFilters reads the query parameters. Unparsable values fall back to
// the defaults, as before; limit is capped at MaxListLimit. It reports false
// when offset exceeds MaxListOffset.
func parseListFilters(c echo.Context) (ListFilters, bool) {
	filters := ListFilters{Limit: 100}

	if raw := c.QueryParam("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			filters.Limit = min(n, MaxListLimit)
		}
	}

	if raw := c.QueryParam("offset"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			if n > MaxListOffset {
				return filters, false
			}
			filters.Offset = n
		}
	}

	if raw := c.QueryParam("from"); raw != "" {
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			filters.From = &t
		}
	}

	if raw := c.QueryParam("to"); raw != "" {
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			filters.To = &t
		}
	}

	// user_email: case-insensitive substring match.
	filters.UserEmail = c.QueryParam("user_email")
	// action: exact match.
	filters.Action = c.QueryParam("action")

	return filters, true
}

// RegisterRoutes registers the GET /audit-log endpoint on the supplied Echo group.
// The group must already be protected by auth middleware so that org_id is
// available, and should carry auth.RequireRole(ReadRoles...).
//
// Supported query params:
//
//	limit      int     — number of entries to return (default 100, max 500)
//	offset     int     — number of entries to skip (default 0, max 50,000; above → 400)
//	from       string  — RFC3339 timestamp; filter created_at >= from
//	to         string  — RFC3339 timestamp; filter created_at <= to
//	user_email string  — case-insensitive substring match on user_email
//	action     string  — exact match on action field
func RegisterRoutes(g *echo.Group, db *pgxpool.Pool) {
	g.GET("", func(c echo.Context) error {
		orgID, _ := c.Get("org_id").(string)
		if orgID == "" {
			return c.JSON(http.StatusUnauthorized, map[string]string{
				"error": "unauthorized",
				"code":  "AUTH_MISSING_ORG",
			})
		}
		if !callerMayRead(c) {
			return c.JSON(http.StatusForbidden, auth.InsufficientRoleResponse{
				Error:         "forbidden: requires role " + strings.Join(ReadRoles, " or "),
				Code:          "AUTH_INSUFFICIENT_ROLE",
				RequiredRoles: ReadRoles,
			})
		}

		filters, ok := parseListFilters(c)
		if !ok {
			return c.JSON(http.StatusBadRequest, map[string]string{
				"error": "offset must not exceed " + strconv.Itoa(MaxListOffset),
				"code":  "AUDIT_LOG_OFFSET_TOO_LARGE",
			})
		}

		result, err := List(c.Request().Context(), db, orgID, filters)
		if err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{
				"error": "failed to fetch audit log",
				"code":  "AUDIT_LOG_FETCH_FAILED",
			})
		}

		return c.JSON(http.StatusOK, result)
	})
}
