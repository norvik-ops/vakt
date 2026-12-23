// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// E1 (R1-KW-205, Story sso-lauffaehig G-6, G-7, G-22): Ein deaktiviertes Konto
// (users.is_active = FALSE) bekam per SSO eine Sitzung, weil provisionOIDCUser
// is_active nie las. Fehlte die Mitgliedschaft, endete der Login in HTTP 500.
//
// Die Tests fahren jeden der SSO-Wege bis zur HTTP-Antwort gegen eine
// echte Datenbank: OIDC über Casdoor (OIDCCallback) und Direkt-SAML
// (completeSAMLLogin). Casdoor ist ein Stub, der Rest ist echt. Den
// Casdoor-SAML-Proxy gibt es seit 2026-12-23 nicht mehr. Geprüft wird, was
// zählt: Statuscode und Fehlercode, keine Zeile in refresh_sessions, kein
// Cookie access_token, der login_history-Eintrag.

type ssoAccountState struct {
	name     string
	active   bool
	member   bool
	wantOK   bool
	wantCode string // error-Parameter des OIDC-Wegs
	// directCode weicht beim Direkt-SAML ab, wo das Konto ohne Mitgliedschaft
	// gar nicht gefunden wird (Suche ist an die Org gebunden, R1-SEC-01) und der
	// JIT-Versuch an der eindeutigen E-Mail scheitert. 5.8: bei Direkt-SAML
	// bleibt ein Konto außerhalb der Org saml_provision_failed (C-7).
	directCode string
	// wantHistory ist der erwartete login_history.result ("" = nicht geprüft).
	wantHistory       string
	wantDirectHistory string
}

var ssoAccountStates = []ssoAccountState{
	{
		name: "per SCIM-PATCH deaktiviert, Mitgliedschaft besteht", active: false, member: true,
		wantCode: "sso_account_inactive", directCode: "sso_account_inactive",
		wantHistory: "inactive", wantDirectHistory: "inactive",
	},
	{
		name: "per SCIM-DELETE deaktiviert, ohne Mitgliedschaft", active: false, member: false,
		wantCode: "sso_account_inactive", directCode: "saml_provision_failed",
		wantHistory: "inactive", wantDirectHistory: "provision_failed",
	},
	{
		name: "aktiv, ohne Mitgliedschaft", active: true, member: false,
		wantCode: "sso_account_inactive", directCode: "saml_provision_failed",
		wantHistory: "inactive", wantDirectHistory: "provision_failed",
	},
	{
		name: "aktiv mit Mitgliedschaft (Gegenprobe)", active: true, member: true,
		wantOK: true, wantHistory: "ok", wantDirectHistory: "ok",
	},
}

// seedSSOAccount legt ein SSO-Konto im gewünschten Zustand an. Der Zustand
// entspricht dem, was SCIM hinterlässt: PATCH active=false setzt nur is_active,
// DELETE entfernt zusätzlich die Mitgliedschaft (services/scim/service.go).
func seedSSOAccount(t *testing.T, pool *pgxpool.Pool, orgID, email, subject, provider string, active, member bool) string {
	t.Helper()
	ctx := context.Background()
	var userID string
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO users (email, display_name, oidc_subject, oidc_provider, is_active, role)
		VALUES ($1, $1, NULLIF($2, ''), NULLIF($3, ''), $4, 'viewer') RETURNING id::text`,
		email, subject, provider, active,
	).Scan(&userID))
	dropUserByEmail(t, pool, email)
	t.Cleanup(func() {
		// orgid-lint: global — Testdaten, über die eindeutige Test-E-Mail eingegrenzt.
		_, _ = pool.Exec(context.Background(), `DELETE FROM login_history WHERE email = $1`, email)
	})
	if member {
		_, err := pool.Exec(ctx, `
			INSERT INTO org_members (org_id, user_id, role_id)
			VALUES ($1::uuid, $2::uuid, (SELECT id FROM roles WHERE name = 'Admin'))`,
			orgID, userID)
		require.NoError(t, err)
	}
	return userID
}

func sessionCount(t *testing.T, pool *pgxpool.Pool, userID string) int {
	t.Helper()
	var n int
	// orgid-lint: global — Testabfrage, auf die Nutzer-ID des Testkontos eingegrenzt.
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT count(*) FROM refresh_sessions WHERE user_id = $1::uuid`, userID).Scan(&n))
	return n
}

func lastLoginResult(t *testing.T, pool *pgxpool.Pool, email string) string {
	t.Helper()
	var result string
	// orgid-lint: global — Testabfrage, auf die eindeutige Test-E-Mail eingegrenzt.
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT result FROM login_history WHERE email = $1 ORDER BY ts DESC LIMIT 1`, email,
	).Scan(&result))
	return result
}

func requireNoAccessCookie(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		require.NotEqual(t, "access_token", c.Name, "abgelehnter SSO-Login hat ein access_token-Cookie gesetzt")
	}
}

// OIDC läuft seit Schritt 3b (story sso-lauffaehig A2) als Browserweg: Einstieg
// und Rückweg per GET, Ablehnung als 302 auf /login?error=<code>. Der Test fährt
// den ganzen Weg über newOIDCEnv (oidc_flow_test.go), Konto in der
// Instanz-Organisation.
func TestSSOInactive_OIDCViaCasdoor(t *testing.T) {
	for _, st := range ssoAccountStates {
		t.Run(st.name, func(t *testing.T) {
			env := newOIDCEnv(t)
			tag := samlTakeoverTag()
			sub := "oidc-inactive-sub-" + tag
			email := "oidc-inactive-" + tag + "@example.com"
			userID := env.seedAccount(email, sub, env.issuer(), st.active, st.member)
			env.idp.add("code-"+tag, map[string]any{"id": sub, "name": "SSO Test", "email": email, "emailVerified": true})

			rec := env.login("code-" + tag)
			require.NotEqual(t, http.StatusInternalServerError, rec.Code, "SSO-Login endet in 500: %s", rec.Body.String())
			if st.wantOK {
				require.Equal(t, SSOCompletePath, location(rec), rec.Body.String())
				require.Equal(t, 1, sessionCount(t, env.pool, userID), "Gegenprobe: aktives Mitglied muss eine Sitzung bekommen")
			} else {
				requireRefused(t, rec, st.wantCode)
				require.Equal(t, 0, sessionCount(t, env.pool, userID), "abgelehnter SSO-Login hat eine Sitzung angelegt")
			}
			require.Equal(t, st.wantHistory, lastLoginResult(t, env.pool, email))
		})
	}
}

// Der E-Mail-Abgleich verknüpft ein bestehendes Konto mit dem Subject des IdP.
// Ein deaktiviertes Konto wird abgelehnt, BEVOR etwas verknüpft wird.
func TestSSOInactive_OIDCEmailMatchDoesNotLinkInactiveAccount(t *testing.T) {
	env := newOIDCEnv(t)
	tag := samlTakeoverTag()
	email := "oidc-link-inactive-" + tag + "@example.com"
	userID := env.seedAccount(email, "", "", false, true)
	env.idp.add("code-"+tag, map[string]any{"id": "new-sub-" + tag, "name": "SSO Test", "email": email, "emailVerified": true})

	requireRefused(t, env.login("code-"+tag), SSOErrAccountInactive)
	require.Equal(t, 0, sessionCount(t, env.pool, userID))
	var subject *string
	require.NoError(t, env.pool.QueryRow(context.Background(),
		`SELECT oidc_subject FROM users WHERE id = $1::uuid`, userID).Scan(&subject))
	require.Nil(t, subject, "deaktiviertes Konto wurde mit dem IdP-Subject verknüpft")
	require.Equal(t, "inactive", lastLoginResult(t, env.pool, email))
}

func TestSSOInactive_DirectSAML(t *testing.T) {
	pool := samlTakeoverDB(t)
	for _, st := range ssoAccountStates {
		t.Run(st.name, func(t *testing.T) {
			tag := samlTakeoverTag()
			orgID := seedSAMLOrg(t, pool, "inactive-"+tag)
			nameID := "direct-inactive-" + tag
			email := "direct-inactive-" + tag + "@example.com"
			userID := seedSSOAccount(t, pool, orgID, email, directSAMLSubject(orgID, nameID), providerSAMLDirect, st.active, st.member)

			ok, loc, got := runSAMLLogin(t, pool, orgID, samlAssertion(nameID, email))
			if st.wantOK {
				require.True(t, ok, "Redirect %s", loc)
				require.Equal(t, userID, got)
			} else {
				require.False(t, ok)
				require.Equal(t, "/login?error="+st.directCode, loc)
				require.Equal(t, 0, sessionCount(t, pool, userID), "abgelehnter Direkt-SAML-Login hat eine Sitzung angelegt")
			}
			require.Equal(t, st.wantDirectHistory, lastLoginResult(t, pool, email))
		})
	}
}

// Punkt 3 (Advisor-Befund): Die Middleware prüft is_active nur bei
// API-Schlüsseln. Eine SSO-Sitzung, die vor der Deaktivierung ausgegeben
// wurde, darf sich trotzdem nicht per Refresh verlängern: Refresh lädt
// is_active und Mitgliedschaft frisch (service.go, Refresh). Dieser Test belegt
// das für eine echte Direkt-SAML-Sitzung, mit Gegenprobe.
func TestSSOInactive_RefreshOfSSOSessionRefusedAfterDeactivation(t *testing.T) {
	pool := samlTakeoverDB(t)
	url := os.Getenv("VAKT_REDIS_URL")
	if url == "" {
		t.Skip("VAKT_REDIS_URL not set — der Refresh-Test braucht eine echte Redis (in CI gesetzt)")
	}
	opt, err := redis.ParseURL(url)
	require.NoError(t, err)
	rdb := redis.NewClient(opt)
	t.Cleanup(func() { _ = rdb.Close() })
	ctx := context.Background()
	require.NoError(t, rdb.Ping(ctx).Err())

	tag := samlTakeoverTag()
	orgID := seedSAMLOrg(t, pool, "refresh-"+tag)
	nameID := "refresh-" + tag
	email := "refresh-" + tag + "@example.com"
	userID := seedSSOAccount(t, pool, orgID, email, directSAMLSubject(orgID, nameID), providerSAMLDirect, true, true)

	svc := NewService(pool, rdb, mustInternalKey(t))
	first, err := svc.provisionSAMLUser(ctx, orgID, nameID, email, "R", "ua", true)
	require.NoError(t, err)
	second, err := svc.provisionSAMLUser(ctx, orgID, nameID, email, "R", "ua", true)
	require.NoError(t, err)

	// Gegenprobe: solange das Konto aktiv ist, verlängert Refresh die Sitzung.
	_, err = svc.Refresh(ctx, first.RefreshToken)
	require.NoError(t, err, "Refresh einer aktiven SSO-Sitzung muss gehen")

	// Wie SCIM-PATCH active=false: nur is_active, Mitgliedschaft bleibt.
	_, err = pool.Exec(ctx, `UPDATE users SET is_active = FALSE WHERE id = $1::uuid`, userID)
	require.NoError(t, err)
	_, err = svc.Refresh(ctx, second.RefreshToken)
	require.Error(t, err, "deaktiviertes Konto hat seine SSO-Sitzung per Refresh verlängert")
}
