// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Expiry in a running instance. Before, Expired was computed once in parse()
// and stored; Instance.Get() then served that frozen value, so a Pro instance
// kept writing (and SSO kept working) past ExpiresAt until the next restart or
// re-read. These tests never re-read the key after the clock moves.

// fakeClock replaces the package clock for one test. Tests in this package do
// not run in parallel, so swapping the variable is race-free.
type fakeClock struct{ t atomic.Int64 }

func (c *fakeClock) now() time.Time      { return time.Unix(0, c.t.Load()) }
func (c *fakeClock) set(t time.Time)     { c.t.Store(t.UnixNano()) }
func (c *fakeClock) add(d time.Duration) { c.t.Add(int64(d)) }

func useFakeClock(t *testing.T, start time.Time) *fakeClock {
	t.Helper()
	c := &fakeClock{}
	c.set(start)
	old := now
	now = c.now
	t.Cleanup(func() { now = old })
	return c
}

// mountInstance mounts what a running instance serves: the instance licence
// middleware, a gated read and write route, and GET /license.
func mountInstance(inst *Instance, h *Handler) *echo.Echo {
	e := echo.New()
	e.Use(inst.Middleware())
	ok := func(c echo.Context) error { return c.String(http.StatusOK, "ok") }
	e.GET("/gated", ok, Require(FeatureAuditPDF))
	e.POST("/gated", ok, Require(FeatureAuditPDF))
	e.GET("/license", h.Get)
	return e
}

func do(t *testing.T, e *echo.Echo, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func licenseIsPro(t *testing.T, e *echo.Echo) bool {
	t.Helper()
	rec := do(t, e, http.MethodGet, "/license")
	require.Equal(t, http.StatusOK, rec.Code)
	var body licenseResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body.IsPro
}

func TestRunningInstance_KeyExpiresWithoutReload(t *testing.T) {
	priv, restore := setupTestKeys(t)
	defer restore()

	t0 := time.Unix(1_900_000_000, 0)
	clock := useFakeClock(t, t0)
	exp := t0.Add(time.Second).Unix()
	key := makeTestKey(t, priv, payload{
		Tier: "pro", Features: []string{FeatureAuditPDF, FeatureSSO},
		Org: "Acme", IssuedAt: t0.Add(-90 * 24 * time.Hour).Unix(), Exp: &exp,
	})

	lic := Load(key, false)
	inst := NewInstance(lic)
	e := mountInstance(inst, NewHandlerForInstance(inst))

	// Before ExpiresAt: full Pro.
	require.False(t, lic.IsExpired())
	assert.Equal(t, http.StatusOK, do(t, e, http.MethodPost, "/gated").Code, "Pro schreibt vor Ablauf")
	assert.Equal(t, http.StatusOK, do(t, e, http.MethodGet, "/gated").Code)
	assert.True(t, Allows(inst.Get(), http.MethodPost, FeatureSSO), "SSO vor Ablauf")
	assert.True(t, licenseIsPro(t, e))

	// Past ExpiresAt. Same process, same *License, no re-read.
	clock.add(2 * time.Second)

	assert.False(t, lic.Expired, "the stored field stays as parsed — proves nothing re-read the key")
	assert.True(t, inst.Get().IsExpired())

	w := do(t, e, http.MethodPost, "/gated")
	assert.Equal(t, http.StatusPaymentRequired, w.Code, "Schreibroute nach Ablauf: 402")
	assert.True(t, strings.Contains(w.Body.String(), "license_expired"), "402 must carry the renewal body: %s", w.Body.String())
	assert.Equal(t, http.StatusOK, do(t, e, http.MethodGet, "/gated").Code, "Leseroute bleibt offen")
	assert.False(t, Allows(inst.Get(), http.MethodPost, FeatureSSO), "SSO nach Ablauf gesperrt")
	assert.False(t, Allows(inst.Get(), http.MethodPost, FeatureSAMLAuth), "SAML nach Ablauf gesperrt")
	assert.False(t, licenseIsPro(t, e), "/license zeigt nach Ablauf kein Pro mehr")
}

// TestRunningInstance_MatchesStartupExpiredKey pins "exactly the behaviour a key
// that was already expired at startup has": every gate answers the same.
func TestRunningInstance_MatchesStartupExpiredKey(t *testing.T) {
	priv, restore := setupTestKeys(t)
	defer restore()

	t0 := time.Unix(1_900_000_000, 0)
	clock := useFakeClock(t, t0)
	exp := t0.Add(time.Second).Unix()
	p := payload{Tier: "pro", Features: []string{FeatureAuditPDF}, Org: "Acme", IssuedAt: t0.Add(-time.Hour).Unix(), Exp: &exp}
	key := makeTestKey(t, priv, p)

	running := Load(key, false)
	clock.add(2 * time.Second)
	atStartup := Load(key, false)
	require.True(t, atStartup.Expired, "control: parsed after expiry sets the field")

	for _, f := range append(AllFeatures(), "unknown") {
		for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete} {
			assert.Equal(t, Allows(atStartup, m, f), Allows(running, m, f), "%s %s", m, f)
		}
		assert.Equal(t, atStartup.Has(f), running.Has(f), f)
		assert.Equal(t, atStartup.HasReadOnly(f), running.HasReadOnly(f), f)
	}
	assert.Equal(t, atStartup.IsPro(), running.IsPro())
}

// TestCachedLicence_ExpiresWhileCached covers DBMiddleware's Redis path: a
// licence cached before expiry must not come back as unexpired after it.
func TestCachedLicence_ExpiresWhileCached(t *testing.T) {
	t0 := time.Unix(1_900_000_000, 0)
	clock := useFakeClock(t, t0)
	exp := t0.Add(time.Second)
	lic := &License{Tier: "pro", Features: []string{FeatureAuditPDF}, ExpiresAt: &exp}

	b, err := json.Marshal(licenseToCache(lic, false))
	require.NoError(t, err)
	clock.add(2 * time.Second)
	var lc licenseCache
	require.NoError(t, json.Unmarshal(b, &lc))
	back := cacheToLicense(lc)

	assert.True(t, back.IsExpired())
	assert.False(t, Allows(back, http.MethodPost, FeatureAuditPDF))
	assert.True(t, Allows(back, http.MethodGet, FeatureAuditPDF))
}

// TestCommunityAndDemo_NeverExpire: neither carries ExpiresAt; the clock must
// not matter to them.
func TestCommunityAndDemo_NeverExpire(t *testing.T) {
	clock := useFakeClock(t, time.Unix(1_900_000_000, 0))
	community, demo := Load("", false), Load("", true)
	clock.add(100 * 365 * 24 * time.Hour)
	assert.False(t, community.IsExpired())
	assert.False(t, demo.IsExpired())
	assert.True(t, Allows(demo, http.MethodPost, FeatureSSO))
	assert.False(t, Allows(community, http.MethodGet, FeatureAuditPDF))
	var nilLic *License
	assert.False(t, nilLic.IsExpired())
}

// TestAutoRenewAfterRuntimeExpiry: a key that ran out while the process lived is
// still renewed by the auto-refresher, and the new key lifts the write block.
func TestAutoRenewAfterRuntimeExpiry(t *testing.T) {
	priv, restore := setupTestKeys(t)
	defer restore()

	t0 := time.Unix(1_900_000_000, 0)
	clock := useFakeClock(t, t0)
	oldExp := t0.Add(time.Second).Unix()
	oldKey := makeTestKey(t, priv, payload{
		Tier: "pro", Features: []string{FeatureAuditPDF}, Org: "Acme",
		IssuedAt: t0.Add(-90 * 24 * time.Hour).Unix(), Exp: &oldExp, RenewalToken: "tok",
	})
	newExp := t0.Add(90 * 24 * time.Hour).Unix()
	newKey := makeTestKey(t, priv, payload{
		Tier: "pro", Features: []string{FeatureAuditPDF}, Org: "Acme",
		IssuedAt: t0.Unix(), Exp: &newExp, RenewalToken: "tok",
	})
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"key":"` + newKey + `"}`))
	}))
	defer srv.Close()

	inst := NewInstance(Load(oldKey, false))
	h := NewHandlerForInstance(inst)
	e := mountInstance(inst, h)
	r := NewAutoRefresher("", srv.URL, true, h, nil, nil)

	clock.add(2 * time.Second)
	require.Equal(t, http.StatusPaymentRequired, do(t, e, http.MethodPost, "/gated").Code, "precondition: expired at runtime")

	r.check(context.Background())

	assert.Equal(t, int32(1), calls.Load(), "an expired key is still due for renewal")
	assert.Equal(t, http.StatusOK, do(t, e, http.MethodPost, "/gated").Code, "neuer Schlüssel hebt die Sperre auf")
	assert.True(t, licenseIsPro(t, e))
	assert.False(t, h.RenewalFailing())
}
