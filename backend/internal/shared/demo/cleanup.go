// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package demo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/shared/demoseed"
)

// DefaultSessionLifetime is how long an ephemeral demo org lives unless
// VAKT_DEMO_SESSION_HOURS says otherwise — the value the code always used.
const DefaultSessionLifetime = 4 * time.Hour

// MaxSessionLifetime caps VAKT_DEMO_SESSION_HOURS. The UI tells every visitor
// „wird nach 4 Stunden gelöscht"; a longer setting would make that promise
// false, so it is cut back. Raising it means changing the UI text too.
const MaxSessionLifetime = 4 * time.Hour

// SessionLifetimeFromHours turns VAKT_DEMO_SESSION_HOURS into a lifetime:
// values <= 0 give the default, values above the cap are cut to the cap.
func SessionLifetimeFromHours(hours int) time.Duration {
	if hours <= 0 {
		return DefaultSessionLifetime
	}
	d := time.Duration(hours) * time.Hour
	if d > MaxSessionLifetime {
		log.Warn().Int("hours", hours).Dur("cap", MaxSessionLifetime).
			Msg("VAKT_DEMO_SESSION_HOURS above the lifetime the demo UI promises — capped")
		return MaxSessionLifetime
	}
	return d
}

// CleanupInterval is how often the API process looks for expired demo orgs.
// An org is therefore gone at most lifetime + 10 min after it was created.
const CleanupInterval = 10 * time.Minute

// ephemeralSlugPattern is demoseed.EphemeralSlugPattern. Tighter than LIKE
// 'demo-%' on purpose: an org a person named "demo-gmbh" is not a visitor session.
const ephemeralSlugPattern = demoseed.EphemeralSlugPattern

// CleanupResult says what one cleanup pass removed.
type CleanupResult struct {
	Orgs         int
	Users        int64
	UploadDirs   int
	OrphanedDirs int
}

// CleanupExpired removes every ephemeral demo org older than maxAge — the
// database rows (cascading from organizations), the member accounts (users has
// no org_id, so they do not cascade), and the uploaded files under uploadDir.
// Afterwards it sweeps upload directories whose org no longer exists, which
// catches files left behind by a pass that died between commit and delete.
//
// Runs only in demo mode. It never touches an org whose slug is not an
// ephemeral demo slug.
func CleanupExpired(ctx context.Context, db *pgxpool.Pool, uploadDir string, maxAge time.Duration) (CleanupResult, error) {
	var res CleanupResult

	// orgid-lint: global — Demo-Aufraeumen ueber alle ephemeren Demo-Orgs der Instanz
	rows, err := db.Query(ctx, `
		SELECT id::text FROM organizations
		WHERE slug ~ $1 AND created_at < NOW() - make_interval(secs => $2)`,
		ephemeralSlugPattern, maxAge.Seconds())
	if err != nil {
		return res, fmt.Errorf("demo cleanup: list expired orgs: %w", err)
	}
	var orgIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return res, fmt.Errorf("demo cleanup: scan org: %w", err)
		}
		orgIDs = append(orgIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, fmt.Errorf("demo cleanup: list expired orgs: %w", err)
	}

	var errs []error
	for _, orgID := range orgIDs {
		users, err := purgeOrg(ctx, db, orgID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		res.Orgs++
		res.Users += users
		res.UploadDirs += removeOrgUploads(uploadDir, orgID)
	}

	orphans, err := sweepOrphanedUploads(ctx, db, uploadDir)
	if err != nil {
		errs = append(errs, err)
	}
	res.OrphanedDirs = orphans

	if res.Orgs > 0 || res.OrphanedDirs > 0 {
		log.Info().Int("orgs", res.Orgs).Int64("users", res.Users).
			Int("upload_dirs", res.UploadDirs).Int("orphaned_dirs", res.OrphanedDirs).
			Msg("demo cleanup: expired demo sessions removed")
	}
	return res, errors.Join(errs...)
}

// purgeOrg deletes one demo org and the accounts that belonged only to it, in
// one transaction. The org goes first: every table that references users
// without ON DELETE CASCADE carries an org_id and is emptied by the org
// cascade, so the user delete afterwards finds no references left.
func purgeOrg(ctx context.Context, db *pgxpool.Pool, orgID string) (int64, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("demo cleanup: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var memberIDs []string
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(array_agg(user_id::text), '{}') FROM org_members WHERE org_id = $1::uuid`,
		orgID).Scan(&memberIDs); err != nil {
		return 0, fmt.Errorf("demo cleanup: members of %s: %w", orgID, err)
	}
	// orgid-lint: global — loescht die Org selbst; Zielzeile ist per id bestimmt
	if _, err := tx.Exec(ctx, `DELETE FROM organizations WHERE id = $1::uuid AND slug ~ $2`, //idempotent: 0 rows when another API replica removed the org first
		orgID, ephemeralSlugPattern); err != nil {
		return 0, fmt.Errorf("demo cleanup: delete org %s: %w", orgID, err)
	}
	// orgid-lint: global — users hat kein org_id; nur Konten ohne verbleibende Mitgliedschaft
	tag, err := tx.Exec(ctx, `
		DELETE FROM users u
		WHERE u.id = ANY($1::uuid[])
		  AND NOT EXISTS (SELECT 1 FROM org_members om WHERE om.user_id = u.id)`,
		memberIDs)
	if err != nil {
		return 0, fmt.Errorf("demo cleanup: delete users of %s: %w", orgID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("demo cleanup: commit %s: %w", orgID, err)
	}
	return tag.RowsAffected(), nil
}

// orgUploadDirs are the per-org upload locations Vakt Comply writes to:
// evidence attachments (EvidenceFileService) and the older per-org layout the
// audit package still reads.
func orgUploadDirs(uploadDir, orgID string) []string {
	return []string{
		filepath.Join(uploadDir, "evidence", orgID),
		filepath.Join(uploadDir, orgID),
	}
}

func removeOrgUploads(uploadDir, orgID string) int {
	if uploadDir == "" {
		return 0
	}
	removed := 0
	for _, dir := range orgUploadDirs(uploadDir, orgID) {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			log.Warn().Err(err).Str("org_id", orgID).Msg("demo cleanup: could not remove upload dir")
			continue
		}
		removed++
	}
	return removed
}

// sweepOrphanedUploads removes per-org upload directories (named by a UUID)
// whose org no longer exists. Directories with other names are left alone.
func sweepOrphanedUploads(ctx context.Context, db *pgxpool.Pool, uploadDir string) (int, error) {
	if uploadDir == "" {
		return 0, nil
	}
	removed := 0
	for _, parent := range []string{filepath.Join(uploadDir, "evidence"), uploadDir} {
		entries, err := os.ReadDir(parent)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return removed, fmt.Errorf("demo cleanup: read %s: %w", parent, err)
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			if _, err := uuid.Parse(entry.Name()); err != nil {
				continue
			}
			var exists bool
			// orgid-lint: global — prueft nur, ob die Org zu einem Upload-Ordner noch existiert
			if err := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM organizations WHERE id = $1::uuid)`,
				entry.Name()).Scan(&exists); err != nil {
				return removed, fmt.Errorf("demo cleanup: org lookup: %w", err)
			}
			if exists {
				continue
			}
			if err := os.RemoveAll(filepath.Join(parent, entry.Name())); err != nil {
				log.Warn().Err(err).Str("dir", entry.Name()).Msg("demo cleanup: could not remove orphaned upload dir")
				continue
			}
			removed++
		}
	}
	return removed, nil
}

// RunCleanupLoop runs CleanupExpired every CleanupInterval until ctx ends. It
// runs in the API process because that is the process with the upload volume
// mounted (docker-compose.yml: only `api` mounts uploads_data).
func RunCleanupLoop(ctx context.Context, db *pgxpool.Pool, uploadDir string, lifetime time.Duration) {
	tick := time.NewTicker(CleanupInterval)
	defer tick.Stop()
	for {
		if _, err := CleanupExpired(ctx, db, uploadDir, lifetime); err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("demo cleanup failed")
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
