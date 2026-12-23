// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package auth

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"encoding/xml"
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

	"github.com/crewjam/saml"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/config"
	"github.com/matharnica/vakt/internal/license"
)

// Story sso-lauffaehig, Schritt 4 (Teil C): der Direkt-SAML-Browserweg, Ende
// zu Ende im Prozess. Echt sind Postgres, Redis, der Echo-Router mit denselben
// Limitern und Lizenz-Gates wie in cmd/api (newOIDCEnv), die Cookies und die
// Weiterleitungen, und die XML-Signaturprüfung von crewjam/saml: Der Test-IdP
// ist crewjam/saml's IdentityProvider mit eigenem, zur Laufzeit erzeugtem
// Schlüssel (kein Schlüssel im Repo).

const (
	samlFlowMasterKey = "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2" // gitleaks:allow — Testschlüssel wie in ci.yml
	samlFlowEntityID  = "https://vakt.example.test/api/v1/auth/saml/metadata"
	samlFlowACSURL    = "https://vakt.example.test/api/v1/auth/saml/acs"
	samlStatusDenied  = "urn:oasis:names:tc:SAML:2.0:status:Responder"
)

// ─── Test-IdP ────────────────────────────────────────────────────────────────

type testSAMLIdP struct {
	idp *saml.IdentityProvider
}

func newTestSAMLIdP(t *testing.T, entityID string) *testSAMLIdP {
	t.Helper()
	certPEM, keyPEM, err := GenerateSAMLCert("test-idp")
	require.NoError(t, err)
	kb, _ := pem.Decode([]byte(keyPEM))
	key, err := x509.ParsePKCS1PrivateKey(kb.Bytes)
	require.NoError(t, err)
	cb, _ := pem.Decode([]byte(certPEM))
	cert, err := x509.ParseCertificate(cb.Bytes)
	require.NoError(t, err)
	meta, err := url.Parse(entityID)
	require.NoError(t, err)
	sso, err := url.Parse(strings.TrimSuffix(entityID, "/metadata") + "/sso")
	require.NoError(t, err)
	return &testSAMLIdP{idp: &saml.IdentityProvider{
		Key:             key,
		Certificate:     cert,
		MetadataURL:     *meta,
		SSOURL:          *sso,
		SignatureMethod: "http://www.w3.org/2001/04/xmldsig-more#rsa-sha256",
	}}
}

func (p *testSAMLIdP) metadataXML(t *testing.T) string {
	t.Helper()
	b, err := xml.Marshal(p.idp.Metadata())
	require.NoError(t, err)
	return string(b)
}

// samlUser is what the test IdP asserts. attrs nil = Casdoor standard
// attributes (Email, Name, DisplayName, basic name format, C-9).
type samlUser struct {
	nameID string
	email  string
	attrs  []saml.Attribute
}

func casdoorAttrs(email, display string) []saml.Attribute {
	basic := "urn:oasis:names:tc:SAML:2.0:attrname-format:basic"
	return []saml.Attribute{
		{Name: "Email", NameFormat: basic, Values: []saml.AttributeValue{{Type: "xs:string", Value: email}}},
		{Name: "Name", NameFormat: basic, Values: []saml.AttributeValue{{Type: "xs:string", Value: "user"}}},
		{Name: "DisplayName", NameFormat: basic, Values: []saml.AttributeValue{{Type: "xs:string", Value: display}}},
	}
}

// respond builds the base64 SAMLResponse the IdP POSTs for requestID. mutate
// may change the assertion before it is signed (audience, attributes).
func (p *testSAMLIdP) respond(t *testing.T, requestID string, u samlUser, mutate func(*saml.Assertion)) string {
	t.Helper()
	req := p.authnRequest(t, requestID)
	require.NoError(t, saml.DefaultAssertionMaker{}.MakeAssertion(req, &saml.Session{
		ID: "sess-" + requestID, CreateTime: time.Now(), ExpireTime: time.Now().Add(time.Hour),
		Index: "idx-" + requestID, NameID: u.nameID,
		NameIDFormat: "urn:oasis:names:tc:SAML:2.0:nameid-format:persistent",
	}))
	attrs := u.attrs
	if attrs == nil {
		attrs = casdoorAttrs(u.email, "SAML "+u.nameID)
	}
	req.Assertion.AttributeStatements = []saml.AttributeStatement{{Attributes: attrs}}
	if mutate != nil {
		mutate(req.Assertion)
	}
	require.NoError(t, req.MakeAssertionEl())
	require.NoError(t, req.MakeResponse())
	return encodeResponseEl(t, req)
}

// respondStatus builds a response with a status other than Success and no
// assertion, like an IdP after "access denied" (C-8). crewjam's IdP always
// signs Success; the status is set afterwards, which breaks the response
// signature. crewjam/saml v0.5.2 evaluates the status before it acts on the
// response signature (parseResponse), and IdPs commonly send error responses
// unsigned — both cases look the same to the SP.
func (p *testSAMLIdP) respondStatus(t *testing.T, requestID, status string) string {
	t.Helper()
	raw := p.respond(t, requestID, samlUser{nameID: "denied", email: "denied@example.test"}, nil)
	doc, err := base64.StdEncoding.DecodeString(raw)
	require.NoError(t, err)
	s := string(doc)
	before := s
	s = strings.Replace(s, `Value="urn:oasis:names:tc:SAML:2.0:status:Success"`, `Value="`+status+`"`, 1)
	require.NotEqual(t, before, s, "Status im Response nicht gefunden")
	// Ohne Assertion: ein abgelehnter Login trägt keine.
	if i, j := strings.Index(s, "<saml:Assertion"), strings.LastIndex(s, "</saml:Assertion>"); i >= 0 && j > i {
		s = s[:i] + s[j+len("</saml:Assertion>"):]
	}
	return base64.StdEncoding.EncodeToString([]byte(s))
}

func (p *testSAMLIdP) authnRequest(t *testing.T, requestID string) *saml.IdpAuthnRequest {
	t.Helper()
	spd := saml.SPSSODescriptor{} // ohne KeyDescriptor: Assertion unverschlüsselt
	return &saml.IdpAuthnRequest{
		IDP:         p.idp,
		HTTPRequest: httptest.NewRequest(http.MethodPost, "https://idp.example.test/sso", nil),
		Now:         saml.TimeNow(),
		Request: saml.AuthnRequest{
			ID: requestID, IssueInstant: saml.TimeNow(), Version: "2.0",
			Issuer: &saml.Issuer{Value: samlFlowEntityID},
		},
		ServiceProviderMetadata: &saml.EntityDescriptor{EntityID: samlFlowEntityID, SPSSODescriptors: []saml.SPSSODescriptor{spd}},
		SPSSODescriptor:         &spd,
		ACSEndpoint:             &saml.IndexedEndpoint{Binding: saml.HTTPPostBinding, Location: samlFlowACSURL},
	}
}

func encodeResponseEl(t *testing.T, req *saml.IdpAuthnRequest) string {
	t.Helper()
	form, err := req.PostBinding()
	require.NoError(t, err)
	return form.SAMLResponse
}

// ─── Testaufbau ──────────────────────────────────────────────────────────────

type samlEnv struct {
	*oidcEnv
	idp *testSAMLIdP
}

// newSAMLEnv baut den Router wie newOIDCEnv (echte Limiter, Lizenz-Gates,
// Postgres, Redis) und legt für die Instanz-Organisation eine aktive
// Direkt-SAML-Konfiguration an, deren IdP der Test-IdP ist.
func newSAMLEnv(t *testing.T, jit bool) *samlEnv {
	t.Helper()
	env := newOIDCEnv(t, func(c *config.Config) { c.SecretKey = samlFlowMasterKey })
	idp := newTestSAMLIdP(t, "https://idp.example.test/metadata")
	seedFlowSAMLConfig(t, env, idp.metadataXML(t), true, jit)
	return &samlEnv{oidcEnv: env, idp: idp}
}

func seedFlowSAMLConfig(t *testing.T, env *oidcEnv, idpMetadata string, enabled, jit bool) {
	t.Helper()
	certPEM, keyPEM, err := GenerateSAMLCert(env.orgID)
	require.NoError(t, err)
	sealed, err := SealSAMLKey(masterKeyFromHex(samlFlowMasterKey), keyPEM)
	require.NoError(t, err)
	_, err = env.pool.Exec(context.Background(), `
		INSERT INTO org_saml_configs (org_id, entity_id, acs_url, idp_metadata, cert_pem, key_pem, enabled, jit_provisioning)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8)`,
		env.orgID, samlFlowEntityID, samlFlowACSURL, idpMetadata, certPEM, sealed, enabled, jit)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = env.pool.Exec(context.Background(), `DELETE FROM org_saml_configs WHERE org_id = $1::uuid`, env.orgID)
	})
}

// initiate fährt GET /auth/saml/initiate und gibt die Antwort, das Cookie
// saml_req_id und die ID des AuthnRequest zurück.
func (env *samlEnv) initiate(t *testing.T) (*httptest.ResponseRecorder, *http.Cookie, string) {
	t.Helper()
	rec := env.do(http.MethodGet, "/api/v1/auth/saml/initiate")
	require.Equal(t, http.StatusFound, rec.Code, rec.Body.String())
	ck := cookieNamed(rec, samlRequestIDCookieName)
	require.NotNil(t, ck, "initiate setzte kein saml_req_id: Location %s", location(rec))
	ar, err := saml.NewIdpAuthnRequest(env.idp.idp, httptest.NewRequest(http.MethodGet, location(rec), nil))
	require.NoError(t, err)
	var authn saml.AuthnRequest
	require.NoError(t, xml.Unmarshal(ar.RequestBuffer, &authn))
	require.NotEmpty(t, authn.ID)
	return rec, ck, authn.ID
}

// acs sendet die SAMLResponse wie der Browser nach dem IdP-Formular.
func (env *samlEnv) acs(samlResponse string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	env.t.Helper()
	body := url.Values{"SAMLResponse": {samlResponse}, "RelayState": {""}}.Encode()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/saml/acs", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = env.ip + ":41000"
	req.Header.Set("User-Agent", "saml-flow-test")
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
	}
	rec := httptest.NewRecorder()
	env.e.ServeHTTP(rec, req)
	return rec
}

// login fährt Einstieg, IdP und ACS im selben Browser.
func (env *samlEnv) login(t *testing.T, u samlUser) *httptest.ResponseRecorder {
	t.Helper()
	_, ck, id := env.initiate(t)
	return env.acs(env.idp.respond(t, id, u, nil), ck)
}

// countParses zählt, wie oft die ACS die SAMLResponse prüft (C-12, G-21).
func countParses(t *testing.T) *atomic.Int64 {
	t.Helper()
	orig := parseSAMLResponse
	var n atomic.Int64
	parseSAMLResponse = func(sp *saml.ServiceProvider, raw []byte, ids []string, u url.URL) (*saml.Assertion, error) {
		n.Add(1)
		return orig(sp, raw, ids, u)
	}
	t.Cleanup(func() { parseSAMLResponse = orig })
	return &n
}

func requireSAMLCookieCleared(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == samlRequestIDCookieName {
			assert.Less(t, c.MaxAge, 0, "saml_req_id wird nach der ACS gelöscht")
			assert.True(t, c.Secure, "C-4: auch das Löschen trägt Secure")
			return
		}
	}
	t.Fatalf("ACS-Antwort löscht saml_req_id nicht")
}

func newSAMLUser(prefix string) samlUser {
	tag := flowTag()
	return samlUser{nameID: prefix + "-nameid-" + tag, email: prefix + "-" + tag + "@example.com"}
}

// ─── C-2, C-4: Einstieg ──────────────────────────────────────────────────────

func TestSAMLFlow_initiateRedirectsToIdPAndBindsRequest(t *testing.T) {
	env := newSAMLEnv(t, false)
	rec, ck, id := env.initiate(t)

	loc, err := url.Parse(location(rec))
	require.NoError(t, err)
	assert.Equal(t, "https://idp.example.test/sso", loc.Scheme+"://"+loc.Host+loc.Path, "C-2: 302 auf den IdP aus der Konfiguration")
	assert.NotEmpty(t, loc.Query().Get("SAMLRequest"), "C-2: HTTP-Redirect-Binding")
	assert.NotContains(t, rec.Header().Get(echoContentType), "json", "kein JSON mehr (Befund N2)")

	// C-2: saml_req_id wie bisher — HMAC über die ID des AuthnRequest.
	got, err := verifySAMLRequestID(masterKeyFromHex(samlFlowMasterKey), ck.Value)
	require.NoError(t, err)
	assert.Equal(t, id, got, "Cookie trägt die ID des AuthnRequest")
	// C-4: Secure immer, auch über http (httptest ohne TLS, ohne X-Forwarded-Proto).
	assert.True(t, ck.Secure, "C-4")
	assert.True(t, ck.HttpOnly)
	assert.Equal(t, http.SameSiteNoneMode, ck.SameSite)
	assert.Equal(t, samlRequestIDCookiePath, ck.Path)
	assert.Equal(t, 600, ck.MaxAge)
}

// ─── C-1, C-3, C-10, G-4, G-18: erfolgreicher Login ──────────────────────────

func TestSAMLFlow_happyPathSetsSessionCookiesAndRedirects(t *testing.T) {
	env := newSAMLEnv(t, true)
	u := newSAMLUser("saml-ok")
	dropUserByEmail(t, env.pool, u.email)
	dropLoginHistory(t, env.pool, u.email)

	rec := env.login(t, u)
	require.Equal(t, http.StatusFound, rec.Code, rec.Body.String())
	require.Equal(t, SSOCompletePath, location(rec), "C-3: Weiterleitung auf die Abschlussseite")
	requireSAMLCookieCleared(t, rec)

	access := cookieNamed(rec, "access_token")
	require.NotNil(t, access, "G-4: kein access_token-Cookie")
	assert.True(t, access.HttpOnly)
	assert.Equal(t, http.SameSiteStrictMode, access.SameSite)
	assert.Equal(t, "/api/v1", access.Path)
	csrf := cookieNamed(rec, CSRFCookieName)
	require.NotNil(t, csrf, "G-4: kein csrf_token-Cookie")
	assert.NotEmpty(t, csrf.Value)

	// C-3 / G-4: kein Token im Body oder in der URL (Befund N2: Roh-JSON mit Tokens).
	assert.NotContains(t, rec.Body.String(), access.Value)
	assert.NotContains(t, rec.Body.String(), "refresh_token")
	assert.NotContains(t, location(rec), access.Value)

	claims, err := ParseAccessToken(env.key, access.Value)
	require.NoError(t, err)
	assert.Equal(t, env.orgID, claims.OrgID, "Sitzung gilt für die Instanz-Organisation")
	assert.Equal(t, []string{"Viewer"}, claims.Roles, "C-10: JIT an legt einen Viewer an")
	assert.True(t, claims.MFA, "G-18: SAML-Tokens tragen mfa = true")

	assert.Equal(t, 1, usersWithEmail(t, env.pool, u.email))
	assert.Equal(t, 1, sessionCount(t, env.pool, claims.UserID))
	assert.Equal(t, "ok", lastLoginResult(t, env.pool, u.email))
	var provider string
	require.NoError(t, env.pool.QueryRow(context.Background(),
		`SELECT oidc_provider FROM users WHERE id = $1::uuid`, claims.UserID).Scan(&provider))
	assert.Equal(t, providerSAMLDirect, provider)
}

// Ein bestehendes Konto behält seine Rolle (G-10 für SAML) — der Admin bleibt Admin.
func TestSAMLFlow_existingAdminKeepsRole(t *testing.T) {
	env := newSAMLEnv(t, false)
	u := newSAMLUser("saml-admin")
	userID := seedSSOAccount(t, env.pool, env.orgID, u.email, directSAMLSubject(env.orgID, u.nameID), providerSAMLDirect, true, true)

	rec := env.login(t, u)
	require.Equal(t, SSOCompletePath, location(rec), rec.Body.String())
	claims, err := ParseAccessToken(env.key, cookieNamed(rec, "access_token").Value)
	require.NoError(t, err)
	assert.Equal(t, userID, claims.UserID)
	assert.Equal(t, []string{"Admin"}, claims.Roles)
}

// ─── C-10: JIT aus ───────────────────────────────────────────────────────────

func TestSAMLFlow_jitOffRefusesUnknownUser(t *testing.T) {
	env := newSAMLEnv(t, false)
	u := newSAMLUser("saml-nojit")
	dropUserByEmail(t, env.pool, u.email)
	dropLoginHistory(t, env.pool, u.email)

	rec := env.login(t, u)
	requireRefused(t, rec, SAMLErrUserNotProvisioned)
	requireSAMLCookieCleared(t, rec)
	assert.Equal(t, 0, usersWithEmail(t, env.pool, u.email), "C-10: JIT aus legt kein Konto an")
}

// ─── C-5: Replay, auch parallel ──────────────────────────────────────────────

func TestSAMLFlow_replayWithOriginalCookieIsRefused(t *testing.T) {
	env := newSAMLEnv(t, true)
	u := newSAMLUser("saml-replay")
	dropUserByEmail(t, env.pool, u.email)
	dropLoginHistory(t, env.pool, u.email)

	_, ck, id := env.initiate(t)
	resp := env.idp.respond(t, id, u, nil)
	first := env.acs(resp, ck)
	require.Equal(t, SSOCompletePath, location(first), first.Body.String())

	// Angreifer: dieselbe SAMLResponse mit dem Original-Cookie noch einmal.
	parses := countParses(t)
	second := env.acs(resp, ck)
	requireRefused(t, second, SAMLErrAssertionInvalid)
	assert.Zero(t, parses.Load(), "ein Replay kostet keine Signaturprüfung")
	assert.Equal(t, 1, sessionsForEmail(t, env.pool, u.email), "C-5: keine zweite Sitzung")
}

func TestSAMLFlow_parallelDoubleSubmissionYieldsOneSession(t *testing.T) {
	env := newSAMLEnv(t, true)
	u := newSAMLUser("saml-parallel")
	dropUserByEmail(t, env.pool, u.email)
	dropLoginHistory(t, env.pool, u.email)

	_, ck, id := env.initiate(t)
	resp := env.idp.respond(t, id, u, nil)

	const n = 8
	var wg sync.WaitGroup
	start := make(chan struct{})
	locs := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			locs[i] = location(env.acs(resp, ck))
		}(i)
	}
	close(start)
	wg.Wait()

	var ok, refused int
	for _, l := range locs {
		switch l {
		case SSOCompletePath:
			ok++
		case SSOLoginErrorURL(SAMLErrAssertionInvalid):
			refused++
		default:
			t.Errorf("unerwartete Antwort: %s", l)
		}
	}
	assert.Equal(t, 1, ok, "C-5: genau eine Sendung meldet an")
	assert.Equal(t, n-1, refused)
	assert.Equal(t, 1, sessionsForEmail(t, env.pool, u.email), "C-5: genau eine Sitzung")
	assert.Equal(t, 1, usersWithEmail(t, env.pool, u.email))
}

// ─── C-6: ohne vorherige Anfrage ─────────────────────────────────────────────

func TestSAMLFlow_withoutRequestCookieIsRefused(t *testing.T) {
	env := newSAMLEnv(t, true)
	u := newSAMLUser("saml-nocookie")
	dropUserByEmail(t, env.pool, u.email)

	parses := countParses(t)
	// a) Gültige, signierte Antwort auf eine echte Anfrage — aber aus einem
	//    anderen Browser, ohne Cookie.
	_, _, id := env.initiate(t)
	requireRefused(t, env.acs(env.idp.respond(t, id, u, nil)), SAMLErrAssertionInvalid)
	// b) Vom IdP gestartet: keine Anfrage, kein InResponseTo, kein Cookie (ADR-0036).
	requireRefused(t, env.acs(env.idp.respond(t, "", u, nil)), SAMLErrAssertionInvalid)

	assert.Zero(t, parses.Load(), "ohne Cookie wird kein XML geprüft")
	assert.Equal(t, 0, usersWithEmail(t, env.pool, u.email))
}

// ─── C-12: manipuliertes Cookie ──────────────────────────────────────────────

func TestSAMLFlow_tamperedCookieIsRefusedBeforeSignatureCheck(t *testing.T) {
	env := newSAMLEnv(t, true)
	u := newSAMLUser("saml-tamper")
	dropUserByEmail(t, env.pool, u.email)

	_, ck, id := env.initiate(t)
	resp := env.idp.respond(t, id, u, nil)
	dot := strings.LastIndexByte(ck.Value, '.')
	require.Positive(t, dot)

	parses := countParses(t)
	for name, value := range map[string]string{
		"falsches HMAC":            ck.Value[:dot] + ".AAAA" + ck.Value[dot+5:],
		"ID ausgetauscht":          "id-fremd" + ck.Value[dot:],
		"HMAC eines anderen Keys":  mustSignWithKey(t, "00"+samlFlowMasterKey[2:], id),
		"kein Trennzeichen":        strings.ReplaceAll(ck.Value, ".", ""),
		"nur die ID ohne Signatur": id,
	} {
		rec := env.acs(resp, &http.Cookie{Name: samlRequestIDCookieName, Value: value})
		requireRefused(t, rec, SAMLErrAssertionInvalid)
		assert.Zero(t, parses.Load(), "%s: Signaturprüfung lief trotz falschem Cookie", name)
	}
	assert.Equal(t, 0, usersWithEmail(t, env.pool, u.email))

	// Gegenprobe: Das echte Cookie ist nicht verbraucht und meldet an.
	rec := env.acs(resp, ck)
	assert.Equal(t, SSOCompletePath, location(rec), rec.Body.String())
}

func mustSignWithKey(t *testing.T, hexKey, id string) string {
	t.Helper()
	v, err := signSAMLRequestID(masterKeyFromHex(hexKey), id)
	require.NoError(t, err)
	return v
}

// ─── C-13: falsches InResponseTo ─────────────────────────────────────────────

func TestSAMLFlow_wrongInResponseToIsRefused(t *testing.T) {
	env := newSAMLEnv(t, true)
	u := newSAMLUser("saml-irt")
	dropUserByEmail(t, env.pool, u.email)

	// Browser A hat Anfrage A gestartet; die gültig signierte Antwort gehört zu
	// Anfrage B (eines anderen Browsers).
	_, cookieA, _ := env.initiate(t)
	_, _, idB := env.initiate(t)
	requireRefused(t, env.acs(env.idp.respond(t, idB, u, nil), cookieA), SAMLErrAssertionInvalid)

	// Und eine frei gewählte InResponseTo.
	_, cookieC, _ := env.initiate(t)
	requireRefused(t, env.acs(env.idp.respond(t, "id-erfunden", u, nil), cookieC), SAMLErrAssertionInvalid)
	assert.Equal(t, 0, usersWithEmail(t, env.pool, u.email))
}

// ─── C-14: ungültige Signatur ────────────────────────────────────────────────

func TestSAMLFlow_invalidSignatureIsRefused(t *testing.T) {
	env := newSAMLEnv(t, true)
	u := newSAMLUser("saml-sig")
	dropUserByEmail(t, env.pool, u.email)
	other := newSAMLUser("saml-sig-victim")
	dropUserByEmail(t, env.pool, other.email)

	// a) Fremder Schlüssel: ein IdP mit derselben Entity-ID, aber eigenem Schlüssel.
	foreign := newTestSAMLIdP(t, "https://idp.example.test/metadata")
	_, ck, id := env.initiate(t)
	requireRefused(t, env.acs(foreign.respond(t, id, u, nil), ck), SAMLErrAssertionInvalid)

	// b) Assertion nach dem Signieren verändert: andere E-Mail eingesetzt.
	_, ck, id = env.initiate(t)
	raw, err := base64.StdEncoding.DecodeString(env.idp.respond(t, id, u, nil))
	require.NoError(t, err)
	tampered := strings.Replace(string(raw), u.email, other.email, 1)
	require.NotEqual(t, string(raw), tampered)
	requireRefused(t, env.acs(base64.StdEncoding.EncodeToString([]byte(tampered)), ck), SAMLErrAssertionInvalid)

	// c) Kein Base64 / leer.
	_, ck, _ = env.initiate(t)
	requireRefused(t, env.acs("kein-base64!", ck), SAMLErrAssertionInvalid)

	assert.Equal(t, 0, usersWithEmail(t, env.pool, u.email))
	assert.Equal(t, 0, usersWithEmail(t, env.pool, other.email))
}

// ─── C-15: falsche Audience ──────────────────────────────────────────────────

func TestSAMLFlow_foreignAudienceIsRefused(t *testing.T) {
	env := newSAMLEnv(t, true)
	u := newSAMLUser("saml-aud")
	dropUserByEmail(t, env.pool, u.email)

	_, ck, id := env.initiate(t)
	resp := env.idp.respond(t, id, u, func(a *saml.Assertion) {
		a.Conditions.AudienceRestrictions = []saml.AudienceRestriction{{Audience: saml.Audience{Value: "https://anderer-sp.example.test/metadata"}}}
	})
	requireRefused(t, env.acs(resp, ck), SAMLErrAssertionInvalid)

	// Ohne AudienceRestriction gilt eine Assertion für jeden SP, der dem IdP
	// vertraut — abgelehnt. (Mehrere <Audience> in einer Restriction liest
	// crewjam/saml v0.5.2 nicht, nur die letzte; das regelt das Wiki mit „nur
	// eine Redirect-URI“, story Abschnitt 2.)
	_, ck, id = env.initiate(t)
	resp = env.idp.respond(t, id, u, func(a *saml.Assertion) {
		a.Conditions.AudienceRestrictions = nil
	})
	raw, err := base64.StdEncoding.DecodeString(resp)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "AudienceRestriction")
	requireRefused(t, env.acs(resp, ck), SAMLErrAssertionInvalid)
	assert.Equal(t, 0, usersWithEmail(t, env.pool, u.email))
}

// ─── C-8: Abbruch beim IdP ───────────────────────────────────────────────────

func TestSAMLFlow_cancelledAtIdP(t *testing.T) {
	env := newSAMLEnv(t, true)

	// Gebunden: InResponseTo passt zum Cookie → sso_cancelled, kein Nutzer, keine Sitzung.
	_, ck, id := env.initiate(t)
	rec := env.acs(env.idp.respondStatus(t, id, samlStatusDenied), ck)
	requireRefused(t, rec, SSOErrCancelled)
	requireSAMLCookieCleared(t, rec)
	assert.Equal(t, 0, usersWithEmail(t, env.pool, "denied@example.test"))

	// Danach geht ein neuer Versuch sofort (die alte ID ist verbraucht, die neue nicht).
	u := newSAMLUser("saml-after-cancel")
	dropUserByEmail(t, env.pool, u.email)
	assert.Equal(t, SSOCompletePath, location(env.login(t, u)))

	// Nicht gebunden: InResponseTo einer anderen Anfrage → saml_assertion_invalid.
	_, cookieA, _ := env.initiate(t)
	_, _, idB := env.initiate(t)
	requireRefused(t, env.acs(env.idp.respondStatus(t, idB, samlStatusDenied), cookieA), SAMLErrAssertionInvalid)
	// Ohne Cookie → saml_assertion_invalid.
	_, _, idC := env.initiate(t)
	requireRefused(t, env.acs(env.idp.respondStatus(t, idC, samlStatusDenied)), SAMLErrAssertionInvalid)
	// IdP-gestartet (kein InResponseTo) mit irgendeinem gültigen Cookie → saml_assertion_invalid.
	_, cookieD, _ := env.initiate(t)
	requireRefused(t, env.acs(env.idp.respondStatus(t, "", samlStatusDenied), cookieD), SAMLErrAssertionInvalid)
}

// ─── C-9: E-Mail-Attribut ────────────────────────────────────────────────────

func TestSAMLFlow_emailAttributeVariants(t *testing.T) {
	env := newSAMLEnv(t, true)
	uri := "urn:oasis:names:tc:SAML:2.0:attrname-format:uri"
	for name, attr := range map[string]func(email string) saml.Attribute{
		"Casdoor-Standard Email": func(e string) saml.Attribute { return casdoorAttrs(e, "x")[0] },
		"mail": func(e string) saml.Attribute {
			return saml.Attribute{Name: "mail", Values: []saml.AttributeValue{{Value: e}}}
		},
		"xmlsoap emailaddress": func(e string) saml.Attribute {
			return saml.Attribute{Name: "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress", Values: []saml.AttributeValue{{Value: e}}}
		},
		"OID mail (URI-Format)": func(e string) saml.Attribute {
			return saml.Attribute{Name: "urn:oid:0.9.2342.19200300.100.1.3", NameFormat: uri, FriendlyName: "mail", Values: []saml.AttributeValue{{Value: e}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			u := newSAMLUser("saml-attr")
			dropUserByEmail(t, env.pool, u.email)
			u.attrs = []saml.Attribute{attr(u.email)}
			rec := env.login(t, u)
			require.Equal(t, SSOCompletePath, location(rec), rec.Body.String())
			assert.Equal(t, 1, usersWithEmail(t, env.pool, u.email))
		})
	}

	// Die NameID zählt nicht als E-Mail (GO-2026-6909), auch wenn sie so aussieht.
	t.Run("nur NameID mit E-Mail-Form", func(t *testing.T) {
		u := newSAMLUser("saml-nameid-only")
		u.nameID = u.email
		dropUserByEmail(t, env.pool, u.email)
		u.attrs = []saml.Attribute{{Name: "Name", Values: []saml.AttributeValue{{Value: "x"}}}}
		requireRefused(t, env.login(t, u), SAMLErrMissingEmail)
		assert.Equal(t, 0, usersWithEmail(t, env.pool, u.email))
	})
}

// ─── C-11: nicht konfiguriert, nicht aktiv, nicht ladbar ─────────────────────

func TestSAMLFlow_notUsableMeansNoButtonAndUnavailable(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, env *oidcEnv)
	}{
		{"nicht konfiguriert", func(*testing.T, *oidcEnv) {}},
		{"nicht aktiv", func(t *testing.T, env *oidcEnv) {
			seedFlowSAMLConfig(t, env, newTestSAMLIdP(t, "https://idp.example.test/metadata").metadataXML(t), false, true)
		}},
		{"Schlüssel nicht entschlüsselbar", func(t *testing.T, env *oidcEnv) {
			seedFlowSAMLConfig(t, env, newTestSAMLIdP(t, "https://idp.example.test/metadata").metadataXML(t), true, true)
			_, err := env.pool.Exec(context.Background(),
				`UPDATE org_saml_configs SET key_pem = '\x00010203' WHERE org_id = $1::uuid`, env.orgID)
			require.NoError(t, err)
		}},
		{"IdP-Metadaten kaputt", func(t *testing.T, env *oidcEnv) {
			seedFlowSAMLConfig(t, env, "<kein xml", true, true)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newOIDCEnv(t, func(c *config.Config) { c.SecretKey = samlFlowMasterKey })
			tc.setup(t, env)

			assert.False(t, ResolveSSOMethods(context.Background(), env.cfg, proSSO, env.pool, nil).SAML, "C-11: sso/methods.saml")
			rec := env.do(http.MethodGet, "/api/v1/auth/saml/initiate")
			requireRefused(t, rec, SSOErrUnavailable)
			assert.Nil(t, cookieNamed(rec, samlRequestIDCookieName), "kein saml_req_id ohne nutzbare Konfiguration")
			// Die ACS fällt nicht mehr still auf den Casdoor-Proxy zurück (der antwortete JSON).
			requireRefused(t, env.do(http.MethodPost, "/api/v1/auth/saml/acs"), SSOErrUnavailable)
		})
	}
}

// sso/methods meldet SAML genau dann, wenn Lizenz und Konfiguration stimmen.
func TestSAMLFlow_ssoMethodsReportsSAML(t *testing.T) {
	env := newSAMLEnv(t, true)
	past := time.Now().Add(-time.Hour)
	expired := &license.License{Tier: "pro", Features: []string{license.FeatureSSO, license.FeatureSAMLAuth}, ExpiresAt: &past, Expired: true}
	onlySSO := &license.License{Tier: "pro", Features: []string{license.FeatureSSO}}

	rec := env.do(http.MethodGet, "/api/v1/auth/sso/methods")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"oidc": true, "saml": true}`, rec.Body.String())

	for name, lic := range map[string]*license.License{
		"Community": community, "Lizenz abgelaufen": expired, "ohne saml_auth": onlySSO, "keine Lizenz": nil,
	} {
		assert.False(t, ResolveSSOMethods(context.Background(), env.cfg, lic, env.pool, nil).SAML, name)
	}
	demo := *env.cfg
	demo.DemoSeed = true
	assert.False(t, ResolveSSOMethods(context.Background(), &demo, proSSO, env.pool, nil).SAML, "Demo-Modus")
	assert.False(t, ResolveSSOMethods(context.Background(), env.cfg, proSSO, nil, nil).SAML, "ohne Datenbank (früher /health)")
}

// ─── G-20: Redis nicht erreichbar ────────────────────────────────────────────

func TestSAMLFlow_redisDownRefusesACS(t *testing.T) {
	env := newSAMLEnv(t, true)
	u := newSAMLUser("saml-noredis")
	dropUserByEmail(t, env.pool, u.email)

	dead := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 200 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = dead.Close() })
	env.e = env.buildEcho(NewService(env.pool, dead, env.key), NewSSOLimiters(dead))

	// Der Einstieg braucht Redis nicht (nur das Cookie); die Limiter bleiben offen.
	_, ck, id := env.initiate(t)
	parses := countParses(t)
	rec := env.acs(env.idp.respond(t, id, u, nil), ck)
	requireRefused(t, rec, SSOErrUnavailable)
	assert.Zero(t, parses.Load(), "ohne Einmal-Verbrauch wird die Antwort nicht verarbeitet")
	assert.Equal(t, 0, usersWithEmail(t, env.pool, u.email))
}

// ─── G-21: Lizenz läuft zwischen Einstieg und Rückweg ab ─────────────────────

func TestSAMLFlow_licenceExpiredBetweenEntryAndReturn(t *testing.T) {
	env := newSAMLEnv(t, true)
	u := newSAMLUser("saml-lic")
	dropUserByEmail(t, env.pool, u.email)
	past := time.Now().Add(-time.Hour)

	for name, lic := range map[string]*license.License{
		"abgelaufen": {Tier: "pro", Features: []string{license.FeatureSSO, license.FeatureSAMLAuth}, ExpiresAt: &past, Expired: true},
		"Community":  community,
	} {
		t.Run(name, func(t *testing.T) {
			env.setLicence(proSSO)
			_, ck, id := env.initiate(t)
			resp := env.idp.respond(t, id, u, nil)
			env.setLicence(lic)
			parses := countParses(t)
			requireRefused(t, env.acs(resp, ck), SSOErrUnavailable)
			assert.Zero(t, parses.Load(), "G-21: die SAML-Antwort wird ohne Lizenz nicht verarbeitet")

			// Auch die Service-Schicht prüft selbst — nicht nur das Routen-Gate.
			_, err := NewService(env.pool, env.rdb, env.key).CompleteSAMLLogin(context.Background(), env.cfg, lic,
				SAMLACSInput{RequestCookie: ck.Value, SAMLResponse: resp})
			assert.ErrorIs(t, err, ErrSSOUnavailable)
			assert.Zero(t, parses.Load())

			// Mit Lizenz wieder: Die ID ist nicht verbraucht, der Login klappt.
			env.setLicence(proSSO)
			assert.Equal(t, SSOCompletePath, location(env.acs(resp, ck)))
			_, _ = env.pool.Exec(context.Background(), `DELETE FROM users WHERE email = $1`, u.email)
		})
	}
	assert.Equal(t, 0, usersWithEmail(t, env.pool, u.email))
}

// ─── G-22: keine Sitzung bei Ablehnung — Fehlercodes vollständig ─────────────

func TestSAMLErrorCode(t *testing.T) {
	for err, want := range map[error]string{
		ErrSSOUnavailable:                            SSOErrUnavailable,
		ErrNoOrganization:                            SSOErrUnavailable,
		fmt.Errorf("x: %w", ErrSSOCancelled):         SSOErrCancelled,
		fmt.Errorf("x: %w", ErrSAMLAssertionInvalid): SAMLErrAssertionInvalid,
		ErrSAMLMissingEmail:                          SAMLErrMissingEmail,
		ErrSAMLUserNotProvisioned:                    SAMLErrUserNotProvisioned,
		ErrSSOAccountInactive:                        SSOErrAccountInactive,
		fmt.Errorf("db kaputt"):                      SAMLErrProvisionFailed,
	} {
		assert.Equal(t, want, SAMLErrorCode(err), "%v", err)
	}
	assert.Empty(t, SAMLErrorCode(nil))
}

const echoContentType = "Content-Type"

// ─── Security-Review HIGH: Identitätskonflikt bei E-Mail-Treffer ─────────────

// Ein Konto, das schon an eine ANDERE NameID desselben Direkt-SAML-IdP gebunden
// ist, darf ein zweites IdP-Konto mit derselben E-Mail nicht übernehmen
// (Gleichstand mit dem OIDC-Pfad, ErrSSOIdentityConflict). Ein Konto ohne
// gespeicherte Identität oder mit einem anderen Issuer wird verknüpft; ein
// ersetzter Issuer landet als sso_identity_relinked im Audit (I-3).
func TestSAMLFlow_identityConflictAndRelink(t *testing.T) {
	var mu sync.Mutex
	var entries []SSOAuditEntry
	old := ssoAuditFn
	SetSSOAuditWriter(func(_ context.Context, e SSOAuditEntry) {
		mu.Lock()
		defer mu.Unlock()
		entries = append(entries, e)
	})
	t.Cleanup(func() { SetSSOAuditWriter(old) })
	audits := func(userID string) []SSOAuditEntry {
		mu.Lock()
		defer mu.Unlock()
		var out []SSOAuditEntry
		for _, e := range entries {
			if e.UserID == userID {
				out = append(out, e)
			}
		}
		return out
	}
	stored := func(t *testing.T, env *samlEnv, userID string) (string, string) {
		t.Helper()
		var provider, subject string
		require.NoError(t, env.pool.QueryRow(context.Background(),
			`SELECT COALESCE(oidc_provider, ''), COALESCE(oidc_subject, '') FROM users WHERE id = $1::uuid`, userID,
		).Scan(&provider, &subject))
		return provider, subject
	}

	t.Run("gleicher IdP, andere NameID: abgelehnt, nichts geschrieben", func(t *testing.T) {
		env := newSAMLEnv(t, true)
		victim := newSAMLUser("saml-victim")
		victimSubject := directSAMLSubject(env.orgID, victim.nameID)
		userID := seedSSOAccount(t, env.pool, env.orgID, victim.email, victimSubject, providerSAMLDirect, true, true)
		dropLoginHistory(t, env.pool, victim.email)

		attacker := samlUser{nameID: "attacker-nameid-" + flowTag(), email: victim.email}
		rec := env.login(t, attacker)
		requireRefused(t, rec, SAMLErrProvisionFailed)
		requireNoAccessCookie(t, rec)
		assert.Equal(t, 0, sessionCount(t, env.pool, userID), "keine Sitzung für das Opferkonto")
		provider, subject := stored(t, env, userID)
		assert.Equal(t, providerSAMLDirect, provider)
		assert.Equal(t, victimSubject, subject, "Opferkonto nicht umgebunden")
		assert.Empty(t, audits(userID), "kein Relink-Audit bei Ablehnung")
		assert.Equal(t, "provision_failed", lastLoginResult(t, env.pool, victim.email))

		// Gegenprobe: die echte NameID meldet weiter an.
		ok := env.login(t, victim)
		assert.Equal(t, SSOCompletePath, location(ok), ok.Body.String())
	})

	t.Run("anderer Issuer: verknüpft und Audit sso_identity_relinked", func(t *testing.T) {
		env := newSAMLEnv(t, true)
		u := newSAMLUser("saml-switch")
		userID := seedSSOAccount(t, env.pool, env.orgID, u.email, "casdoor-sub-"+flowTag(), "casdoor:https://old-idp.example", true, true)

		rec := env.login(t, u)
		require.Equal(t, SSOCompletePath, location(rec), rec.Body.String())
		provider, subject := stored(t, env, userID)
		assert.Equal(t, providerSAMLDirect, provider)
		assert.Equal(t, directSAMLSubject(env.orgID, u.nameID), subject)
		got := audits(userID)
		require.Len(t, got, 1)
		assert.Equal(t, "sso_identity_relinked", got[0].Action)
		assert.Equal(t, "casdoor:https://old-idp.example", got[0].OldIssuer)
		assert.Equal(t, providerSAMLDirect, got[0].NewIssuer)
		assert.Equal(t, env.orgID, got[0].OrgID)
	})

	t.Run("ohne gespeicherte Identität: verknüpft, kein Relink-Audit", func(t *testing.T) {
		env := newSAMLEnv(t, true)
		u := newSAMLUser("saml-fresh-link")
		userID := seedSSOAccount(t, env.pool, env.orgID, u.email, "", "", true, true)

		rec := env.login(t, u)
		require.Equal(t, SSOCompletePath, location(rec), rec.Body.String())
		provider, subject := stored(t, env, userID)
		assert.Equal(t, providerSAMLDirect, provider)
		assert.Equal(t, directSAMLSubject(env.orgID, u.nameID), subject)
		assert.Empty(t, audits(userID))
	})
}

// ─── Security-Review MED: mehrdeutige E-Mail ─────────────────────────────────

func TestSAMLFlow_ambiguousEmailIsRefused(t *testing.T) {
	env := newSAMLEnv(t, true)
	victim := newSAMLUser("saml-amb-victim")
	userID := seedSSOAccount(t, env.pool, env.orgID, victim.email, "", "", true, true)
	u := newSAMLUser("saml-amb")
	dropUserByEmail(t, env.pool, u.email)
	u.attrs = []saml.Attribute{
		{Name: "Email", Values: []saml.AttributeValue{{Value: u.email}}},
		{Name: "mail", Values: []saml.AttributeValue{{Value: victim.email}}},
	}
	rec := env.login(t, u)
	requireRefused(t, rec, SAMLErrAssertionInvalid)
	assert.Equal(t, 0, usersWithEmail(t, env.pool, u.email))
	assert.Equal(t, 0, sessionCount(t, env.pool, userID), "keine Sitzung für das zweite Konto")

	// FriendlyName „mail“ an einem fremden Attribut wird nicht zur E-Mail.
	f := newSAMLUser("saml-friendly")
	f.attrs = []saml.Attribute{{Name: "urn:x:alias", FriendlyName: "mail", Values: []saml.AttributeValue{{Value: victim.email}}}}
	requireRefused(t, env.login(t, f), SAMLErrMissingEmail)
	assert.Equal(t, 0, sessionCount(t, env.pool, userID))
}

// ─── Security-Review Runde 2: gleiche Regel für alle Anbieter ────────────────

// Die Bindungsregel aus provisionOIDCUser (identityConflict) für den
// Altbestand mit Provider "saml" (Direkt-SAML vor 2026-11-09 und der seit
// 2026-12-23 entfernte Casdoor-SAML-Proxy), über die Service-Schicht gegen die
// echte Datenbank. Die Datenzeilen bleiben, deshalb bleibt der Test.
func TestProvisionOIDCUser_identityBindingAllProviders(t *testing.T) {
	var mu sync.Mutex
	var entries []SSOAuditEntry
	old := ssoAuditFn
	SetSSOAuditWriter(func(_ context.Context, e SSOAuditEntry) {
		mu.Lock()
		defer mu.Unlock()
		entries = append(entries, e)
	})
	t.Cleanup(func() { SetSSOAuditWriter(old) })
	audits := func(userID string) []SSOAuditEntry {
		mu.Lock()
		defer mu.Unlock()
		var out []SSOAuditEntry
		for _, e := range entries {
			if e.UserID == userID {
				out = append(out, e)
			}
		}
		return out
	}
	env := newSAMLEnv(t, true)
	svc := NewService(env.pool, env.rdb, env.key)
	ctx := context.Background()
	stored := func(t *testing.T, userID string) (string, string) {
		t.Helper()
		var provider, subject string
		require.NoError(t, env.pool.QueryRow(ctx,
			`SELECT COALESCE(oidc_provider, ''), COALESCE(oidc_subject, '') FROM users WHERE id = $1::uuid`, userID,
		).Scan(&provider, &subject))
		return provider, subject
	}
	proxyLogin := func(sub, email string) (string, error) {
		id, _, _, err := svc.provisionOIDCUser(ctx, sub, "", "saml", email, "X", "", "", true, true)
		return id, err
	}

	t.Run("Proxy hängt kein Direkt-SAML-Konto um", func(t *testing.T) {
		u := newSAMLUser("proxy-vs-direct")
		subj := directSAMLSubject(env.orgID, u.nameID)
		userID := seedSSOAccount(t, env.pool, env.orgID, u.email, subj, providerSAMLDirect, true, true)
		_, err := proxyLogin("casdoor-"+flowTag(), u.email)
		require.ErrorIs(t, err, ErrSSOIdentityConflict)
		p, s := stored(t, userID)
		assert.Equal(t, providerSAMLDirect, p)
		assert.Equal(t, subj, s)
		assert.Zero(t, sessionCount(t, env.pool, userID))
		assert.Empty(t, audits(userID))
	})

	t.Run("Proxy: gleicher Anbieter, anderes Subject", func(t *testing.T) {
		u := newSAMLUser("proxy-same")
		userID := seedSSOAccount(t, env.pool, env.orgID, u.email, "casdoor-a-"+flowTag(), "saml", true, true)
		_, err := proxyLogin("casdoor-b-"+flowTag(), u.email)
		require.ErrorIs(t, err, ErrSSOIdentityConflict)
		_, s := stored(t, userID)
		assert.True(t, strings.HasPrefix(s, "casdoor-a-"), "Subject unverändert")
	})

	t.Run("Proxy: anderer Issuer wird verknüpft, Audit mit Instanz-Organisation", func(t *testing.T) {
		u := newSAMLUser("proxy-switch")
		userID := seedSSOAccount(t, env.pool, env.orgID, u.email, "kc-"+flowTag(), "keycloak", true, true)
		newSub := "casdoor-new-" + flowTag()
		got, err := proxyLogin(newSub, u.email)
		require.NoError(t, err)
		assert.Equal(t, userID, got)
		p, s := stored(t, userID)
		assert.Equal(t, "saml", p)
		assert.Equal(t, newSub, s)
		a := audits(userID)
		require.Len(t, a, 1)
		assert.Equal(t, "sso_identity_relinked", a[0].Action)
		assert.Equal(t, env.orgID, a[0].OrgID, "leere targetOrgID → Instanz-Organisation")
		assert.Equal(t, "keycloak", a[0].OldIssuer)
		assert.Equal(t, "saml", a[0].NewIssuer)
	})

	t.Run("Subject-Suche nur beim selben Anbieter (I-1)", func(t *testing.T) {
		shared := "shared-sub-" + flowTag()
		owner := newSAMLUser("kc-owner")
		ownerID := seedSSOAccount(t, env.pool, env.orgID, owner.email, shared, "keycloak", true, true)
		other := newSAMLUser("proxy-stranger")
		dropUserByEmail(t, env.pool, other.email)
		got, err := proxyLogin(shared, other.email)
		require.NoError(t, err)
		assert.NotEqual(t, ownerID, got, "gleiches Subject eines anderen Anbieters traf ein fremdes Konto")
		assert.Zero(t, sessionCount(t, env.pool, ownerID))
	})

	t.Run("Direkt-SAML trifft Altbestand saml mit anderer NameID: abgelehnt", func(t *testing.T) {
		u := newSAMLUser("legacy-other")
		userID := seedSSOAccount(t, env.pool, env.orgID, u.email, "raw-other-"+flowTag(), "saml", true, true)
		rec := env.login(t, u)
		requireRefused(t, rec, SAMLErrProvisionFailed)
		p, s := stored(t, userID)
		assert.Equal(t, "saml", p)
		assert.True(t, strings.HasPrefix(s, "raw-other-"))
		assert.Zero(t, sessionCount(t, env.pool, userID))
	})

	t.Run("Direkt-SAML trifft Altbestand mit derselben NameID: Konto bleibt", func(t *testing.T) {
		u := newSAMLUser("legacy-same")
		userID := seedSSOAccount(t, env.pool, env.orgID, u.email, u.nameID, "saml", true, true)
		rec := env.login(t, u)
		require.Equal(t, SSOCompletePath, location(rec), rec.Body.String())
		claims, err := ParseAccessToken(env.key, cookieNamed(rec, "access_token").Value)
		require.NoError(t, err)
		assert.Equal(t, userID, claims.UserID)
		p, s := stored(t, userID)
		assert.Equal(t, providerSAMLDirect, p)
		assert.Equal(t, directSAMLSubject(env.orgID, u.nameID), s)
	})
}

func TestIdentityConflict(t *testing.T) {
	for _, tc := range []struct {
		name                                        string
		provider, subject, legacy, oldProv, oldSubj string
		want                                        bool
	}{
		{"keine Identität", "saml", "s", "", "", "", false},
		{"gleicher Anbieter, gleiches Subject", "saml", "s", "", "saml", "s", false},
		{"gleicher Anbieter, anderes Subject", "saml", "s", "", "saml", "t", true},
		{"anderer Issuer", "saml", "s", "", "keycloak", "t", false},
		{"Proxy trifft Direkt-SAML", "saml", "s", "", providerSAMLDirect, "org:x", true},
		{"OIDC-Anbieter trifft Direkt-SAML", "casdoor:https://idp", "s", "", providerSAMLDirect, "org:x", true},
		{"Direkt-SAML, Altbestand gleiche NameID", providerSAMLDirect, "org:n", "n", "saml", "n", false},
		{"Direkt-SAML, Altbestand andere NameID", providerSAMLDirect, "org:n", "n", "saml", "m", true},
		{"Direkt-SAML, anderer Issuer", providerSAMLDirect, "org:n", "n", "casdoor:https://idp", "c", false},
		{"Direkt-SAML, nur Provider gespeichert", providerSAMLDirect, "org:n", "n", providerSAMLDirect, "", false},
	} {
		assert.Equal(t, tc.want, identityConflict(tc.provider, tc.subject, tc.legacy, tc.oldProv, tc.oldSubj), tc.name)
	}
}

// OIDC (Casdoor per Umgebung) hängt ein Direkt-SAML-Konto ebenfalls nicht um.
func TestProvisionCasdoorOIDCUser_doesNotRehangDirectSAML(t *testing.T) {
	env := newSAMLEnv(t, true)
	u := newSAMLUser("oidc-vs-direct")
	subj := directSAMLSubject(env.orgID, u.nameID)
	userID := seedSSOAccount(t, env.pool, env.orgID, u.email, subj, providerSAMLDirect, true, true)
	svc := NewService(env.pool, env.rdb, env.key)
	_, _, err := svc.provisionCasdoorOIDCUser(context.Background(), env.orgID, "casdoor:https://idp.example",
		casdoorUserProfile{Sub: "oidc-" + flowTag(), Email: u.email, EmailVerified: true}, true)
	require.ErrorIs(t, err, ErrSSOIdentityConflict)
	var provider, subject string
	require.NoError(t, env.pool.QueryRow(context.Background(),
		`SELECT oidc_provider, oidc_subject FROM users WHERE id = $1::uuid`, userID).Scan(&provider, &subject))
	assert.Equal(t, providerSAMLDirect, provider)
	assert.Equal(t, subj, subject)
}

// Review PR #366 (blockierend): Der AuthnRequest fragt nie eine transiente
// NameID an. Mit "transient" (crewjam-Standard bei leerem Format) schicken
// Entra ID, Keycloak und AD FS je Login eine neue NameID, und ab dem zweiten
// Login lehnt die Kontobindung ab.
func TestSAMLFlow_authnRequestDoesNotAskForTransientNameID(t *testing.T) {
	env := newSAMLEnv(t, true)
	rec := env.do(http.MethodGet, "/api/v1/auth/saml/initiate")
	require.Equal(t, http.StatusFound, rec.Code)
	ar, err := saml.NewIdpAuthnRequest(env.idp.idp, httptest.NewRequest(http.MethodGet, location(rec), nil))
	require.NoError(t, err)
	var authn saml.AuthnRequest
	require.NoError(t, xml.Unmarshal(ar.RequestBuffer, &authn))
	require.NotNil(t, authn.NameIDPolicy)
	if authn.NameIDPolicy.Format != nil {
		assert.NotEqual(t, string(saml.TransientNameIDFormat), *authn.NameIDPolicy.Format)
		assert.Contains(t, []string{"", string(saml.UnspecifiedNameIDFormat)}, *authn.NameIDPolicy.Format,
			"unspecified: der IdP schickt seine stabile Kennung")
	}
	assert.NotContains(t, string(ar.RequestBuffer), "nameid-format:transient")

	// Zwei Logins desselben Nutzers mit derselben (stabilen) NameID landen im selben Konto.
	u := newSAMLUser("saml-twice")
	dropUserByEmail(t, env.pool, u.email)
	first := env.login(t, u)
	require.Equal(t, SSOCompletePath, location(first), first.Body.String())
	second := env.login(t, u)
	require.Equal(t, SSOCompletePath, location(second), second.Body.String())
	assert.Equal(t, 1, usersWithEmail(t, env.pool, u.email))
}

// Review PR #366 (MED): /health und /auth/sso/methods sind öffentliche GETs.
// Die SAML-Prüfung dahinter entschlüsselt und parst nur, wenn sich die
// Konfiguration geändert hat (oder nach samlProbeTTL), und schreibt nie —
// auch nicht den Neuverschlüsselungs-Pfad für Klartext-Altschlüssel.
func TestDirectSAMLUsable_cachedAndReadOnly(t *testing.T) {
	env := newSAMLEnv(t, true)
	ctx := context.Background()

	before := samlProbeLoads.Load()
	for i := 0; i < 5; i++ {
		require.True(t, ResolveSSOMethods(ctx, env.cfg, proSSO, env.pool, nil).SAML)
	}
	assert.Equal(t, int64(1), samlProbeLoads.Load()-before, "fünf Aufrufe, eine volle Prüfung")

	// Änderung der Zeile (wie ein Admin-Speichern) macht den Cache ungültig.
	_, err := env.pool.Exec(ctx, `UPDATE org_saml_configs SET enabled = FALSE, updated_at = NOW() WHERE org_id = $1::uuid`, env.orgID)
	require.NoError(t, err)
	assert.False(t, ResolveSSOMethods(ctx, env.cfg, proSSO, env.pool, nil).SAML, "abgeschaltet wirkt sofort")
	_, err = env.pool.Exec(ctx, `UPDATE org_saml_configs SET enabled = TRUE, updated_at = NOW() WHERE org_id = $1::uuid`, env.orgID)
	require.NoError(t, err)
	assert.True(t, ResolveSSOMethods(ctx, env.cfg, proSSO, env.pool, nil).SAML)
	assert.Equal(t, int64(2), samlProbeLoads.Load()-before)

	// Klartext-Altschlüssel: die Prüfung liest ihn, schreibt ihn aber nicht zurück.
	certPEM, keyPEM2, err := GenerateSAMLCert(env.orgID)
	require.NoError(t, err)
	_, err = env.pool.Exec(ctx, `UPDATE org_saml_configs SET cert_pem = $2, key_pem = $3, updated_at = NOW() WHERE org_id = $1::uuid`,
		env.orgID, certPEM, []byte(keyPEM2))
	require.NoError(t, err)
	var stampBefore time.Time
	require.NoError(t, env.pool.QueryRow(ctx, `SELECT updated_at FROM org_saml_configs WHERE org_id = $1::uuid`, env.orgID).Scan(&stampBefore))
	assert.True(t, ResolveSSOMethods(ctx, env.cfg, proSSO, env.pool, nil).SAML)
	var stored []byte
	var stampAfter time.Time
	require.NoError(t, env.pool.QueryRow(ctx, `SELECT key_pem, updated_at FROM org_saml_configs WHERE org_id = $1::uuid`, env.orgID).Scan(&stored, &stampAfter))
	assert.Equal(t, keyPEM2, string(stored), "die öffentliche Prüfung hat den Schlüssel neu geschrieben")
	assert.Equal(t, stampBefore, stampAfter)
}

// Review PR #366 (MED, Bestandslücke): Das Upgrade alter Direkt-SAML-Konten
// (Provider "saml", rohe NameID) ist an die E-Mail der Assertion gebunden. Ein
// Casdoor-Proxy-Konto trägt ebenfalls Provider "saml"; ist sein Subject eine
// E-Mail, durfte eine NameID mit diesem Wert es bisher übernehmen.
func TestSAMLFlow_legacyUpgradeNeedsMatchingEmail(t *testing.T) {
	env := newSAMLEnv(t, true)
	victim := newSAMLUser("legacy-victim")
	victimID := seedSSOAccount(t, env.pool, env.orgID, victim.email, victim.email, "saml", true, true)
	attacker := newSAMLUser("legacy-attacker")
	dropUserByEmail(t, env.pool, attacker.email)
	attacker.nameID = victim.email // NameID = Subject des Proxy-Kontos

	rec := env.login(t, attacker)
	if location(rec) == SSOCompletePath {
		claims, err := ParseAccessToken(env.key, cookieNamed(rec, "access_token").Value)
		require.NoError(t, err)
		require.NotEqual(t, victimID, claims.UserID, "NameID hat das fremde Proxy-Konto übernommen")
	}
	var provider, subject string
	require.NoError(t, env.pool.QueryRow(context.Background(),
		`SELECT oidc_provider, oidc_subject FROM users WHERE id = $1::uuid`, victimID).Scan(&provider, &subject))
	assert.Equal(t, "saml", provider, "Proxy-Konto wurde umgehängt")
	assert.Equal(t, victim.email, subject)
	assert.Zero(t, sessionCount(t, env.pool, victimID))
}

// Review PR #366 (MED): Ein abgebrochener Request oder ein Lesefehler darf die
// SAML-Prüfung nicht für die Cache-Dauer auf „aus“ stellen.
func TestDirectSAMLUsable_cancelOrReadErrorDoesNotPoisonCache(t *testing.T) {
	env := newSAMLEnv(t, true)

	// Abgebrochener Request-Kontext (Client hat getrennt): die Prüfung läuft
	// vom Request gelöst und liefert das echte Ergebnis.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	assert.True(t, ResolveSSOMethods(cancelled, env.cfg, proSSO, env.pool, nil).SAML, "Abbruch des Clients schaltet SAML nicht ab")
	assert.True(t, ResolveSSOMethods(context.Background(), env.cfg, proSSO, env.pool, nil).SAML)

	// Lesefehler: geschlossener Pool. loadOrgSAMLConfig meldet einen Fehler
	// (nicht „nicht konfiguriert“), probeDirectSAML einen nicht cachebaren.
	pool, err := pgxpool.New(context.Background(), os.Getenv("VAKT_DB_URL"))
	require.NoError(t, err)
	pool.Close()
	conf, err := loadOrgSAMLConfig(context.Background(), pool, env.orgID, masterKeyFromHex(samlFlowMasterKey), false)
	assert.Nil(t, conf)
	assert.ErrorIs(t, err, errSAMLConfigRead)
	ok, err := probeDirectSAML(context.Background(), pool, env.cfg, env.orgID)
	assert.False(t, ok)
	assert.ErrorIs(t, err, errSAMLConfigRead, "Lesefehler ist kein endgültiges Nein")

	// Kein Eintrag: weiterhin (nil, nil) = nicht konfiguriert.
	conf, err = loadOrgSAMLConfig(context.Background(), env.pool, "00000000-0000-0000-0000-000000000000", masterKeyFromHex(samlFlowMasterKey), false)
	assert.Nil(t, conf)
	assert.NoError(t, err)
}
