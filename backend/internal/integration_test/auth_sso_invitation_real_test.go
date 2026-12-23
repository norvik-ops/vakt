//go:build integration

// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/auth"
	"github.com/matharnica/vakt/internal/config"
	"github.com/matharnica/vakt/internal/services/scim"
	"github.com/matharnica/vakt/internal/shared/usermgmt"
)

// F6 — Einladung per SSO (Story sso-lauffaehig 5.12, G-6a bis G-6d, G-22).
//
// Ein SSO-Login ohne Konto nimmt eine echte offene Einladung aus
// user_invitations an: Konto ohne Passwort, Mitgliedschaft mit der Rolle der
// Einladung, accepted_at gesetzt, alles in einer Transaktion. users.is_active =
// FALSE ist nie eine Einladung.
//
// Jeder Test bekommt eine frische Postgres mit allen Migrationen. Die
// Einladungsannahme ist die echte usermgmt.Service.ClaimInvitationForSSO, so
// verdrahtet wie in cmd/api/routes.go. Casdoor ist ein Stub, der Rest echt.
// Die drei Wege: OIDC (OIDCLoginForTest), SAML über Casdoor (SAMLLogin) und
// Direkt-SAML nach geprüfter Signatur (DirectSAMLLoginForTest).

type invEnv struct {
	t        *testing.T
	ctx      context.Context
	pool     *pgxpool.Pool
	svc      *auth.Service
	orgID    string // Instanz-Organisation (die älteste)
	otherOrg string // zweite Organisation (nur Testdaten, G-6c)
}

func newInvEnv(t *testing.T) *invEnv {
	t.Helper()
	if testing.Short() {
		t.Skip("integration: -short mode")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	pool, cleanup := startRoleTestPostgres(ctx, t)
	t.Cleanup(cleanup)

	env := &invEnv{t: t, ctx: ctx, pool: pool}
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO organizations (name, slug, created_at) VALUES ('Kundenorg', 'kundenorg', NOW() - INTERVAL '1 day')
		RETURNING id::text`).Scan(&env.orgID))
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO organizations (name, slug) VALUES ('Fremdorg', 'fremdorg')
		RETURNING id::text`).Scan(&env.otherOrg))

	um := usermgmt.NewService(pool, usermgmt.SMTPConfig{}, "")
	env.svc = auth.NewService(pool, nil, mustKeyIntegration(t)).WithInvitationClaimer(um.ClaimInvitationForSSO)
	return env
}

// invite legt eine Einladung an. expiresIn < 0 = abgelaufen; accepted = schon angenommen.
func (env *invEnv) invite(orgID, email, role string, expiresIn time.Duration, accepted bool) string {
	env.t.Helper()
	var id string
	require.NoError(env.t, env.pool.QueryRow(env.ctx, `
		INSERT INTO user_invitations (org_id, email, role, token_hash, invited_by, expires_at, accepted_at)
		VALUES ($1::uuid, $2, $3, md5(random()::text), 'admin@example.org', NOW() + make_interval(secs => $4),
		        CASE WHEN $5 THEN NOW() ELSE NULL END)
		RETURNING id::text`,
		orgID, email, role, expiresIn.Seconds(), accepted,
	).Scan(&id))
	return id
}

func (env *invEnv) invitationOpen(id string) bool {
	env.t.Helper()
	var open bool
	// orgid-lint: global — Testabfrage über die Primärschlüssel-ID der Testeinladung.
	require.NoError(env.t, env.pool.QueryRow(env.ctx,
		`SELECT accepted_at IS NULL FROM user_invitations WHERE id = $1::uuid`, id).Scan(&open))
	return open
}

func (env *invEnv) count(sql string, args ...any) int {
	env.t.Helper()
	var n int
	require.NoError(env.t, env.pool.QueryRow(env.ctx, sql, args...).Scan(&n))
	return n
}

func (env *invEnv) usersWith(email string) int {
	// orgid-lint: global — Testabfrage über die eindeutige Test-E-Mail.
	return env.count(`SELECT count(*) FROM users WHERE lower(email) = lower($1)`, email)
}

func (env *invEnv) sessionsOf(email string) int {
	// orgid-lint: global — Testabfrage über die eindeutige Test-E-Mail.
	return env.count(`SELECT count(*) FROM refresh_sessions s JOIN users u ON u.id = s.user_id WHERE lower(u.email) = lower($1)`, email)
}

// member liefert Rolle (roles.name), users.role und ob ein Passwort gesetzt ist.
func (env *invEnv) member(email string) (platform, cached string, hasPassword, active bool) {
	env.t.Helper()
	require.NoError(env.t, env.pool.QueryRow(env.ctx, `
		SELECT r.name, u.role, u.password_hash IS NOT NULL, u.is_active
		FROM users u
		JOIN org_members om ON om.user_id = u.id AND om.org_id = $2::uuid
		JOIN roles r ON r.id = om.role_id
		WHERE lower(u.email) = lower($1)`, email, env.orgID,
	).Scan(&platform, &cached, &hasPassword, &active))
	return
}

func (env *invEnv) oidc(sub, email string, verified, jit bool) (*auth.AuthResponse, error) {
	env.t.Helper()
	casdoor := newMockCasdoor(env.t, casdoorProfileResponse{Sub: sub, Email: email, Name: "Ida Eingeladen", EmailVerified: verified})
	env.t.Cleanup(casdoor.Close)
	return env.svc.OIDCLoginForTest(env.ctx, &config.Config{
		CasdoorURL: casdoor.URL, CasdoorClientID: "test-client", CasdoorClientSecret: "test-secret",
		CasdoorJITProvisioning: jit, FrontendURL: "http://localhost:5173",
	}, "code-"+sub, "ua")
}

// samlCasdoor fährt den Casdoor-SAML-Proxy (SAMLLogin) mit einem Stub für /api/saml/login.
// verified = false lässt emailVerified weg (fehlend zählt als unbestätigt).
func (env *invEnv) samlCasdoor(sub, email string, verified bool) (*auth.AuthResponse, error) {
	env.t.Helper()
	return env.samlCasdoorJIT(sub, email, verified, true)
}

// samlCasdoorJIT ist samlCasdoor mit CASDOOR_JIT_PROVISIONING = jit.
func (env *invEnv) samlCasdoorJIT(sub, email string, verified, jit bool) (*auth.AuthResponse, error) {
	env.t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/saml/login", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body := map[string]any{"sub": sub, "email": email, "name": "Sami SAML"}
		if verified {
			body["emailVerified"] = true
		}
		_ = json.NewEncoder(w).Encode(body)
	})
	srv := httptest.NewServer(mux)
	env.t.Cleanup(srv.Close)
	return env.svc.SAMLLogin(env.ctx, &config.Config{CasdoorURL: srv.URL, CasdoorJITProvisioning: jit}, "PHNhbWw+", "", "ua")
}

func (env *invEnv) samlDirect(nameID, email string, jit bool) (*auth.AuthResponse, error) {
	env.t.Helper()
	return env.svc.DirectSAMLLoginForTest(env.ctx, env.orgID, nameID, email, "Dora Direkt", jit)
}

// claims liest das ausgestellte Zugriffstoken — dort stehen Rolle und Organisation
// der Sitzung, nicht in AuthResponse.User.
func (env *invEnv) claims(resp *auth.AuthResponse) *auth.Claims {
	env.t.Helper()
	require.NotNil(env.t, resp)
	c, err := auth.ParseAccessToken(mustKeyIntegration(env.t), resp.AccessToken)
	require.NoError(env.t, err)
	return c
}

// ── G-6a: Einladung angenommen ───────────────────────────────────────────────

func TestSSOInvitation_G6a_AcceptedOnEveryPath(t *testing.T) {
	cases := []struct {
		name  string
		role  string
		want  string // roles.name nach der Annahme
		cache string // users.role
		login func(env *invEnv, email string) (*auth.AuthResponse, error)
	}{
		{"OIDC, JIT aus", "SecurityAnalyst", "SecurityAnalyst", "editor",
			func(env *invEnv, email string) (*auth.AuthResponse, error) {
				return env.oidc("sub-"+email, email, true, false)
			}},
		{"OIDC, JIT an: Rolle der Einladung schlägt Viewer", "Admin", "Admin", "admin",
			func(env *invEnv, email string) (*auth.AuthResponse, error) {
				return env.oidc("sub-"+email, email, true, true)
			}},
		{"SAML über Casdoor", "InternalAuditor", "InternalAuditor", "viewer",
			func(env *invEnv, email string) (*auth.AuthResponse, error) {
				return env.samlCasdoor("sub-"+email, email, true)
			}},
		{"Direkt-SAML, JIT aus", "SecurityAnalyst", "SecurityAnalyst", "editor",
			func(env *invEnv, email string) (*auth.AuthResponse, error) {
				return env.samlDirect("nameid-"+email, email, false)
			}},
		{"Direkt-SAML, Altname editor", "editor", "SecurityAnalyst", "editor",
			func(env *invEnv, email string) (*auth.AuthResponse, error) {
				return env.samlDirect("nameid-"+email, email, true)
			}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newInvEnv(t)
			email := fmt.Sprintf("eingeladen-%d@example.org", i)
			// Eine ältere zweite Einladung derselben Person (Viewer) bleibt nicht offen
			// zurück (Security-Review F6); es gilt die neueste.
			restID := env.invite(env.orgID, email, "Viewer", 7*24*time.Hour, false)
			// Groß- und Kleinschreibung der Einladung spielt keine Rolle.
			invID := env.invite(env.orgID, fmt.Sprintf("Eingeladen-%d@Example.org", i), tc.role, 7*24*time.Hour, false)

			resp, err := tc.login(env, email)
			require.NoError(t, err, "SSO-Login mit gültiger Einladung muss gelingen")
			require.NotNil(t, resp)
			claims := env.claims(resp)
			assert.Equal(t, []string{tc.want}, claims.Roles, "Token trägt die Rolle der Einladung")
			assert.Equal(t, env.orgID, claims.OrgID, "Token gilt für die Instanz-Organisation")

			platform, cached, hasPassword, active := env.member(email)
			assert.Equal(t, tc.want, platform, "org_members trägt die Rolle der Einladung")
			assert.Equal(t, tc.cache, cached, "users.role ist der Cache-Wert der Rolle (ADR-0077)")
			assert.False(t, hasPassword, "SSO-Konto ohne Passwort")
			assert.True(t, active)
			assert.False(t, env.invitationOpen(invID), "accepted_at ist gesetzt")
			assert.False(t, env.invitationOpen(restID), "zweite Einladung derselben Person geschlossen")
			assert.Equal(t, 1, env.usersWith(email))
			assert.Equal(t, 1, env.sessionsOf(email), "eingeloggt: genau eine Sitzung")

			// Der nächste Login findet das Konto über das Subject; keine zweite Annahme.
			resp2, err := tc.login(env, email)
			require.NoError(t, err)
			assert.Equal(t, claims.UserID, env.claims(resp2).UserID)
			assert.Equal(t, 1, env.usersWith(email))
		})
	}
}

// ── G-6b: per SCIM deaktiviert bleibt gesperrt ───────────────────────────────

func TestSSOInvitation_G6b_SCIMDeactivatedStaysLocked(t *testing.T) {
	type path struct {
		name  string
		login func(env *invEnv, sub, email string) (*auth.AuthResponse, error)
	}
	paths := []path{
		{"OIDC", func(env *invEnv, sub, email string) (*auth.AuthResponse, error) {
			return env.oidc(sub, email, true, true)
		}},
		{"SAML über Casdoor", func(env *invEnv, sub, email string) (*auth.AuthResponse, error) {
			return env.samlCasdoor(sub, email, true)
		}},
		{"Direkt-SAML", func(env *invEnv, sub, email string) (*auth.AuthResponse, error) {
			return env.samlDirect(sub, email, true)
		}},
	}
	for _, how := range []string{"SCIM-PATCH active=false", "SCIM-DELETE"} {
		for _, p := range paths {
			t.Run(how+" / "+p.name, func(t *testing.T) {
				env := newInvEnv(t)
				email := "offboarded@example.org"
				sc := scim.NewService(env.pool)
				u, err := sc.CreateUser(env.ctx, env.orgID, scim.SCIMUser{UserName: email, Email: email, DisplayName: "Off Boarded", Active: true})
				require.NoError(t, err)
				if how == "SCIM-DELETE" {
					require.NoError(t, sc.DeactivateUser(env.ctx, env.orgID, u.ID))
				} else {
					_, err = sc.PatchUser(env.ctx, env.orgID, u.ID, []scim.PatchOp{{Op: "replace", Path: "active", Value: false}})
					require.NoError(t, err)
				}
				invID := env.invite(env.orgID, email, "Admin", 7*24*time.Hour, false)

				_, err = p.login(env, "sub-offboarded", email)
				require.Error(t, err)
				assert.ErrorIs(t, err, auth.ErrSSOAccountInactive, "is_active = FALSE ist nie eine Einladung")
				assert.True(t, env.invitationOpen(invID), "Einladung bleibt unverbraucht")
				assert.Equal(t, 1, env.usersWith(email), "kein zweites Konto")
				// orgid-lint: global — Testabfrage über die eindeutige Test-E-Mail.
				assert.Equal(t, 0, env.count(`SELECT count(*) FROM users WHERE lower(email) = lower($1) AND is_active`, email),
					"is_active bleibt FALSE")
				assert.Equal(t, 0, env.sessionsOf(email), "G-22: keine Sitzung")
			})
		}
	}
}

// Ein deaktiviertes Konto in anderer Schreibweise der E-Mail bekommt über die
// Einladung keinen aktiven Zwilling (users.email ist case-sensitiv eindeutig).
func TestSSOInvitation_G6b_DeactivatedOtherSpellingGetsNoTwin(t *testing.T) {
	env := newInvEnv(t)
	_, err := env.pool.Exec(env.ctx, `INSERT INTO users (email, is_active, role) VALUES ('Bob@Example.org', FALSE, 'viewer')`)
	require.NoError(t, err)
	invID := env.invite(env.orgID, "bob@example.org", "Admin", 7*24*time.Hour, false)

	_, err = env.oidc("sub-bob", "bob@example.org", true, false)
	assert.ErrorIs(t, err, auth.ErrSSOAccountInactive)
	assert.Equal(t, auth.SSOErrAccountInactive, auth.SSOErrorCode(err))
	assert.True(t, env.invitationOpen(invID))
	assert.Equal(t, 1, env.usersWith("bob@example.org"))
}

// ── G-6c: ungültige Einladung wird nicht angenommen (JIT aus) ────────────────

func TestSSOInvitation_G6c_InvalidInvitationIsNotAccepted(t *testing.T) {
	const email = "kandidat@example.org"
	cases := []struct {
		name     string
		seed     func(env *invEnv) string // liefert die Einladungs-ID ("" = keine Zeile)
		verified bool
		want     error
		wantCode string
	}{
		{"abgelaufen", func(env *invEnv) string { return env.invite(env.orgID, email, "Admin", -time.Hour, false) },
			true, auth.ErrOIDCUserNotProvisioned, auth.SSOErrUserNotProvisioned},
		{"widerrufen (Zeile gelöscht)", func(env *invEnv) string {
			id := env.invite(env.orgID, email, "Admin", 7*24*time.Hour, false)
			um := usermgmt.NewService(env.pool, usermgmt.SMTPConfig{}, "")
			require.NoError(env.t, um.RevokeInvitation(env.ctx, env.orgID, id))
			return ""
		}, true, auth.ErrOIDCUserNotProvisioned, auth.SSOErrUserNotProvisioned},
		{"bereits angenommen", func(env *invEnv) string { return env.invite(env.orgID, email, "Admin", 7*24*time.Hour, true) },
			true, auth.ErrOIDCUserNotProvisioned, auth.SSOErrUserNotProvisioned},
		{"andere E-Mail", func(env *invEnv) string {
			return env.invite(env.orgID, "jemand-anders@example.org", "Admin", 7*24*time.Hour, false)
		},
			true, auth.ErrOIDCUserNotProvisioned, auth.SSOErrUserNotProvisioned},
		{"Einladung einer anderen Organisation", func(env *invEnv) string { return env.invite(env.otherOrg, email, "Admin", 7*24*time.Hour, false) },
			true, auth.ErrOIDCUserNotProvisioned, auth.SSOErrUserNotProvisioned},
		{"OIDC mit emailVerified = false bei gültiger Einladung", func(env *invEnv) string { return env.invite(env.orgID, email, "Admin", 7*24*time.Hour, false) },
			false, auth.ErrEmailNotVerified, auth.SSOErrEmailNotVerified},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newInvEnv(t)
			invID := tc.seed(env)
			var openBefore bool
			if invID != "" {
				openBefore = env.invitationOpen(invID)
			}
			users := env.count(`SELECT count(*) FROM users`)

			_, err := env.oidc("sub-kandidat", email, tc.verified, false)
			require.Error(t, err)
			assert.ErrorIs(t, err, tc.want)
			assert.Equal(t, tc.wantCode, auth.SSOErrorCode(err))
			assert.Equal(t, users, env.count(`SELECT count(*) FROM users`), "kein Konto angelegt")
			assert.Equal(t, 0, env.sessionsOf(email), "G-22: keine Sitzung")
			if invID != "" {
				assert.Equal(t, openBefore, env.invitationOpen(invID), "Einladung unverändert")
			}
		})
	}

	// emailVerified = false: auch bei JIT an kein Rückfall auf JIT — die Einladung
	// reserviert die Adresse.
	t.Run("emailVerified = false, JIT an: kein Rückfall auf JIT", func(t *testing.T) {
		env := newInvEnv(t)
		invID := env.invite(env.orgID, email, "Admin", 7*24*time.Hour, false)
		_, err := env.oidc("sub-kandidat", email, false, true)
		assert.ErrorIs(t, err, auth.ErrEmailNotVerified)
		assert.Equal(t, 0, env.usersWith(email))
		assert.True(t, env.invitationOpen(invID))
	})
}

// ── G-6d: einmalig, auch bei zwei gleichzeitigen Logins ─────────────────────

// Code-Review F6: Je Runde hat die Person ZWEI offene Einladungen (ältere
// Viewer, neueste SecurityAnalyst). Mit SKIP LOCKED nahmen zwei Logins je eine,
// liefen in einen Deadlock (40P01) oder bekamen die ältere Rolle. Jetzt müssen
// beide Logins gelingen — auch bei JIT aus findet der zweite das neue Konto —,
// genau ein Konto entsteht, mit der Rolle der neuesten, und keine bleibt offen.
func TestSSOInvitation_G6d_ConcurrentLoginsYieldOneAccount(t *testing.T) {
	type path struct {
		name  string
		login func(env *invEnv, sub, email string) (*auth.AuthResponse, error)
	}
	paths := []path{
		{name: "OIDC, JIT aus",
			login: func(env *invEnv, sub, email string) (*auth.AuthResponse, error) {
				return env.oidc(sub, email, true, false)
			}},
		{name: "OIDC, JIT an",
			login: func(env *invEnv, sub, email string) (*auth.AuthResponse, error) {
				return env.oidc(sub, email, true, true)
			}},
		{name: "SAML über Casdoor, JIT aus",
			login: func(env *invEnv, sub, email string) (*auth.AuthResponse, error) {
				return env.samlCasdoorJIT(sub, email, true, false)
			}},
		{name: "Direkt-SAML, JIT aus",
			login: func(env *invEnv, sub, email string) (*auth.AuthResponse, error) {
				return env.samlDirect(sub, email, false)
			}},
	}
	for _, p := range paths {
		t.Run(p.name, func(t *testing.T) {
			env := newInvEnv(t)
			for round := 0; round < 20; round++ {
				email := fmt.Sprintf("parallel-%d@example.org", round)
				sub := fmt.Sprintf("sub-parallel-%d", round)
				olderID := env.invite(env.orgID, email, "Viewer", 7*24*time.Hour, false)
				_, err := env.pool.Exec(env.ctx, `UPDATE user_invitations SET created_at = NOW() - INTERVAL '1 hour' WHERE id = $1::uuid AND org_id = $2::uuid`, olderID, env.orgID)
				require.NoError(t, err)
				invID := env.invite(env.orgID, email, "SecurityAnalyst", 7*24*time.Hour, false)

				var wg sync.WaitGroup
				start := make(chan struct{})
				errs := make([]error, 2)
				resps := make([]*auth.AuthResponse, 2)
				for i := range 2 {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						resps[i], errs[i] = p.login(env, sub, email)
					}()
				}
				close(start)
				wg.Wait()

				ok := 0
				for i, err := range errs {
					if err == nil {
						ok++
						assert.Equal(t, []string{"SecurityAnalyst"}, env.claims(resps[i]).Roles)
						continue
					}
					t.Errorf("Runde %d: Login scheitert: %v", round, err)
				}
				assert.Equal(t, 2, ok, "Runde %d: beide Logins gelingen", round)
				assert.Equal(t, 1, env.usersWith(email), "Runde %d: genau ein Konto", round)
				// orgid-lint: global — Testabfrage über die eindeutige Test-E-Mail; die Org steht im JOIN.
				assert.Equal(t, 1, env.count(`SELECT count(*) FROM org_members om JOIN users u ON u.id = om.user_id WHERE lower(u.email) = lower($1)`, email),
					"Runde %d: genau eine Mitgliedschaft", round)
				assert.False(t, env.invitationOpen(invID), "Runde %d: Einladung angenommen", round)
				assert.False(t, env.invitationOpen(olderID), "Runde %d: ältere Einladung geschlossen", round)
				platform, _, _, _ := env.member(email)
				assert.Equal(t, "SecurityAnalyst", platform, "Runde %d: Rolle der Einladung", round)
			}
		})
	}
}

// Ohne Verdrahtung verhält sich SSO wie „keine Einladung" (story 5.12).
func TestSSOInvitation_WithoutClaimerBehavesAsNoInvitation(t *testing.T) {
	env := newInvEnv(t)
	env.svc = auth.NewService(env.pool, nil, mustKeyIntegration(t))
	invID := env.invite(env.orgID, "ohne@example.org", "Admin", 7*24*time.Hour, false)
	_, err := env.oidc("sub-ohne", "ohne@example.org", true, false)
	assert.ErrorIs(t, err, auth.ErrOIDCUserNotProvisioned)
	assert.True(t, env.invitationOpen(invID))
}

// Security-Review F6: Der Casdoor-SAML-Proxy sieht die Assertion nicht selbst,
// nur die Antwort von Casdoor. Eine Einladung zählt dort nur, wenn Casdoor
// emailVerified = true meldet; fehlt das Feld, gilt die E-Mail als unbestätigt.
func TestSSOInvitation_CasdoorSAMLProxyNeedsConfirmedEmail(t *testing.T) {
	env := newInvEnv(t)
	email := "proxy-unbestaetigt@example.org"
	invID := env.invite(env.orgID, email, "Admin", 7*24*time.Hour, false)

	_, err := env.samlCasdoor("sub-proxy", email, false)
	require.Error(t, err)
	assert.ErrorIs(t, err, auth.ErrEmailNotVerified)
	assert.True(t, env.invitationOpen(invID), "Einladung bleibt offen")
	assert.Equal(t, 0, env.usersWith(email), "kein Rückfall auf JIT, kein Konto")
	assert.Equal(t, 0, env.sessionsOf(email), "G-22: keine Sitzung")
}

// Security-Review (HIGH): Der Proxy verknüpfte ein bestehendes Konto per E-Mail
// mit fest emailVerified = true. Ein Casdoor-Konto mit fremder, unbestätigter
// E-Mail übernahm so das Vakt-Konto. Jetzt gilt dieselbe Regel wie bei OIDC
// (ADR-0033): Verknüpfen nur mit gemeldetem emailVerified. Ein per Subject schon
// gebundenes Konto meldet sich weiter an; JIT ohne Einladung bleibt.
// (Bis zu diesem Fix hieß der Test ...KeepsExistingBehaviour und verlangte das
// Verknüpfen ohne emailVerified.)
func TestSSOInvitation_CasdoorSAMLProxyLinksOnlyConfirmedEmail(t *testing.T) {
	env := newInvEnv(t)
	email := "proxy-alt@example.org"
	var userID string
	require.NoError(t, env.pool.QueryRow(env.ctx,
		`INSERT INTO users (email, is_active, role) VALUES ($1, TRUE, 'viewer') RETURNING id::text`, email,
	).Scan(&userID))
	require.NoError(t, ensureMember(env.ctx, env.pool, userID, env.orgID))
	bound := func() string {
		var sub string
		require.NoError(t, env.pool.QueryRow(env.ctx,
			`SELECT COALESCE(oidc_subject, '') FROM users WHERE id = $1::uuid`, userID).Scan(&sub))
		return sub
	}

	_, err := env.samlCasdoor("sub-angreifer", email, false)
	require.Error(t, err, "ohne emailVerified keine Verknüpfung")
	assert.ErrorIs(t, err, auth.ErrEmailNotVerified)
	assert.Equal(t, auth.SSOErrEmailNotVerified, auth.SSOErrorCode(err))
	assert.Empty(t, bound(), "Konto bleibt ungebunden")
	assert.Equal(t, 0, env.sessionsOf(email), "keine Sitzung")

	resp, err := env.samlCasdoor("sub-proxy-alt", email, true)
	require.NoError(t, err, "mit bestätigter E-Mail wird verknüpft")
	assert.Equal(t, userID, env.claims(resp).UserID)
	assert.Equal(t, "sub-proxy-alt", bound())

	resp, err = env.samlCasdoor("sub-proxy-alt", email, false)
	require.NoError(t, err, "per Subject gebundenes Konto meldet sich ohne emailVerified weiter an")
	assert.Equal(t, userID, env.claims(resp).UserID)

	resp, err = env.samlCasdoor("sub-proxy-neu", "proxy-neu@example.org", false)
	require.NoError(t, err, "ohne Einladung bleibt die JIT-Anlage des Proxys")
	assert.Equal(t, []string{"Viewer"}, env.claims(resp).Roles)
}

// Dieselbe Fehlerklasse ohne Einladung: Die Kontosuche vergleicht die E-Mail
// exakt. Ohne Prüfung legte JIT neben einem deaktivierten "Kim@…" einen aktiven
// Zwilling "kim@…" an und hob so die Deaktivierung auf.
func TestSSOJIT_NoActiveTwinOfDeactivatedAccountInOtherSpelling(t *testing.T) {
	// code: was der Browser sieht. Direkt-SAML bleibt beim generischen
	// saml_provision_failed (C-7: ein Konto außerhalb der Organisation wird nicht verraten).
	paths := []struct {
		name  string
		login func(env *invEnv) (*auth.AuthResponse, error)
		code  func(error) string
		want  string
	}{
		{"OIDC, JIT an", func(env *invEnv) (*auth.AuthResponse, error) {
			return env.oidc("sub-kim", "kim@example.org", true, true)
		},
			auth.SSOErrorCode, auth.SSOErrAccountInactive},
		{"SAML über Casdoor", func(env *invEnv) (*auth.AuthResponse, error) {
			return env.samlCasdoor("sub-kim", "kim@example.org", true)
		},
			auth.SSOErrorCode, auth.SSOErrAccountInactive},
		{"Direkt-SAML, JIT an", func(env *invEnv) (*auth.AuthResponse, error) {
			return env.samlDirect("nameid-kim", "kim@example.org", true)
		},
			auth.SAMLErrorCode, auth.SAMLErrProvisionFailed},
	}
	for _, p := range paths {
		t.Run(p.name, func(t *testing.T) {
			env := newInvEnv(t)
			_, err := env.pool.Exec(env.ctx, `INSERT INTO users (email, is_active, role) VALUES ('Kim@Example.org', FALSE, 'viewer')`)
			require.NoError(t, err)

			_, err = p.login(env)
			require.Error(t, err)
			assert.Equal(t, p.want, p.code(err))
			assert.Equal(t, 1, env.usersWith("kim@example.org"), "kein Zwilling")
			assert.Equal(t, 0, env.sessionsOf("kim@example.org"))
		})
	}
}

// Security-Review (MED): Ohne sub machte der Proxy die E-Mail zum Subject. Die
// Subject-Suche traf so ein Konto mit oidc_subject = E-Mail, ganz ohne
// E-Mail-Bestätigung. Jetzt gilt I-2 wie bei OIDC: kein Subject, kein Login.
func TestSSOInvitation_CasdoorSAMLProxyWithoutSubjectIsRefused(t *testing.T) {
	env := newInvEnv(t)
	email := "proxy-altbindung@example.org"
	var userID string
	require.NoError(t, env.pool.QueryRow(env.ctx,
		`INSERT INTO users (email, is_active, role, oidc_provider, oidc_subject)
		 VALUES ($1, TRUE, 'viewer', 'saml', $1) RETURNING id::text`, email,
	).Scan(&userID))
	require.NoError(t, ensureMember(env.ctx, env.pool, userID, env.orgID))

	_, err := env.samlCasdoor("", email, false)
	require.Error(t, err)
	assert.ErrorIs(t, err, auth.ErrOIDCNoSubject)
	assert.Equal(t, 0, env.sessionsOf(email), "keine Sitzung")
	assert.Equal(t, 1, env.usersWith(email))
}

// Security-Review (LOW): Der Proxy legte per JIT immer an, auch mit
// CASDOOR_JIT_PROVISIONING aus. Jetzt gilt die Einstellung wie bei OIDC; eine
// Einladung gilt auch bei JIT aus.
func TestSSOInvitation_CasdoorSAMLProxyHonoursJITSetting(t *testing.T) {
	env := newInvEnv(t)
	_, err := env.samlCasdoorJIT("sub-unbekannt", "unbekannt@example.org", true, false)
	require.Error(t, err)
	assert.ErrorIs(t, err, auth.ErrSAMLUserNotProvisioned)
	assert.Equal(t, 0, env.usersWith("unbekannt@example.org"), "JIT aus legt kein Konto an")

	invID := env.invite(env.orgID, "eingeladen-proxy@example.org", "Admin", 7*24*time.Hour, false)
	resp, err := env.samlCasdoorJIT("sub-eingeladen", "eingeladen-proxy@example.org", true, false)
	require.NoError(t, err, "Einladung gilt auch bei JIT aus")
	assert.Equal(t, []string{"Admin"}, env.claims(resp).Roles)
	assert.False(t, env.invitationOpen(invID))
}

// G-6d, Code-Review F6: Link-Annahme (AcceptInvitation) und SSO-Login derselben
// Person gleichzeitig, mit wechselndem Zeitversatz. Beide Reihenfolgen müssen
// vorkommen. Gewinnt der Link, verknüpft der SSO-Login das neue Konto (bestätigte
// E-Mail); gewinnt SSO, findet der Link nichts Offenes mehr. Immer genau ein
// Konto, nie ein unerwarteter Fehler (kein 500).
func TestSSOInvitation_G6d_LinkAcceptVersusSSOLogin(t *testing.T) {
	env := newInvEnv(t)
	um := usermgmt.NewService(env.pool, usermgmt.SMTPConfig{}, "")
	linkWon, ssoWon := 0, 0
	// AcceptInvitation hasht zuerst das Passwort (bcrypt, einige 100 ms), daher
	// der Versatz bis 600 ms für den SSO-Login.
	for round := 0; round < 14; round++ {
		email := fmt.Sprintf("link-sso-%d@example.org", round)
		token := fmt.Sprintf("link-sso-token-%d-%d", round, time.Now().UnixNano())
		var invID string
		require.NoError(t, env.pool.QueryRow(env.ctx, `
			INSERT INTO user_invitations (org_id, email, role, token_hash, invited_by)
			VALUES ($1::uuid, $2, 'SecurityAnalyst', encode(sha256(convert_to($3, 'UTF8')), 'hex'), 'admin@example.org')
			RETURNING id::text`, env.orgID, email, token).Scan(&invID))

		delay := time.Duration(round%7) * 100 * time.Millisecond
		var wg sync.WaitGroup
		var linkErr, ssoErr error
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			linkErr = um.AcceptInvitation(env.ctx, usermgmt.AcceptInviteInput{Token: token, Name: "Link", Password: "Str0ng-Passw0rd!x"})
		}()
		go func() {
			defer wg.Done()
			<-start
			time.Sleep(delay)
			_, ssoErr = env.oidc("sub-"+email, email, true, false)
		}()
		close(start)
		wg.Wait()

		require.NoError(t, ssoErr, "Runde %d: SSO-Login gelingt in beiden Reihenfolgen", round)
		if linkErr == nil {
			linkWon++
		} else {
			require.ErrorIs(t, linkErr, usermgmt.ErrInvitationNotFound, "Runde %d: Link scheitert nur sauber", round)
			ssoWon++
		}
		assert.Equal(t, 1, env.usersWith(email), "Runde %d: genau ein Konto", round)
		assert.False(t, env.invitationOpen(invID), "Runde %d: Einladung angenommen", round)
		platform, _, _, _ := env.member(email)
		assert.Equal(t, "SecurityAnalyst", platform, "Runde %d: Rolle der Einladung", round)
	}
	assert.Positive(t, linkWon, "Link-Annahme gewinnt mindestens einmal")
	assert.Positive(t, ssoWon, "SSO-Login gewinnt mindestens einmal")
	t.Logf("Link gewann %d, SSO gewann %d", linkWon, ssoWon)
}
