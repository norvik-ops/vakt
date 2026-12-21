// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
)

// dbExecutor is the subset of pgxpool.Pool the rotation stages need.  Tests
// can inject a thin in-memory implementation that drives the same SQL via a
// real Postgres (testcontainers) without re-importing the pool type.
type dbExecutor interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// rowOutcome classifies what happened to a single row.  There must never be a
// fourth, unnamed outcome ("silently did nothing") — that is the defect class
// this type exists to make impossible.
type rowOutcome int

const (
	// outcomeRotated: decrypted with the OLD key, re-encrypted under the NEW one.
	outcomeRotated rowOutcome = iota
	// outcomeAlreadyNewKey: the row already decrypts with the NEW key.  An
	// earlier run of this same rotation got here before it stopped, so the row
	// needs no work and re-running is safe (see "Resumability" in main.go).
	outcomeAlreadyNewKey
	// outcomeUnreadable: neither key opens the value.  We do not know what it
	// is, so we cannot claim it was rotated.  Never skipped — always counted,
	// named, and fatal for the run.
	outcomeUnreadable
	// outcomeNoCiphertext: the row was examined and provably holds nothing to
	// rotate (a known cloud provider whose encrypted sub-field is absent or
	// empty).  Distinct from "unreadable": here we DO know there is no secret.
	outcomeNoCiphertext
)

// stageResult is the honest tally of one rotation stage.  Examined is the
// denominator: without it, "rotated: 0" is indistinguishable from "there was
// nothing to do" and from "we skipped every row".
type stageResult struct {
	Examined      int
	Rotated       int
	AlreadyNewKey int
	Unreadable    int
	// NoCiphertext counts rows that were examined and provably carry nothing to
	// rotate (e.g. a known cloud provider whose encrypted sub-field is absent or
	// empty).  It exists so that every examined row lands in exactly one bucket.
	NoCiphertext int
	// UnreadableIDs names the offending rows so the operator can inspect them
	// instead of grepping a log for warnings.  Capped by appendUnreadable.
	UnreadableIDs []string
}

// balanced reports whether every examined row landed in exactly one bucket.
// A stage that loses a row here is silently dropping work — the very defect
// class this file was rewritten to make impossible.  Asserted in main.go and
// pinned by TestStageResultBucketsAreExhaustive.
func (r stageResult) balanced() bool {
	return r.Examined == r.Rotated+r.AlreadyNewKey+r.Unreadable+r.NoCiphertext
}

// maxNamedUnreadable caps the row IDs carried in the error message.  The count
// stays exact; only the enumeration is truncated.
const maxNamedUnreadable = 20

func (r *stageResult) appendUnreadable(id string) {
	r.Unreadable++
	if len(r.UnreadableIDs) < maxNamedUnreadable {
		r.UnreadableIDs = append(r.UnreadableIDs, id)
	}
}

// errUnreadableRows reports rows that neither key could open.  Returning an
// error instead of logging a warning and moving on is the whole point: a value
// we cannot read is a value we cannot prove we rotated.
func (r *stageResult) errUnreadableRows(table string) error {
	if r.Unreadable == 0 {
		return nil
	}
	shown := strings.Join(r.UnreadableIDs, ", ")
	if r.Unreadable > len(r.UnreadableIDs) {
		shown += fmt.Sprintf(", … (%d weitere)", r.Unreadable-len(r.UnreadableIDs))
	}
	return fmt.Errorf(
		"%s: %d of %d rows decrypt with NEITHER the old nor the new key — "+
			"not rotated, and deliberately not skipped; inspect these rows: %s",
		table, r.Unreadable, r.Examined, shown)
}

// reencryptRow decrypts rowCT with oldKey and re-encrypts under newKey, for the
// marker-less (no Associated Data) stores.
//
// It probes the NEW key on failure so that re-running an interrupted rotation is
// a no-op for rows that already made it across, rather than reporting them as
// unreadable.  That distinction is what lets the tool be resumable and strict at
// the same time.
func reencryptRow(oldKey, newKey, rowCT []byte) ([]byte, rowOutcome, error) {
	if plain, err := sharedcrypto.Decrypt(oldKey, rowCT); err == nil {
		newCT, encErr := sharedcrypto.Encrypt(newKey, plain)
		if encErr != nil {
			return nil, outcomeUnreadable, fmt.Errorf("re-encrypt: %w", encErr)
		}
		return newCT, outcomeRotated, nil
	}
	if _, err := sharedcrypto.Decrypt(newKey, rowCT); err == nil {
		return nil, outcomeAlreadyNewKey, nil
	}
	return nil, outcomeUnreadable, nil
}

// vaultAADMarkerV2 is the wire marker ADR-0059 puts in front of context-bound
// ciphertexts.  The Vault module is archived (docs/stories/module-archivieren.md),
// but its so_secrets rows stay in the database; rotation keeps re-encrypting them
// so a restored module can still read them.  The marker and the AAD formula are
// pinned by vault_format_test.go — drift here would silently re-open exactly the
// bug this file fixes.
var vaultAADMarkerV2 = []byte("enc:v2:")

// vaultSecretAAD mirrors the archived vaktvault.SecretAAD — the Associated Data binding a
// secret's ciphertext to its (org, secret row) context.
func vaultSecretAAD(orgID, secretID string) []byte {
	return []byte(orgID + ":" + secretID)
}

// reencryptVaultSecret rotates one so_secrets row, honouring BOTH storage
// formats ADR-0059 allows in that column:
//
//	enc:v2:<nonce|ct+tag>  — sealed with AAD = "<org_id>:<secret_id>"
//	<nonce|ct+tag>         — legacy, marker-less, sealed without AAD
//
// The old code called crypto.Decrypt, which opens an enc:v2: value with aad=nil.
// The GCM tag check therefore failed for every context-bound secret, the row was
// treated as "already rotated" and skipped — leaving every Vault secret readable
// under the OLD master key after a run that reported success.
//
// Legacy rows are UPGRADED to enc:v2: instead of being rewritten marker-less:
// the rotation rewrites the row anyway and both org_id and secret_id are known
// here, which is precisely ADR-0059's lazy-upgrade trigger ("beim nächsten
// Write").  Every reader of so_secrets.encrypted_value goes through
// DecryptWithAAD with this same AAD (GetSecret and the share-link reveal), so
// the upgrade is transparent to them — checked before choosing this.
func reencryptVaultSecret(oldProjectKey, newProjectKey, rowCT, aad []byte) ([]byte, rowOutcome, error) {
	bound := bytes.HasPrefix(rowCT, vaultAADMarkerV2)

	// Path 1: the value as stored, under the OLD key.
	var plain []byte
	var err error
	if bound {
		plain, err = sharedcrypto.DecryptWithAAD(oldProjectKey, rowCT, aad)
	} else {
		plain, err = sharedcrypto.Decrypt(oldProjectKey, rowCT)
	}
	if err == nil {
		// Write back context-bound: preserved for v2, upgraded for legacy.
		newCT, encErr := sharedcrypto.EncryptWithAAD(newProjectKey, plain, aad)
		if encErr != nil {
			return nil, outcomeUnreadable, fmt.Errorf("re-encrypt vault secret: %w", encErr)
		}
		return newCT, outcomeRotated, nil
	}

	// Path 2: already carried across by an earlier, interrupted run?
	if bound {
		if _, e := sharedcrypto.DecryptWithAAD(newProjectKey, rowCT, aad); e == nil {
			return nil, outcomeAlreadyNewKey, nil
		}
	} else if _, e := sharedcrypto.Decrypt(newProjectKey, rowCT); e == nil {
		return nil, outcomeAlreadyNewKey, nil
	}

	return nil, outcomeUnreadable, nil
}

// rotateVaultSecrets re-encrypts every so_secrets row.  Vault uses a TWO-stage
// HKDF:
//
//	master --HKDF("vakt-vault-v1")--> vaultKey
//	vaultKey --DeriveProjectKey(projectID)--> projectKey
//	AES-256-GCM(projectKey, plaintext) --> encrypted_value
//
// Per row we must therefore derive the per-project key for both the old and
// new master.  The project_id lives one JOIN away via so_environments.
func rotateVaultSecrets(ctx context.Context, pool *pgxpool.Pool, oldMaster, newMaster []byte) (stageResult, error) {
	return rotateVaultSecretsExec(ctx, pool, oldMaster, newMaster)
}

func rotateVaultSecretsExec(ctx context.Context, db dbExecutor, oldMaster, newMaster []byte) (stageResult, error) {
	var res stageResult
	oldVault, err := sharedcrypto.DeriveServiceKey(oldMaster, purposeVault)
	if err != nil {
		return res, fmt.Errorf("derive old vault key: %w", err)
	}
	newVault, err := sharedcrypto.DeriveServiceKey(newMaster, purposeVault)
	if err != nil {
		return res, fmt.Errorf("derive new vault key: %w", err)
	}

	// org_id is selected because it is half of the Associated Data (ADR-0059);
	// without it an enc:v2: value cannot be opened at all.
	// orgid-lint: global — rotate-key admin tool intentionally re-encrypts ALL secrets across all orgs
	rows, err := db.Query(ctx, `
		SELECT s.id::text, s.org_id::text, e.project_id::text, s.encrypted_value
		FROM so_secrets s
		JOIN so_environments e ON e.id = s.environment_id
		ORDER BY s.id`)
	if err != nil {
		return res, fmt.Errorf("query so_secrets: %w", err)
	}
	type record struct {
		id, orgID, projectID string
		ct                   []byte
	}
	var recs []record
	for rows.Next() {
		var r record
		if scanErr := rows.Scan(&r.id, &r.orgID, &r.projectID, &r.ct); scanErr != nil {
			rows.Close()
			return res, fmt.Errorf("scan so_secrets: %w", scanErr)
		}
		recs = append(recs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, fmt.Errorf("iterate so_secrets: %w", err)
	}
	res.Examined = len(recs)

	for _, r := range recs {
		oldProjectKey, err := sharedcrypto.DeriveProjectKey(oldVault, r.projectID)
		if err != nil {
			return res, fmt.Errorf("derive old project key (%s): %w", r.projectID, err)
		}
		newProjectKey, err := sharedcrypto.DeriveProjectKey(newVault, r.projectID)
		if err != nil {
			return res, fmt.Errorf("derive new project key (%s): %w", r.projectID, err)
		}
		aad := vaultSecretAAD(r.orgID, r.id)
		newCT, outcome, err := reencryptVaultSecret(oldProjectKey, newProjectKey, r.ct, aad)
		if err != nil {
			return res, fmt.Errorf("re-encrypt so_secrets %s: %w", r.id, err)
		}
		switch outcome {
		case outcomeAlreadyNewKey:
			res.AlreadyNewKey++
			continue
		case outcomeUnreadable:
			res.appendUnreadable(r.id)
			continue
		case outcomeRotated:
		}
		// orgid-lint: global — rotate-key: updates by PK after decrypting with per-project key derived from old master
		if _, err := db.Exec(ctx,
			`UPDATE so_secrets SET encrypted_value = $1, updated_at = now() WHERE id = $2::uuid`,
			newCT, r.id,
		); err != nil {
			return res, fmt.Errorf("update so_secrets %s: %w", r.id, err)
		}
		res.Rotated++
	}
	return res, res.errUnreadableRows("so_secrets.encrypted_value")
}

// rotateTOTPSecrets handles the per-user TOTP seed table.  Single-stage HKDF
// purpose, scoped to the enabled set so we don't touch disabled rows that
// might intentionally hold legacy ciphertext.
func rotateTOTPSecrets(ctx context.Context, pool *pgxpool.Pool, oldMaster, newMaster []byte) (stageResult, error) {
	return rotateColumnByServiceKey(ctx, pool, oldMaster, newMaster, purposeTOTP, columnRotation{
		Table:        "totp_secrets",
		SelectSQL:    `SELECT user_id::text, secret FROM totp_secrets WHERE enabled = true ORDER BY user_id`,
		UpdateSQL:    `UPDATE totp_secrets SET secret = $1, updated_at = now() WHERE user_id = $2::uuid`,
		IDColumnName: "user_id",
		HexEncoded:   true, // totp_secrets.secret is TEXT storing hex(ciphertext)
	})
}

func rotateAlertChannelURLs(ctx context.Context, pool *pgxpool.Pool, oldMaster, newMaster []byte) (stageResult, error) {
	return rotateColumnByServiceKey(ctx, pool, oldMaster, newMaster, purposeAlert, columnRotation{
		Table: "notification_channels (url_encrypted)",
		// orgid-lint: global — master-key rotation CLI, iterates every row across all orgs by design
		SelectSQL:    `SELECT id::text, url_encrypted FROM notification_channels WHERE url_encrypted IS NOT NULL ORDER BY id`,
		UpdateSQL:    `UPDATE notification_channels SET url_encrypted = $1 WHERE id = $2::uuid`,
		IDColumnName: "id",
	})
}

func rotateAlertChannelHMACs(ctx context.Context, pool *pgxpool.Pool, oldMaster, newMaster []byte) (stageResult, error) {
	return rotateColumnByServiceKey(ctx, pool, oldMaster, newMaster, purposeAlert, columnRotation{
		Table: "notification_channels (hmac_secret_encrypted)",
		// orgid-lint: global — master-key rotation CLI, iterates every row across all orgs by design
		SelectSQL:    `SELECT id::text, hmac_secret_encrypted FROM notification_channels WHERE hmac_secret_encrypted IS NOT NULL ORDER BY id`,
		UpdateSQL:    `UPDATE notification_channels SET hmac_secret_encrypted = $1 WHERE id = $2::uuid`,
		IDColumnName: "id",
	})
}

// rotateGitHubAccessTokens reads the hex-encoded TEXT column, decrypts the
// bytes, re-encrypts under the new key, and writes the hex-encoded
// ciphertext back.  Special-cased because every other encrypted column is
// stored as raw BYTEA.
func rotateGitHubAccessTokens(ctx context.Context, pool *pgxpool.Pool, oldMaster, newMaster []byte) (stageResult, error) {
	return rotateGitHubAccessTokensExec(ctx, pool, oldMaster, newMaster)
}

func rotateGitHubAccessTokensExec(ctx context.Context, db dbExecutor, oldMaster, newMaster []byte) (stageResult, error) {
	var res stageResult
	oldKey, err := sharedcrypto.DeriveServiceKey(oldMaster, purposeGithub)
	if err != nil {
		return res, fmt.Errorf("derive old github key: %w", err)
	}
	newKey, err := sharedcrypto.DeriveServiceKey(newMaster, purposeGithub)
	if err != nil {
		return res, fmt.Errorf("derive new github key: %w", err)
	}

	// orgid-lint: global — master-key rotation CLI, iterates every row across all orgs by design
	rows, err := db.Query(ctx,
		`SELECT id::text, access_token FROM integrations_github WHERE access_token IS NOT NULL AND access_token != '' ORDER BY id`)
	if err != nil {
		return res, fmt.Errorf("query integrations_github: %w", err)
	}
	type record struct {
		id       string
		tokenHex string
	}
	var recs []record
	for rows.Next() {
		var r record
		if scanErr := rows.Scan(&r.id, &r.tokenHex); scanErr != nil {
			rows.Close()
			return res, fmt.Errorf("scan integrations_github: %w", scanErr)
		}
		recs = append(recs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, fmt.Errorf("iterate integrations_github: %w", err)
	}
	res.Examined = len(recs)

	for _, r := range recs {
		ctBytes, err := hex.DecodeString(r.tokenHex)
		if err != nil {
			// Not hex means we cannot even reach the ciphertext — an unreadable
			// row, not a skippable one.
			res.appendUnreadable(r.id)
			continue
		}
		newCT, outcome, err := reencryptRow(oldKey, newKey, ctBytes)
		if err != nil {
			return res, fmt.Errorf("re-encrypt integrations_github %s: %w", r.id, err)
		}
		switch outcome {
		case outcomeAlreadyNewKey:
			res.AlreadyNewKey++
			continue
		case outcomeUnreadable:
			res.appendUnreadable(r.id)
			continue
		case outcomeRotated:
		}
		newHex := hex.EncodeToString(newCT)
		// orgid-lint: global — master-key rotation CLI, iterates every row across all orgs by design
		if _, err := db.Exec(ctx,
			`UPDATE integrations_github SET access_token = $1, updated_at = now() WHERE id = $2::uuid`,
			newHex, r.id,
		); err != nil {
			return res, fmt.Errorf("update integrations_github %s: %w", r.id, err)
		}
		res.Rotated++
	}
	return res, res.errUnreadableRows("integrations_github.access_token")
}

// rotateSAMLKeyPEMs handles two cases in one pass:
//
//  1. Rows encrypted under the new HKDF-derived saml key — standard re-encrypt
//     with the new HKDF-derived saml key.
//  2. Legacy rows encrypted under the *raw* old master key (pre-ADR-0038).
//     The fallback path decrypts with the raw old master and re-encrypts
//     with the new HKDF-derived key.  After rotate-key, the SP can drop the
//     raw-master path in saml_direct.go.
//
// errRowSkipped is returned internally to distinguish "neither path
// decrypted" from "we successfully migrated a legacy row".
var errRowSkipped = errors.New("row could not be decrypted with any known key")

func rotateSAMLKeyPEMs(ctx context.Context, pool *pgxpool.Pool, oldMaster, newMaster []byte) (stageResult, error) {
	return rotateSAMLKeyPEMsExec(ctx, pool, oldMaster, newMaster)
}

func rotateSAMLKeyPEMsExec(ctx context.Context, db dbExecutor, oldMaster, newMaster []byte) (stageResult, error) {
	var res stageResult
	oldSAMLKey, err := sharedcrypto.DeriveServiceKey(oldMaster, purposeSAML)
	if err != nil {
		return res, fmt.Errorf("derive old saml key: %w", err)
	}
	newSAMLKey, err := sharedcrypto.DeriveServiceKey(newMaster, purposeSAML)
	if err != nil {
		return res, fmt.Errorf("derive new saml key: %w", err)
	}

	rows, err := db.Query(ctx, `
		SELECT org_id::text, key_pem
		FROM org_saml_configs
		WHERE key_pem IS NOT NULL AND length(key_pem) > 0
		ORDER BY org_id`)
	if err != nil {
		return res, fmt.Errorf("query org_saml_configs: %w", err)
	}
	type record struct {
		orgID string
		ct    []byte
	}
	var recs []record
	for rows.Next() {
		var r record
		var ct []byte
		if scanErr := rows.Scan(&r.orgID, &ct); scanErr != nil {
			rows.Close()
			return res, fmt.Errorf("scan org_saml_configs: %w", scanErr)
		}
		r.ct = ct
		recs = append(recs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, fmt.Errorf("iterate org_saml_configs: %w", err)
	}
	res.Examined = len(recs)

	for _, r := range recs {
		newCT, migrated, err := reencryptSAMLRow(oldSAMLKey, oldMaster, newSAMLKey, r.ct)
		if err != nil {
			if errors.Is(err, errRowSkipped) {
				// Resumability: a row already under the new key is done, not broken.
				if _, e := sharedcrypto.Decrypt(newSAMLKey, r.ct); e == nil {
					res.AlreadyNewKey++
					continue
				}
				res.appendUnreadable(r.orgID)
				continue
			}
			return res, fmt.Errorf("re-encrypt org_saml_configs %s: %w", r.orgID, err)
		}
		if _, err := db.Exec(ctx,
			`UPDATE org_saml_configs SET key_pem = $1, updated_at = now() WHERE org_id = $2::uuid`,
			newCT, r.orgID,
		); err != nil {
			return res, fmt.Errorf("update org_saml_configs %s: %w", r.orgID, err)
		}
		if migrated {
			log.Info().Str("org_id", r.orgID).Msg("saml: migrated legacy raw-master ciphertext to HKDF-derived key")
		}
		res.Rotated++
	}
	return res, res.errUnreadableRows("org_saml_configs.key_pem")
}

// reencryptSAMLRow attempts the HKDF path first; on failure it tries the
// legacy raw-master path, sets `migrated=true` and re-encrypts under the
// HKDF-derived new key.  Returns errRowSkipped when neither path works.
func reencryptSAMLRow(oldSAMLKey, oldRawMaster, newSAMLKey, ct []byte) ([]byte, bool, error) {
	if plain, err := sharedcrypto.Decrypt(oldSAMLKey, ct); err == nil {
		newCT, encErr := sharedcrypto.Encrypt(newSAMLKey, plain)
		if encErr != nil {
			return nil, false, encErr
		}
		return newCT, false, nil
	}
	if plain, err := sharedcrypto.Decrypt(oldRawMaster, ct); err == nil {
		newCT, encErr := sharedcrypto.Encrypt(newSAMLKey, plain)
		if encErr != nil {
			return nil, false, encErr
		}
		return newCT, true, nil
	}
	return nil, false, errRowSkipped
}

// webhookSecretPrefix tags ciphertexts stored in webhooks.secret. Same
// constant value as internal/shared/platform/webhooks/service.go; kept
// duplicated here to avoid importing the runtime package from a cmd/* tree.
const webhookSecretPrefix = "enc:v1:"

// rotateWebhookSecrets rotates the enc:v1:-prefixed TEXT values in
// webhooks.secret. Legacy plaintext rows (no prefix) are skipped — they
// were already migrated at API boot time (see ADR-0043's boot hook).
// Skipping prevents the tool from accidentally encrypting a plaintext row
// under the NEW key while the rest of the database still uses the OLD.
func rotateWebhookSecrets(ctx context.Context, pool *pgxpool.Pool, oldMaster, newMaster []byte) (stageResult, error) {
	return rotateWebhookSecretsExec(ctx, pool, oldMaster, newMaster)
}

func rotateWebhookSecretsExec(ctx context.Context, db dbExecutor, oldMaster, newMaster []byte) (stageResult, error) {
	var res stageResult
	oldKey, err := sharedcrypto.DeriveServiceKey(oldMaster, purposeWebhook)
	if err != nil {
		return res, fmt.Errorf("derive old webhook key: %w", err)
	}
	newKey, err := sharedcrypto.DeriveServiceKey(newMaster, purposeWebhook)
	if err != nil {
		return res, fmt.Errorf("derive new webhook key: %w", err)
	}
	// orgid-lint: global — master-key rotation CLI, iterates every row across all orgs by design
	rows, err := db.Query(ctx, `
		SELECT id::text, secret FROM webhooks
		WHERE secret LIKE 'enc:v1:%' ORDER BY id`)
	if err != nil {
		return res, fmt.Errorf("query webhooks: %w", err)
	}
	type record struct {
		id, stored string
	}
	var recs []record
	for rows.Next() {
		var r record
		if scanErr := rows.Scan(&r.id, &r.stored); scanErr != nil {
			rows.Close()
			return res, fmt.Errorf("scan webhooks: %w", scanErr)
		}
		recs = append(recs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, fmt.Errorf("iterate webhooks: %w", err)
	}
	res.Examined = len(recs)

	for _, r := range recs {
		b64 := r.stored[len(webhookSecretPrefix):]
		ctBytes, err := base64.URLEncoding.DecodeString(b64)
		if err != nil {
			res.appendUnreadable(r.id)
			continue
		}
		newCT, outcome, err := reencryptRow(oldKey, newKey, ctBytes)
		if err != nil {
			return res, fmt.Errorf("re-encrypt webhooks %s: %w", r.id, err)
		}
		switch outcome {
		case outcomeAlreadyNewKey:
			res.AlreadyNewKey++
			continue
		case outcomeUnreadable:
			res.appendUnreadable(r.id)
			continue
		case outcomeRotated:
		}
		newStored := webhookSecretPrefix + base64.URLEncoding.EncodeToString(newCT)
		// orgid-lint: global — master-key rotation CLI, iterates every row across all orgs by design
		if _, err := db.Exec(ctx, `UPDATE webhooks SET secret = $1 WHERE id = $2::uuid`, newStored, r.id); err != nil {
			return res, fmt.Errorf("update webhooks %s: %w", r.id, err)
		}
		res.Rotated++
	}
	return res, res.errUnreadableRows("webhooks.secret")
}

// cloudEncryptedField maps each supported cloud provider to the JSONB sub-
// field that carries hex-encoded AES-256-GCM ciphertext.  Keep in sync with
// the service-side writers in internal/shared/platform/integrations/cloud.
//
// AWS: secret_access_key — Encrypt(masterKey, plaintext_secret) → hex
// Azure: client_secret — Encrypt(masterKey, plaintext_client_secret) → hex
//
// Adding a future provider (GCP, OCI, …) only requires appending an entry
// here.  Empty string means "this provider has no encrypted sub-field".
var cloudEncryptedField = map[string]string{
	"aws":   "secret_access_key",
	"azure": "client_secret",
}

// rotateCloudIntegrations walks every cloud_integrations row, finds the
// provider-specific encrypted sub-field in the JSONB config, decrypts it
// with the OLD cloud key, re-encrypts with the NEW one, and writes the
// new JSONB back.
//
// A provider that is NOT in cloudEncryptedField is reported as unreadable, not
// skipped: we cannot prove its config carries no ciphertext, so we must not
// claim the row was rotated.  cloud_integrations.provider currently permits 13
// values (see the CHECK constraint) while this map covers two — the remaining
// eleven are a known, deliberately loud coverage gap, not an oversight.
func rotateCloudIntegrations(ctx context.Context, pool *pgxpool.Pool, oldMaster, newMaster []byte) (stageResult, error) {
	return rotateCloudIntegrationsExec(ctx, pool, oldMaster, newMaster)
}

func rotateCloudIntegrationsExec(ctx context.Context, db dbExecutor, oldMaster, newMaster []byte) (stageResult, error) {
	var res stageResult
	oldKey, err := sharedcrypto.DeriveServiceKey(oldMaster, purposeCloud)
	if err != nil {
		return res, fmt.Errorf("derive old cloud key: %w", err)
	}
	newKey, err := sharedcrypto.DeriveServiceKey(newMaster, purposeCloud)
	if err != nil {
		return res, fmt.Errorf("derive new cloud key: %w", err)
	}

	// orgid-lint: global — master-key rotation CLI, iterates every row across all orgs by design
	rows, err := db.Query(ctx, `
		SELECT id::text, provider, config::text
		FROM cloud_integrations
		ORDER BY id`)
	if err != nil {
		return res, fmt.Errorf("query cloud_integrations: %w", err)
	}
	type record struct {
		id, provider, configJSON string
	}
	var recs []record
	for rows.Next() {
		var r record
		if scanErr := rows.Scan(&r.id, &r.provider, &r.configJSON); scanErr != nil {
			rows.Close()
			return res, fmt.Errorf("scan cloud_integrations: %w", scanErr)
		}
		recs = append(recs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, fmt.Errorf("iterate cloud_integrations: %w", err)
	}
	res.Examined = len(recs)

	for _, r := range recs {
		field, ok := cloudEncryptedField[r.provider]
		if !ok || field == "" {
			// We do not know where this provider keeps its ciphertext, so we
			// cannot assert there is none. Loud, not silent.
			res.appendUnreadable(r.id + " (provider=" + r.provider + ", not in cloudEncryptedField)")
			continue
		}
		newCfgJSON, outcome, err := reencryptCloudConfig(r.configJSON, field, oldKey, newKey)
		if err != nil {
			return res, fmt.Errorf("re-encrypt cloud_integrations %s: %w", r.id, err)
		}
		switch outcome {
		case outcomeAlreadyNewKey:
			res.AlreadyNewKey++
			continue
		case outcomeUnreadable:
			res.appendUnreadable(r.id + " (provider=" + r.provider + ", field=" + field + ")")
			continue
		case outcomeNoCiphertext:
			res.NoCiphertext++
			continue
		case outcomeRotated:
		}
		// orgid-lint: global — master-key rotation CLI, iterates every row across all orgs by design
		if _, err := db.Exec(ctx,
			`UPDATE cloud_integrations SET config = $1::jsonb, updated_at = now() WHERE id = $2::uuid`,
			newCfgJSON, r.id,
		); err != nil {
			return res, fmt.Errorf("update cloud_integrations %s: %w", r.id, err)
		}
		res.Rotated++
	}
	return res, res.errUnreadableRows("cloud_integrations.config")
}

// reencryptCloudConfig parses a JSONB config blob, rotates the named encrypted
// sub-field, and returns the re-marshalled JSON together with the outcome.
//
// "Sub-field absent or empty" (outcomeNoCiphertext) and "sub-field present but
// unreadable" (outcomeUnreadable) used to collapse into one silent skip. They
// are opposites: the first is proof that there is nothing to rotate, the second
// is proof that we failed to rotate something.
func reencryptCloudConfig(configJSON, field string, oldKey, newKey []byte) (string, rowOutcome, error) {
	var cfg map[string]any
	if err := json.Unmarshal([]byte(configJSON), &cfg); err != nil {
		return "", outcomeUnreadable, fmt.Errorf("parse config json: %w", err)
	}
	raw, ok := cfg[field]
	if !ok {
		return "", outcomeNoCiphertext, nil
	}
	hexStr, ok := raw.(string)
	if !ok || hexStr == "" {
		return "", outcomeNoCiphertext, nil
	}
	ctBytes, err := hex.DecodeString(hexStr)
	if err != nil {
		// A non-hex value in a field documented as hex(ciphertext) is corrupt,
		// not empty — we must not report the row as rotated.
		return "", outcomeUnreadable, nil
	}
	newCT, outcome, err := reencryptRow(oldKey, newKey, ctBytes)
	if err != nil {
		return "", outcomeUnreadable, err
	}
	if outcome != outcomeRotated {
		return "", outcome, nil
	}
	cfg[field] = hex.EncodeToString(newCT)
	out, err := json.Marshal(cfg)
	if err != nil {
		return "", outcomeUnreadable, fmt.Errorf("marshal config json: %w", err)
	}
	return string(out), outcomeRotated, nil
}

// columnRotation is the description a stage needs to be a generic
// HKDF-purpose-and-table rotation.  Avoids per-table boilerplate for the
// straightforward single-column cases (totp, alert, …).
type columnRotation struct {
	Table        string
	SelectSQL    string
	UpdateSQL    string
	IDColumnName string // for log lines only
	// HexEncoded is true when the column is TEXT storing hex(ciphertext)
	// (e.g. totp_secrets.secret — see auth/totp_handler.go) rather than raw
	// BYTEA. Without this the tool reads the hex string as ciphertext, fails
	// to decrypt, and silently skips every row (breaks 2FA after a rotation).
	HexEncoded bool
}

func rotateColumnByServiceKey(ctx context.Context, db dbExecutor, oldMaster, newMaster []byte, purpose string, spec columnRotation) (stageResult, error) {
	var res stageResult
	oldKey, err := sharedcrypto.DeriveServiceKey(oldMaster, purpose)
	if err != nil {
		return res, fmt.Errorf("derive old %s key: %w", purpose, err)
	}
	newKey, err := sharedcrypto.DeriveServiceKey(newMaster, purpose)
	if err != nil {
		return res, fmt.Errorf("derive new %s key: %w", purpose, err)
	}

	rows, err := db.Query(ctx, spec.SelectSQL)
	if err != nil {
		return res, fmt.Errorf("query %s: %w", spec.Table, err)
	}
	type record struct {
		id string
		ct []byte
	}
	var recs []record
	for rows.Next() {
		var r record
		if scanErr := rows.Scan(&r.id, &r.ct); scanErr != nil {
			rows.Close()
			return res, fmt.Errorf("scan %s: %w", spec.Table, scanErr)
		}
		recs = append(recs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, fmt.Errorf("iterate %s: %w", spec.Table, err)
	}
	res.Examined = len(recs)

	for _, r := range recs {
		ct := r.ct
		if spec.HexEncoded {
			// TEXT column: the scanned bytes are the hex string itself.
			decoded, derr := hex.DecodeString(string(r.ct))
			if derr != nil {
				res.appendUnreadable(r.id)
				continue
			}
			ct = decoded
		}
		newCT, outcome, err := reencryptRow(oldKey, newKey, ct)
		if err != nil {
			return res, fmt.Errorf("re-encrypt %s %s: %w", spec.Table, r.id, err)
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
		var writeVal any = newCT
		if spec.HexEncoded {
			writeVal = hex.EncodeToString(newCT)
		}
		if _, err := db.Exec(ctx, spec.UpdateSQL, writeVal, r.id); err != nil {
			return res, fmt.Errorf("update %s %s: %w", spec.Table, r.id, err)
		}
		res.Rotated++
	}
	return res, res.errUnreadableRows(spec.Table)
}
