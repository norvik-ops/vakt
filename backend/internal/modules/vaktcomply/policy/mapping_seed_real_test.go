// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package policy

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/db"
)

// TestSeedFrameworkMappings_RealDB belegt den Start-Seeder gegen die echte Datenbank:
// auf leerer Tabelle schreibt er genau den Katalog (N Zeilen), ein zweiter Lauf schreibt
// nichts Neues, und keiner der Läufe liefert einen Fehler — also nimmt die Tabelle jede Zeile
// an (Check-Constraint mapping_type, UNIQUE-Schlüssel, Parallel-unnest).
//
// Läuft in einer Transaktion, die am Ende zurückgerollt wird: Die globale Tabelle der
// geteilten Test-DB bleibt unverändert.
//
// Was es NICHT prüft: dass cmd/api/routes.go den Seeder beim Start aufruft.
func TestSeedFrameworkMappings_RealDB(t *testing.T) {
	url := os.Getenv("VAKT_DB_URL")
	if url == "" {
		t.Skip("VAKT_DB_URL not set — dieser Test braucht eine migrierte Postgres (CI setzt sie)")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })

	_, err = tx.Exec(ctx, `DELETE FROM ck_framework_control_mappings`)
	require.NoError(t, err)

	repo := &Repository{q: db.New(tx)}
	rows := globalMappingCatalogue()
	require.NotEmpty(t, rows)

	first, err := seedGlobalMappings(ctx, repo, rows)
	require.NoError(t, err)
	require.Equal(t, int64(len(rows)), first, "leere Tabelle: jede Katalogzeile wird geschrieben")

	second, err := seedGlobalMappings(ctx, repo, rows)
	require.NoError(t, err)
	require.Zero(t, second, "zweiter Lauf: nichts Neues, ON CONFLICT DO NOTHING")

	var count int64
	require.NoError(t, tx.QueryRow(ctx, `SELECT count(*) FROM ck_framework_control_mappings`).Scan(&count))
	require.Equal(t, int64(len(rows)), count)
	t.Logf("Katalog: %d Zeilen in 1 Statement; zweiter Lauf: %d neu", first, second)
}
