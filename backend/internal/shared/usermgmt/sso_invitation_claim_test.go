// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package usermgmt

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/auth"
)

// ClaimInvitationForSSO — der Vertrag von auth.InvitationClaimer gegen eine
// echte Postgres (Story sso-lauffaehig 5.12, F6). Die drei SSO-Wege samt
// SCIM-Fällen und Wettlauf prüft internal/integration_test/
// auth_sso_invitation_real_test.go; hier steht, was die Funktion selbst
// verspricht.

func claimIdentity(email string) auth.SSOIdentity {
	return auth.SSOIdentity{
		Subject: "sub-" + email, Issuer: "casdoor:https://idp.example.test",
		Email: email, DisplayName: "Ida Eingeladen", EmailVerified: true,
	}
}

func claimEmail(t *testing.T, pool *pgxpool.Pool, tag string) string {
	t.Helper()
	email := fmt.Sprintf("sso-claim-%s-%d@example.com", tag, os.Getpid())
	t.Cleanup(func() {
		// orgid-lint: global — Aufräumen des Testkontos über die eindeutige E-Mail.
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE lower(email) = lower($1)`, email)
	})
	return email
}

func TestClaimInvitationForSSO_createsAccountWithInvitedRoleAndAcceptsOnce(t *testing.T) {
	pool, orgID := testDB(t)
	svc := NewService(pool, SMTPConfig{}, "")
	ctx := context.Background()

	for _, role := range []string{"Admin", "SecurityAnalyst", "InternalAuditor", "editor"} {
		t.Run(role, func(t *testing.T) {
			email := claimEmail(t, pool, role)
			seedInvitation(t, pool, orgID, email, role)

			userID, roleName, err := svc.ClaimInvitationForSSO(ctx, orgID, claimIdentity(email))
			require.NoError(t, err)
			want := assignmentFor(role)
			assert.Equal(t, want.platform, roleName)

			var platform, cached, subject, provider string
			var hasPassword, active bool
			// orgid-lint: global — Testabfrage über die neue Nutzer-ID; die Org steht im JOIN.
			require.NoError(t, pool.QueryRow(ctx, `
				SELECT r.name, u.role, u.oidc_subject, u.oidc_provider, u.password_hash IS NOT NULL, u.is_active
				FROM users u JOIN org_members om ON om.user_id = u.id AND om.org_id = $2::uuid
				JOIN roles r ON r.id = om.role_id WHERE u.id = $1::uuid`, userID, orgID,
			).Scan(&platform, &cached, &subject, &provider, &hasPassword, &active))
			assert.Equal(t, want.platform, platform, "org_members trägt die Rolle der Einladung")
			assert.Equal(t, want.simple, cached, "users.role ist der Cache-Wert (ADR-0077)")
			assert.Equal(t, "sub-"+email, subject)
			assert.Equal(t, "casdoor:https://idp.example.test", provider)
			assert.False(t, hasPassword, "SSO-Konto ohne Passwort")
			assert.True(t, active)

			var accepted bool
			require.NoError(t, pool.QueryRow(ctx,
				`SELECT accepted_at IS NOT NULL FROM user_invitations WHERE org_id = $1::uuid AND email = $2`,
				orgID, email).Scan(&accepted))
			assert.True(t, accepted, "accepted_at gesetzt")

			// Einmalig: ein zweiter Versuch findet keine offene Einladung mehr.
			_, _, err = svc.ClaimInvitationForSSO(ctx, orgID, claimIdentity(email))
			assert.ErrorIs(t, err, auth.ErrNoInvitation)
		})
	}
}

func TestClaimInvitationForSSO_unverifiedEmailWithInvitationWritesNothing(t *testing.T) {
	pool, orgID := testDB(t)
	svc := NewService(pool, SMTPConfig{}, "")
	ctx := context.Background()
	email := claimEmail(t, pool, "unverified")
	seedInvitation(t, pool, orgID, email, "Admin")

	id := claimIdentity(email)
	id.EmailVerified = false
	_, _, err := svc.ClaimInvitationForSSO(ctx, orgID, id)
	assert.ErrorIs(t, err, auth.ErrEmailNotVerified, "die Einladung reserviert die Adresse")

	var users, open int
	// orgid-lint: global — Testabfrage über die eindeutige Test-E-Mail.
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE lower(email) = lower($1)`, email).Scan(&users))
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM user_invitations WHERE org_id = $1::uuid AND email = $2 AND accepted_at IS NULL`,
		orgID, email).Scan(&open))
	assert.Zero(t, users)
	assert.Equal(t, 1, open)

	// Ohne Einladung: unbestätigt ist dann schlicht „keine Einladung".
	id.Email = "nobody-" + email
	_, _, err = svc.ClaimInvitationForSSO(ctx, orgID, id)
	assert.ErrorIs(t, err, auth.ErrNoInvitation)
}

func TestClaimInvitationForSSO_existingAccountInAnySpellingIsRefused(t *testing.T) {
	pool, orgID := testDB(t)
	svc := NewService(pool, SMTPConfig{}, "")
	ctx := context.Background()
	email := claimEmail(t, pool, "taken")
	seedInvitation(t, pool, orgID, email, "Admin")
	_, err := pool.Exec(ctx, `INSERT INTO users (email, is_active, role) VALUES (upper($1), FALSE, 'viewer')`, email)
	require.NoError(t, err)
	t.Cleanup(func() {
		// orgid-lint: global — Aufräumen des Testkontos über die eindeutige E-Mail.
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE email = upper($1)`, email)
	})

	_, _, err = svc.ClaimInvitationForSSO(ctx, orgID, claimIdentity(email))
	assert.ErrorIs(t, err, auth.ErrSSOAccountInactive, "is_active = FALSE ist nie eine Einladung")

	var open int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM user_invitations WHERE org_id = $1::uuid AND email = $2 AND accepted_at IS NULL`,
		orgID, email).Scan(&open))
	assert.Equal(t, 1, open, "Einladung bleibt offen (Rollback)")
}

func TestClaimInvitationForSSO_incompleteIdentityIsNoInvitation(t *testing.T) {
	svc := NewService(nil, SMTPConfig{}, "")
	ctx := context.Background()
	full := claimIdentity("x@example.com")
	for name, mutate := range map[string]func(*auth.SSOIdentity){
		"ohne E-Mail":     func(i *auth.SSOIdentity) { i.Email = "" },
		"ohne Subject":    func(i *auth.SSOIdentity) { i.Subject = "" },
		"ohne Issuer":     func(i *auth.SSOIdentity) { i.Issuer = "" },
		"ohne Org (\"\")": nil,
	} {
		t.Run(name, func(t *testing.T) {
			id := full
			org := "00000000-0000-0000-0000-000000000001"
			if mutate == nil {
				org = ""
			} else {
				mutate(&id)
			}
			_, _, err := svc.ClaimInvitationForSSO(ctx, org, id)
			assert.ErrorIs(t, err, auth.ErrNoInvitation)
		})
	}
}

// Security-Review F6 — Token-Weg (AcceptInvitation): users.email ist eindeutig,
// aber case-sensitiv (Migration 001). Ein Konto in anderer Schreibweise darf über
// die Einladung keinen Zwilling bekommen; die Einladung bleibt dann offen.
func TestAcceptInvitation_refusesTwinOfExistingAccountInOtherSpelling(t *testing.T) {
	pool, orgID := testDB(t)
	svc := NewService(pool, SMTPConfig{}, "")
	ctx := context.Background()
	email := claimEmail(t, pool, "token-twin")
	token := seedInvitation(t, pool, orgID, email, "Admin")
	_, err := pool.Exec(ctx, `INSERT INTO users (email, is_active, role) VALUES (upper($1), FALSE, 'viewer')`, email)
	require.NoError(t, err)

	err = svc.AcceptInvitation(ctx, AcceptInviteInput{Token: token, Name: "Zwilling", Password: "Str0ng-Passw0rd!x"})
	require.Error(t, err)

	var users, open int
	// orgid-lint: global — Testabfrage über die eindeutige Test-E-Mail.
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE lower(email) = lower($1)`, email).Scan(&users))
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM user_invitations WHERE org_id = $1::uuid AND email = $2 AND accepted_at IS NULL`,
		orgID, email).Scan(&open))
	assert.Equal(t, 1, users, "kein zweites Konto")
	assert.Equal(t, 1, open, "Einladung bleibt offen (Rollback)")
}

// Zwei gleichzeitige Annahmen desselben Tokens legen genau ein Konto an, und
// eine zweite offene Einladung derselben Person bleibt nicht zurück.
func TestAcceptInvitation_concurrentAcceptsYieldOneAccountAndCloseTheRest(t *testing.T) {
	pool, orgID := testDB(t)
	svc := NewService(pool, SMTPConfig{}, "")
	ctx := context.Background()
	email := claimEmail(t, pool, "token-race")
	token := seedInvitation(t, pool, orgID, email, "SecurityAnalyst")
	// Zweite, ältere Einladung derselben Person mit eigenem Token.
	_, err := pool.Exec(ctx, `
		INSERT INTO user_invitations (org_id, email, role, token_hash, invited_by, created_at)
		VALUES ($1::uuid, upper($2), 'Viewer', md5(random()::text), 'admin@example.com', NOW() - INTERVAL '1 hour')`,
		orgID, email)
	require.NoError(t, err)

	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = svc.AcceptInvitation(ctx, AcceptInviteInput{Token: token, Name: "Parallel", Password: "Str0ng-Passw0rd!x"})
		}()
	}
	close(start)
	wg.Wait()

	ok := 0
	for _, e := range errs {
		if e == nil {
			ok++
		}
	}
	assert.Equal(t, 1, ok, "genau eine Annahme gelingt: %v", errs)
	var users, open int
	// orgid-lint: global — Testabfrage über die eindeutige Test-E-Mail.
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE lower(email) = lower($1)`, email).Scan(&users))
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM user_invitations WHERE org_id = $1::uuid AND lower(email) = lower($2) AND accepted_at IS NULL`,
		orgID, email).Scan(&open))
	assert.Equal(t, 1, users)
	assert.Zero(t, open, "keine Rest-Einladung offen")
}

// Die SSO-Annahme schließt eine zweite offene Einladung derselben Person mit.
func TestClaimInvitationForSSO_closesOtherOpenInvitations(t *testing.T) {
	pool, orgID := testDB(t)
	svc := NewService(pool, SMTPConfig{}, "")
	ctx := context.Background()
	email := claimEmail(t, pool, "claim-rest")
	seedInvitation(t, pool, orgID, email, "Admin")
	_, err := pool.Exec(ctx, `
		INSERT INTO user_invitations (org_id, email, role, token_hash, invited_by, created_at)
		VALUES ($1::uuid, upper($2), 'Viewer', md5(random()::text), 'admin@example.com', NOW() - INTERVAL '1 hour')`,
		orgID, email)
	require.NoError(t, err)

	_, role, err := svc.ClaimInvitationForSSO(ctx, orgID, claimIdentity(email))
	require.NoError(t, err)
	assert.Equal(t, "Admin", role, "die neueste Einladung zählt")
	var open int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM user_invitations WHERE org_id = $1::uuid AND lower(email) = lower($2) AND accepted_at IS NULL`,
		orgID, email).Scan(&open))
	assert.Zero(t, open)
}

// Code-Review F6: closeOtherInvitations schließt nur die Zeilen, die
// lockOpenInvitations gesperrt hat. Eine Einladung, die währenddessen angelegt
// wird, bleibt offen (und kann das UPDATE nicht außerhalb der festen
// Sperrreihenfolge warten lassen).
func TestCloseOtherInvitations_onlyClosesLockedRows(t *testing.T) {
	pool, orgID := testDB(t)
	ctx := context.Background()
	email := claimEmail(t, pool, "locked-only")
	seedInvitation(t, pool, orgID, email, "Admin")
	_, err := pool.Exec(ctx, `
		INSERT INTO user_invitations (org_id, email, role, token_hash, invited_by, created_at)
		VALUES ($1::uuid, $2, 'Viewer', md5(random()::text), 'admin@example.com', NOW() - INTERVAL '1 hour')`,
		orgID, email)
	require.NoError(t, err)

	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	locked, newest, role, err := lockOpenInvitations(ctx, tx, orgID, email)
	require.NoError(t, err)
	require.Len(t, locked, 2)
	assert.Equal(t, "Admin", role, "neueste zuerst")

	// Während die Transaktion läuft, legt ein Admin eine neue Einladung an.
	var lateID string
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO user_invitations (org_id, email, role, token_hash, invited_by)
		VALUES ($1::uuid, $2, 'SecurityAnalyst', md5(random()::text), 'admin@example.com')
		RETURNING id::text`, orgID, email).Scan(&lateID))

	_, err = tx.Exec(ctx, `UPDATE user_invitations SET accepted_at = NOW() WHERE id = $1::uuid AND org_id = $2::uuid`, newest, orgID)
	require.NoError(t, err)
	require.NoError(t, closeOtherInvitations(ctx, tx, orgID, locked, newest))
	require.NoError(t, tx.Commit(ctx))

	var openIDs []string
	rows, err := pool.Query(ctx,
		`SELECT id::text FROM user_invitations WHERE org_id = $1::uuid AND lower(email) = lower($2) AND accepted_at IS NULL`,
		orgID, email)
	require.NoError(t, err)
	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		openIDs = append(openIDs, id)
	}
	rows.Close()
	assert.Equal(t, []string{lateID}, openIDs, "nur die später angelegte Einladung bleibt offen")
}
