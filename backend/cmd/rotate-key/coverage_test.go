//go:build integration

// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package main

import (
	"context"
	"fmt"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A rotation tool is only as complete as the list of columns it knows about,
// and an absent stage looks exactly like a column that does not exist. This
// test turns that absence into a declared, reviewed list: every encrypted
// column in the schema must be either covered by a stage or listed here with a
// reason. Adding an encrypted column without touching this file turns it red.
//
// What this test CANNOT see, stated plainly rather than implied: it discovers
// columns by the project's naming conventions (see encryptedColumnPredicate).
// A ciphertext column that follows no convention — say `foo.blob` — is
// invisible to it. The conventions cover every encrypted column that exists
// today (measured 2026-08-06); a future one that breaks them needs a manual
// entry here, and that limit is the price of not hand-maintaining a list of
// all 202 tables.

// columnCoverage declares one encrypted column and how rotate-key treats it.
type columnCoverage struct {
	Table  string
	Column string
	// Stage names the rotate-key stage that covers it, or "" if uncovered.
	Stage string
	// Why documents an uncovered column. Required when Stage is "".
	Why string
}

// encryptedColumns is the measured inventory (2026-08-06, against the full
// migration set): 14 encrypted columns. Since migration 266 all 14 are covered
// by a stage; the uncovered list is empty and TestNoEncryptedColumnIsLeftUnrotated
// keeps it that way.
var encryptedColumns = []columnCoverage{
	// ── covered ──
	{Table: "so_secrets", Column: "encrypted_value", Stage: "so_secrets (vault)"},
	{Table: "totp_secrets", Column: "secret", Stage: "totp_secrets"},
	{Table: "notification_channels", Column: "url_encrypted", Stage: "notification_channels.url_encrypted"},
	{Table: "notification_channels", Column: "hmac_secret_encrypted", Stage: "notification_channels.hmac_secret_encrypted"},
	{Table: "integrations_github", Column: "access_token", Stage: "integrations_github.access_token"},
	{Table: "org_saml_configs", Column: "key_pem", Stage: "org_saml_configs.key_pem"},
	{Table: "webhooks", Column: "secret", Stage: "webhooks.secret"},
	{Table: "cloud_integrations", Column: "config", Stage: "cloud_integrations.config (per-provider sub-fields)"},

	// ── formerly NOT covered: written by internal/admin under the RAW master ──
	// Until migration 266 admin.Service sealed these with rawMasterKey directly
	// (cmd/api/routes.go: adminSvc.WithMasterKey), with no HKDF purpose, so no
	// stage could reach them and a key swap made them permanently undecryptable.
	// They now use the derived sub-key "vakt-admin-v1" (purposeAdmin) and carry
	// the marker "enc:adm1:"; each has a stage built from adminColumns().
	{Table: "org_oidc_configs", Column: "client_secret_enc", Stage: "org_oidc_configs.client_secret_enc"},
	{Table: "organizations", Column: "smtp_pass_enc", Stage: "organizations.smtp_pass_enc"},
	{Table: "organizations", Column: "ldap_bind_pass_enc", Stage: "organizations.ldap_bind_pass_enc"},
	{Table: "organizations", Column: "backup_passphrase_enc", Stage: "organizations.backup_passphrase_enc"},
	{Table: "organizations", Column: "backup_notify_webhook_enc", Stage: "organizations.backup_notify_webhook_enc"},
	{Table: "organizations", Column: "backup_dest_config_enc", Stage: "organizations.backup_dest_config_enc"},
}

// TestNoEncryptedColumnIsLeftUnrotated is the assurance the declared list is
// supposed to give: after migration 266 there is no encrypted column that
// rotate-key knowingly leaves behind. It is separate from
// TestUncoveredColumnsCarryAReason on purpose — that one only demands a reason,
// which an empty list satisfies vacuously. This one demands the list be empty.
func TestNoEncryptedColumnIsLeftUnrotated(t *testing.T) {
	var uncovered []string
	for _, c := range encryptedColumns {
		if c.Stage == "" {
			uncovered = append(uncovered, c.Table+"."+c.Column+" ("+c.Why+")")
		}
	}
	assert.Empty(t, uncovered,
		"encrypted column(s) without a rotation stage — after a key swap these become "+
			"permanently undecryptable: %v", uncovered)
}

// encryptedColumnPredicate is the SQL that decides which columns count as
// ciphertext. Two sources: the *_enc / *_encrypted naming convention, and an
// explicit list for the columns that predate it.
//
// Why this reads no customer data: the FROM is information_schema.columns, the
// server's own catalog of column metadata. It has no org_id column, because it
// describes the shape of tables rather than holding any organisation's rows —
// there is no tenant boundary here to honour. The tenant table names the lint
// recognises (so_secrets, webhooks, …) occur only as string literals on the
// right-hand side of the IN list: they are comparison VALUES, not tables being
// queried.
// orgid-lint: global — liest information_schema (Server-Katalog über
// Spalten-Metadaten, ohne org_id-Spalte und ohne Organisationsdaten); die
// Mandanten-Tabellennamen stehen hier nur als Vergleichs-String-Literale.
const encryptedColumnPredicate = `
	SELECT table_name, column_name
	FROM information_schema.columns
	WHERE table_schema = 'public'
	  AND (
	        column_name LIKE '%\_enc'
	     OR column_name LIKE '%\_encrypted'
	     OR (table_name, column_name) IN (
	            ('so_secrets','encrypted_value'),
	            ('totp_secrets','secret'),
	            ('integrations_github','access_token'),
	            ('org_saml_configs','key_pem'),
	            ('webhooks','secret'),
	            ('cloud_integrations','config')
	        )
	  )
	  AND data_type <> 'boolean'
	ORDER BY table_name, column_name`

// TestEncryptedColumnInventoryIsComplete: the schema must not contain an
// encrypted column that this file has never heard of.
func TestEncryptedColumnInventoryIsComplete(t *testing.T) {
	pool, cleanup := bootPostgresForRotate(t)
	defer cleanup()

	rows, err := pool.Query(context.Background(), encryptedColumnPredicate)
	require.NoError(t, err)
	defer rows.Close()

	declared := map[string]columnCoverage{}
	for _, c := range encryptedColumns {
		declared[c.Table+"."+c.Column] = c
	}

	var found, undeclared []string
	for rows.Next() {
		var table, column string
		require.NoError(t, rows.Scan(&table, &column))
		key := table + "." + column
		found = append(found, key)
		if _, ok := declared[key]; !ok {
			undeclared = append(undeclared, key)
		}
	}
	require.NoError(t, rows.Err())

	// Name the denominator, so "OK" cannot mean "we looked at nothing".
	t.Logf("encrypted columns in schema: %d; declared: %d", len(found), len(declared))
	require.NotEmpty(t, found, "the predicate found no encrypted columns at all — it is broken, not the schema")

	sort.Strings(undeclared)
	assert.Empty(t, undeclared, "encrypted column(s) not declared in encryptedColumns — "+
		"either add a rotate-key stage or record why it is not rotated: %v", undeclared)

	// The reverse direction: a declared column that no longer exists means the
	// inventory is stale and is quietly describing a schema we do not have.
	inSchema := map[string]bool{}
	for _, f := range found {
		inSchema[f] = true
	}
	var stale []string
	for key := range declared {
		if !inSchema[key] {
			stale = append(stale, key)
		}
	}
	sort.Strings(stale)
	assert.Empty(t, stale, "declared column(s) no longer exist in the schema: %v", stale)
}

// TestUncoveredColumnsCarryAReason: an uncovered column without a stated reason
// is indistinguishable from one somebody forgot.
func TestUncoveredColumnsCarryAReason(t *testing.T) {
	for _, c := range encryptedColumns {
		if c.Stage == "" {
			assert.NotEmpty(t, c.Why,
				fmt.Sprintf("%s.%s has no stage and no reason", c.Table, c.Column))
		}
	}
}

// TestDeclaredStagesExist pins the inventory against the actual stage list in
// main.go: a stage name that no longer exists would let a column claim coverage
// it does not have.
func TestDeclaredStagesExist(t *testing.T) {
	actual := map[string]bool{}
	for _, st := range rotationStages() {
		actual[st.name] = true
	}
	require.NotEmpty(t, actual)

	for _, c := range encryptedColumns {
		if c.Stage == "" {
			continue
		}
		assert.True(t, actual[c.Stage],
			fmt.Sprintf("%s.%s claims stage %q, which main.go does not register", c.Table, c.Column, c.Stage))
	}
}
