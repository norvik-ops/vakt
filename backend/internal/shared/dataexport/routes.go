package dataexport

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
)

// RegisterRoutes mounts the export endpoint on the provided group.
// g should already be a protected (auth-required) group restricted to ExportRole —
// e.g. protected.Group("/export", auth.RequireRole(ExportRole)). The handler checks
// the role again, so a mount without the middleware still answers 403.
// version is the running Vakt version, recorded in the archive's meta.json.
func RegisterRoutes(g *echo.Group, db *pgxpool.Pool, version string) {
	g.GET("", ExportHandler(db, version))
	g.GET("/full", ExportHandler(db, version))
}
