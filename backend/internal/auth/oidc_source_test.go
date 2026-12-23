// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/config"
)

// Story sso-lauffaehig, Schritt 6 / Teil B: die zweite OIDC-Quelle (Oberfläche)
// im echten Login-Weg — Postgres, Redis, Router, Cookies wie in oidc_flow_test.go.
// Die Quelle selbst ist hier ein Fake mit derselben Signatur wie
// admin.Service.OIDCClientConfig; das echte Entschlüsseln (B-9 mit allen drei
// Formaten) belegt admin/handler_sso_oidc_test.go.

// fakeUISource ist eine umschaltbare Oberflächen-Konfiguration.
type fakeUISource struct {
	mu   sync.Mutex
	conf *OIDCClientConfig
	err  error
}

func (f *fakeUISource) load(_ context.Context, _ string) (*OIDCClientConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	if f.conf == nil {
		return nil, nil
	}
	c := *f.conf
	return &c, nil
}

func (f *fakeUISource) set(conf *OIDCClientConfig, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conf, f.err = conf, err
}

// bump simuliert ein gespeichertes Ändern eines Feldes: neue Version (B-13).
func (f *fakeUISource) bump() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conf.Version++
}

// uiEnv ist ein OIDC-Testaufbau mit zwei Casdoor-Fakes: env.idp hinter CASDOOR_*
// und ui hinter der Oberflächen-Konfiguration.
type uiEnv struct {
	*oidcEnv
	uiIdP *fakeCasdoor
	src   *fakeUISource
}

func newUIEnv(t *testing.T, mutate ...func(*config.Config)) *uiEnv {
	t.Helper()
	env := newOIDCEnv(t, mutate...)
	ui := &uiEnv{oidcEnv: env, uiIdP: newFakeCasdoor(t), src: &fakeUISource{}}
	ui.src.set(ui.uiConf(false), nil)
	svc := NewService(env.pool, env.rdb, env.key).WithOIDCConfigSource(ui.src.load)
	env.e = env.buildEcho(svc, NewSSOLimiters(env.rdb))
	return ui
}

func (u *uiEnv) uiConf(jit bool) *OIDCClientConfig {
	return &OIDCClientConfig{
		ProviderURL: u.uiIdP.srv.URL, ClientID: "ui-client", ClientSecret: "ui-secret-for-tests",
		JIT: jit, Version: 7,
	}
}

func (u *uiEnv) uiIssuer() string { return oidcIssuer(u.uiIdP.srv.URL) }

func authorizeTarget(t *testing.T, rec interface{ Header() http.Header }) (host, clientID string) {
	t.Helper()
	loc, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)
	return loc.Host, loc.Query().Get("client_id")
}

// ─── B-2: Vorrang, keine Feldmischung ────────────────────────────────────────

func TestOIDCSource_B2_uiWinsCompletely(t *testing.T) {
	// Env: JIT aus. Oberfläche: JIT an, eigener IdP, eigene Client-ID.
	u := newUIEnv(t)
	u.src.set(u.uiConf(true), nil)
	tag := flowTag()
	email := "oidc-ui-b2-" + tag + "@example.com"
	dropUserByEmail(t, u.pool, email)
	dropLoginHistory(t, u.pool, email)
	u.uiIdP.add("code-"+tag, map[string]any{"id": "ui-sub-" + tag, "name": "ui", "email": email, "emailVerified": true})

	rec, ck := u.initiate()
	require.Equal(t, http.StatusFound, rec.Code)
	require.NotNil(t, ck)
	host, clientID := authorizeTarget(t, rec)
	uiURL, _ := url.Parse(u.uiIdP.srv.URL)
	assert.Equal(t, uiURL.Host, host, "B-2: Einstieg führt zum IdP der Oberfläche")
	assert.Equal(t, "ui-client", clientID, "B-2: Client-ID aus der Oberfläche, nicht aus CASDOOR_CLIENT_ID")

	cb := u.callback("code=code-"+tag+"&state="+ck.Value, ck)
	require.Equal(t, SSOCompletePath, location(cb), cb.Body.String())
	assert.Zero(t, u.idp.calls(), "B-2: der Env-IdP wird nie angefragt")
	assert.Equal(t, int64(1), u.uiIdP.tokenCalls.Load())

	// JIT kam aus der Oberfläche (Env hat JIT aus) und der Issuer ist der der Oberfläche.
	var provider string
	// orgid-lint: global — Testabfrage, auf die eindeutige Test-E-Mail eingegrenzt.
	require.NoError(t, u.pool.QueryRow(context.Background(),
		`SELECT oidc_provider FROM users WHERE email = $1`, email).Scan(&provider))
	assert.Equal(t, u.uiIssuer(), provider, "B-2: Konto ist an den Issuer der Oberfläche gebunden")
}

// ─── B-3: Deaktivieren → Env, ohne Env → kein Knopf ─────────────────────────

func TestOIDCSource_B3_disableFallsBackToEnv(t *testing.T) {
	u := newUIEnv(t)
	rec, _ := u.initiate()
	host, _ := authorizeTarget(t, rec)
	uiURL, _ := url.Parse(u.uiIdP.srv.URL)
	require.Equal(t, uiURL.Host, host)

	u.src.set(nil, nil) // in der Oberfläche deaktiviert
	rec, ck := u.initiate()
	require.NotNil(t, ck)
	host, clientID := authorizeTarget(t, rec)
	envURL, _ := url.Parse(u.cfg.CasdoorURL)
	assert.Equal(t, envURL.Host, host, "B-3: nach dem Deaktivieren gilt CASDOOR_*")
	assert.Equal(t, u.cfg.CasdoorClientID, clientID)

	t.Run("ohne Env verschwindet der Knopf", func(t *testing.T) {
		u := newUIEnv(t, func(c *config.Config) { c.CasdoorURL, c.CasdoorClientID, c.CasdoorClientSecret = "", "", "" })
		assert.JSONEq(t, `{"oidc":true,"saml":false}`, u.do(http.MethodGet, "/api/v1/auth/sso/methods").Body.String(),
			"B-1: Oberfläche allein reicht für den Knopf")
		u.src.set(nil, nil)
		assert.JSONEq(t, `{"oidc":false,"saml":false}`, u.do(http.MethodGet, "/api/v1/auth/sso/methods").Body.String(),
			"B-3: ohne Env und ohne aktive Oberfläche kein Knopf")
		r, ck := u.initiate()
		requireRefused(t, r, SSOErrUnavailable)
		assert.Nil(t, ck)
	})
}

// ─── B-4: Konfigurationswechsel während eines Logins ─────────────────────────

func TestOIDCSource_B4_configChangeDuringLoginIsRefusedBeforeTokenExchange(t *testing.T) {
	cases := []struct {
		name   string
		start  func(u *uiEnv) // Stand beim Einstieg
		change func(t *testing.T, u *uiEnv)
	}{
		{"gleiche Quelle ui, Feld geändert (Version +1)",
			func(u *uiEnv) {},
			func(_ *testing.T, u *uiEnv) { u.src.bump() }},
		{"ui → env (Oberfläche deaktiviert)",
			func(u *uiEnv) {},
			func(_ *testing.T, u *uiEnv) { u.src.set(nil, nil) }},
		{"env → ui (Oberfläche aktiviert)",
			func(u *uiEnv) { u.src.set(nil, nil) },
			func(_ *testing.T, u *uiEnv) { u.src.set(u.uiConf(false), nil) }},
		{"Organisation gewechselt",
			func(u *uiEnv) {},
			func(t *testing.T, u *uiEnv) { seedFlowInstanceOrg(t, u.pool) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := newUIEnv(t)
			tc.start(u)
			tag := flowTag()
			email := "oidc-ui-b4-" + tag + "@example.com"
			u.seedAccount(email, "b4-sub-"+tag, u.uiIssuer(), true, true)
			account := map[string]any{"id": "b4-sub-" + tag, "name": "b4", "email": email, "emailVerified": true}
			u.idp.add("code-"+tag, account)
			u.uiIdP.add("code-"+tag, account)

			rec, ck := u.initiate()
			require.Equal(t, http.StatusFound, rec.Code)
			require.NotNil(t, ck)
			tc.change(t, u)

			requireRefused(t, u.callback("code=code-"+tag+"&state="+ck.Value, ck), SSOErrStateInvalid)
			assert.Zero(t, u.idp.tokenCalls.Load()+u.uiIdP.tokenCalls.Load(), "B-4: kein Token-Tausch nach einem Wechsel")
			assert.Zero(t, u.idp.calls()+u.uiIdP.calls(), "B-4: Casdoor wird gar nicht angefragt")
			assert.Zero(t, sessionsForEmail(t, u.pool, email))
		})
	}

	t.Run("Gegenprobe: ohne Wechsel gelingt derselbe Ablauf", func(t *testing.T) {
		u := newUIEnv(t)
		tag := flowTag()
		email := "oidc-ui-b4ok-" + tag + "@example.com"
		u.seedAccount(email, "b4ok-sub-"+tag, u.uiIssuer(), true, true)
		u.uiIdP.add("code-"+tag, map[string]any{"id": "b4ok-sub-" + tag, "name": "ok", "email": email, "emailVerified": true})
		assert.Equal(t, SSOCompletePath, location(u.login("code-"+tag)))
	})
}

// ─── B-7: JIT aus der Oberfläche ─────────────────────────────────────────────

func TestOIDCSource_B7_jitSwitchOfTheUI(t *testing.T) {
	// CASDOOR_JIT_PROVISIONING=true darf die Oberfläche nicht übersteuern (keine Mischung).
	u := newUIEnv(t, func(c *config.Config) { c.CasdoorJITProvisioning = true })
	tag := flowTag()
	email := "oidc-ui-jit-" + tag + "@example.com"
	dropUserByEmail(t, u.pool, email)
	dropLoginHistory(t, u.pool, email)
	u.uiIdP.add("code-"+tag, map[string]any{"id": "uijit-sub-" + tag, "name": "j", "email": email, "emailVerified": true})

	u.src.set(u.uiConf(false), nil)
	requireRefused(t, u.login("code-"+tag), SSOErrUserNotProvisioned)
	assert.Zero(t, usersWithEmail(t, u.pool, email), "B-7/G-9: JIT der Oberfläche aus → kein Konto")

	u.src.set(u.uiConf(true), nil)
	rec := u.login("code-" + tag)
	require.Equal(t, SSOCompletePath, location(rec), rec.Body.String())
	claims, err := ParseAccessToken(u.key, cookieNamed(rec, "access_token").Value)
	require.NoError(t, err)
	assert.Equal(t, []string{"Viewer"}, claims.Roles, "B-7/G-8: JIT der Oberfläche an → Viewer")
}

// ─── B-9: kaputtes Secret → sso_unavailable, kein Rückfall auf Env ───────────

func TestOIDCSource_B9_unusableUIConfigNeverFallsBackToEnv(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = prev })

	u := newUIEnv(t) // Env ist vollständig — ein Rückfall wäre möglich
	u.src.set(nil, errors.New("oidc config: open client secret: cipher: message authentication failed"))

	assert.JSONEq(t, `{"oidc":false,"saml":false}`, u.do(http.MethodGet, "/api/v1/auth/sso/methods").Body.String(),
		"B-9: kein Knopf, obwohl CASDOOR_* vollständig ist")
	rec, ck := u.initiate()
	requireRefused(t, rec, SSOErrUnavailable)
	assert.Nil(t, ck, "B-9: keine Weiterleitung — auch nicht zum Env-IdP")
	assert.Zero(t, u.idp.calls()+u.uiIdP.calls())

	logged := buf.String()
	assert.Contains(t, logged, u.orgID, "B-9: der Log nennt die Organisation")
	assert.Contains(t, logged, "no fallback")
	assert.NotContains(t, logged, u.cfg.CasdoorClientSecret)
	assert.NotContains(t, logged, "ui-secret-for-tests")

	t.Run("bricht zwischen Einstieg und Rückweg", func(t *testing.T) {
		u := newUIEnv(t)
		tag := flowTag()
		email := "oidc-ui-b9-" + tag + "@example.com"
		u.seedAccount(email, "b9-sub-"+tag, u.uiIssuer(), true, true)
		u.uiIdP.add("code-"+tag, map[string]any{"id": "b9-sub-" + tag, "name": "b9", "email": email, "emailVerified": true})
		_, ck := u.initiate()
		require.NotNil(t, ck)
		u.src.set(nil, errors.New("decrypt failed"))
		requireRefused(t, u.callback("code=code-"+tag+"&state="+ck.Value, ck), SSOErrUnavailable)
		assert.Zero(t, u.idp.calls()+u.uiIdP.calls(), "B-9: kein Token-Tausch, weder bei ui noch bei env")
		assert.Zero(t, sessionsForEmail(t, u.pool, email))
	})
}

// ─── SSRF: Adressen, die kein IdP hat, werden beim Verbinden abgelehnt ──────

func TestOIDCDial_refusesLinkLocalMulticastUnspecified(t *testing.T) {
	for _, ip := range []string{"169.254.169.254", "fe80::1", "224.0.0.1", "0.0.0.0", "::"} {
		assert.True(t, oidcForbiddenIP(net.ParseIP(ip)), ip)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := oidcDialContext(ctx, "tcp", net.JoinHostPort(ip, "80"))
		cancel()
		require.Error(t, err, ip)
		assert.Contains(t, err.Error(), "refused", ip)
	}
	for _, ip := range []string{"127.0.0.1", "10.0.0.5", "172.18.0.4", "192.168.1.10", "203.0.113.7", "::1"} {
		assert.False(t, oidcForbiddenIP(net.ParseIP(ip)), "%s: Casdoor im LAN/Compose-Netz bleibt erlaubt", ip)
	}

	// Ende zu Ende: eine Oberflächen-Konfiguration auf den Metadaten-Dienst endet
	// als sso_failed, ohne dass eine Verbindung aufgebaut wird.
	u := newUIEnv(t)
	conf := u.uiConf(true)
	conf.ProviderURL = "http://169.254.169.254"
	u.src.set(conf, nil)
	rec, ck := u.initiate()
	require.NotNil(t, ck)
	assert.True(t, strings.HasPrefix(rec.Header().Get("Location"), "http://169.254.169.254/login/oauth/authorize"))
	requireRefused(t, u.callback("code=x&state="+ck.Value, ck), SSOErrFailed)
}

// ─── SSRF über Weiterleitungen: der Back-Channel folgt keinem 3xx ────────────

func TestOIDCBackChannel_followsNoRedirect(t *testing.T) {
	var secondHits atomic.Int64
	var leaked atomic.Bool
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondHits.Add(1)
		var b bytes.Buffer
		_, _ = b.ReadFrom(r.Body)
		if strings.Contains(b.String(), "ui-secret-for-tests") {
			leaked.Store(true)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"access_token":"x"}`))
	}))
	t.Cleanup(second.Close)

	targets := map[string]string{
		"Metadaten-Dienst": "http://169.254.169.254/latest/meta-data/",
		"zweite Adresse":   second.URL + "/api/login/oauth/access_token",
	}
	for name, target := range targets {
		for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
			t.Run(fmt.Sprintf("%s %d", name, status), func(t *testing.T) {
				redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, target, status)
				}))
				t.Cleanup(redirector.Close)

				conf := &OIDCClientConfig{ProviderURL: redirector.URL, ClientID: "ui-client", ClientSecret: "ui-secret-for-tests", Version: 1}
				_, err := fetchCasdoorProfile(context.Background(), conf, "code", "https://vakt.example.test/cb")
				require.Error(t, err)
				assert.ErrorIs(t, err, ErrSSOUnavailable, "3xx ist ein Konfigurationsfehler")
				assert.NotContains(t, err.Error(), target, "das Ziel steht nicht im Fehler")
			})
		}
	}
	assert.Zero(t, secondHits.Load(), "die zweite Adresse wurde nie angefragt")
	assert.False(t, leaked.Load(), "das Secret ging nie an das Weiterleitungsziel")

	// Ende zu Ende: Rückweg mit umleitendem Provider endet als sso_unavailable.
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, second.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)
	u := newUIEnv(t)
	conf := u.uiConf(true)
	conf.ProviderURL = redirector.URL
	u.src.set(conf, nil)
	rec, ck := u.initiate()
	require.Equal(t, http.StatusFound, rec.Code)
	require.NotNil(t, ck)
	requireRefused(t, u.callback("code=x&state="+ck.Value, ck), SSOErrUnavailable)
	assert.Zero(t, secondHits.Load())
}
