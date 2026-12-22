// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/config"
)

// E1 (R1-KW-205, Story sso-lauffaehig G-6, G-7, G-22): Ein deaktiviertes Konto
// (users.is_active = FALSE) bekam per SSO eine Sitzung, weil provisionOIDCUser
// is_active nie las. Fehlte die Mitgliedschaft, endete der Login in HTTP 500.
//
// Die Tests fahren jeden der drei SSO-Wege bis zur HTTP-Antwort gegen eine
// echte Datenbank: OIDC über Casdoor (OIDCCallback), SAML über Casdoor
// (SAMLCallback) und Direkt-SAML (completeSAMLLogin). Casdoor ist ein Stub,
// der Rest ist echt. Geprüft wird, was zählt: Statuscode und Fehlercode, keine
// Zeile in refresh_sessions, kein Cookie access_token, der login_history-Eintrag.

type ssoAccountState struct {
	name     string
	active   bool
	member   bool
	wantOK   bool
	wantCode string // JSON-Code (Casdoor-Wege) bzw. error-Parameter (Direkt-SAML)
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

// casdoorOIDCStub beantwortet die beiden Aufrufe von OIDCLogin. accounts ordnet
// einem Autorisierungscode das Casdoor-Konto zu; der Token ist der Code selbst.
func casdoorOIDCStub(t *testing.T, accounts map[string]map[string]any) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": body["code"], "token_type": "Bearer"})
	})
	mux.HandleFunc("/api/get-account", func(w http.ResponseWriter, r *http.Request) {
		account, ok := accounts[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok", "sub": account["id"], "name": account["name"], "data": account,
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// casdoorSAMLStub beantwortet /api/saml/login so, wie SAMLLogin es liest.
func casdoorSAMLStub(t *testing.T, sub, email string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/saml/login", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"sub": sub, "email": email, "name": "SSO Test"})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func postJSON(t *testing.T, handler echo.HandlerFunc, path string, body map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(body)
	require.NoError(t, err)
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	require.NoError(t, handler(e.NewContext(req, rec)))
	return rec
}

func requireCasdoorOutcome(t *testing.T, pool *pgxpool.Pool, st ssoAccountState, rec *httptest.ResponseRecorder, userID, email string) {
	t.Helper()
	require.NotEqual(t, http.StatusInternalServerError, rec.Code, "SSO-Login endet in 500: %s", rec.Body.String())
	if st.wantOK {
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, 1, sessionCount(t, pool, userID), "Gegenprobe: aktives Mitglied muss eine Sitzung bekommen")
	} else {
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		var body map[string]string
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		require.Equal(t, st.wantCode, body["code"])
		require.Equal(t, 0, sessionCount(t, pool, userID), "abgelehnter SSO-Login hat eine Sitzung angelegt")
		requireNoAccessCookie(t, rec)
	}
	require.Equal(t, st.wantHistory, lastLoginResult(t, pool, email))
}

func TestSSOInactive_OIDCViaCasdoor(t *testing.T) {
	pool := samlTakeoverDB(t)
	for _, st := range ssoAccountStates {
		t.Run(st.name, func(t *testing.T) {
			tag := samlTakeoverTag()
			orgID := seedSAMLOrg(t, pool, "sso-inactive-oidc-"+tag)
			sub := "oidc-inactive-sub-" + tag
			email := "oidc-inactive-" + tag + "@example.com"
			userID := seedSSOAccount(t, pool, orgID, email, sub, "google", st.active, st.member)

			casdoor := casdoorOIDCStub(t, map[string]map[string]any{
				"code-" + tag: {"id": sub, "name": "SSO Test", "email": email, "emailVerified": true},
			})
			h := NewHandler(NewService(pool, nil, mustInternalKey(t)), &config.Config{
				CasdoorURL: casdoor.URL, CasdoorClientID: "c", CasdoorClientSecret: "s", FrontendURL: "http://localhost",
			})
			rec := postJSON(t, h.OIDCCallback, "/api/v1/auth/oidc/callback",
				map[string]string{"code": "code-" + tag, "state": "state-" + tag, "provider": "google"})
			requireCasdoorOutcome(t, pool, st, rec, userID, email)
		})
	}
}

// Der E-Mail-Abgleich verknüpft ein bestehendes Konto mit dem Subject des IdP.
// Ein deaktiviertes Konto wird abgelehnt, BEVOR etwas verknüpft wird.
func TestSSOInactive_OIDCEmailMatchDoesNotLinkInactiveAccount(t *testing.T) {
	pool := samlTakeoverDB(t)
	tag := samlTakeoverTag()
	orgID := seedSAMLOrg(t, pool, "sso-inactive-link-"+tag)
	email := "oidc-link-inactive-" + tag + "@example.com"
	userID := seedSSOAccount(t, pool, orgID, email, "", "", false, true)

	casdoor := casdoorOIDCStub(t, map[string]map[string]any{
		"code-" + tag: {"id": "new-sub-" + tag, "name": "SSO Test", "email": email, "emailVerified": true},
	})
	h := NewHandler(NewService(pool, nil, mustInternalKey(t)), &config.Config{
		CasdoorURL: casdoor.URL, CasdoorClientID: "c", CasdoorClientSecret: "s", FrontendURL: "http://localhost",
	})
	rec := postJSON(t, h.OIDCCallback, "/api/v1/auth/oidc/callback",
		map[string]string{"code": "code-" + tag, "state": "state-" + tag, "provider": "google"})

	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Equal(t, 0, sessionCount(t, pool, userID))
	var subject *string
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT oidc_subject FROM users WHERE id = $1::uuid`, userID).Scan(&subject))
	require.Nil(t, subject, "deaktiviertes Konto wurde mit dem IdP-Subject verknüpft")
	require.Equal(t, "inactive", lastLoginResult(t, pool, email))
}

func TestSSOInactive_SAMLViaCasdoor(t *testing.T) {
	pool := samlTakeoverDB(t)
	for _, st := range ssoAccountStates {
		t.Run(st.name, func(t *testing.T) {
			tag := samlTakeoverTag()
			orgID := seedSAMLOrg(t, pool, "sso-inactive-saml-"+tag)
			sub := "saml-inactive-sub-" + tag
			email := "saml-inactive-" + tag + "@example.com"
			userID := seedSSOAccount(t, pool, orgID, email, sub, "saml", st.active, st.member)

			casdoor := casdoorSAMLStub(t, sub, email)
			h := NewHandler(NewService(pool, nil, mustInternalKey(t)), &config.Config{CasdoorURL: casdoor.URL})
			rec := postJSON(t, h.SAMLCallback, "/api/v1/auth/saml/callback",
				map[string]string{"saml_response": "x", "relay_state": "y"})
			requireCasdoorOutcome(t, pool, st, rec, userID, email)
		})
	}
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

			code, loc, got := runSAMLLogin(t, pool, orgID, samlAssertion(nameID, email))
			require.NotEqual(t, http.StatusInternalServerError, code)
			if st.wantOK {
				require.Equal(t, http.StatusOK, code, "Redirect %s", loc)
				require.Equal(t, userID, got)
			} else {
				require.Equal(t, http.StatusFound, code)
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
