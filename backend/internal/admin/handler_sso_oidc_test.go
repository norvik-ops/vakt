// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package admin

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/pquerna/otp/totp"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/matharnica/vakt/internal/auth"
	"github.com/matharnica/vakt/internal/config"
	"github.com/matharnica/vakt/internal/license"
	"github.com/matharnica/vakt/internal/shared/apidocs"
	sharedcrypto "github.com/matharnica/vakt/internal/shared/crypto"
	sharedmw "github.com/matharnica/vakt/internal/shared/middleware"
	"github.com/matharnica/vakt/internal/shared/notify"
)

// Story sso-lauffaehig, Schritt 6 / Teil B: GET und PUT /admin/org/oidc-config
// über den echten Router (admin.Register: RequireRole, Lizenz-Gate), echte
// Paseto-Prüfung, echte Postgres und Redis, echte Re-Authentifizierung
// (auth.Service.VerifyReauth). Nur die Mail ist ein Rekorder (B-12).

var (
	oidcProLicence = &license.License{Tier: "pro", Features: []string{license.FeatureSSO}}
	oidcCommunity  = &license.License{Tier: "community"}
	oidcTestSeq    atomic.Int64
)

const oidcTestPassword = "Richtig-Passwort-1!"

type mailRecorder struct {
	mu   sync.Mutex
	msgs []notify.Message
	fail bool
}

func (m *mailRecorder) Notify(_ context.Context, msg notify.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("smtp: connection refused")
	}
	m.msgs = append(m.msgs, msg)
	return nil
}

func (m *mailRecorder) sent() []notify.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]notify.Message(nil), m.msgs...)
}

type oidcAdminEnv struct {
	t       *testing.T
	pool    *pgxpool.Pool
	rdb     *redis.Client
	e       *echo.Echo
	key     auth.SymmetricKey
	cfg     *config.Config
	svc     *Service
	mail    *mailRecorder
	totpKey []byte
	master  []byte
	orgID   string
	ip      string
	tag     string

	admin, admin2, viewer, ssoAdmin, totpAdmin oidcUser

	licMu sync.Mutex
	lic   *license.License
}

type oidcUser struct {
	id, email, token string
	totpSecret       string
}

func oidcTestRedis(t *testing.T) *redis.Client {
	t.Helper()
	raw := os.Getenv("VAKT_REDIS_URL")
	if raw == "" {
		t.Skip("VAKT_REDIS_URL not set — die Re-Authentifizierung zählt in die Login-Sperre in Redis")
	}
	opt, err := redis.ParseURL(raw)
	require.NoError(t, err)
	rdb := redis.NewClient(opt)
	t.Cleanup(func() { _ = rdb.Close() })
	require.NoError(t, rdb.Ping(context.Background()).Err())
	return rdb
}

func newOIDCAdminEnv(t *testing.T, mutate ...func(*config.Config)) *oidcAdminEnv {
	t.Helper()
	pool := samlTestPool(t)
	rdb := oidcTestRedis(t)
	n := oidcTestSeq.Add(1)
	rawKey := make([]byte, 32)
	_, err := rand.Read(rawKey)
	require.NoError(t, err)
	key, err := auth.GenerateSymmetricKeyFromBytes(rawKey)
	require.NoError(t, err)
	totpKey := make([]byte, 32)
	_, err = rand.Read(totpKey)
	require.NoError(t, err)

	cfg := &config.Config{FrontendURL: "https://vakt.example.test"}
	for _, m := range mutate {
		m(cfg)
	}
	env := &oidcAdminEnv{
		t: t, pool: pool, rdb: rdb, key: key, cfg: cfg, totpKey: totpKey,
		master: samlTestMaster(t), mail: &mailRecorder{}, lic: oidcProLicence,
		ip:  fmt.Sprintf("10.%d.%d.%d", 150+os.Getpid()%100, (n/250)%250, n%250+1),
		tag: fmt.Sprintf("%d-%d", os.Getpid(), n),
	}
	env.orgID = samlTestOrg(t, pool)
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = pool.Exec(ctx, `DELETE FROM org_oidc_configs WHERE org_id = $1::uuid`, env.orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM audit_log WHERE org_id = $1::uuid`, env.orgID)
		keys, _ := rdb.Keys(ctx, "login_fail_ip*"+env.ip+"*").Result()
		if len(keys) > 0 {
			_ = rdb.Del(ctx, keys...).Err()
		}
	})

	env.admin = env.seedUser("admin", "Admin", true, false)
	env.admin2 = env.seedUser("admin2", "Admin", true, false)
	env.viewer = env.seedUser("viewer", "Viewer", true, false)
	env.ssoAdmin = env.seedUser("ssoadmin", "Admin", false, false)
	env.totpAdmin = env.seedUser("totpadmin", "Admin", false, true)

	authSvc := auth.NewService(pool, rdb, key).WithTOTPKey(totpKey)
	env.svc = NewService(pool, "vaktcomply").WithMasterKey(env.master).
		WithOIDCEnvironment(cfg).WithReauthVerifier(authSvc.VerifyReauth).WithOIDCChangeMailer(env.mail)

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
	g := e.Group("/api/v1", auth.AuthMiddleware(key, pool, rdb))
	noop := func(next echo.HandlerFunc) echo.HandlerFunc { return next }
	Register(g, NewHandler(env.svc), NewHealthHandler(pool, rdb, cfg), pool, rdb, noop)
	auth.RegisterTOTP(e.Group("/api/v1/auth"), pool, totpKey, auth.AuthMiddleware(key, pool, rdb), authSvc)
	env.e = e
	return env
}

func (env *oidcAdminEnv) seedUser(name, role string, withPassword, withTOTP bool) oidcUser {
	t := env.t
	t.Helper()
	ctx := context.Background()
	email := fmt.Sprintf("oidc-%s-%s@example.com", name, env.tag)
	var hash *string
	if withPassword {
		h, err := bcrypt.GenerateFromPassword([]byte(oidcTestPassword), bcrypt.MinCost)
		require.NoError(t, err)
		s := string(h)
		hash = &s
	}
	u := oidcUser{email: email}
	require.NoError(t, env.pool.QueryRow(ctx,
		`INSERT INTO users (email, password_hash, is_active, role) VALUES ($1, $2, TRUE, $3) RETURNING id::text`,
		email, hash, strings.ToLower(role)).Scan(&u.id))
	t.Cleanup(func() { _, _ = env.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1::uuid`, u.id) })
	_, err := env.pool.Exec(ctx, `
		INSERT INTO org_members (org_id, user_id, role_id)
		VALUES ($1::uuid, $2::uuid, (SELECT id FROM roles WHERE name = $3))`, env.orgID, u.id, role)
	require.NoError(t, err)
	if withTOTP {
		secret, _, err := auth.GenerateTOTPSecret(email, "Vakt")
		require.NoError(t, err)
		ct, err := sharedcrypto.Encrypt(env.totpKey, []byte(secret))
		require.NoError(t, err)
		_, err = env.pool.Exec(ctx,
			// Set up in an earlier session: older than the sign-in below.
			`INSERT INTO totp_secrets (user_id, secret, enabled, enrolled_at, created_at, updated_at)
			 VALUES ($1::uuid, $2, TRUE, now() - interval '1 minute', now() - interval '1 minute', now() - interval '1 minute')`,
			u.id, hex.EncodeToString(ct))
		require.NoError(t, err)
		u.totpSecret = secret
	}
	u.token = env.signIn(u.id, role)
	return u
}

// signIn mints the access token a real sign-in would: AuthTime = now, after any
// TOTP seeded above (Claims.AuthTime, the session start).
func (env *oidcAdminEnv) signIn(userID, role string) string {
	env.t.Helper()
	tok, err := auth.IssueAccessToken(env.key, auth.Claims{
		UserID: userID, OrgID: env.orgID, Roles: []string{role}, AuthTime: time.Now(),
	})
	require.NoError(env.t, err)
	return tok
}

// twoFA calls the real TOTP enrolment (/auth/2fa/...) with the user's session.
func (env *oidcAdminEnv) twoFA(u *oidcUser, path string, body map[string]any) *httptest.ResponseRecorder {
	env.t.Helper()
	var buf bytes.Buffer
	require.NoError(env.t, json.NewEncoder(&buf).Encode(body))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/2fa/"+path, &buf)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	req.RemoteAddr = env.ip + ":42000"
	req.AddCookie(&http.Cookie{Name: "access_token", Value: u.token})
	req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: "csrf-" + env.tag})
	req.Header.Set(auth.CSRFHeaderName, "csrf-"+env.tag)
	rec := httptest.NewRecorder()
	env.e.ServeHTTP(rec, req)
	return rec
}

func (env *oidcAdminEnv) setLicence(l *license.License) {
	env.licMu.Lock()
	defer env.licMu.Unlock()
	env.lic = l
}

func (env *oidcAdminEnv) call(method string, u *oidcUser, body map[string]any) *httptest.ResponseRecorder {
	env.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		require.NoError(env.t, json.NewEncoder(&buf).Encode(body))
	}
	req := httptest.NewRequest(method, "/api/v1/admin/org/oidc-config", &buf)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	req.RemoteAddr = env.ip + ":42000"
	if u != nil {
		req.AddCookie(&http.Cookie{Name: "access_token", Value: u.token})
	}
	rec := httptest.NewRecorder()
	env.e.ServeHTTP(rec, req)
	return rec
}

// save is a PUT with the given fields; reauth via the admin's password unless
// the body already says otherwise.
func (env *oidcAdminEnv) put(u *oidcUser, body map[string]any) *httptest.ResponseRecorder {
	env.t.Helper()
	return env.call(http.MethodPut, u, body)
}

func baseOIDCBody(secret string) map[string]any {
	return map[string]any{
		"provider_url": "https://casdoor.example.test", "client_id": "vakt-ui-client",
		"client_secret": secret, "enabled": true, "jit_provisioning": false,
		"current_password": oidcTestPassword,
	}
}

func with(body map[string]any, kv ...any) map[string]any {
	out := map[string]any{}
	for k, v := range body {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		k, _ := kv[i].(string)
		if kv[i+1] == nil {
			delete(out, k)
			continue
		}
		out[k] = kv[i+1]
	}
	return out
}

func decodeView(t *testing.T, rec *httptest.ResponseRecorder) OIDCConfigView {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var v OIDCConfigView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &v))
	return v
}

func (env *oidcAdminEnv) storedVersion() int64 {
	env.t.Helper()
	var v int64
	err := env.pool.QueryRow(context.Background(),
		`SELECT config_version FROM org_oidc_configs WHERE org_id = $1::uuid`, env.orgID).Scan(&v)
	if err != nil {
		return 0
	}
	return v
}

type auditRow struct {
	userID  string
	email   string
	details map[string]string
}

func (env *oidcAdminEnv) audits() []auditRow {
	env.t.Helper()
	rows, err := env.pool.Query(context.Background(), `
		SELECT COALESCE(user_id::text, ''), COALESCE(user_email, ''), COALESCE(details::text, '{}')
		FROM audit_log WHERE org_id = $1::uuid AND action = 'oidc_config_updated' ORDER BY created_at`, env.orgID)
	require.NoError(env.t, err)
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var r auditRow
		var raw string
		require.NoError(env.t, rows.Scan(&r.userID, &r.email, &raw))
		require.NoError(env.t, json.Unmarshal([]byte(raw), &r.details))
		out = append(out, r)
	}
	return out
}

func (env *oidcAdminEnv) failCounters(email string) (ip, ipEmail int64) {
	env.t.Helper()
	ctx := context.Background()
	ip, _ = env.rdb.Get(ctx, "login_fail_ip:"+env.ip).Int64()
	ipEmail, _ = env.rdb.Get(ctx, "login_fail_ip_email:"+env.ip+":"+email).Int64()
	return ip, ipEmail
}

// ─── B-5: GET-Felder, Vertrag, kein Secret ───────────────────────────────────

func TestOIDCConfigAPI_B5_viewFieldsMatchSpecAndHideSecret(t *testing.T) {
	spec, err := apidocs.SpecBytes()
	require.NoError(t, err)
	doc, err := openapi3.NewLoader().LoadFromData(spec)
	require.NoError(t, err)
	schema := doc.Components.Schemas["OrgOIDCConfig"]
	require.NotNil(t, schema, "OpenAPI: components.schemas.OrgOIDCConfig fehlt")
	validate := func(rec *httptest.ResponseRecorder) map[string]any {
		var raw map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &raw))
		require.NoError(t, schema.Value.VisitJSON(raw), "B-5: Antwort weicht vom Vertrag ab: %s", rec.Body.String())
		return raw
	}

	env := newOIDCAdminEnv(t, func(c *config.Config) {
		c.CasdoorURL, c.CasdoorClientID, c.CasdoorClientSecret = "https://env-casdoor.example.test", "env-client", "env-secret-value"
	})
	empty := env.call(http.MethodGet, &env.admin, nil)
	require.Equal(t, http.StatusOK, empty.Code)
	raw := validate(empty)
	assert.Equal(t, false, raw["configured"])
	assert.Equal(t, true, raw["env_configured"])
	assert.Equal(t, "https://env-casdoor.example.test", raw["env_provider_url"])
	assert.Equal(t, "env", raw["effective_source"])
	assert.Equal(t, "https://vakt.example.test/api/v1/auth/oidc/callback", raw["redirect_uri"])
	assert.EqualValues(t, 0, raw["config_version"])

	const secret = "ui-secret-never-returned"
	put := env.put(&env.admin, with(baseOIDCBody(secret), "jit_provisioning", true))
	require.Equal(t, http.StatusOK, put.Code, put.Body.String())
	validate(put)
	got := env.call(http.MethodGet, &env.admin, nil)
	raw = validate(got)
	assert.Equal(t, true, raw["configured"])
	assert.Equal(t, true, raw["jit_provisioning"])
	assert.Equal(t, "ui", raw["effective_source"])
	assert.EqualValues(t, 1, raw["config_version"])
	for _, rec := range []*httptest.ResponseRecorder{put, got} {
		assert.NotContains(t, rec.Body.String(), secret, "B-5: Secret in der Antwort")
		assert.NotContains(t, rec.Body.String(), "env-secret-value")
		assert.NotContains(t, rec.Body.String(), "secret_enc")
	}
}

// ─── B-8: Rechte-Matrix ──────────────────────────────────────────────────────

func TestOIDCConfigAPI_B8_rightsMatrix(t *testing.T) {
	env := newOIDCAdminEnv(t)
	body := baseOIDCBody("matrix-secret")
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		t.Run(method, func(t *testing.T) {
			b := body
			if method == http.MethodGet {
				b = nil
			}
			env.setLicence(oidcProLicence)
			assert.Equal(t, http.StatusUnauthorized, env.call(method, nil, b).Code, "ohne Anmeldung")
			assert.Equal(t, http.StatusForbidden, env.call(method, &env.viewer, b).Code, "Viewer")
			env.setLicence(oidcCommunity)
			assert.Equal(t, http.StatusPaymentRequired, env.call(method, &env.admin, b).Code, "Community-Admin")
			env.setLicence(oidcProLicence)
		})
	}
	assert.Zero(t, env.storedVersion(), "keine der Ablehnungen hat gespeichert")
	assert.Empty(t, env.audits())

	// DELETE ist entfallen: kein Schreibweg an der Re-Authentifizierung vorbei.
	del := env.call(http.MethodDelete, &env.admin, nil)
	assert.Contains(t, []int{http.StatusNotFound, http.StatusMethodNotAllowed}, del.Code, del.Body.String())
}

// ─── B-10: erneute Anmeldung bei jedem PUT ───────────────────────────────────

func TestOIDCConfigAPI_B10_everyPutNeedsReauth(t *testing.T) {
	env := newOIDCAdminEnv(t)

	// Anlegen ohne Bestätigung → 403, nichts gespeichert.
	rec := env.put(&env.admin, with(baseOIDCBody("s1"), "current_password", nil))
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"reauth_required"`)
	assert.Zero(t, env.storedVersion(), "B-10: ohne Bestätigung keine Zeile")
	ipFails, pairFails := env.failCounters(env.admin.email)
	assert.Zero(t, ipFails+pairFails, "ohne Wert ist es kein Fehlversuch")

	require.Equal(t, http.StatusOK, env.put(&env.admin, baseOIDCBody("s1")).Code)
	require.EqualValues(t, 1, env.storedVersion())

	// Ändern, Aktivieren, Deaktivieren: jede Art ohne Bestätigung abgelehnt, Version bleibt.
	changes := map[string]map[string]any{
		"Ändern":       with(baseOIDCBody(""), "provider_url", "https://other.example.test"),
		"Deaktivieren": with(baseOIDCBody(""), "enabled", false),
		"JIT an":       with(baseOIDCBody(""), "jit_provisioning", true),
		"Secret neu":   baseOIDCBody("s2"),
	}
	for name, body := range changes {
		for _, bad := range []map[string]any{
			with(body, "current_password", nil),
			with(body, "current_password", "falsch-falsch-1!"),
		} {
			rec := env.put(&env.admin, bad)
			assert.Equal(t, http.StatusForbidden, rec.Code, "%s: %s", name, rec.Body.String())
			assert.Contains(t, rec.Body.String(), `"reauth_required"`, name)
		}
		assert.EqualValues(t, 1, env.storedVersion(), "%s: Version unverändert", name)
	}
	assert.Len(t, env.audits(), 1, "nur das Anlegen hat einen Audit-Eintrag")

	// Fehlversuche zählen in die Login-Sperre (dieselben Schlüssel wie POST /auth/login).
	ipFails, pairFails = env.failCounters(env.admin.email)
	assert.EqualValues(t, len(changes), ipFails, "B-10: Fehlversuche je IP")
	assert.EqualValues(t, len(changes), pairFails, "B-10: Fehlversuche je (IP, E-Mail)")

	// Deaktivieren aus einem Zustand mit gespeichertem Secret, mit Passwort.
	v := decodeView(t, env.put(&env.admin, with(baseOIDCBody(""), "enabled", false)))
	assert.False(t, v.Enabled)
	assert.EqualValues(t, 2, v.ConfigVersion)

	t.Run("TOTP statt Passwort", func(t *testing.T) {
		code, err := totp.GenerateCode(env.totpAdmin.totpSecret, time.Now())
		require.NoError(t, err)
		body := with(baseOIDCBody(""), "current_password", nil, "totp_code", code, "enabled", true)
		assert.Equal(t, http.StatusForbidden, env.put(&env.totpAdmin, with(body, "totp_code", "000000")).Code, "falscher Code")
		v := decodeView(t, env.put(&env.totpAdmin, body))
		assert.True(t, v.Enabled)
		// Derselbe Code ein zweites Mal (Replay) → abgelehnt.
		replay := env.put(&env.totpAdmin, with(body, "enabled", false))
		assert.Equal(t, http.StatusForbidden, replay.Code, "B-10: TOTP-Code ist nur einmal gültig")
		// Ein Konto mit TOTP, aber ohne Passwort, kommt mit Passwort nicht durch.
		pw := env.put(&env.totpAdmin, with(baseOIDCBody(""), "enabled", false))
		assert.Equal(t, http.StatusForbidden, pw.Code)
	})

	t.Run("reiner SSO-Admin ohne Passwort und TOTP", func(t *testing.T) {
		before := env.storedVersion()
		rec := env.put(&env.ssoAdmin, with(baseOIDCBody(""), "current_password", "irgendwas-1!", "enabled", false))
		require.Equal(t, http.StatusForbidden, rec.Code)
		assert.Contains(t, rec.Body.String(), `"reauth_totp_setup_required"`)
		assert.Contains(t, rec.Body.String(), "TOTP ein", "B-10: Hinweis, erst TOTP einzurichten")
		assert.Equal(t, before, env.storedVersion())
	})
}

func TestOIDCConfigAPI_B10_lockoutRefusesEvenTheRightPassword(t *testing.T) {
	env := newOIDCAdminEnv(t)
	require.Equal(t, http.StatusOK, env.put(&env.admin, baseOIDCBody("lock")).Code)
	locked := false
	for i := 0; i < 15 && !locked; i++ {
		rec := env.put(&env.admin, with(baseOIDCBody(""), "enabled", false, "current_password", "falsch-falsch-1!"))
		locked = rec.Code == http.StatusTooManyRequests
	}
	require.True(t, locked, "B-10: Fehlversuche führen in die Login-Sperre")
	rec := env.put(&env.admin, with(baseOIDCBody(""), "enabled", false))
	assert.Equal(t, http.StatusTooManyRequests, rec.Code, "gesperrt heißt gesperrt — auch mit richtigem Passwort")
	assert.Contains(t, rec.Body.String(), `"reauth_locked"`)
	assert.Equal(t, "900", rec.Header().Get("Retry-After"), "Sperrfrist wie beim Login")
	assert.EqualValues(t, 1, env.storedVersion())
}

// ─── B-11, B-12, B-13, B-14 ──────────────────────────────────────────────────

func TestOIDCConfigAPI_B11toB14_auditMailVersionEffectiveSource(t *testing.T) {
	env := newOIDCAdminEnv(t, func(c *config.Config) {
		c.CasdoorURL, c.CasdoorClientID, c.CasdoorClientSecret = "https://env-casdoor.example.test", "env-client", "env-secret-value"
	})
	const secret1, secret2 = "first-secret-abc", "second-secret-xyz"

	v := decodeView(t, env.put(&env.admin, baseOIDCBody(secret1)))
	assert.EqualValues(t, 1, v.ConfigVersion, "B-13: neue Zeile beginnt bei 1")
	v = decodeView(t, env.put(&env.admin, baseOIDCBody("")))
	assert.EqualValues(t, 1, v.ConfigVersion, "ohne Änderung keine neue Version")
	v = decodeView(t, env.put(&env.admin, with(baseOIDCBody(secret2), "provider_url", "https://casdoor2.example.test/")))
	assert.EqualValues(t, 2, v.ConfigVersion, "B-13: genau +1")
	assert.Equal(t, "https://casdoor2.example.test", v.ProviderURL)
	v = decodeView(t, env.put(&env.admin, with(baseOIDCBody(""), "provider_url", "https://casdoor2.example.test", "enabled", false)))
	assert.EqualValues(t, 3, v.ConfigVersion)
	assert.Equal(t, "env", v.EffectiveSource, "B-14: nach dem Deaktivieren gilt CASDOOR_*")

	audits := env.audits()
	require.Len(t, audits, 3, "B-11: ein Eintrag je gespeicherter Änderung, keiner für den Leerlauf")
	first, second, third := audits[0], audits[1], audits[2]
	assert.Equal(t, env.admin.id, first.userID)
	assert.Equal(t, env.admin.email, first.email, "B-11: Akteur")
	assert.Equal(t, map[string]string{
		"old_version": "0", "new_version": "1", "changed_fields": "provider_url,client_id,enabled,jit_provisioning",
		"secret_changed": "true", "enabled": "true", "effective_source": "ui",
	}, first.details)
	assert.Equal(t, "provider_url", second.details["changed_fields"])
	assert.Equal(t, "true", second.details["secret_changed"])
	assert.Equal(t, "1", second.details["old_version"])
	assert.Equal(t, "2", second.details["new_version"])
	assert.Equal(t, "enabled", third.details["changed_fields"])
	assert.Equal(t, "false", third.details["secret_changed"])
	assert.Equal(t, "env", third.details["effective_source"], "B-11: beim Deaktivieren die danach wirksame Quelle")

	var auditText string
	require.NoError(t, env.pool.QueryRow(context.Background(),
		`SELECT string_agg(details::text, ' ') FROM audit_log WHERE org_id = $1::uuid`, env.orgID).Scan(&auditText))
	for _, s := range []string{secret1, secret2, "env-secret-value"} {
		assert.NotContains(t, auditText, s, "B-11: nie das Secret")
	}

	// B-12: jede gespeicherte Änderung → eine Mail an jeden aktiven Admin (nicht an den Viewer).
	mails := env.mail.sent()
	recipients := map[string]int{}
	for _, m := range mails {
		assert.Equal(t, notify.ChannelEmail, m.Channel)
		recipients[m.Target]++
		assert.Contains(t, m.Body, env.admin.email, "B-12: Akteur")
		assert.Contains(t, m.Body, "Zeitpunkt:")
		assert.Contains(t, m.Body, "Geänderte Felder:")
		for _, s := range []string{secret1, secret2, "env-secret-value", "vakt-ui-client"} {
			assert.NotContains(t, m.Body+m.Title, s, "B-12: Mail ohne Secret und Client-ID")
		}
	}
	for _, u := range []oidcUser{env.admin, env.admin2, env.ssoAdmin, env.totpAdmin} {
		assert.Equal(t, 3, recipients[u.email], "B-12: %s bekommt jede Änderung", u.email)
	}
	assert.Zero(t, recipients[env.viewer.email], "der Viewer ist kein Empfänger")

	t.Run("B-14 ohne Env: danach ist OIDC aus", func(t *testing.T) {
		env := newOIDCAdminEnv(t)
		require.Equal(t, http.StatusOK, env.put(&env.admin, baseOIDCBody("x1")).Code)
		v := decodeView(t, env.put(&env.admin, with(baseOIDCBody(""), "enabled", false)))
		assert.Equal(t, "none", v.EffectiveSource)
		assert.False(t, v.EnvConfigured)
		assert.Equal(t, "none", env.audits()[1].details["effective_source"])
	})
}

func TestOIDCConfigAPI_B12_mailFailureKeepsTheChange(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })

	env := newOIDCAdminEnv(t)
	env.mail.fail = true
	rec := env.put(&env.admin, baseOIDCBody("mail-fail-secret"))
	require.Equal(t, http.StatusOK, rec.Code, "B-12: ein Versandfehler bricht das Speichern nicht")
	assert.EqualValues(t, 1, env.storedVersion())
	assert.Len(t, env.audits(), 1)
	assert.Contains(t, buf.String(), "admin notice failed", "B-12: das Log nennt den Fehler")
	assert.Contains(t, buf.String(), "smtp: connection refused")
	assert.NotContains(t, buf.String(), "mail-fail-secret")
}

func TestOIDCConfigAPI_B13_concurrentSavesGetDistinctVersions(t *testing.T) {
	env := newOIDCAdminEnv(t)
	require.Equal(t, http.StatusOK, env.put(&env.admin, baseOIDCBody("c0")).Code)
	const n = 6
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = env.put(&env.admin, with(baseOIDCBody(""), "client_id", fmt.Sprintf("client-%d", i))).Code
		}(i)
	}
	wg.Wait()
	for _, c := range codes {
		require.Equal(t, http.StatusOK, c)
	}
	assert.EqualValues(t, 1+n, env.storedVersion(), "B-13: jede Änderung genau +1, keine Version doppelt")
	seen := map[string]bool{}
	for _, a := range env.audits() {
		assert.False(t, seen[a.details["new_version"]], "Version %s doppelt vergeben", a.details["new_version"])
		seen[a.details["new_version"]] = true
	}
}

// A stored secret is never carried over to another provider URL: whoever runs
// the new URL would receive it with the next token request.
func TestOIDCConfigAPI_newProviderURLNeedsTheSecretAgain(t *testing.T) {
	env := newOIDCAdminEnv(t)
	ctx := context.Background()
	const secret = "secret-for-the-first-idp"
	require.Equal(t, http.StatusOK, env.put(&env.admin, baseOIDCBody(secret)).Code)
	var storedBefore []byte
	require.NoError(t, env.pool.QueryRow(ctx,
		`SELECT client_secret_enc FROM org_oidc_configs WHERE org_id = $1::uuid`, env.orgID).Scan(&storedBefore))
	mailsBefore := len(env.mail.sent())

	for name, body := range map[string]map[string]any{
		"aktiv":       with(baseOIDCBody(""), "provider_url", "https://other-idp.example.test"),
		"deaktiviert": with(baseOIDCBody(""), "provider_url", "https://other-idp.example.test", "enabled", false),
		"URL und JIT": with(baseOIDCBody(""), "provider_url", "https://other-idp.example.test", "jit_provisioning", true),
	} {
		rec := env.put(&env.admin, body)
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, "%s: %s", name, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"oidc_secret_required"`, name)
	}
	assert.EqualValues(t, 1, env.storedVersion(), "nichts gespeichert, Version bleibt")
	assert.Len(t, env.audits(), 1)
	assert.Len(t, env.mail.sent(), mailsBefore)
	var storedAfter []byte
	var url string
	require.NoError(t, env.pool.QueryRow(ctx,
		`SELECT client_secret_enc, provider_url FROM org_oidc_configs WHERE org_id = $1::uuid`, env.orgID).Scan(&storedAfter, &url))
	assert.Equal(t, storedBefore, storedAfter)
	assert.Equal(t, "https://casdoor.example.test", url)

	// Gleiche URL (auch mit Schrägstrich am Ende) braucht kein neues Secret.
	v := decodeView(t, env.put(&env.admin, with(baseOIDCBody(""), "provider_url", "https://casdoor.example.test/", "jit_provisioning", true)))
	assert.EqualValues(t, 2, v.ConfigVersion)
	// Neue URL mit neuem Secret geht.
	v = decodeView(t, env.put(&env.admin, with(baseOIDCBody("secret-for-the-second-idp"), "provider_url", "https://other-idp.example.test")))
	assert.EqualValues(t, 3, v.ConfigVersion)
	conf, err := env.svc.OIDCClientConfig(ctx, env.orgID)
	require.NoError(t, err)
	assert.Equal(t, "secret-for-the-second-idp", conf.ClientSecret)
}

func TestOIDCConfigAPI_inputValidation(t *testing.T) {
	env := newOIDCAdminEnv(t)
	for _, bad := range []string{"ftp://casdoor.example.test", "https://user:pw@casdoor.example.test",
		"http://169.254.169.254", "https://casdoor.example.test/?x=1", "casdoor.example.test"} {
		rec := env.put(&env.admin, with(baseOIDCBody("s"), "provider_url", bad))
		assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, "%s: %s", bad, rec.Body.String())
	}
	rec := env.put(&env.admin, baseOIDCBody(""))
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, "neue Konfiguration ohne Secret")
	assert.Zero(t, env.storedVersion())
	ipFails, _ := env.failCounters(env.admin.email)
	assert.Zero(t, ipFails, "Eingabefehler zählen nicht als Fehlversuch")
}

// ─── B-9: Entschlüsselung über den Admin-Weg, kein Rückfall auf Env ─────────

func TestOIDCClientConfig_B9_opensAllFormatsAndRefusesBrokenRows(t *testing.T) {
	env := newOIDCAdminEnv(t)
	ctx := context.Background()
	require.Equal(t, http.StatusOK, env.put(&env.admin, with(baseOIDCBody("plain-secret"), "jit_provisioning", true)).Code)

	conf, err := env.svc.OIDCClientConfig(ctx, env.orgID)
	require.NoError(t, err)
	require.NotNil(t, conf)
	assert.Equal(t, "plain-secret", conf.ClientSecret, "enc:adm1:")
	assert.True(t, conf.JIT)
	assert.EqualValues(t, 1, conf.Version)

	setStored := func(b []byte) {
		_, err := env.pool.Exec(ctx, `UPDATE org_oidc_configs SET client_secret_enc = $2 WHERE org_id = $1::uuid`, env.orgID, b)
		require.NoError(t, err)
	}
	ct, err := sharedcrypto.Encrypt(env.master, []byte("legacy-secret"))
	require.NoError(t, err)
	setStored([]byte("enc:v1:" + base64.URLEncoding.EncodeToString(ct)))
	conf, err = env.svc.OIDCClientConfig(ctx, env.orgID)
	require.NoError(t, err)
	assert.Equal(t, "legacy-secret", conf.ClientSecret, "Altformat enc:v1:")
	setStored(ct)
	conf, err = env.svc.OIDCClientConfig(ctx, env.orgID)
	require.NoError(t, err)
	assert.Equal(t, "legacy-secret", conf.ClientSecret, "Altformat roher Master")

	// Kaputte Zeile: Fehler, nicht nil — und ohne Secret im Fehlertext.
	other, err := (&Service{masterKey: samlTestMaster(t)}).sealSecret([]byte("foreign-secret"))
	require.NoError(t, err)
	setStored(other)
	conf, err = env.svc.OIDCClientConfig(ctx, env.orgID)
	require.Error(t, err, "B-9: unlesbares Secret ist ein Fehler")
	assert.Nil(t, conf)
	assert.NotContains(t, err.Error(), "foreign-secret")

	// Deaktiviert → keine Quelle (nil, nil), auch wenn das Secret kaputt ist.
	_, err = env.pool.Exec(ctx, `UPDATE org_oidc_configs SET enabled = FALSE WHERE org_id = $1::uuid`, env.orgID)
	require.NoError(t, err)
	conf, err = env.svc.OIDCClientConfig(ctx, env.orgID)
	require.NoError(t, err)
	assert.Nil(t, conf)
}

// Ende zu Ende über die Verdrahtung: Die Quelle der Oberfläche ist das, was
// auth.ResolveSSOMethods sieht (sso/methods, /health) — mit kaputtem Secret
// ist OIDC aus, obwohl CASDOOR_* vollständig ist (B-9, kein Rückfall).
func TestOIDCClientConfig_B9_wiredIntoTheLoginSourceWithoutEnvFallback(t *testing.T) {
	env := newOIDCAdminEnv(t, func(c *config.Config) {
		c.CasdoorURL, c.CasdoorClientID, c.CasdoorClientSecret = "https://env-casdoor.example.test", "env-client", "env-secret-value"
	})
	ctx := context.Background()
	// Die Quelle liest immer die Test-Organisation. Welche Organisation als
	// Instanz gilt (die älteste), prüfen die auth-Tests; hier darauf zu setzen
	// wäre ein Wettlauf, weil die auth-Tests in derselben Test-DB parallel ältere
	// Organisationen anlegen. Geprüft wird die Strecke echtes Entschlüsseln →
	// Fehler → ResolveSSOMethods ohne Rückfall auf CASDOOR_*.
	src := auth.OIDCConfigSource(func(ctx context.Context, _ string) (*auth.OIDCClientConfig, error) {
		return env.svc.OIDCClientConfig(ctx, env.orgID)
	})
	require.Equal(t, http.StatusOK, env.put(&env.admin, baseOIDCBody("wired-secret")).Code)
	assert.True(t, auth.ResolveSSOMethods(ctx, env.cfg, oidcProLicence, env.pool, src).OIDC)

	bad, err := (&Service{masterKey: samlTestMaster(t)}).sealSecret([]byte("x"))
	require.NoError(t, err)
	_, err = env.pool.Exec(ctx, `UPDATE org_oidc_configs SET client_secret_enc = $2 WHERE org_id = $1::uuid`, env.orgID, bad)
	require.NoError(t, err)
	assert.False(t, auth.ResolveSSOMethods(ctx, env.cfg, oidcProLicence, env.pool, src).OIDC,
		"B-9: kaputte Oberflächen-Konfiguration schaltet OIDC ab statt auf CASDOOR_* zu fallen")
	assert.True(t, auth.ResolveSSOMethods(ctx, env.cfg, oidcProLicence, env.pool, nil).OIDC,
		"Gegenprobe: ohne Oberflächen-Quelle gilt CASDOOR_*")
}

// Review round 3 (Security, BLOCKER): TOTP can be enrolled with nothing but the
// session (/auth/2fa/setup + /confirm). If such a TOTP counted for the
// re-authentication, a stolen session could set up its own authenticator and
// then change the OIDC configuration with it. It must not count until a new
// sign-in; and an account with a password must give the password.
func TestOIDCConfigAPI_B10_totpFromTheSameSessionDoesNotCount(t *testing.T) {
	env := newOIDCAdminEnv(t)
	require.Equal(t, http.StatusOK, env.put(&env.admin, baseOIDCBody("totp-session")).Code)
	before := env.storedVersion()

	// A pure SSO admin (no password, no TOTP) enrols TOTP with its session.
	thief := env.seedUser("fresh", "Admin", false, false)
	setup := env.twoFA(&thief, "setup", map[string]any{})
	require.Equal(t, http.StatusOK, setup.Code, setup.Body.String())
	var enrol struct {
		Secret string `json:"secret"`
	}
	require.NoError(t, json.Unmarshal(setup.Body.Bytes(), &enrol))
	first, err := totp.GenerateCode(enrol.Secret, time.Now())
	require.NoError(t, err)
	confirm := env.twoFA(&thief, "confirm", map[string]any{"code": first})
	require.Equal(t, http.StatusOK, confirm.Code, confirm.Body.String())

	// Same session, a fresh valid code (next window: not a replay).
	next, err := totp.GenerateCode(enrol.Secret, time.Now().Add(30*time.Second))
	require.NoError(t, err)
	body := with(baseOIDCBody(""), "current_password", nil, "totp_code", next, "enabled", false)
	rec := env.put(&thief, body)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"reauth_relogin_required"`)
	assert.Equal(t, before, env.storedVersion(), "nichts gespeichert")
	ipFails, pairFails := env.failCounters(thief.email)
	assert.Zero(t, ipFails+pairFails, "kein Versuch: es wurde nichts verglichen")

	// After a new sign-in the same TOTP counts. The pause keeps the sign-in
	// clearly after the confirm (the claim is in milliseconds).
	time.Sleep(10 * time.Millisecond)
	thief.token = env.signIn(thief.id, "Admin")
	v := decodeView(t, env.put(&thief, body))
	assert.False(t, v.Enabled)
	assert.Equal(t, before+1, v.ConfigVersion)

	// An account with a password: a valid TOTP does not replace the password.
	owner := env.seedUser("pwtotp", "Admin", true, true)
	code, err := totp.GenerateCode(owner.totpSecret, time.Now())
	require.NoError(t, err)
	only := env.put(&owner, with(baseOIDCBody(""), "current_password", nil, "totp_code", code, "enabled", true))
	require.Equal(t, http.StatusForbidden, only.Code, only.Body.String())
	assert.Contains(t, only.Body.String(), `"reauth_required"`)
	assert.Equal(t, before+1, env.storedVersion())
}

// Review round 3 (MED): a row stored before the URL rules may still end in "/"
// or carry a query. Disabling it must work without the secret: the trailing
// slash alone is not a new provider, and a query URL is accepted verbatim, only
// to switch the row off.
func TestOIDCConfigAPI_oldStoredURLCanBeDisabled(t *testing.T) {
	env := newOIDCAdminEnv(t)
	ctx := context.Background()
	setStoredURL := func(u string) {
		_, err := env.pool.Exec(ctx, `UPDATE org_oidc_configs SET provider_url = $2, enabled = TRUE WHERE org_id = $1::uuid`, env.orgID, u)
		require.NoError(t, err)
	}
	require.Equal(t, http.StatusOK, env.put(&env.admin, baseOIDCBody("old-secret")).Code)

	t.Run("Schrägstrich am Ende", func(t *testing.T) {
		setStoredURL("https://casdoor.example.test/")
		v := decodeView(t, env.put(&env.admin, with(baseOIDCBody(""), "provider_url", "https://casdoor.example.test/", "enabled", false)))
		assert.False(t, v.Enabled)
		setStoredURL("https://casdoor.example.test/")
		v = decodeView(t, env.put(&env.admin, with(baseOIDCBody(""), "enabled", false)))
		assert.False(t, v.Enabled, "normalisierte URL gegen alte mit Schrägstrich")
	})

	t.Run("alte URL mit Parameter", func(t *testing.T) {
		old := "https://casdoor.example.test/?tenant=a"
		setStoredURL(old)
		v := decodeView(t, env.put(&env.admin, with(baseOIDCBody(""), "provider_url", old, "enabled", false)))
		assert.False(t, v.Enabled)
		assert.Equal(t, old, v.ProviderURL, "URL bleibt wie gespeichert")

		// Einschalten verlangt eine gültige URL.
		on := env.put(&env.admin, with(baseOIDCBody("s"), "provider_url", old, "enabled", true))
		assert.Equal(t, http.StatusUnprocessableEntity, on.Code)
		// Eine fremde ungültige URL wird auch zum Ausschalten nicht gespeichert.
		other := env.put(&env.admin, with(baseOIDCBody(""), "provider_url", "https://evil.example.test/?x=1", "enabled", false))
		assert.Equal(t, http.StatusUnprocessableEntity, other.Code)
	})
}

// Review round 3 (LOW): plain http carries the client secret readable; only
// for addresses in the own network (loopback, private).
func TestOIDCConfigAPI_plainHTTPOnlyToLocalAddresses(t *testing.T) {
	env := newOIDCAdminEnv(t)
	for _, bad := range []string{"http://8.8.8.8", "http://203.0.113.10:8000", "http://[2001:db8::1]"} {
		rec := env.put(&env.admin, with(baseOIDCBody("s"), "provider_url", bad))
		assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, "%s: %s", bad, rec.Body.String())
	}
	for _, good := range []string{"http://127.0.0.1:8000", "http://10.0.0.5:8000", "http://localhost:8000", "https://8.8.8.8"} {
		rec := env.put(&env.admin, with(baseOIDCBody("s-"+good), "provider_url", good))
		assert.Equal(t, http.StatusOK, rec.Code, "%s: %s", good, rec.Body.String())
	}
}

// Review round 3 (LOW): /health and GET /auth/sso/methods ask
// OIDCAvailability. It must not open the secret per call — only when the row
// content changed — and it never hands out the secret. B-9 still holds: a row
// whose secret does not open is unavailable.
func TestOIDCAvailability_opensTheSecretOnlyAfterAChange(t *testing.T) {
	env := newOIDCAdminEnv(t)
	ctx := context.Background()
	require.Equal(t, http.StatusOK, env.put(&env.admin, baseOIDCBody("avail-secret")).Code)

	conf, err := env.svc.OIDCAvailability(ctx, env.orgID)
	require.NoError(t, err)
	require.NotNil(t, conf)
	assert.Empty(t, conf.ClientSecret, "die Verfügbarkeit trägt kein Secret")
	assert.Equal(t, "https://casdoor.example.test", conf.ProviderURL)

	// Wrong key from now on: a second call that decrypted would fail. The row
	// is unchanged, so the remembered answer stands — nothing was opened.
	good := env.svc.masterKey
	env.svc.masterKey = make([]byte, 32)
	env.svc.secretKey = nil
	t.Cleanup(func() { env.svc.masterKey, env.svc.secretKey = good, nil })
	for i := 0; i < 3; i++ {
		conf, err = env.svc.OIDCAvailability(ctx, env.orgID)
		require.NoError(t, err, "Aufruf %d hat das Secret erneut geöffnet", i)
		require.NotNil(t, conf)
	}

	// A changed row is checked again (and here does not open: B-9).
	_, err = env.pool.Exec(ctx, `UPDATE org_oidc_configs SET client_secret_enc = $2 WHERE org_id = $1::uuid`, env.orgID, []byte("enc:adm1:kaputt"))
	require.NoError(t, err)
	conf, err = env.svc.OIDCAvailability(ctx, env.orgID)
	assert.Error(t, err, "B-9: geänderte Zeile mit unlesbarem Secret ist nicht verfügbar")
	assert.Nil(t, conf)

	// Disabled: no row to offer, nothing opened.
	_, err = env.pool.Exec(ctx, `UPDATE org_oidc_configs SET enabled = FALSE WHERE org_id = $1::uuid`, env.orgID)
	require.NoError(t, err)
	conf, err = env.svc.OIDCAvailability(ctx, env.orgID)
	assert.NoError(t, err)
	assert.Nil(t, conf)
}

// Review round 3 (LOW): two first saves at once both find no row and both
// insert; the primary key lets one win. The other is a 409, not a 500.
func TestOIDCConfigAPI_concurrentFirstSaveIs409(t *testing.T) {
	env := newOIDCAdminEnv(t)
	ctx := context.Background()

	// Deterministic: the insert path meets an existing row.
	require.Equal(t, http.StatusOK, env.put(&env.admin, baseOIDCBody("first")).Code)
	tx, err := env.pool.Begin(ctx)
	require.NoError(t, err)
	_, err = insertOrgOIDCConfig(ctx, tx, env.orgID, oidcConfigWrite{ProviderURL: "https://casdoor.example.test", ClientID: "x", SecretEnc: []byte("enc:adm1:x")})
	_ = tx.Rollback(ctx)
	require.ErrorIs(t, err, ErrOIDCConcurrentCreate)

	// Real race over HTTP: never a 500, exactly one row at version 1.
	_, err = env.pool.Exec(ctx, `DELETE FROM org_oidc_configs WHERE org_id = $1::uuid`, env.orgID)
	require.NoError(t, err)
	const n = 6
	var wg sync.WaitGroup
	codes := make([]int, n)
	bodies := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec := env.put(&env.admin, baseOIDCBody(fmt.Sprintf("race-%d", i)))
			codes[i], bodies[i] = rec.Code, rec.Body.String()
		}(i)
	}
	wg.Wait()
	ok := 0
	for i, c := range codes {
		require.Contains(t, []int{http.StatusOK, http.StatusConflict}, c, bodies[i])
		if c == http.StatusConflict {
			assert.Contains(t, bodies[i], `"oidc_config_conflict"`)
		}
		if c == http.StatusOK {
			ok++
		}
	}
	assert.GreaterOrEqual(t, ok, 1)
	assert.GreaterOrEqual(t, env.storedVersion(), int64(1))
}

// stepUpServer mounts the real RequireMFASensitive behind the real
// AuthMiddleware on a probe route, the way cmd/api mounts it on admin writes.
func (env *oidcAdminEnv) stepUpServer() *echo.Echo {
	e := echo.New()
	e.IPExtractor = echo.ExtractIPDirect()
	g := e.Group("/api/v1", auth.AuthMiddleware(env.key, env.pool, env.rdb),
		sharedmw.RequireMFASensitive(env.pool, env.totpKey, auth.ValidateTOTP))
	g.POST("/admin/probe", func(c echo.Context) error { return c.NoContent(http.StatusNoContent) })
	_, err := env.pool.Exec(context.Background(),
		`UPDATE organizations SET require_mfa_sensitive_calls = TRUE WHERE id = $1::uuid`, env.orgID)
	require.NoError(env.t, err)
	return e
}

// send is one request with either a session cookie or an API key.
func (env *oidcAdminEnv) send(e *echo.Echo, method, path, sessionToken, apiKey string, body map[string]any, mfa string) *httptest.ResponseRecorder {
	env.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		require.NoError(env.t, json.NewEncoder(&buf).Encode(body))
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	req.RemoteAddr = env.ip + ":42000"
	if sessionToken != "" {
		req.AddCookie(&http.Cookie{Name: "access_token", Value: sessionToken})
		req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: "csrf-" + env.tag})
		req.Header.Set(auth.CSRFHeaderName, "csrf-"+env.tag)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	if mfa != "" {
		req.Header.Set("X-MFA-Token", mfa)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

// seedAPIKey stores an admin-scoped key for u and returns the raw key and id.
func (env *oidcAdminEnv) seedAPIKey(u oidcUser) (raw, id string) {
	env.t.Helper()
	raw = "sk_test_" + strings.ReplaceAll(env.tag, "-", "") + "_" + u.id[:8]
	sum := sha256.Sum256([]byte(raw))
	require.NoError(env.t, env.pool.QueryRow(context.Background(), `
		INSERT INTO api_keys (org_id, created_by, name, key_hash, key_prefix, scopes)
		VALUES ($1::uuid, $2::uuid, 'test', $3, $4, ARRAY['admin']) RETURNING id::text`,
		env.orgID, u.id, hex.EncodeToString(sum[:]), raw[:12]).Scan(&id))
	env.t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `DELETE FROM api_keys WHERE id = $1::uuid AND org_id = $2::uuid`, id, env.orgID)
	})
	return raw, id
}

// Review round 3, follow-up A (HIGH): the recovery-code exchange runs inside a
// session and mints a new pair. It must keep the session start — otherwise
// setup → confirm → recovery makes the fresh TOTP look older than the sign-in.
func TestOIDCConfigAPI_recoveryDoesNotRestartTheSession(t *testing.T) {
	env := newOIDCAdminEnv(t)
	require.Equal(t, http.StatusOK, env.put(&env.admin, baseOIDCBody("recovery")).Code)
	before := env.storedVersion()

	thief := env.seedUser("recov", "Admin", false, false)
	setup := env.twoFA(&thief, "setup", map[string]any{})
	require.Equal(t, http.StatusOK, setup.Code, setup.Body.String())
	var enrol struct {
		Secret string `json:"secret"`
	}
	require.NoError(t, json.Unmarshal(setup.Body.Bytes(), &enrol))
	first, err := totp.GenerateCode(enrol.Secret, time.Now())
	require.NoError(t, err)
	confirm := env.twoFA(&thief, "confirm", map[string]any{"code": first})
	require.Equal(t, http.StatusOK, confirm.Code, confirm.Body.String())
	var codes struct {
		Recovery []string `json:"recovery_codes"`
	}
	require.NoError(t, json.Unmarshal(confirm.Body.Bytes(), &codes))
	require.NotEmpty(t, codes.Recovery)

	time.Sleep(10 * time.Millisecond)
	rec := env.twoFA(&thief, "recovery", map[string]any{"code": codes.Recovery[0]})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var pair struct {
		AccessToken string `json:"access_token"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &pair))
	require.NotEmpty(t, pair.AccessToken)
	recovered := thief
	recovered.token = pair.AccessToken

	next, err := totp.GenerateCode(enrol.Secret, time.Now().Add(30*time.Second))
	require.NoError(t, err)
	put := env.put(&recovered, with(baseOIDCBody(""), "current_password", nil, "totp_code", next, "enabled", false))
	require.Equal(t, http.StatusForbidden, put.Code, put.Body.String())
	assert.Contains(t, put.Body.String(), `"reauth_relogin_required"`)
	assert.Equal(t, before, env.storedVersion())

	srv := env.stepUpServer()
	step := env.send(srv, http.MethodPost, "/api/v1/admin/probe", recovered.token, "", nil, next)
	require.Equal(t, http.StatusForbidden, step.Code, step.Body.String())
	assert.Contains(t, step.Body.String(), `"MFA_RELOGIN_REQUIRED"`)

	// Gegenprobe: after a real sign-in the same TOTP passes the step-up.
	ok := env.send(srv, http.MethodPost, "/api/v1/admin/probe", env.signIn(thief.id, "Admin"), "", nil, next)
	assert.Equal(t, http.StatusNoContent, ok.Code, ok.Body.String())
}

// Review round 3, follow-up B (MED): an API key is a standing credential
// without a sign-in. It may not manage factors or the OIDC configuration, and on
// other step-up routes it counts only with a TOTP older than the key.
func TestAPIKeys_factorsOIDCAndStepUp(t *testing.T) {
	env := newOIDCAdminEnv(t)
	owner := env.seedUser("keyowner", "Admin", true, true) // TOTP set up a minute ago
	key, keyID := env.seedAPIKey(owner)

	t.Run("Faktoren und OIDC nur mit Sitzung", func(t *testing.T) {
		for _, p := range []string{"setup", "confirm", "disable", "recovery", "recovery-codes/regenerate"} {
			rec := env.send(env.e, http.MethodPost, "/api/v1/auth/2fa/"+p, "", key, map[string]any{"code": "123456"}, "")
			require.Equal(t, http.StatusForbidden, rec.Code, "%s: %s", p, rec.Body.String())
			assert.Contains(t, rec.Body.String(), `"AUTH_SESSION_REQUIRED"`, p)
		}
		rec := env.send(env.e, http.MethodPut, "/api/v1/admin/org/oidc-config", "", key, baseOIDCBody("via-key"), "")
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"AUTH_SESSION_REQUIRED"`)
		assert.Zero(t, env.storedVersion())
	})

	t.Run("Step-up mit Schlüssel: TOTP muss älter sein als der Schlüssel", func(t *testing.T) {
		srv := env.stepUpServer()
		code, err := totp.GenerateCode(owner.totpSecret, time.Now())
		require.NoError(t, err)
		assert.Equal(t, http.StatusNoContent,
			env.send(srv, http.MethodPost, "/api/v1/admin/probe", "", key, nil, code).Code, "Schlüssel nach dem TOTP")

		_, err = env.pool.Exec(context.Background(),
			`UPDATE api_keys SET created_at = now() - interval '2 minutes' WHERE id = $1::uuid AND org_id = $2::uuid`, keyID, env.orgID)
		require.NoError(t, err)
		rec := env.send(srv, http.MethodPost, "/api/v1/admin/probe", "", key, nil, code)
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"MFA_TOTP_NEWER_THAN_KEY"`)

		// Rotation issues a new secret: the new one counts from the rotation; the
		// old one, still valid in its grace period, does not count for step-up.
		rotated := key + "_neu"
		newSum := sha256.Sum256([]byte(rotated))
		oldSum := sha256.Sum256([]byte(key))
		_, err = env.pool.Exec(context.Background(), `
			UPDATE api_keys SET key_hash = $3, previous_key_hash = $4,
			       previous_key_grace_expires_at = now() + interval '1 hour', rotated_at = now()
			WHERE id = $1::uuid AND org_id = $2::uuid`,
			keyID, env.orgID, hex.EncodeToString(newSum[:]), hex.EncodeToString(oldSum[:]))
		require.NoError(t, err)
		assert.Equal(t, http.StatusNoContent,
			env.send(srv, http.MethodPost, "/api/v1/admin/probe", "", rotated, nil, code).Code, "neuer Schlüssel nach Rotation")
		old := env.send(srv, http.MethodPost, "/api/v1/admin/probe", "", key, nil, code)
		require.Equal(t, http.StatusForbidden, old.Code, old.Body.String())
		assert.Contains(t, old.Body.String(), `"MFA_ROTATED_KEY_NOT_ACCEPTED"`)
	})
}

// Review round 4: a used backup code rewrites backup_codes and updated_at. That
// is not a new enrolment; an API key issued after the enrolment must still pass
// the step-up afterwards (enrolled_at, not updated_at).
func TestAPIKeys_backupCodeUseKeepsTheEnrolment(t *testing.T) {
	env := newOIDCAdminEnv(t)
	owner := env.seedUser("backup", "Admin", true, false)
	setup := env.twoFA(&owner, "setup", map[string]any{})
	require.Equal(t, http.StatusOK, setup.Code, setup.Body.String())
	var enrol struct {
		Secret string `json:"secret"`
	}
	require.NoError(t, json.Unmarshal(setup.Body.Bytes(), &enrol))
	first, err := totp.GenerateCode(enrol.Secret, time.Now())
	require.NoError(t, err)
	confirm := env.twoFA(&owner, "confirm", map[string]any{"code": first})
	require.Equal(t, http.StatusOK, confirm.Code, confirm.Body.String())
	var codes struct {
		Backup []string `json:"backup_codes"`
	}
	require.NoError(t, json.Unmarshal(confirm.Body.Bytes(), &codes))
	require.NotEmpty(t, codes.Backup)

	time.Sleep(10 * time.Millisecond)
	key, _ := env.seedAPIKey(owner) // issued after the enrolment
	time.Sleep(10 * time.Millisecond)

	used := env.twoFA(&owner, "verify", map[string]any{"backup_code": codes.Backup[0]})
	require.Equal(t, http.StatusOK, used.Code, used.Body.String())
	var updatedAfterKey bool
	require.NoError(t, env.pool.QueryRow(context.Background(), `
		SELECT t.updated_at > k.created_at FROM totp_secrets t, api_keys k
		WHERE t.user_id = $1::uuid AND k.created_by = $1::uuid AND k.org_id = $2::uuid`,
		owner.id, env.orgID).Scan(&updatedAfterKey))
	require.True(t, updatedAfterKey, "Vorbedingung: der Backup-Code hat updated_at nach dem Schlüssel gesetzt")

	srv := env.stepUpServer()
	code, err := totp.GenerateCode(enrol.Secret, time.Now().Add(30*time.Second))
	require.NoError(t, err)
	rec := env.send(srv, http.MethodPost, "/api/v1/admin/probe", "", key, nil, code)
	assert.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
}
