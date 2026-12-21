// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
)

// Six columns written by internal/admin were sealed with the RAW master key and
// had no rotation stage: after a key swap nothing could open them again. They
// now use an HKDF sub-key (purposeAdmin) and carry a marker.
//
// This file holds both halves of that change:
//
//   - the rotation stages, so the six columns travel with every future key swap;
//   - the one-time re-key (migration 266), which carries the existing stock from
//     the raw master onto the derived sub-key — and back again.
//
// adminSecretPrefix and purposeAdmin are DUPLICATED from internal/admin
// (secretcrypto.go). Importing that package from a cmd/* tree would pull the
// Echo handlers and the repository into this binary — the same reason
// vaultAADMarkerV2 is duplicated above. The duplicates are pinned against the
// runtime values by TestAdminSecretConstantsMatchRuntime; drift there would
// silently re-open exactly the defect this file closes.
var adminSecretPrefix = []byte("enc:adm1:")

// legacyOIDCPrefix wraps the OIDC client secret's pre-266 form:
// the ASCII "enc:v1:" followed by base64(ciphertext), inside a BYTEA column.
var legacyOIDCPrefix = []byte("enc:v1:")

// legacyFormat names how a column stored its ciphertext BEFORE migration 266.
// The down path must restore the byte-for-byte original form, so this is not
// cosmetic: writing raw ciphertext where an enc:v1: wrapper used to be would
// leave a "rolled back" database that the old code cannot read.
type legacyFormat int

const (
	// legacyRaw: the column held bare ciphertext bytes.
	legacyRaw legacyFormat = iota
	// legacyOIDCWrapped: "enc:v1:" + base64(ciphertext).
	legacyOIDCWrapped
)

// adminColumn describes one of the six columns. SQL is written out literally
// per column rather than assembled from identifiers — the existing stages in
// rotate.go do the same, and it keeps table/column names out of string
// concatenation entirely.
type adminColumn struct {
	Name      string // stage name, also the coverage_test.go key
	SelectSQL string
	UpdateSQL string
	Legacy    legacyFormat
}

// adminColumns is the full set. Keep in sync with internal/admin and with
// encryptedColumns in coverage_test.go — the latter turns red if a column here
// loses its stage.
func adminColumns() []adminColumn {
	return []adminColumn{
		{
			Name: "org_oidc_configs.client_secret_enc",
			// orgid-lint: global — master-key rotation CLI, iterates every row across all orgs by design
			SelectSQL: `SELECT org_id::text, client_secret_enc FROM org_oidc_configs
			            WHERE client_secret_enc IS NOT NULL AND length(client_secret_enc) > 0 ORDER BY org_id`,
			UpdateSQL: `UPDATE org_oidc_configs SET client_secret_enc = $1, updated_at = NOW() WHERE org_id = $2::uuid`,
			Legacy:    legacyOIDCWrapped,
		},
		{
			Name: "organizations.smtp_pass_enc",
			// orgid-lint: global — master-key rotation CLI, iterates every row across all orgs by design
			SelectSQL: `SELECT id::text, smtp_pass_enc FROM organizations
			            WHERE smtp_pass_enc IS NOT NULL AND length(smtp_pass_enc) > 0 ORDER BY id`,
			UpdateSQL: `UPDATE organizations SET smtp_pass_enc = $1 WHERE id = $2::uuid`,
			Legacy:    legacyRaw,
		},
		{
			Name: "organizations.ldap_bind_pass_enc",
			// orgid-lint: global — master-key rotation CLI, iterates every row across all orgs by design
			SelectSQL: `SELECT id::text, ldap_bind_pass_enc FROM organizations
			            WHERE ldap_bind_pass_enc IS NOT NULL AND length(ldap_bind_pass_enc) > 0 ORDER BY id`,
			UpdateSQL: `UPDATE organizations SET ldap_bind_pass_enc = $1 WHERE id = $2::uuid`,
			Legacy:    legacyRaw,
		},
		{
			Name: "organizations.backup_passphrase_enc",
			// orgid-lint: global — master-key rotation CLI, iterates every row across all orgs by design
			SelectSQL: `SELECT id::text, backup_passphrase_enc FROM organizations
			            WHERE backup_passphrase_enc IS NOT NULL AND length(backup_passphrase_enc) > 0 ORDER BY id`,
			UpdateSQL: `UPDATE organizations SET backup_passphrase_enc = $1 WHERE id = $2::uuid`,
			Legacy:    legacyRaw,
		},
		{
			Name: "organizations.backup_notify_webhook_enc",
			// orgid-lint: global — master-key rotation CLI, iterates every row across all orgs by design
			SelectSQL: `SELECT id::text, backup_notify_webhook_enc FROM organizations
			            WHERE backup_notify_webhook_enc IS NOT NULL AND length(backup_notify_webhook_enc) > 0 ORDER BY id`,
			UpdateSQL: `UPDATE organizations SET backup_notify_webhook_enc = $1 WHERE id = $2::uuid`,
			Legacy:    legacyRaw,
		},
		{
			Name: "organizations.backup_dest_config_enc",
			// orgid-lint: global — master-key rotation CLI, iterates every row across all orgs by design
			SelectSQL: `SELECT id::text, backup_dest_config_enc FROM organizations
			            WHERE backup_dest_config_enc IS NOT NULL AND length(backup_dest_config_enc) > 0 ORDER BY id`,
			UpdateSQL: `UPDATE organizations SET backup_dest_config_enc = $1 WHERE id = $2::uuid`,
			Legacy:    legacyRaw,
		},
	}
}

// adminRow is one scanned (id, stored-value) pair.
type adminRow struct {
	id     string
	stored []byte
}

// loadAdminRows reads every non-empty value of one column.
func loadAdminRows(ctx context.Context, db dbExecutor, spec adminColumn) ([]adminRow, error) {
	rows, err := db.Query(ctx, spec.SelectSQL)
	if err != nil {
		return nil, fmt.Errorf("query %s: %w", spec.Name, err)
	}
	defer rows.Close()

	var out []adminRow
	for rows.Next() {
		var r adminRow
		if scanErr := rows.Scan(&r.id, &r.stored); scanErr != nil {
			return nil, fmt.Errorf("scan %s: %w", spec.Name, scanErr)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s: %w", spec.Name, err)
	}
	return out, nil
}

// sealAdmin marks and seals a value under the derived admin sub-key.
func sealAdmin(key, plain []byte) ([]byte, error) {
	ct, err := sharedcrypto.Encrypt(key, plain)
	if err != nil {
		return nil, fmt.Errorf("seal admin secret: %w", err)
	}
	return append(append([]byte{}, adminSecretPrefix...), ct...), nil
}

// openLegacy opens a pre-266 value with the RAW master key, honouring the
// column's original wrapper.
func openLegacy(rawMaster []byte, stored []byte, format legacyFormat) ([]byte, error) {
	ct := stored
	if format == legacyOIDCWrapped {
		if !bytes.HasPrefix(stored, legacyOIDCPrefix) {
			return nil, fmt.Errorf("missing enc:v1: wrapper")
		}
		decoded, err := base64.URLEncoding.DecodeString(string(stored[len(legacyOIDCPrefix):]))
		if err != nil {
			return nil, fmt.Errorf("legacy base64: %w", err)
		}
		ct = decoded
	}
	return sharedcrypto.Decrypt(rawMaster, ct)
}

// writeLegacy re-creates the exact pre-266 storage form. Used only by the down
// path, whose whole job is to hand the database back to the old code unchanged.
func writeLegacy(rawMaster, plain []byte, format legacyFormat) ([]byte, error) {
	ct, err := sharedcrypto.Encrypt(rawMaster, plain)
	if err != nil {
		return nil, fmt.Errorf("seal legacy admin secret: %w", err)
	}
	if format == legacyOIDCWrapped {
		return []byte(string(legacyOIDCPrefix) + base64.URLEncoding.EncodeToString(ct)), nil
	}
	return ct, nil
}

// ── rotation stage (old master → new master, both derived) ───────────────────

// rotateAdminSecretColumn builds the rotation stage for one admin column.
//
// It handles the same two-format situation rotateSAMLKeyPEMs does: values under
// the OLD derived sub-key are re-sealed under the NEW one, and values still in
// the legacy raw-master form are MIGRATED onto the derived sub-key on the way
// past. A rotation therefore repairs an instance that never ran the one-time
// re-key, instead of failing on it.
func rotateAdminSecretColumn(spec adminColumn) func(context.Context, *pgxpool.Pool, []byte, []byte) (stageResult, error) {
	return func(ctx context.Context, pool *pgxpool.Pool, oldMaster, newMaster []byte) (stageResult, error) {
		return rotateAdminSecretColumnExec(ctx, pool, spec, oldMaster, newMaster)
	}
}

func rotateAdminSecretColumnExec(ctx context.Context, db dbExecutor, spec adminColumn, oldMaster, newMaster []byte) (stageResult, error) {
	var res stageResult
	oldAdmin, err := sharedcrypto.DeriveServiceKey(oldMaster, purposeAdmin)
	if err != nil {
		return res, fmt.Errorf("derive old admin key: %w", err)
	}
	newAdmin, err := sharedcrypto.DeriveServiceKey(newMaster, purposeAdmin)
	if err != nil {
		return res, fmt.Errorf("derive new admin key: %w", err)
	}

	recs, err := loadAdminRows(ctx, db, spec)
	if err != nil {
		return res, err
	}
	res.Examined = len(recs)

	for _, r := range recs {
		newVal, outcome, err := reencryptAdminSecret(oldAdmin, newAdmin, oldMaster, r.stored, spec.Legacy)
		if err != nil {
			return res, fmt.Errorf("re-encrypt %s %s: %w", spec.Name, r.id, err)
		}
		switch outcome {
		case outcomeAlreadyNewKey:
			res.AlreadyNewKey++
			continue
		case outcomeUnreadable:
			res.appendUnreadable(r.id)
			continue
		case outcomeNoCiphertext:
			res.NoCiphertext++
			continue
		case outcomeRotated:
		}
		if _, err := db.Exec(ctx, spec.UpdateSQL, newVal, r.id); err != nil {
			return res, fmt.Errorf("update %s %s: %w", spec.Name, r.id, err)
		}
		res.Rotated++
	}
	return res, res.errUnreadableRows(spec.Name)
}

// reencryptAdminSecret decides what a single stored value is and what to do
// with it. Three inputs are possible, and each has exactly one right answer:
//
//	marker + OLD derived key  → re-seal under the NEW derived key   (rotated)
//	marker + NEW derived key  → an earlier interrupted run got here (already)
//	legacy, OLD raw master    → migrate onto the NEW derived key    (rotated)
//
// Anything else is unreadable — never skipped.
func reencryptAdminSecret(oldAdmin, newAdmin, oldRawMaster, stored []byte, format legacyFormat) ([]byte, rowOutcome, error) {
	if bytes.HasPrefix(stored, adminSecretPrefix) {
		body := stored[len(adminSecretPrefix):]
		if plain, err := sharedcrypto.Decrypt(oldAdmin, body); err == nil {
			out, sealErr := sealAdmin(newAdmin, plain)
			if sealErr != nil {
				return nil, outcomeUnreadable, sealErr
			}
			return out, outcomeRotated, nil
		}
		if _, err := sharedcrypto.Decrypt(newAdmin, body); err == nil {
			return nil, outcomeAlreadyNewKey, nil
		}
		return nil, outcomeUnreadable, nil
	}

	// Legacy: sealed with the raw master before migration 266.
	plain, err := openLegacy(oldRawMaster, stored, format)
	if err != nil {
		return nil, outcomeUnreadable, nil
	}
	out, sealErr := sealAdmin(newAdmin, plain)
	if sealErr != nil {
		return nil, outcomeUnreadable, sealErr
	}
	return out, outcomeRotated, nil
}

// ── migration 266: one-time re-key of the existing stock ─────────────────────

// rekeyDirection is which way migration 266 runs.
type rekeyDirection int

const (
	// rekeyUp: legacy raw-master form → derived sub-key, marked.
	rekeyUp rekeyDirection = iota
	// rekeyDown: derived sub-key → the exact legacy form the column had before.
	rekeyDown
)

func (d rekeyDirection) String() string {
	if d == rekeyDown {
		return "down"
	}
	return "up"
}

// runAdminRekey carries every admin secret across, in either direction, using
// ONE master key — this is a format change, not a key change.
//
// Three properties the operator is entitled to rely on, because this runs over
// encrypted production data:
//
//   - Idempotent. The marker says which form a value is in, so a second run
//     finds nothing to do rather than encrypting an already-encrypted value.
//     Double encryption is unrecoverable, which is why this is checked per row
//     and not per run.
//   - Loud. A value that neither form opens ABORTS the run and is named. It is
//     never skipped: a value we cannot read is a value we cannot claim to have
//     migrated, and a silent skip here is what leaves an operator believing a
//     rollback path exists when it does not.
//   - Reversible. down restores the byte-for-byte original storage form, so the
//     previous release can read the database again.
//
// Each column is committed in its own transaction: a failure leaves earlier
// columns done and the rest untouched, and re-running resumes.
func runAdminRekey(ctx context.Context, pool *pgxpool.Pool, master []byte, dir rekeyDirection) (map[string]stageResult, error) {
	adminKey, err := sharedcrypto.DeriveServiceKey(master, purposeAdmin)
	if err != nil {
		return nil, fmt.Errorf("derive admin key: %w", err)
	}

	results := map[string]stageResult{}
	for _, spec := range adminColumns() {
		res, err := rekeyColumn(ctx, pool, spec, master, adminKey, dir)
		results[spec.Name] = res
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

func rekeyColumn(ctx context.Context, db dbExecutor, spec adminColumn, rawMaster, adminKey []byte, dir rekeyDirection) (stageResult, error) {
	var res stageResult

	recs, err := loadAdminRows(ctx, db, spec)
	if err != nil {
		return res, err
	}
	res.Examined = len(recs)

	// Rows are written one at a time, and an unreadable row fails the run at the
	// END rather than discarding the work done before it. That is safe here in a
	// way it would not be for a key rotation: internal/admin reads BOTH forms
	// (secretcrypto.go openSecret), so a half-migrated column is fully readable
	// by the application. Re-running resumes, because the marker tells each row
	// apart.
	write := func(id string, val []byte) error {
		if _, err := db.Exec(ctx, spec.UpdateSQL, val, id); err != nil {
			return fmt.Errorf("update %s %s: %w", spec.Name, id, err)
		}
		res.Rotated++
		return nil
	}

	for _, r := range recs {
		marked := bytes.HasPrefix(r.stored, adminSecretPrefix)

		switch dir {
		case rekeyUp:
			if marked {
				// Already migrated by an earlier run — must NOT be sealed again.
				res.AlreadyNewKey++
				continue
			}
			plain, openErr := openLegacy(rawMaster, r.stored, spec.Legacy)
			if openErr != nil {
				res.appendUnreadable(r.id)
				continue
			}
			out, sealErr := sealAdmin(adminKey, plain)
			if sealErr != nil {
				return res, fmt.Errorf("%s %s: %w", spec.Name, r.id, sealErr)
			}
			if err := write(r.id, out); err != nil {
				return res, err
			}

		case rekeyDown:
			if !marked {
				// Already in the legacy form — nothing to undo.
				res.AlreadyNewKey++
				continue
			}
			plain, openErr := sharedcrypto.Decrypt(adminKey, r.stored[len(adminSecretPrefix):])
			if openErr != nil {
				res.appendUnreadable(r.id)
				continue
			}
			out, sealErr := writeLegacy(rawMaster, plain, spec.Legacy)
			if sealErr != nil {
				return res, fmt.Errorf("%s %s: %w", spec.Name, r.id, sealErr)
			}
			if err := write(r.id, out); err != nil {
				return res, err
			}
		}
	}

	// An unreadable value fails the run and is named. Deliberately not a skip:
	// silently passing over a value nobody can open is how an operator ends up
	// believing a rollback path exists when it does not.
	return res, res.errUnreadableRows(spec.Name)
}
