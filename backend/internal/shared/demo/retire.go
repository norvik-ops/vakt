// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package demo

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"
	"golang.org/x/crypto/bcrypt"
)

// The shared org older releases seeded on every start in demo mode. Its
// sign-in details were fixed and stood in the public source, so anyone could
// sign in to it as an admin. Both values come from the removed seed: slug AND
// name must match, so a real org that merely has the slug "demo" is never
// touched. There is no stronger marker — the old seed wrote nothing else that a
// person's own org could not also contain.
const (
	legacySharedSlug = "demo"
	legacySharedName = "Musterfirma GmbH"
	lockedSuffix     = " (Alt-Demo, Login gesperrt)"
)

// LockLegacySharedOrg makes the fixed sign-in of the shared demo org from older
// releases unusable. It runs on every start in demo mode and acts
// once: afterwards the org is renamed and no longer matches.
//
// For EVERY account of that org the password hash is replaced by the hash of a
// random value nobody knows, pw_version is raised and the refresh sessions are
// deleted — an account that also belongs to another org must lose the publicly
// known password as well. Only accounts with no other membership are also
// deactivated; a person who also works in a real org keeps the account and can
// set a new password through the reset flow.
//
// It locks instead of deleting, so an operator can still look at the data. An
// access token issued before this start can live out its TTL (at most 1 h) if
// Redis still holds the old pw_version; signing in with the fixed password is
// impossible from the first second.
//
// Returns the number of accounts whose password was replaced by this call.
func LockLegacySharedOrg(ctx context.Context, db *pgxpool.Pool) (int64, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("demo: lock shared org: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var userIDs []string
	// orgid-lint: global — sucht die Konten der einen geteilten Alt-Demo-Org per Slug und Name
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(array_agg(om.user_id::text), '{}')
		FROM org_members om
		JOIN organizations o ON o.id = om.org_id
		WHERE o.slug = $1 AND o.name = $2`,
		legacySharedSlug, legacySharedName).Scan(&userIDs); err != nil {
		return 0, fmt.Errorf("demo: lock shared org: members: %w", err)
	}
	if len(userIDs) == 0 {
		return 0, nil
	}

	var locked int64
	for _, id := range userIDs {
		hash, err := unusablePasswordHash()
		if err != nil {
			return 0, fmt.Errorf("demo: lock shared org: hash: %w", err)
		}
		// orgid-lint: global — users hat kein org_id; Ziel ist genau ein Konto der Alt-Org
		tag, err := tx.Exec(ctx, `
			UPDATE users
			SET password_hash = $2, pw_version = pw_version + 1, updated_at = NOW(),
			    is_active = is_active AND EXISTS (
			        SELECT 1 FROM org_members other
			        JOIN organizations o ON o.id = other.org_id
			        WHERE other.user_id = users.id
			          AND NOT (o.slug = $3 AND o.name = $4))
			WHERE id = $1::uuid`,
			id, hash, legacySharedSlug, legacySharedName)
		if err != nil {
			return 0, fmt.Errorf("demo: lock shared org: users: %w", err)
		}
		locked += tag.RowsAffected()
	}

	// Rename the org so the marker no longer matches: the next start finds
	// nothing, and an account whose owner has since set a new password through
	// the reset flow keeps it. Without this every restart would lock it again.
	// orgid-lint: global — benennt genau die eine Alt-Demo-Org um (Slug und Name)
	if _, err := tx.Exec(ctx, `UPDATE organizations SET name = $3, updated_at = NOW() WHERE slug = $1 AND name = $2`, //idempotent: exactly the row matched above, inside the same transaction
		legacySharedSlug, legacySharedName, legacySharedName+lockedSuffix); err != nil {
		return 0, fmt.Errorf("demo: lock shared org: rename: %w", err)
	}

	// The Redis copy of a refresh token stays until its TTL; POST /auth/refresh
	// also checks users.is_active, and the deactivated accounts are refused.
	// orgid-lint: global — widerruft die Refresh-Sitzungen genau dieser Konten
	if _, err := tx.Exec(ctx, `DELETE FROM refresh_sessions WHERE user_id = ANY($1::uuid[])`, //idempotent: 0 rows when the accounts had no session
		userIDs); err != nil {
		return 0, fmt.Errorf("demo: lock shared org: sessions: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("demo: lock shared org: commit: %w", err)
	}
	// No e-mail addresses or other account details in the log.
	log.Warn().Int64("accounts", locked).
		Msg("demo: sign-in of the shared demo org from older releases locked")
	return locked, nil
}

// unusablePasswordHash returns a bcrypt hash of 32 random bytes that are
// thrown away — a valid hash no password will ever match.
func unusablePasswordHash() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	h, err := bcrypt.GenerateFromPassword([]byte(hex.EncodeToString(raw)), bcrypt.DefaultCost)
	return string(h), err
}
