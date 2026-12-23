package admin

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"

	"github.com/matharnica/vakt/internal/auth"
	siemSvc "github.com/matharnica/vakt/internal/services/siem"
	"github.com/matharnica/vakt/internal/shared/platform/features"
)

// Register mounts admin routes under g.  All routes require the "Admin" role.
//
// mfaSensitive enforces a TOTP step-up on write routes when the org opted into
// require_mfa_sensitive_calls (S131-R-H24). It skips safe methods, so admin GETs
// are unaffected; pass a no-op if step-up is not wired.
func Register(g *echo.Group, h *Handler, health *HealthHandler, db *pgxpool.Pool, rdb *redis.Client, mfaSensitive echo.MiddlewareFunc) {
	// No IP allowlist here: sharedmw.AdminIPAllowlist() hangs once on the whole
	// protected tree (cmd/api/routes.go) and covers every /admin route, including
	// the ones registered outside this package. Re-mounting it per sub-group is
	// what let its coverage drift to 48 of 59 routes in the first place — a
	// repetition looks like coverage and is really a second place to keep in sync.
	admin := g.Group("/admin", auth.RequireRole("Admin"), mfaSensitive)
	admin.GET("/health", health.HandleHealth)
	admin.GET("/audit-logs", h.ListAuditLogs)

	// SIEM export endpoints
	siem := NewSIEMHandler(db)
	admin.GET("/audit-log/export.cef", siem.ExportCEF)
	admin.GET("/audit-log/export.syslog", siem.ExportSyslog)

	// GET /users and PATCH /users/:id/role are NOT registered here — they'd
	// be shadowed anyway by usermgmt.RegisterRoutes's later registration on
	// the identical /admin path (Echo lets the last registration silently
	// win on an exact path collision). usermgmt's versions are the real
	// implementation (last-admin protection, session revocation on
	// downgrade); this package used to carry a dead, less-safe duplicate.
	admin.POST("/users", h.CreateUser) // S105-1: direct creation, no SMTP
	// POST /users/invite is gone (story sso-lauffaehig G-6e): it created users
	// rows with is_active = FALSE — the same state SCIM leaves after a
	// deactivation. Invitations go through usermgmt's /admin/invitations only.
	admin.GET("/modules", h.ListModules)

	// Notification channel management
	admin.GET("/notifications/channels", h.ListNotificationChannels)
	admin.POST("/notifications/channels", h.CreateNotificationChannel)
	admin.DELETE("/notifications/channels/:id", h.DeleteNotificationChannel)

	// Current org info + trust center settings
	admin.GET("/org", h.GetCurrentOrg)
	admin.PUT("/org", h.UpdateOrg) // S121-D3 (C6): org branding (logo) save
	admin.PUT("/trust-center", h.UpdateTrustCenter)

	// Org security policy (MFA enforcement, etc.)
	admin.GET("/org/security", h.GetOrgSecurity)
	admin.PUT("/org/security", h.UpdateOrgSecurity)

	// Per-org AI model selection (S32-3 ADR-0024)
	admin.GET("/org/ai-settings", h.GetOrgAISettings)
	admin.PUT("/org/ai-settings", h.UpdateOrgAISettings)

	// Per-org SMTP configuration (DB-backed, password encrypted with master key)
	admin.GET("/org/smtp", h.GetOrgSMTPSettings)
	admin.PUT("/org/smtp", h.UpdateOrgSMTPSettings)

	// Per-org backup configuration (DB-backed, secrets encrypted with master key)
	admin.GET("/org/backup-config", h.GetOrgBackupConfig)
	admin.PUT("/org/backup-config", h.UpdateOrgBackupConfig)

	// Per-org guided backup destination (DB-backed, config encrypted with master key)
	admin.GET("/org/backup-dest", h.GetOrgBackupDest)
	admin.PUT("/org/backup-dest", h.UpdateOrgBackupDest)

	// Per-org LDAP/AD configuration (DB-backed, bind password encrypted with master key)
	admin.GET("/org/ldap", h.GetOrgLDAPConfig)
	admin.PUT("/org/ldap", h.UpdateOrgLDAPConfig)
	admin.POST("/org/ldap/test", h.TestOrgLDAPConnection)
	admin.POST("/org/ldap/sync", h.SyncOrgLDAP)

	// Per-org IP allowlist + MFA-for-sensitive-calls (S21-5, S21-6). Community
	// since 2026-12-06 (Story zuschnitt-community-pro, Paket 4): until then both
	// toggles hung on FeatureAPI, while the enforcement (sharedmw.OrgIPAllowlist,
	// sharedmw.RequireMFASensitive in cmd/api/routes.go) never checked a license.
	// A security baseline behind a paywall is the wrong cut; the Admin role on
	// this group is the only gate. API keys themselves stay Pro (apikeys).
	admin.GET("/org/security-ext", h.GetOrgSecurityExtensions)
	admin.PUT("/org/ip-allowlist", h.UpdateOrgIPAllowlist)
	admin.PUT("/org/mfa-sensitive", h.UpdateOrgMFASensitive)

	// Per-user module permissions (GET is Community; PUT requires Pro)
	admin.GET("/users/:user_id/permissions", h.Permissions.GetPermissions)
	admin.PUT("/users/:user_id/permissions", h.Permissions.UpdatePermissions, features.Require(features.FeatureGranularPermissions))

	// Security events dashboard + account unlock
	sec := NewSecurityHandler(db, rdb)
	admin.GET("/security-events", sec.GetSecurityEvents)
	admin.DELETE("/accounts/:email/unlock", sec.UnlockAccount)

	// Pro-gated SIEM config
	siemH := siemSvc.NewHandler(siemSvc.NewService(db))
	admin.GET("/org/siem", siemH.GetSIEMConfig, features.Require(features.FeatureSIEM))
	admin.PUT("/org/siem", siemH.UpdateSIEMConfig, features.Require(features.FeatureSIEM))
	admin.POST("/org/siem/test", siemH.TestForward, features.Require(features.FeatureSIEM))

	// SAML direct SP config — Pro feature (S105-4: moved from CE in v0.17.0)
	admin.GET("/org/saml-config", h.GetOrgSAMLConfig, features.Require(features.FeatureSAMLAuth))
	admin.PUT("/org/saml-config", h.UpdateOrgSAMLConfig, features.Require(features.FeatureSAMLAuth))
	admin.POST("/org/saml-config/regenerate-cert", h.RegenerateSAMLCert, features.Require(features.FeatureSAMLAuth))
	admin.POST("/org/saml-config/fetch-metadata", h.FetchSAMLMetadata, features.Require(features.FeatureSAMLAuth))

	// Pro: OIDC/Casdoor config in DB (S105-2). Since Teil B the login reads it,
	// so PUT is the ONLY write path and re-authenticates every time (story
	// sso-lauffaehig B-10). DELETE /org/oidc-config is gone: it disabled the
	// configuration without re-authentication, audit entry, admin mail or a new
	// version — PUT with enabled=false does the same with all four.
	admin.GET("/org/oidc-config", h.GetOrgOIDCConfig, features.Require(features.FeatureSSO))
	// API keys are refused: the change is confirmed with the person's own factor.
	admin.PUT("/org/oidc-config", h.UpdateOrgOIDCConfig, features.Require(features.FeatureSSO), auth.RequireSession())

	// Pro-gated SCIM token management (S21-4)
	admin.GET("/scim/tokens", h.ListSCIMTokens, features.Require(features.FeatureSCIMProvisioning))
	admin.POST("/scim/tokens", h.CreateSCIMToken, features.Require(features.FeatureSCIMProvisioning))
	admin.DELETE("/scim/tokens/:id", h.RevokeSCIMToken, features.Require(features.FeatureSCIMProvisioning))

}
