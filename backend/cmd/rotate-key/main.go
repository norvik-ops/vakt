// cmd/rotate-key rotates the Vakt master encryption key by re-encrypting every
// at-rest secret that the running application would derive from the master key.
//
// Environment variables:
//
//	VAKT_DB_URL          — PostgreSQL connection string
//	VAKT_OLD_SECRET_KEY  — current master key (64 hex chars / 32 bytes)
//	VAKT_NEW_SECRET_KEY  — replacement master key (64 hex chars / 32 bytes)
//
// What is rotated (must stay aligned with the HKDF wiring in cmd/api/main.go):
//
//   - so_secrets.encrypted_value          (vault project secrets, via DeriveProjectKey)
//   - totp_secrets.secret                 (per-user TOTP seeds)
//   - notification_channels.url_encrypted (alerting webhook URLs)
//   - notification_channels.hmac_secret_encrypted
//   - integrations_github.access_token    (hex-encoded ciphertext)
//   - org_saml_configs.key_pem            (SP private keys — also MIGRATES rows
//     encrypted under the legacy raw master
//     key onto the HKDF-derived saml key)
//
// Each row is decrypted with the OLD service key and re-encrypted with the NEW
// service key.  Every examined row lands in exactly one of four buckets —
// rotated, already-under-the-new-key, provably-no-ciphertext, unreadable — and
// the totals are printed per stage.  There is deliberately no "skipped" bucket
// any more: a value the tool does not understand is NAMED and makes the run
// fail, because a value we cannot read is a value we cannot prove we rotated.
// (Until 2026-08 the opposite was true: unreadable rows were logged as
// "already rotated?" and the run still exited 0.)
//
// # Storage formats
//
// so_secrets.encrypted_value holds two formats side by side (ADR-0059):
// context-bound values marked "enc:v2:", sealed with AAD = "<org_id>:<secret_id>",
// and legacy marker-less values.  Opening an enc:v2: value with plain Decrypt
// fails the GCM tag check — that was the defect: every Vault secret was skipped
// and stayed readable under the OLD master key after a run reporting success.
// Legacy rows are upgraded to enc:v2: during rotation (ADR-0059's lazy upgrade).
//
// # Resumability and interruption
//
// There is NO global transaction.  Rows commit one UPDATE at a time, so an
// interrupted run leaves the database MIXED: some values under the new key,
// some still under the old.  That is deliberate, and it is safe only under the
// operating rule below — the application holds exactly one master key, so it
// could not read a mixed database under any design.
//
//	Rotation is an offline operation: stop the API and workers, run it to
//	completion, then swap the key.  KEEP THE OLD KEY until a run reports
//	success for every stage.
//
// Recovery from an interruption is to re-run with the SAME old/new pair: every
// stage probes the NEW key before declaring a row unreadable, so rows that
// already made it across count as already-rotated instead of being mistaken for
// corruption.  Re-running is therefore idempotent and is the supported repair
// path.  A single stage is not atomic; the run as a whole is convergent.
//
// # Migration 266 — admin secrets onto a derived sub-key
//
// Until 2026-08 six columns written by internal/admin were sealed with the RAW
// master key and had NO stage: org_oidc_configs.client_secret_enc and
// organizations.{smtp_pass_enc, ldap_bind_pass_enc, backup_passphrase_enc,
// backup_notify_webhook_enc, backup_dest_config_enc}.  A key swap therefore made
// the SSO client secret, the SMTP and LDAP credentials and the backup passphrase
// permanently undecryptable — silently, because no stage looked at them.
//
// They now use the derived sub-key "vakt-admin-v1" and carry the marker
// "enc:adm1:", they have a rotation stage each (see adminColumns), and the
// existing stock is carried across by:
//
//	rotate-key admin-rekey up      # legacy raw master  → derived sub-key
//	rotate-key admin-rekey down    # derived sub-key    → legacy raw master
//
// The re-key lives in this binary and not in db/migrations/266 because it must
// decrypt and re-encrypt: golang-migrate runs plain SQL, and the database has
// neither AES-GCM nor HKDF.  266 carries the schema-side documentation of the
// format.  Running it is OPTIONAL for correctness — internal/admin reads both
// forms, and the rotation stages migrate a legacy row on the way past — but it
// is what bounds how long raw-master ciphertext survives in the database.
//
// # Still not covered (measured 2026-08-06 — kept honest by coverage_test.go)
//
// cloud_integrations covers 2 of the 13 permitted providers.  That gap is
// declared as a reviewed list in coverage_test.go rather than left as an
// absence; adding an encrypted column without touching that list turns the
// test red.
package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// hkdfPurposes lists every per-service key Vakt derives from the master key.
// Keep this in sync with the deriveKey() calls in cmd/api/main.go — when a
// new encrypted column is added, both lists must be extended.
const (
	purposeVault   = "vakt-vault-v1"
	purposeTOTP    = "vakt-totp-v1"
	purposeAlert   = "vakt-alert-v1"
	purposeGithub  = "vakt-github-v1"
	purposeWebhook = "vakt-webhook-v1"
	purposeCloud   = "vakt-cloud-v1"
	// SAML used the raw master key historically (see ADR-0038).  We now
	// derive a dedicated sub-key and migrate stored rows opportunistically.
	purposeSAML = "vakt-saml-v1"
	// Admin-managed secrets (SSO client secret, SMTP/LDAP credentials, backup
	// passphrase and destination) used the raw master key until migration 266
	// and had no stage at all — a key swap made them permanently undecryptable.
	// Same treatment as SAML: dedicated sub-key, legacy rows migrated on the way
	// past.  Duplicated in internal/admin; pinned by adminsecrets_test.go.
	purposeAdmin = "vakt-admin-v1"
)

func main() {
	log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr})

	// Migration 266 runs from this binary rather than as a .sql file: it has to
	// decrypt and re-encrypt, and golang-migrate executes plain SQL against a
	// Postgres that has neither AES-GCM nor HKDF.  See the "Migration 266"
	// section above.
	//
	//	rotate-key admin-rekey up    (VAKT_SECRET_KEY)
	//	rotate-key admin-rekey down  (VAKT_SECRET_KEY)
	if len(os.Args) > 1 && os.Args[1] == "admin-rekey" {
		runAdminRekeyCommand(os.Args[2:])
		return
	}

	dbURL := mustEnv("VAKT_DB_URL")
	oldMaster, err := decodeMasterKey(mustEnv("VAKT_OLD_SECRET_KEY"))
	if err != nil {
		log.Fatal().Err(err).Msg("VAKT_OLD_SECRET_KEY must be 64 hex chars (32 bytes)")
	}
	newMaster, err := decodeMasterKey(mustEnv("VAKT_NEW_SECRET_KEY"))
	if err != nil {
		log.Fatal().Err(err).Msg("VAKT_NEW_SECRET_KEY must be 64 hex chars (32 bytes)")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		log.Fatal().Err(err).Msg("connect to database")
	}
	defer pool.Close()

	hadFailure := false
	for _, st := range rotationStages() {
		res, err := st.fn(ctx, pool, oldMaster, newMaster)
		evt := log.Info()
		if err != nil {
			evt = log.Error().Err(err)
			hadFailure = true
		}
		// The buckets must account for every examined row. If they do not, the
		// stage lost work without saying so — treat that as a failed run rather
		// than printing a tally that does not add up.
		if !res.balanced() {
			evt = log.Error().Err(fmt.Errorf(
				"internal: stage tally does not add up (examined=%d rotated=%d already=%d none=%d unreadable=%d)",
				res.Examined, res.Rotated, res.AlreadyNewKey, res.NoCiphertext, res.Unreadable))
			hadFailure = true
		}
		evt.
			Str("stage", st.name).
			Int("examined", res.Examined).
			Int("rotated", res.Rotated).
			Int("already_new_key", res.AlreadyNewKey).
			Int("no_ciphertext", res.NoCiphertext).
			Int("unreadable", res.Unreadable).
			Msg("rotate-key stage complete")
	}

	if hadFailure {
		log.Fatal().Msg("rotate-key: at least one stage reported an error — review output above. " +
			"KEEP the old key: re-run with the same key pair to resume; rows already carried " +
			"across are recognised and left alone.")
	}
	log.Info().Msg("rotate-key: all stages completed — every examined row is now under the new key")
}

// runAdminRekeyCommand is migration 266's entry point.  It takes ONE key
// (VAKT_SECRET_KEY, the key currently in use) because this changes the storage
// FORMAT, not the key: raw master → derived sub-key, or back.
func runAdminRekeyCommand(args []string) {
	if len(args) != 1 || (args[0] != "up" && args[0] != "down") {
		fmt.Fprintln(os.Stderr, "usage: rotate-key admin-rekey up|down")
		os.Exit(2)
	}
	dir := rekeyUp
	if args[0] == "down" {
		dir = rekeyDown
	}

	dbURL := mustEnv("VAKT_DB_URL")
	master, err := decodeMasterKey(mustEnv("VAKT_SECRET_KEY"))
	if err != nil {
		log.Fatal().Err(err).Msg("VAKT_SECRET_KEY must be 64 hex chars (32 bytes)")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		log.Fatal().Err(err).Msg("connect to database")
	}
	defer pool.Close()

	results, runErr := runAdminRekey(ctx, pool, master, dir)
	for _, spec := range adminColumns() {
		res, ok := results[spec.Name]
		if !ok {
			// Not reached: the run stopped before this column.  Named anyway, so
			// the output cannot be mistaken for "this column had nothing to do".
			log.Warn().Str("column", spec.Name).Msg("admin-rekey: not reached")
			continue
		}
		log.Info().
			Str("column", spec.Name).
			Str("direction", dir.String()).
			Int("examined", res.Examined).
			Int("converted", res.Rotated).
			Int("already_in_target_format", res.AlreadyNewKey).
			Int("unreadable", res.Unreadable).
			Msg("admin-rekey column complete")
	}
	if runErr != nil {
		log.Fatal().Err(runErr).Msg("admin-rekey: aborted — no value was skipped; " +
			"the named rows decrypt with neither format. Fix or remove them, then re-run: " +
			"rows already converted are recognised and left alone.")
	}
	log.Info().Str("direction", dir.String()).Msg("admin-rekey: all admin secrets are in the target format")
}

// rotationStage pairs a stage's reported name with its implementation.
type rotationStage struct {
	name string
	fn   func(context.Context, *pgxpool.Pool, []byte, []byte) (stageResult, error)
}

// rotationStages is the canonical order.  The run does NOT short-circuit on a
// per-stage error: a later stage may still succeed, and the operator wants the
// full picture before re-running.  Extracted from main so coverage_test.go can
// check the declared column inventory against the stages that actually exist.
func rotationStages() []rotationStage {
	stages := []rotationStage{
		{"so_secrets (vault)", rotateVaultSecrets},
		{"totp_secrets", rotateTOTPSecrets},
		{"notification_channels.url_encrypted", rotateAlertChannelURLs},
		{"notification_channels.hmac_secret_encrypted", rotateAlertChannelHMACs},
		{"integrations_github.access_token", rotateGitHubAccessTokens},
		{"org_saml_configs.key_pem", rotateSAMLKeyPEMs},
		{"webhooks.secret", rotateWebhookSecrets},
		{"cloud_integrations.config (per-provider sub-fields)", rotateCloudIntegrations},
	}
	// The six admin-managed columns.  Appended from one list so a column cannot
	// be given a sub-key without also being given a stage.
	for _, spec := range adminColumns() {
		stages = append(stages, rotationStage{spec.Name, rotateAdminSecretColumn(spec)})
	}
	return stages
}

func decodeMasterKey(hexKey string) ([]byte, error) {
	key, err := hex.DecodeString(hexKey)
	if err != nil {
		return nil, fmt.Errorf("hex decode: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("expected 32 bytes, got %d", len(key))
	}
	return key, nil
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		fmt.Fprintf(os.Stderr, "ERROR: %s is required\n", key)
		os.Exit(1)
	}
	return v
}
