// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/config"
	"github.com/matharnica/vakt/internal/license"
	sharedmw "github.com/matharnica/vakt/internal/shared/middleware"
)

// Story sso-lauffaehig, Schritt 3a/3b (A1, A2): der OIDC-Browserweg über die
// CASDOOR_*-Quelle, Ende zu Ende im Prozess. Echt sind Postgres, Redis, der
// Echo-Router mit denselben Limitern und Lizenz-Gates wie in cmd/api, die
// Cookies und die Weiterleitungen. Casdoor ist ein httptest-Server, der seine
// Aufrufe zählt (story 5.11: Go-Ebene mit Stub, der echte Casdoor kommt in A3).

// ─── Casdoor-Fake ────────────────────────────────────────────────────────────

type fakeCasdoor struct {
	srv          *httptest.Server
	tokenCalls   atomic.Int64
	accountCalls atomic.Int64

	mu          sync.Mutex
	accounts    map[string]map[string]any // code → Casdoor-Konto (data im Envelope)
	tokenMode   string                    // "" | "error" | "500" | "slow"
	accountMode string                    // "" | "envelope_error" | "500"
}

func newFakeCasdoor(t *testing.T) *fakeCasdoor {
	t.Helper()
	f := &fakeCasdoor{accounts: map[string]map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		f.tokenCalls.Add(1)
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		mode := f.tokenMode
		f.mu.Unlock()
		switch mode {
		case "error":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		case "500":
			http.Error(w, "upstream broken", http.StatusInternalServerError)
			return
		case "slow":
			time.Sleep(500 * time.Millisecond)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": body["code"], "token_type": "Bearer"})
	})
	mux.HandleFunc("/api/get-account", func(w http.ResponseWriter, r *http.Request) {
		f.accountCalls.Add(1)
		f.mu.Lock()
		mode := f.accountMode
		account, ok := f.accounts[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		f.mu.Unlock()
		switch mode {
		case "envelope_error":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "error", "msg": "token is invalid"})
			return
		case "500":
			http.Error(w, "upstream broken", http.StatusInternalServerError)
			return
		}
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok", "sub": account["id"], "name": account["name"], "data": account,
		})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCasdoor) add(code string, account map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accounts[code] = account
}

func (f *fakeCasdoor) set(tokenMode, accountMode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokenMode, f.accountMode = tokenMode, accountMode
}

func (f *fakeCasdoor) calls() int64 { return f.tokenCalls.Load() + f.accountCalls.Load() }

// ─── Testaufbau ──────────────────────────────────────────────────────────────

var (
	proSSO     = &license.License{Tier: "pro", Features: []string{license.FeatureSSO, license.FeatureSAMLAuth}}
	community  = &license.License{Tier: "community"}
	oidcIPSeq  atomic.Int64
	flowOrgSeq atomic.Int64
)

type oidcEnv struct {
	t     *testing.T
	pool  *pgxpool.Pool
	rdb   *redis.Client
	e     *echo.Echo
	cfg   *config.Config
	key   SymmetricKey
	idp   *fakeCasdoor
	orgID string
	ip    string

	licMu sync.Mutex
	lic   *license.License
}

func flowRedis(t *testing.T) *redis.Client {
	t.Helper()
	raw := os.Getenv("VAKT_REDIS_URL")
	if raw == "" {
		t.Skip("VAKT_REDIS_URL not set — der OIDC-Flow braucht eine echte Redis (in CI gesetzt)")
	}
	opt, err := redis.ParseURL(raw)
	require.NoError(t, err)
	rdb := redis.NewClient(opt)
	t.Cleanup(func() { _ = rdb.Close() })
	require.NoError(t, rdb.Ping(context.Background()).Err())
	return rdb
}

// seedFlowInstanceOrg legt die Organisation an, die resolveInstanceOrg als
// Instanz-Organisation findet: die älteste. Sie wird vor jede andere Zeile
// zurückdatiert, weil die gemeinsame Test-DB Organisationen anderer Pakete trägt.
func seedFlowInstanceOrg(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	slug := fmt.Sprintf("oidc-instance-%d-%d", os.Getpid(), flowOrgSeq.Add(1))
	var orgID string
	require.NoError(t, pool.QueryRow(context.Background(), `
		INSERT INTO organizations (name, slug, created_at)
		VALUES ($1, $1, COALESCE((SELECT min(created_at) FROM organizations), now()) - interval '1 day')
		RETURNING id::text`, slug,
	).Scan(&orgID))
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM organizations WHERE id = $1::uuid`, orgID)
	})
	return orgID
}

// newOIDCEnv baut den Auth-Teil des Routers wie cmd/api/routes.go: Gruppen-
// Limiter mit SkipPaths, eigene SSO-Töpfe (NewSSOLimiters), Lizenz am Context.
func newOIDCEnv(t *testing.T, mutate ...func(*config.Config)) *oidcEnv {
	t.Helper()
	pool := samlTakeoverDB(t)
	rdb := flowRedis(t)
	idp := newFakeCasdoor(t)
	cfg := &config.Config{
		CasdoorURL:          idp.srv.URL,
		CasdoorClientID:     "vakt-client",
		CasdoorClientSecret: "client-secret-for-tests",
		FrontendURL:         "https://vakt.example.test",
	}
	for _, m := range mutate {
		m(cfg)
	}
	n := oidcIPSeq.Add(1)
	env := &oidcEnv{
		t: t, pool: pool, rdb: rdb, cfg: cfg, idp: idp, key: mustInternalKey(t),
		orgID: seedFlowInstanceOrg(t, pool),
		ip:    fmt.Sprintf("10.%d.%d.%d", 100+os.Getpid()%100, (n/250)%250, n%250+1),
		lic:   proSSO,
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, p := range []string{"auth", "sso_methods", "sso_init", "sso_return"} {
			_ = rdb.Del(ctx, "rate:"+p+":"+env.ip).Err()
		}
	})
	env.e = env.buildEcho(NewService(pool, rdb, env.key), NewSSOLimiters(rdb))
	return env
}

func (env *oidcEnv) buildEcho(svc *Service, limiters SSOLimiters) *echo.Echo {
	e := echo.New()
	e.IPExtractor = echo.ExtractIPDirect()
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			env.licMu.Lock()
			c.Set("license", env.lic)
			env.licMu.Unlock()
			return next(c)
		}
	})
	g := e.Group("/api/v1/auth", sharedmw.SkipPaths(
		sharedmw.IPRateLimitRedis(svc.redis, "auth", 5, time.Minute, false), sharedmw.OwnLimitAuthRoutes...))
	Register(g, NewHandler(svc, env.cfg), nil, limiters)
	// Ein schreibender Endpunkt nur für Admins, hinter echter Paseto-Prüfung
	// und echter MFA-Pflicht der Organisation (G-10 Viewer-403, G-18).
	e.POST("/api/v1/probe/admin-write", func(c echo.Context) error { return c.NoContent(http.StatusNoContent) },
		AuthMiddleware(env.key, env.pool, svc.redis), MFAEnforceMiddleware(env.pool), RequireRole("Admin"))
	return e
}

func (env *oidcEnv) setLicence(l *license.License) {
	env.licMu.Lock()
	defer env.licMu.Unlock()
	env.lic = l
}

func (env *oidcEnv) do(method, target string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	env.t.Helper()
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = env.ip + ":41000"
	req.Header.Set("User-Agent", "oidc-flow-test")
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
	}
	rec := httptest.NewRecorder()
	env.e.ServeHTTP(rec, req)
	return rec
}

func (env *oidcEnv) initiate() (*httptest.ResponseRecorder, *http.Cookie) {
	env.t.Helper()
	rec := env.do(http.MethodGet, "/api/v1/auth/oidc/initiate")
	return rec, cookieNamed(rec, oidcStateCookie)
}

func (env *oidcEnv) callback(query string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	env.t.Helper()
	return env.do(http.MethodGet, "/api/v1/auth/oidc/callback?"+query, cookies...)
}

// login fährt Einstieg und Rückweg im selben Browser (Cookie oidc_state).
func (env *oidcEnv) login(code string) *httptest.ResponseRecorder {
	env.t.Helper()
	rec, stateCookie := env.initiate()
	require.Equal(env.t, http.StatusFound, rec.Code, rec.Body.String())
	require.NotNil(env.t, stateCookie, "initiate setzte kein oidc_state-Cookie: Location %s", rec.Header().Get(echo.HeaderLocation))
	return env.callback("code="+url.QueryEscape(code)+"&state="+stateCookie.Value, stateCookie)
}

func cookieNamed(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name && c.MaxAge >= 0 {
			return c
		}
	}
	return nil
}

func location(rec *httptest.ResponseRecorder) string { return rec.Header().Get(echo.HeaderLocation) }

// requireRefused prüft eine Ablehnung: 302 auf /login?error=code, keine
// JSON-Antwort, kein access_token-Cookie (G-15, G-22).
func requireRefused(t *testing.T, rec *httptest.ResponseRecorder, code string) {
	t.Helper()
	require.Equal(t, http.StatusFound, rec.Code, "body: %s", rec.Body.String())
	require.Equal(t, "/login?error="+code, location(rec))
	require.NotContains(t, rec.Header().Get(echo.HeaderContentType), "application/json")
	requireNoAccessCookie(t, rec)
}

func (env *oidcEnv) seedAccount(email, subject, provider string, active, member bool) string {
	env.t.Helper()
	return seedSSOAccount(env.t, env.pool, env.orgID, email, subject, provider, active, member)
}

func (env *oidcEnv) issuer() string { return oidcIssuer(env.cfg.CasdoorURL) }

func flowTag() string { return samlTakeoverTag() }

func usersWithEmail(t *testing.T, pool *pgxpool.Pool, email string) int {
	t.Helper()
	var n int
	// orgid-lint: global — Testabfrage, auf die eindeutige Test-E-Mail eingegrenzt.
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT count(*) FROM users WHERE email = $1`, email).Scan(&n))
	return n
}

func sessionsForEmail(t *testing.T, pool *pgxpool.Pool, email string) int {
	t.Helper()
	var n int
	// orgid-lint: global — Testabfrage, auf die eindeutige Test-E-Mail eingegrenzt.
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT count(*) FROM refresh_sessions rs JOIN users u ON u.id = rs.user_id
		WHERE u.email = $1`, email).Scan(&n))
	return n
}

func dropLoginHistory(t *testing.T, pool *pgxpool.Pool, email string) {
	t.Helper()
	t.Cleanup(func() {
		// orgid-lint: global — Testdaten, über die eindeutige Test-E-Mail eingegrenzt.
		_, _ = pool.Exec(context.Background(), `DELETE FROM login_history WHERE email = $1`, email)
	})
}

// ─── A-2, A-3: Einstieg ──────────────────────────────────────────────────────

func TestOIDCFlow_initiateRedirectsAndBindsState(t *testing.T) {
	env := newOIDCEnv(t)

	for _, target := range []string{
		"/api/v1/auth/oidc/initiate",
		// A-2: provider ist optional und wird ignoriert. Früher endete ein
		// unbekannter Provider erst NACH dem Login beim IdP (R1-07-B07-3).
		"/api/v1/auth/oidc/initiate?provider=okta",
	} {
		rec := env.do(http.MethodGet, target)
		require.Equal(t, http.StatusFound, rec.Code, rec.Body.String())

		loc, err := url.Parse(location(rec))
		require.NoError(t, err)
		assert.Equal(t, env.idp.srv.URL+"/login/oauth/authorize", loc.Scheme+"://"+loc.Host+loc.Path)
		q := loc.Query()
		assert.Equal(t, "vakt-client", q.Get("client_id"))
		assert.Equal(t, "code", q.Get("response_type"))
		assert.Equal(t, "https://vakt.example.test/api/v1/auth/oidc/callback", q.Get("redirect_uri"))
		assert.Equal(t, "openid profile email", q.Get("scope"))
		assert.NotContains(t, location(rec), "client-secret-for-tests", "Secret in der Weiterleitung")

		state := q.Get("state")
		require.Len(t, state, 32, "state muss 128 Bit Zufall sein (hex)")
		ck := cookieNamed(rec, oidcStateCookie)
		require.NotNil(t, ck)
		assert.Equal(t, state, ck.Value, "A-3: Cookie trägt den state der Anfrage")
		assert.True(t, ck.HttpOnly)
		assert.Equal(t, http.SameSiteLaxMode, ck.SameSite)
		assert.Equal(t, "/api/v1/auth/oidc", ck.Path)
		assert.Equal(t, 600, ck.MaxAge)

		ttl, err := env.rdb.TTL(context.Background(), oidcStateKeyPrefix+state).Result()
		require.NoError(t, err)
		assert.Greater(t, ttl, 9*time.Minute)
		assert.LessOrEqual(t, ttl, 10*time.Minute)
		_ = env.rdb.Del(context.Background(), oidcStateKeyPrefix+state)
	}
	assert.Zero(t, env.idp.calls(), "der Einstieg fragt Casdoor nicht an")
}

// ─── G-4, G-10, G-18: erfolgreicher Login ────────────────────────────────────

func TestOIDCFlow_happyPathSetsSessionCookiesAndRedirects(t *testing.T) {
	env := newOIDCEnv(t)
	tag := flowTag()
	email := "oidc-ok-" + tag + "@example.com"
	sub := "oidc-ok-sub-" + tag
	userID := env.seedAccount(email, sub, env.issuer(), true, true) // Rolle Admin
	env.idp.add("code-"+tag, map[string]any{"id": sub, "name": "ok", "email": email, "emailVerified": true})

	// G-18: Die Organisation verlangt TOTP; der SSO-Nutzer hat es zunächst nicht eingerichtet.
	_, err := env.pool.Exec(context.Background(), `UPDATE organizations SET require_mfa = TRUE WHERE id = $1::uuid`, env.orgID)
	require.NoError(t, err)

	rec := env.login("code-" + tag)
	require.Equal(t, http.StatusFound, rec.Code, rec.Body.String())
	require.Equal(t, SSOCompletePath, location(rec), "G-4: Weiterleitung auf die Abschlussseite")

	access := cookieNamed(rec, "access_token")
	require.NotNil(t, access, "G-4: kein access_token-Cookie")
	assert.True(t, access.HttpOnly)
	assert.Equal(t, http.SameSiteStrictMode, access.SameSite)
	assert.Equal(t, "/api/v1", access.Path)
	csrf := cookieNamed(rec, CSRFCookieName)
	require.NotNil(t, csrf, "G-4: kein csrf_token-Cookie")
	assert.NotEmpty(t, csrf.Value)

	// G-4: kein Token in URL oder Seiteninhalt.
	assert.NotContains(t, location(rec), access.Value)
	assert.NotContains(t, rec.Body.String(), access.Value)
	assert.NotContains(t, rec.Body.String(), "refresh_token")

	// Das oidc_state-Cookie ist verbraucht.
	var cleared bool
	for _, c := range rec.Result().Cookies() {
		if c.Name == oidcStateCookie && c.MaxAge < 0 {
			cleared = true
		}
	}
	assert.True(t, cleared, "oidc_state-Cookie wird nach dem Rückweg gelöscht")

	claims, err := ParseAccessToken(env.key, access.Value)
	require.NoError(t, err)
	assert.Equal(t, userID, claims.UserID)
	assert.Equal(t, env.orgID, claims.OrgID, "Sitzung gilt für die Instanz-Organisation")
	assert.Equal(t, []string{"Admin"}, claims.Roles, "G-10: bestehender Admin bleibt Admin")
	assert.True(t, claims.MFA, "G-18: SSO-Tokens tragen mfa = true")

	assert.Equal(t, 1, sessionCount(t, env.pool, userID))
	assert.Equal(t, "ok", lastLoginResult(t, env.pool, email))

	// G-18 (Stand origin/main, bewusst unverändert): Verlangt die Organisation
	// TOTP, muss auch ein SSO-Nutzer TOTP in Vakt eingerichtet haben. Ohne
	// Einrichtung blockiert die Org-Pflicht die SSO-Sitzung (MFA_REQUIRED).
	probe := env.do(http.MethodPost, "/api/v1/probe/admin-write", access)
	assert.Equal(t, http.StatusForbidden, probe.Code, "SSO-Sitzung ohne TOTP-Einrichtung kam an der Org-MFA-Pflicht vorbei: %s", probe.Body.String())
	assert.Contains(t, probe.Body.String(), "MFA_REQUIRED")

	// Mit eingerichtetem TOTP gilt der SSO-Login als nachgewiesener zweiter
	// Faktor (mfa = true): kein zusätzlicher TOTP-Schritt nach dem IdP.
	_, err = env.pool.Exec(context.Background(),
		`INSERT INTO totp_secrets (user_id, secret, enabled) VALUES ($1::uuid, 'not-a-real-secret', TRUE)`, userID)
	require.NoError(t, err)
	probe = env.do(http.MethodPost, "/api/v1/probe/admin-write", access)
	assert.Equal(t, http.StatusNoContent, probe.Code, "SSO-Admin mit TOTP-Einrichtung blockiert: %s", probe.Body.String())

	// Gegenprobe: Eine Passwort-Sitzung (mfa=false) desselben Kontos bleibt an
	// der Org-MFA-Pflicht hängen.
	pwSession, err := IssueAccessToken(env.key, Claims{UserID: userID, OrgID: env.orgID, Roles: []string{"Admin"}})
	require.NoError(t, err)
	blocked := env.do(http.MethodPost, "/api/v1/probe/admin-write", &http.Cookie{Name: "access_token", Value: pwSession})
	assert.Equal(t, http.StatusForbidden, blocked.Code, "Passwort-Sitzung ohne zweiten Faktor kam durch: %s", blocked.Body.String())

	// G-10: Rolle in Vakt geändert → beim nächsten SSO-Login gilt die neue Rolle.
	_, err = env.pool.Exec(context.Background(), `
		UPDATE org_members SET role_id = (SELECT id FROM roles WHERE name = 'Viewer')
		WHERE user_id = $1::uuid AND org_id = $2::uuid`, userID, env.orgID)
	require.NoError(t, err)
	rec = env.login("code-" + tag)
	require.Equal(t, SSOCompletePath, location(rec))
	claims, err = ParseAccessToken(env.key, cookieNamed(rec, "access_token").Value)
	require.NoError(t, err)
	assert.Equal(t, []string{"Viewer"}, claims.Roles)
}

// ─── G-8, G-9, G-10, A-12: JIT ───────────────────────────────────────────────

func TestOIDCFlow_jitOnCreatesViewerThatCannotWrite(t *testing.T) {
	env := newOIDCEnv(t, func(c *config.Config) { c.CasdoorJITProvisioning = true })
	tag := flowTag()
	email := "oidc-jit-" + tag + "@example.com"
	dropUserByEmail(t, env.pool, email)
	dropLoginHistory(t, env.pool, email)
	env.idp.add("code-"+tag, map[string]any{"id": "jit-sub-" + tag, "name": "jit", "email": email, "emailVerified": true})

	rec := env.login("code-" + tag)
	require.Equal(t, SSOCompletePath, location(rec), rec.Body.String())

	var provider, role, orgID string
	// orgid-lint: global — Testabfrage, auf die eindeutige Test-E-Mail eingegrenzt.
	require.NoError(t, env.pool.QueryRow(context.Background(), `
		SELECT u.oidc_provider, r.name, om.org_id::text FROM users u
		JOIN org_members om ON om.user_id = u.id JOIN roles r ON r.id = om.role_id
		WHERE u.email = $1`, email).Scan(&provider, &role, &orgID))
	assert.Equal(t, env.issuer(), provider, "neues Konto trägt den Issuer (I-1)")
	assert.Equal(t, "Viewer", role, "G-8: JIT legt einen Viewer an")
	assert.Equal(t, env.orgID, orgID, "G-8: Mitglied der Instanz-Organisation")

	probe := env.do(http.MethodPost, "/api/v1/probe/admin-write", cookieNamed(rec, "access_token"))
	assert.Equal(t, http.StatusForbidden, probe.Code, "G-10: per JIT angelegter Viewer darf nicht schreiben")
}

func TestOIDCFlow_jitDefaultIsOff(t *testing.T) {
	t.Setenv("CASDOOR_JIT_PROVISIONING", "")
	env := newOIDCEnv(t)
	require.False(t, env.cfg.CasdoorJITProvisioning, "A-12: JIT ist ohne Variable aus")
	tag := flowTag()
	email := "oidc-nojit-" + tag + "@example.com"
	dropUserByEmail(t, env.pool, email)
	dropLoginHistory(t, env.pool, email)
	env.idp.add("code-"+tag, map[string]any{"id": "nojit-sub-" + tag, "name": "x", "email": email, "emailVerified": true})

	var before int
	require.NoError(t, env.pool.QueryRow(context.Background(), `SELECT count(*) FROM users`).Scan(&before))
	requireRefused(t, env.login("code-"+tag), SSOErrUserNotProvisioned)
	assert.Zero(t, usersWithEmail(t, env.pool, email), "G-9: kein Konto angelegt")
	assert.Equal(t, "oidc_failed", lastLoginResult(t, env.pool, email))
}

// ─── G-22 und die Ablehnungen aus 5.8, tabellengetrieben ─────────────────────

func TestOIDCFlow_refusalsIssueNoSession(t *testing.T) {
	type setup func(env *oidcEnv, tag, email string) // legt Konto und Casdoor-Profil an
	verified := func(env *oidcEnv, tag, email string, extra map[string]any) {
		acc := map[string]any{"id": "ref-sub-" + tag, "name": "r", "email": email, "emailVerified": true}
		for k, v := range extra {
			acc[k] = v
		}
		env.idp.add("code-"+tag, acc)
	}
	cases := []struct {
		name        string
		jit         bool
		setup       setup
		wantCode    string
		wantHistory string
	}{
		{"G-6 deaktiviert, Mitgliedschaft besteht", false, func(env *oidcEnv, tag, email string) {
			env.seedAccount(email, "ref-sub-"+tag, env.issuer(), false, true)
			verified(env, tag, email, nil)
		}, SSOErrAccountInactive, "inactive"},
		{"G-6 deaktiviert, auch mit JIT an", true, func(env *oidcEnv, tag, email string) {
			env.seedAccount(email, "ref-sub-"+tag, env.issuer(), false, true)
			verified(env, tag, email, nil)
		}, SSOErrAccountInactive, "inactive"},
		{"G-7 ohne Mitgliedschaft", false, func(env *oidcEnv, tag, email string) {
			env.seedAccount(email, "ref-sub-"+tag, env.issuer(), true, false)
			verified(env, tag, email, nil)
		}, SSOErrAccountInactive, "inactive"},
		{"A-9 nur Mitglied einer anderen Organisation", true, func(env *oidcEnv, tag, email string) {
			other := seedSAMLOrg(t, env.pool, "a9-"+tag)
			seedSSOAccount(t, env.pool, other, email, "ref-sub-"+tag, env.issuer(), true, true)
			verified(env, tag, email, nil)
		}, SSOErrAccountInactive, "inactive"},
		{"G-11 lokales Konto, E-Mail unbestätigt", false, func(env *oidcEnv, tag, email string) {
			env.seedAccount(email, "", "", true, true)
			verified(env, tag, email, map[string]any{"emailVerified": false})
		}, SSOErrEmailNotVerified, "oidc_failed"},
		{"G-9 unbekannt, JIT aus", false, func(env *oidcEnv, tag, email string) {
			dropUserByEmail(t, env.pool, email)
			dropLoginHistory(t, env.pool, email)
			verified(env, tag, email, nil)
		}, SSOErrUserNotProvisioned, "oidc_failed"},
		{"A-11 keine E-Mail", true, func(env *oidcEnv, tag, email string) {
			env.idp.add("code-"+tag, map[string]any{"id": "ref-sub-" + tag, "name": "r", "emailVerified": true})
		}, SSOErrNoEmail, ""},
		{"I-2 kein Subject", true, func(env *oidcEnv, tag, email string) {
			dropUserByEmail(t, env.pool, email)
			dropLoginHistory(t, env.pool, email)
			env.idp.add("code-"+tag, map[string]any{"name": "r", "email": email, "emailVerified": true})
		}, SSOErrFailed, "oidc_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newOIDCEnv(t, func(c *config.Config) { c.CasdoorJITProvisioning = tc.jit })
			tag := flowTag()
			email := "oidc-ref-" + tag + "@example.com"
			tc.setup(env, tag, email)
			usersBefore := usersWithEmail(t, env.pool, email)

			rec := env.login("code-" + tag)
			requireRefused(t, rec, tc.wantCode)
			assert.Equal(t, usersBefore, usersWithEmail(t, env.pool, email), "Ablehnung hat ein Konto angelegt")
			assert.Zero(t, sessionsForEmail(t, env.pool, email), "G-22: Ablehnung hat eine Sitzung angelegt")
			if tc.wantHistory != "" {
				assert.Equal(t, tc.wantHistory, lastLoginResult(t, env.pool, email))
			}
		})
	}
}

// ─── A-4 bis A-8, A-14: State an den Browser gebunden ────────────────────────

func TestOIDCFlow_stateBinding(t *testing.T) {
	newAccount := func(t *testing.T, env *oidcEnv) (code, email string) {
		tag := flowTag()
		email = "oidc-state-" + tag + "@example.com"
		env.seedAccount(email, "state-sub-"+tag, env.issuer(), true, true)
		env.idp.add("code-"+tag, map[string]any{"id": "state-sub-" + tag, "name": "s", "email": email, "emailVerified": true})
		return "code-" + tag, email
	}

	t.Run("A-4 falscher State zum Cookie", func(t *testing.T) {
		env := newOIDCEnv(t)
		code, email := newAccount(t, env)
		_, ck := env.initiate()
		requireRefused(t, env.callback("code="+code+"&state=deadbeefdeadbeefdeadbeefdeadbeef", ck), SSOErrStateInvalid)
		assert.Zero(t, env.idp.calls(), "A-4: Casdoor darf bei falschem State nicht angefragt werden")
		assert.Zero(t, sessionsForEmail(t, env.pool, email))
	})

	t.Run("A-6 fremder Browser ohne Cookie (Login-CSRF)", func(t *testing.T) {
		env := newOIDCEnv(t)
		code, email := newAccount(t, env)
		_, ck := env.initiate() // der Angreifer startet den Login in SEINEM Browser
		requireRefused(t, env.callback("code="+code+"&state="+ck.Value), SSOErrStateInvalid)
		assert.Zero(t, env.idp.calls())
		assert.Zero(t, sessionsForEmail(t, env.pool, email))
	})

	t.Run("A-5 Replay, auch mit Original-Cookie", func(t *testing.T) {
		env := newOIDCEnv(t)
		code, email := newAccount(t, env)
		_, ck := env.initiate()
		first := env.callback("code="+code+"&state="+ck.Value, ck)
		require.Equal(t, SSOCompletePath, location(first))
		calls := env.idp.calls()

		requireRefused(t, env.callback("code="+code+"&state="+ck.Value, ck), SSOErrStateInvalid)
		assert.Equal(t, calls, env.idp.calls(), "A-5: Replay fragt Casdoor nicht noch einmal")
		assert.Equal(t, 1, sessionsForEmail(t, env.pool, email), "A-5: keine zweite Sitzung")
	})

	t.Run("A-7 abgelaufener State", func(t *testing.T) {
		env := newOIDCEnv(t)
		code, email := newAccount(t, env)
		_, ck := env.initiate()
		// Die TTL von 10 Minuten verstreicht in Redis (verkürzt, sonst gleich).
		require.NoError(t, env.rdb.PExpire(context.Background(), oidcStateKeyPrefix+ck.Value, 20*time.Millisecond).Err())
		time.Sleep(60 * time.Millisecond)
		requireRefused(t, env.callback("code="+code+"&state="+ck.Value, ck), SSOErrStateInvalid)
		assert.Zero(t, env.idp.calls())
		assert.Zero(t, sessionsForEmail(t, env.pool, email))
	})

	t.Run("A-8 Abbruch beim IdP verbraucht den State, neuer Versuch geht sofort", func(t *testing.T) {
		env := newOIDCEnv(t)
		code, email := newAccount(t, env)
		_, ck := env.initiate()
		requireRefused(t, env.callback("error=access_denied&state="+ck.Value, ck), SSOErrCancelled)
		exists, err := env.rdb.Exists(context.Background(), oidcStateKeyPrefix+ck.Value).Result()
		require.NoError(t, err)
		assert.Zero(t, exists, "A-8: State nach Abbruch verbraucht")
		assert.Zero(t, env.idp.calls())
		assert.Zero(t, sessionsForEmail(t, env.pool, email))

		assert.Equal(t, SSOCompletePath, location(env.login(code)), "A-8: neuer Versuch gelingt sofort")
	})

	t.Run("A-14 zwei Tabs: nur der zweite Login gilt", func(t *testing.T) {
		env := newOIDCEnv(t)
		code, email := newAccount(t, env)
		_, first := env.initiate()
		_, second := env.initiate() // überschreibt das Cookie im selben Browser
		requireRefused(t, env.callback("code="+code+"&state="+first.Value, second), SSOErrStateInvalid)
		assert.Zero(t, sessionsForEmail(t, env.pool, email), "A-14: keine Sitzung aus dem ersten Tab")
		ok := env.callback("code="+code+"&state="+second.Value, second)
		assert.Equal(t, SSOCompletePath, location(ok))
		assert.Equal(t, 1, sessionsForEmail(t, env.pool, email))
	})
}

// ─── G-19: IdP nicht erreichbar oder Token-Tausch scheitert ──────────────────

func TestOIDCFlow_idpFailuresEndAsSSOFailed(t *testing.T) {
	require.LessOrEqual(t, oidcHTTPTimeoutDefault, 10*time.Second, "G-19: Zeitüberschreitung höchstens 10 s")

	cases := []struct {
		name, tokenMode, accountMode string
	}{
		{"Token-Endpunkt meldet Fehler", "error", ""},
		{"Token-Endpunkt 5xx", "500", ""},
		{"Zeitüberschreitung", "slow", ""},
		{"get-account mit Fehler-Envelope", "", "envelope_error"},
		{"get-account 5xx", "", "500"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newOIDCEnv(t, func(c *config.Config) { c.CasdoorJITProvisioning = true })
			if tc.tokenMode == "slow" {
				old := oidcHTTPTimeout
				oidcHTTPTimeout = 100 * time.Millisecond
				t.Cleanup(func() { oidcHTTPTimeout = old })
			}
			tag := flowTag()
			email := "oidc-idpfail-" + tag + "@example.com"
			dropUserByEmail(t, env.pool, email)
			env.idp.add("code-"+tag, map[string]any{"id": "idpfail-" + tag, "name": "f", "email": email, "emailVerified": true})
			env.idp.set(tc.tokenMode, tc.accountMode)

			var failedBefore int
			require.NoError(t, env.pool.QueryRow(context.Background(), `
				SELECT count(*) FROM login_history WHERE org_id = $1::uuid AND result = 'oidc_failed'`, env.orgID).Scan(&failedBefore))

			rec, ck := env.initiate()
			require.Equal(t, http.StatusFound, rec.Code)
			requireRefused(t, env.callback("code=code-"+tag+"&state="+ck.Value, ck), SSOErrFailed)

			exists, err := env.rdb.Exists(context.Background(), oidcStateKeyPrefix+ck.Value).Result()
			require.NoError(t, err)
			assert.Zero(t, exists, "G-19: State verbraucht")
			assert.Zero(t, usersWithEmail(t, env.pool, email), "G-19: kein Konto")

			var failedAfter int
			require.NoError(t, env.pool.QueryRow(context.Background(), `
				SELECT count(*) FROM login_history WHERE org_id = $1::uuid AND result = 'oidc_failed'`, env.orgID).Scan(&failedAfter))
			assert.Equal(t, failedBefore+1, failedAfter, "G-19: login_history mit oidc_failed")
		})
	}
}

// ─── G-2, G-16, G-21: Lizenz und Demo ────────────────────────────────────────

func TestOIDCFlow_licenceAndDemoGateRedirect(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	expired := &license.License{Tier: "pro", Features: []string{license.FeatureSSO, license.FeatureSAMLAuth}, ExpiresAt: &past, Expired: true}

	for _, tc := range []struct {
		name string
		lic  *license.License
		demo bool
	}{
		{"G-2 Community", community, false},
		{"G-21 Lizenz abgelaufen", expired, false},
		{"G-16 Demo-Modus", proSSO, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newOIDCEnv(t, func(c *config.Config) { c.DemoSeed = tc.demo })
			env.setLicence(tc.lic)

			methods := env.do(http.MethodGet, "/api/v1/auth/sso/methods")
			require.Equal(t, http.StatusOK, methods.Code, "G-2: sso/methods scheitert nie mit 402")
			assert.JSONEq(t, `{"oidc":false,"saml":false}`, methods.Body.String())

			keysBefore, err := env.rdb.Keys(context.Background(), oidcStateKeyPrefix+"*").Result()
			require.NoError(t, err)
			rec, ck := env.initiate()
			requireRefused(t, rec, SSOErrUnavailable)
			assert.Nil(t, ck, "kein State-Cookie ohne Lizenz")
			keysAfter, err := env.rdb.Keys(context.Background(), oidcStateKeyPrefix+"*").Result()
			require.NoError(t, err)
			assert.Len(t, keysAfter, len(keysBefore), "ohne Lizenz wird kein State gespeichert")

			requireRefused(t, env.callback("code=x&state=y", &http.Cookie{Name: oidcStateCookie, Value: "y"}), SSOErrUnavailable)
			requireRefused(t, env.do(http.MethodGet, "/api/v1/auth/saml/initiate"), SSOErrUnavailable)
			requireRefused(t, env.do(http.MethodPost, "/api/v1/auth/saml/acs"), SSOErrUnavailable)
			assert.Zero(t, env.idp.calls())

			if tc.lic != community {
				return
			}
			// Community: Die Metadaten bleiben 402 JSON (G-2). Eine abgelaufene
			// Lizenz behält dort ihr Leserecht (GET), das ist kein Login.
			meta := env.do(http.MethodGet, "/api/v1/auth/saml/metadata")
			assert.Equal(t, http.StatusPaymentRequired, meta.Code)
		})
	}

	t.Run("G-21 Lizenz läuft zwischen Einstieg und Rückweg ab", func(t *testing.T) {
		env := newOIDCEnv(t)
		tag := flowTag()
		email := "oidc-lic-" + tag + "@example.com"
		env.seedAccount(email, "lic-sub-"+tag, env.issuer(), true, true)
		env.idp.add("code-"+tag, map[string]any{"id": "lic-sub-" + tag, "name": "l", "email": email, "emailVerified": true})

		_, ck := env.initiate()
		require.NotNil(t, ck)
		env.setLicence(expired)
		requireRefused(t, env.callback("code=code-"+tag+"&state="+ck.Value, ck), SSOErrUnavailable)
		assert.Zero(t, env.idp.calls(), "G-21: Casdoor wird nach Lizenzablauf nicht angefragt")
		assert.Zero(t, sessionsForEmail(t, env.pool, email))

		// Die Service-Prüfung greift auch ohne das Routen-Gate (Lehre: ein Gate
		// an der Route ist nicht die einzige Durchsetzung).
		svc := NewService(env.pool, env.rdb, env.key)
		_, err := svc.CompleteOIDCLogin(context.Background(), env.cfg, expired,
			OIDCCallbackParams{State: ck.Value, CookieState: ck.Value, Code: "code-" + tag})
		assert.ErrorIs(t, err, ErrSSOUnavailable)
		assert.Zero(t, env.idp.calls())
	})
}

// ─── G-1, A-10: sso/methods ──────────────────────────────────────────────────

func TestOIDCFlow_ssoMethods(t *testing.T) {
	env := newOIDCEnv(t)
	rec := env.do(http.MethodGet, "/api/v1/auth/sso/methods")
	require.Equal(t, http.StatusOK, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, map[string]any{"oidc": true, "saml": false}, body, "G-1: genau zwei Felder; SAML bis Teil C aus")
	for _, secret := range []string{env.cfg.CasdoorURL, env.cfg.CasdoorClientID, env.cfg.CasdoorClientSecret, env.orgID, "http"} {
		assert.NotContains(t, rec.Body.String(), secret, "G-1: sso/methods verrät %q", secret)
	}

	for _, missing := range []string{"CASDOOR_URL", "CASDOOR_CLIENT_ID", "CASDOOR_CLIENT_SECRET"} {
		t.Run("A-10 ohne "+missing, func(t *testing.T) {
			env := newOIDCEnv(t, func(c *config.Config) {
				switch missing {
				case "CASDOOR_URL":
					c.CasdoorURL = ""
				case "CASDOOR_CLIENT_ID":
					c.CasdoorClientID = ""
				case "CASDOOR_CLIENT_SECRET":
					c.CasdoorClientSecret = ""
				}
			})
			assert.Equal(t, []string{missing}, env.cfg.CasdoorEnvMissing(), "A-10: Warnung nennt die fehlende Variable")
			rec := env.do(http.MethodGet, "/api/v1/auth/sso/methods")
			assert.JSONEq(t, `{"oidc":false,"saml":false}`, rec.Body.String())
			r, ck := env.initiate()
			requireRefused(t, r, SSOErrUnavailable)
			assert.Nil(t, ck)
		})
	}
}

// ─── G-20: Redis nicht erreichbar ────────────────────────────────────────────

func TestOIDCFlow_redisDownEndsAsUnavailable(t *testing.T) {
	env := newOIDCEnv(t)
	dead := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialTimeout: 100 * time.Millisecond})
	t.Cleanup(func() { _ = dead.Close() })
	// Service und Limiter hängen an der toten Redis — wie bei einem Ausfall.
	env.e = env.buildEcho(NewService(env.pool, dead, env.key), NewSSOLimiters(dead))

	rec, ck := env.initiate()
	requireRefused(t, rec, SSOErrUnavailable)
	assert.Nil(t, ck, "G-20: ohne Redis keine Weiterleitung zu Casdoor")

	requireRefused(t, env.callback("code=x&state=abc", &http.Cookie{Name: oidcStateCookie, Value: "abc"}), SSOErrUnavailable)
	assert.Zero(t, env.idp.calls())

	// Die Limiter bleiben offen: sso/methods antwortet weiter.
	assert.Equal(t, http.StatusOK, env.do(http.MethodGet, "/api/v1/auth/sso/methods").Code)
}

// ─── I-1, I-3: Issuer-Bindung und IdP-Wechsel ────────────────────────────────

func TestOIDCFlow_subjectIsBoundToIssuer(t *testing.T) {
	env := newOIDCEnv(t, func(c *config.Config) { c.CasdoorJITProvisioning = true })
	tag := flowTag()
	sub := "shared-sub-" + tag
	victimEmail := "oidc-victim-" + tag + "@example.com"
	victim := env.seedAccount(victimEmail, sub, "casdoor:https://other-idp.example", true, true)

	attackerEmail := "oidc-attacker-" + tag + "@example.com"
	dropUserByEmail(t, env.pool, attackerEmail)
	dropLoginHistory(t, env.pool, attackerEmail)
	env.idp.add("code-"+tag, map[string]any{"id": sub, "name": "a", "email": attackerEmail, "emailVerified": true})

	rec := env.login("code-" + tag)
	require.Equal(t, SSOCompletePath, location(rec))
	claims, err := ParseAccessToken(env.key, cookieNamed(rec, "access_token").Value)
	require.NoError(t, err)
	assert.NotEqual(t, victim, claims.UserID, "I-1: dasselbe Subject eines anderen Issuers traf ein fremdes Konto")
	assert.Zero(t, sessionCount(t, env.pool, victim))

	var provider string
	require.NoError(t, env.pool.QueryRow(context.Background(),
		`SELECT oidc_provider FROM users WHERE id = $1::uuid`, victim).Scan(&provider))
	assert.Equal(t, "casdoor:https://other-idp.example", provider, "Opferkonto verändert")
}

func TestOIDCFlow_idpSwitchRelinksOnlyByVerifiedEmail(t *testing.T) {
	var mu sync.Mutex
	var entries []SSOAuditEntry
	old := ssoAuditFn
	SetSSOAuditWriter(func(_ context.Context, e SSOAuditEntry) {
		mu.Lock()
		defer mu.Unlock()
		entries = append(entries, e)
	})
	t.Cleanup(func() { SetSSOAuditWriter(old) })

	t.Run("bestätigte E-Mail verknüpft neu und schreibt Audit", func(t *testing.T) {
		env := newOIDCEnv(t)
		tag := flowTag()
		email := "oidc-relink-" + tag + "@example.com"
		// Altkonto aus der Zeit vor der Issuer-Bindung (Provider-Wert "google").
		userID := env.seedAccount(email, "old-sub-"+tag, "google", true, true)
		env.idp.add("code-"+tag, map[string]any{"id": "new-sub-" + tag, "name": "r", "email": email, "emailVerified": true})

		rec := env.login("code-" + tag)
		require.Equal(t, SSOCompletePath, location(rec))

		var subject, provider string
		require.NoError(t, env.pool.QueryRow(context.Background(),
			`SELECT oidc_subject, oidc_provider FROM users WHERE id = $1::uuid`, userID).Scan(&subject, &provider))
		assert.Equal(t, "new-sub-"+tag, subject)
		assert.Equal(t, env.issuer(), provider)

		mu.Lock()
		defer mu.Unlock()
		require.NotEmpty(t, entries, "I-3: kein Audit-Eintrag sso_identity_relinked")
		last := entries[len(entries)-1]
		assert.Equal(t, "sso_identity_relinked", last.Action)
		assert.Equal(t, userID, last.UserID)
		assert.Equal(t, env.orgID, last.OrgID)
		assert.Equal(t, "google", last.OldIssuer)
		assert.Equal(t, env.issuer(), last.NewIssuer)
		raw, _ := json.Marshal(last)
		assert.NotContains(t, string(raw), "new-sub-"+tag, "Audit trägt kein Subject")
		assert.NotContains(t, string(raw), "client-secret-for-tests")
	})

	for _, tc := range []struct {
		name     string
		active   bool
		verified bool
		want     string
	}{
		{"unbestätigte E-Mail", true, false, SSOErrEmailNotVerified},
		{"deaktiviertes Konto", false, true, SSOErrAccountInactive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newOIDCEnv(t)
			tag := flowTag()
			email := "oidc-relink-no-" + tag + "@example.com"
			userID := env.seedAccount(email, "old-sub-"+tag, "casdoor:https://previous-idp.example", tc.active, true)
			env.idp.add("code-"+tag, map[string]any{"id": "new-sub-" + tag, "name": "r", "email": email, "emailVerified": tc.verified})

			requireRefused(t, env.login("code-"+tag), tc.want)
			var subject, provider string
			require.NoError(t, env.pool.QueryRow(context.Background(),
				`SELECT oidc_subject, oidc_provider FROM users WHERE id = $1::uuid`, userID).Scan(&subject, &provider))
			assert.Equal(t, "old-sub-"+tag, subject, "Konto wurde trotz Ablehnung neu verknüpft")
			assert.Equal(t, "casdoor:https://previous-idp.example", provider)
		})
	}
}

// Security-Review PR #361: Ein Konto, das schon an ein Subject DESSELBEN Issuers
// gebunden ist, darf nicht über die E-Mail auf ein anderes Subject umgeschrieben
// werden. Sonst übernimmt ein zweites Konto beim selben IdP mit derselben
// (als bestätigt gemeldeten) E-Mail das Vakt-Konto, auch ein Admin-Konto.
func TestOIDCFlow_sameIssuerOtherSubjectIsRefused(t *testing.T) {
	var mu sync.Mutex
	var entries []SSOAuditEntry
	old := ssoAuditFn
	SetSSOAuditWriter(func(_ context.Context, e SSOAuditEntry) {
		mu.Lock()
		defer mu.Unlock()
		entries = append(entries, e)
	})
	t.Cleanup(func() { SetSSOAuditWriter(old) })

	env := newOIDCEnv(t, func(c *config.Config) { c.CasdoorJITProvisioning = true })
	tag := flowTag()
	email := "oidc-takeover-" + tag + "@example.com"
	victim := env.seedAccount(email, "owner-sub-"+tag, env.issuer(), true, true) // Admin
	env.idp.add("code-"+tag, map[string]any{"id": "attacker-sub-" + tag, "name": "x", "email": email, "emailVerified": true})

	requireRefused(t, env.login("code-"+tag), SSOErrFailed)
	assert.Zero(t, sessionCount(t, env.pool, victim), "Übernahme hat eine Sitzung erzeugt")
	assert.Equal(t, "oidc_failed", lastLoginResult(t, env.pool, email))

	var subject, provider string
	require.NoError(t, env.pool.QueryRow(context.Background(),
		`SELECT oidc_subject, oidc_provider FROM users WHERE id = $1::uuid`, victim).Scan(&subject, &provider))
	assert.Equal(t, "owner-sub-"+tag, subject, "Konto wurde auf das fremde Subject umgeschrieben")
	assert.Equal(t, env.issuer(), provider)
	assert.Equal(t, 1, usersWithEmail(t, env.pool, email), "Ablehnung hat ein zweites Konto angelegt")
	mu.Lock()
	assert.Empty(t, entries, "abgelehnte Übernahme darf keinen Relink-Audit schreiben")
	mu.Unlock()

	// Der rechtmäßige Inhaber kommt weiter herein.
	env.idp.add("owner-"+tag, map[string]any{"id": "owner-sub-" + tag, "name": "o", "email": email, "emailVerified": true})
	assert.Equal(t, SSOCompletePath, location(env.login("owner-"+tag)))
}

func TestOIDCIssuer_normalisation(t *testing.T) {
	for in, want := range map[string]string{
		"https://Auth.Example.COM/":          "casdoor:https://auth.example.com",
		"https://auth.example.com:443":       "casdoor:https://auth.example.com",
		"HTTP://auth.example.com:80/":        "casdoor:http://auth.example.com",
		"http://casdoor:8000":                "casdoor:http://casdoor:8000",
		"https://example.com/casdoor/":       "casdoor:https://example.com/casdoor",
		"  https://auth.example.com/sso//  ": "casdoor:https://auth.example.com/sso",
	} {
		assert.Equal(t, want, oidcIssuer(in), in)
	}
}

// ─── A1: G-12, G-13 mit echter Redis ─────────────────────────────────────────

func TestOIDCFlow_rateLimits(t *testing.T) {
	t.Run("G-12 zwanzig vollständige Logins in 60 s", func(t *testing.T) {
		env := newOIDCEnv(t)
		tag := flowTag()
		email := "oidc-rl-" + tag + "@example.com"
		env.seedAccount(email, "rl-sub-"+tag, env.issuer(), true, true)
		env.idp.add("code-"+tag, map[string]any{"id": "rl-sub-" + tag, "name": "r", "email": email, "emailVerified": true})
		for i := 1; i <= 20; i++ {
			require.Equal(t, http.StatusOK, env.do(http.MethodGet, "/api/v1/auth/sso/methods").Code, "Login %d: sso/methods", i)
			rec := env.login("code-" + tag)
			require.Equal(t, SSOCompletePath, location(rec), "Login %d abgelehnt: %s", i, location(rec))
		}
		assert.Equal(t, 20, sessionsForEmail(t, env.pool, email))
	})

	t.Run("G-13 der 61. Einstieg legt keinen State an", func(t *testing.T) {
		env := newOIDCEnv(t)
		for i := 1; i <= 60; i++ {
			rec, ck := env.initiate()
			require.NotNil(t, ck, "Aufruf %d", i)
			require.NotEqual(t, "/login?error="+SSOErrRateLimited, location(rec), "Aufruf %d", i)
			_ = env.rdb.Del(context.Background(), oidcStateKeyPrefix+ck.Value)
		}
		before, err := env.rdb.Keys(context.Background(), oidcStateKeyPrefix+"*").Result()
		require.NoError(t, err)
		rec, ck := env.initiate()
		requireRefused(t, rec, SSOErrRateLimited)
		assert.Nil(t, ck)
		after, err := env.rdb.Keys(context.Background(), oidcStateKeyPrefix+"*").Result()
		require.NoError(t, err)
		assert.Len(t, after, len(before), "G-13: der 61. Einstieg hat State angelegt")
		requireRefused(t, env.do(http.MethodGet, "/api/v1/auth/saml/initiate"), SSOErrRateLimited)
	})

	t.Run("G-13 der 61. Rückweg leitet um, nie 429", func(t *testing.T) {
		env := newOIDCEnv(t)
		for i := 1; i <= 60; i++ {
			rec := env.callback("code=x&state=nope", &http.Cookie{Name: oidcStateCookie, Value: "nope"})
			require.Equal(t, "/login?error="+SSOErrStateInvalid, location(rec), "Aufruf %d", i)
		}
		requireRefused(t, env.callback("code=x&state=nope", &http.Cookie{Name: oidcStateCookie, Value: "nope"}), SSOErrRateLimited)
		requireRefused(t, env.do(http.MethodPost, "/api/v1/auth/saml/acs"), SSOErrRateLimited)
	})

	t.Run("G-13 der 121. Aufruf von sso/methods bekommt 429 JSON", func(t *testing.T) {
		env := newOIDCEnv(t)
		for i := 1; i <= 120; i++ {
			require.Equal(t, http.StatusOK, env.do(http.MethodGet, "/api/v1/auth/sso/methods").Code, "Aufruf %d", i)
		}
		rec := env.do(http.MethodGet, "/api/v1/auth/sso/methods")
		assert.Equal(t, http.StatusTooManyRequests, rec.Code)
		assert.Contains(t, rec.Header().Get(echo.HeaderContentType), "application/json")
	})

	t.Run("G-14 /register behält das Gruppenlimit", func(t *testing.T) {
		env := newOIDCEnv(t)
		// Erst SSO-Verkehr: er darf den Gruppentopf nicht leeren.
		for i := 0; i < 10; i++ {
			env.do(http.MethodGet, "/api/v1/auth/sso/methods")
		}
		var codes []int
		for i := 0; i < 6; i++ {
			codes = append(codes, env.do(http.MethodPost, "/api/v1/auth/refresh").Code)
		}
		for i, c := range codes[:5] {
			assert.NotEqual(t, http.StatusTooManyRequests, c, "Aufruf %d von /refresh: SSO-Verkehr hat den Gruppentopf verbraucht", i+1)
		}
		assert.Equal(t, http.StatusTooManyRequests, codes[5], "/refresh muss beim 6. Aufruf am Gruppenlimit scheitern")
	})
}

// ─── A-15: POST-Rückweg entfernt ─────────────────────────────────────────────

func TestOIDCCallback_postIsGoneInEverySpelling(t *testing.T) {
	e := echo.New()
	Register(e.Group("/api/v1/auth"), NewHandler(NewService(nil, nil, mustInternalKey(t)), &config.Config{}), nil, SSOLimiters{})

	var getSeen bool
	for _, r := range e.Routes() {
		if !strings.EqualFold(r.Path, "/api/v1/auth/oidc/callback") {
			continue
		}
		require.Equal(t, http.MethodGet, r.Method, "A-15: %s %s ist noch registriert", r.Method, r.Path)
		require.Equal(t, "/api/v1/auth/oidc/callback", r.Path, "Rückweg in anderer Schreibweise registriert")
		getSeen = true
	}
	require.True(t, getSeen, "GET /auth/oidc/callback fehlt — der Test wäre leer")

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/oidc/callback", strings.NewReader(`{}`)))
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code, "A-15: POST /auth/oidc/callback muss 405 antworten")
}
