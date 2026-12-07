//go:build integration

// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/matharnica/vakt/internal/auth"
	"github.com/matharnica/vakt/internal/shared/demo"
)

// Diese Tests fahren den Demo-Modus (VAKT_DEMO=true) auf dem ECHTEN Baum aus
// setupEcho() gegen echtes Postgres und Redis. Sie decken die vier Punkte der
// Demo-Haertung ab, die nur dort beweisbar sind:
//
//  1. die geteilte Alt-Demo-Org mit festen Zugangsdaten ist nach dem Start
//     nicht mehr anmeldbar, und es wird keine neue angelegt;
//  2. jede registrierte Schreib-Route ausserhalb der Allowlist antwortet im
//     Demo-Modus 403 DEMO_RESTRICTED — und ohne Demo-Modus nie;
//  3. das Aufraeumen loescht Org, Konten UND hochgeladene Dateien;
//  4. ueber der Obergrenze gleichzeitiger Demo-Orgs gibt es 503.

const demoTestClientIP = "192.0.2.1" // RemoteAddr, die httptest jedem Request gibt

type demoStack struct {
	pool      *pgxpool.Pool
	rdb       *redis.Client
	uploadDir string
}

func startDemoStack(t *testing.T) *demoStack {
	t.Helper()
	if testing.Short() {
		t.Skip("integration: -short mode")
	}
	dsn, redisURL := startExpiryStack(t)
	uploadDir := t.TempDir()
	t.Setenv("VAKT_UPLOAD_DIR", uploadDir)

	pool, err := pgxpool.New(context.Background(), dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	opt, err := redis.ParseURL(redisURL)
	require.NoError(t, err)
	rdb := redis.NewClient(opt)
	t.Cleanup(func() { _ = rdb.Close() })

	s := &demoStack{pool: pool, rdb: rdb, uploadDir: uploadDir}
	t.Cleanup(s.clearRateLimits)
	return s
}

// clearRateLimits leert die IP-Eimer der httptest-Adresse. Alle Tests dieses
// Pakets teilen sich IP und Redis; ein Sweep darf kein verbrauchtes Budget
// stehen lassen (siehe license_expiry_readonly_test.go).
func (s *demoStack) clearRateLimits() {
	ctx := context.Background()
	iter := s.rdb.Scan(ctx, 0, "rate:*:"+demoTestClientIP, 100).Iterator()
	for iter.Next(ctx) {
		_ = s.rdb.Del(ctx, iter.Val()).Err()
	}
}

// tree baut den echten Baum. demoMode steuert VAKT_DEMO.
func (s *demoStack) tree(t *testing.T, demoMode bool, maxOrgs int) *echo.Echo {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel) // beendet die Aufraeum-Schleife des Demo-Modus
	cfg := testConfig()
	cfg.DemoSeed = demoMode
	cfg.DemoMaxOrgs = maxOrgs
	cfg.UploadDir = s.uploadDir
	e, _ := setupEcho(ctx, cfg)
	return e
}

func writeRoutes(e *echo.Echo) []string {
	var out []string
	for _, r := range e.Routes() {
		if strings.Contains(r.Name, "glob..func") && strings.HasSuffix(r.Path, "/*") {
			continue // Echos eigener 404/405-Fallback
		}
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			out = append(out, r.Method+" "+r.Path)
		}
	}
	sort.Strings(out)
	return out
}

func concretePath(routePath string) string {
	return expiryParamSeg.ReplaceAllString(routePath, nilUUID)
}

// ── Punkt 2: Allowlist gegen jede registrierte Schreib-Route ────────────────

func TestDemoGuardCoversEveryWriteRouteOnTheRealTree(t *testing.T) {
	s := startDemoStack(t)
	e := s.tree(t, true, 0)

	writes := writeRoutes(e)
	require.Greater(t, len(writes), 100, "zu wenige Schreib-Routen — der Test misst den falschen Baum")

	registered := map[string]bool{}
	for _, w := range writes {
		registered[w] = true
	}

	// (a) Keine toten Eintraege: Jede erlaubte Route existiert wirklich. Eine
	//     umbenannte Route faellt sonst still aus der Demo heraus.
	var dead []string
	for key := range demo.AllowedWrites {
		if !registered[key] {
			dead = append(dead, key)
		}
	}
	sort.Strings(dead)
	assert.Empty(t, dead, "AllowedWrites nennt Routen, die der Server nicht registriert")

	// (b) Jede nicht erlaubte Schreib-Route wird im Demo-Modus abgewiesen — auch
	//     eine, die nach diesem Test neu dazukommt.
	var blocked, leaked []string
	for _, w := range writes {
		if _, ok := demo.AllowedWrites[w]; ok {
			continue
		}
		method, path, _ := strings.Cut(w, " ")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(method, concretePath(path), nil))
		if rec.Code == http.StatusForbidden && strings.Contains(rec.Body.String(), "DEMO_RESTRICTED") {
			blocked = append(blocked, w)
		} else {
			leaked = append(leaked, fmt.Sprintf("%s → %d", w, rec.Code))
		}
	}
	t.Logf("Schreib-Routen geprueft: %d · erlaubt: %d · gesperrt: %d · durchgelassen: %d",
		len(writes), len(demo.AllowedWrites), len(blocked), len(leaked))
	assert.Empty(t, leaked, "nicht erlaubte Schreib-Routen erreichen im Demo-Modus ihren Handler")
	assert.Equal(t, len(writes)-len(demo.AllowedWrites)+len(dead), len(blocked))

	// (c) Die gefaehrlichen Routen aus dem Befund sind namentlich zu.
	for _, w := range []string{
		"PUT /api/v1/admin/org/ai-settings", "PUT /api/v1/admin/org/smtp",
		"PUT /api/v1/admin/org/backup-dest", "PUT /api/v1/admin/org/ip-allowlist",
		"POST /api/v1/webhooks", "POST /api/v1/api-keys", "POST /api/v1/admin/scim/tokens",
		"POST /api/v1/license/activate", "POST /api/v1/admin/users/invite",
		"PUT /api/v1/integrations/cloud/aws/config", "POST /api/v1/auditor/invites",
		"POST /api/v1/vaktcomply/ccm/checks",
	} {
		assert.Contains(t, blocked, w)
	}

	// (d) Erlaubte Routen erreichen ihren Handler (Antwort egal, nur nicht der Guard).
	for _, w := range []string{"POST /api/v1/auth/login", "POST /api/v1/vaktcomply/risks"} {
		method, path, _ := strings.Cut(w, " ")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader("{}")))
		assert.NotContains(t, rec.Body.String(), "DEMO_RESTRICTED", w)
	}
}

// Ohne VAKT_DEMO darf sich nichts aendern: keine einzige Schreib-Route
// antwortet mit dem Demo-Code.
func TestDemoGuardIsInertWithoutDemoMode(t *testing.T) {
	s := startDemoStack(t)
	e := s.tree(t, false, 0)

	writes := writeRoutes(e)
	require.Greater(t, len(writes), 100)
	var restricted []string
	for _, w := range writes {
		method, path, _ := strings.Cut(w, " ")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(method, concretePath(path), nil))
		if strings.Contains(rec.Body.String(), "DEMO_RESTRICTED") {
			restricted = append(restricted, w)
		}
		if rec.Code == http.StatusTooManyRequests {
			s.clearRateLimits()
		}
	}
	assert.Empty(t, restricted, "ohne VAKT_DEMO sperrt der Demo-Guard Routen")

	// Die Demo-Endpunkte gibt es ohne Demo-Modus gar nicht.
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/demo/login", nil))
	assert.NotEqual(t, http.StatusOK, rec.Code)
}

// ── Punkt 1: geteilte Alt-Demo-Org mit festen Zugangsdaten ──────────────────

func TestDemoStartLocksLegacySharedOrgAndSeedsNothing(t *testing.T) {
	s := startDemoStack(t)
	ctx := context.Background()

	// Frische Datenbank: der Start im Demo-Modus legt KEINE geteilte Org an.
	require.NoError(t, prepareDemoMode(ctx, s.pool))
	var shared int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM organizations WHERE slug = 'demo'`).Scan(&shared))
	assert.Zero(t, shared, "der Demo-Start darf keine geteilte Org mit festen Zugangsdaten anlegen")

	// Alt-Bestand: die geteilte Org, wie fruehere Releases sie anlegten (Slug UND
	// Name aus dem alten Seed). Passwort zufaellig — es geht um den Mechanismus.
	password := "pw-" + uuid.NewString()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	require.NoError(t, err)

	newUser := func(prefix string) (string, string) {
		email := prefix + "-" + uuid.NewString()[:8] + "@example.test"
		var id string
		require.NoError(t, s.pool.QueryRow(ctx,
			`INSERT INTO users (email, password_hash, role) VALUES ($1, $2, 'admin') RETURNING id::text`,
			email, string(hash)).Scan(&id))
		return id, email
	}
	member := func(orgID, userID string) {
		_, err := s.pool.Exec(ctx, `
			INSERT INTO org_members (org_id, user_id, role_id)
			SELECT $1::uuid, $2::uuid, id FROM roles WHERE name = 'Admin'`, orgID, userID)
		require.NoError(t, err)
	}

	var sharedOrg, otherOrg string
	require.NoError(t, s.pool.QueryRow(ctx,
		`INSERT INTO organizations (name, slug) VALUES ('Musterfirma GmbH', 'demo') RETURNING id::text`).Scan(&sharedOrg))
	require.NoError(t, s.pool.QueryRow(ctx,
		`INSERT INTO organizations (name, slug) VALUES ('Echte Firma', 'echte-firma-'||substr(md5(random()::text),1,6)) RETURNING id::text`).Scan(&otherOrg))
	onlyID, onlyEmail := newUser("legacy")
	bothID, bothEmail := newUser("both")
	member(sharedOrg, onlyID)
	member(sharedOrg, bothID)
	member(otherOrg, bothID)

	e := s.tree(t, true, 0)
	login := func(mail string) int {
		s.clearRateLimits()
		body, _ := json.Marshal(map[string]string{"email": mail, "password": password})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec.Code
	}

	// Vorher: der feste Login funktioniert fuer beide Konten — genau der Befund.
	require.Equal(t, http.StatusOK, login(onlyEmail), "Vorbedingung: Alt-Login muss vor dem Sperren gehen")
	require.Equal(t, http.StatusOK, login(bothEmail), "Vorbedingung: Alt-Login muss vor dem Sperren gehen")

	require.NoError(t, prepareDemoMode(ctx, s.pool))

	// Nachher: mit dem bekannten Passwort kommt KEIN Konto der Alt-Org mehr hinein —
	// auch nicht eines, das zusaetzlich in einer echten Org Mitglied ist.
	assert.Equal(t, http.StatusUnauthorized, login(onlyEmail), "der feste Demo-Login muss gesperrt sein")
	assert.Equal(t, http.StatusUnauthorized, login(bothEmail),
		"auch ein Konto mit weiterer Mitgliedschaft darf das oeffentlich bekannte Passwort nicht behalten")

	activeOf := func(id string) bool {
		var active bool
		require.NoError(t, s.pool.QueryRow(ctx, `SELECT is_active FROM users WHERE id = $1::uuid`, id).Scan(&active))
		return active
	}
	assert.False(t, activeOf(onlyID), "Konto nur in der Alt-Org wird deaktiviert")
	assert.True(t, activeOf(bothID), "Konto mit echter Mitgliedschaft bleibt aktiv (neues Passwort ueber Reset)")

	// Einmalig: die Org ist umbenannt, ein zweiter Start findet nichts mehr und
	// laesst ein inzwischen neu gesetztes Passwort in Ruhe.
	n, err := demo.LockLegacySharedOrg(ctx, s.pool)
	require.NoError(t, err)
	assert.Zero(t, n)

	// Eine echte Org, die nur zufaellig den Slug "demo" traegt, bleibt unberuehrt.
	_, err = s.pool.Exec(ctx, `UPDATE organizations SET slug = 'demo-alt-'||substr(md5(random()::text),1,6) WHERE id = $1::uuid`, sharedOrg)
	require.NoError(t, err)
	var realDemo string
	require.NoError(t, s.pool.QueryRow(ctx,
		`INSERT INTO organizations (name, slug) VALUES ('Demo AG', 'demo') RETURNING id::text`).Scan(&realDemo))
	realID, realEmail := newUser("real")
	member(realDemo, realID)
	require.NoError(t, prepareDemoMode(ctx, s.pool))
	assert.Equal(t, http.StatusOK, login(realEmail), "eine echte Org namens demo darf nicht gesperrt werden")
	assert.True(t, activeOf(realID))
}

// ── Punkt 3 + 4: Aufraeumen und Obergrenze, ueber den echten Demo-Weg ───────

// demoLogin meldet einen Besucher ueber POST /demo/login an und gibt Cookies,
// CSRF-Token und Antwort-Code zurueck.
func demoLogin(t *testing.T, s *demoStack, e *echo.Echo) (int, []*http.Cookie, string, string) {
	t.Helper()
	s.clearRateLimits()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/demo/login", strings.NewReader(`{"role":"admin"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	var body struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, rec.Result().Cookies(), body.CSRFToken, rec.Body.String()
}

func TestDemoCleanupRemovesOrgUsersAndUploads(t *testing.T) {
	s := startDemoStack(t)
	ctx := context.Background()
	e := s.tree(t, true, 0)

	// Ein Besucher meldet sich an und laedt eine Datei hoch — ueber die echten
	// Routen, damit der Test den echten Speicherort trifft, nicht einen geratenen.
	code, cookies, csrf, body := demoLogin(t, s, e)
	require.Equal(t, http.StatusOK, code, body)

	var orgID, controlID string
	require.NoError(t, s.pool.QueryRow(ctx, `
		SELECT o.id::text, c.id::text FROM organizations o
		JOIN ck_controls c ON c.org_id = o.id
		WHERE o.slug ~ '^demo-[0-9a-f]{8}$' LIMIT 1`).Scan(&orgID, &controlID))

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "nachweis.txt")
	require.NoError(t, err)
	_, _ = fw.Write([]byte("Demo-Nachweis, wird nach 4 Stunden geloescht.\n"))
	require.NoError(t, mw.Close())
	req := httptest.NewRequest(http.MethodPost, "/api/v1/vaktcomply/controls/"+controlID+"/evidence-files", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	for _, c := range cookies {
		req.AddCookie(c)
	}
	req.Header.Set(auth.CSRFHeaderName, csrf)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusCreated, rec.Code, "Upload im Demo-Modus: %s", rec.Body.String())

	orgUploads := filepath.Join(s.uploadDir, "evidence", orgID)
	entries, err := os.ReadDir(orgUploads)
	require.NoError(t, err, "der Upload muss unter evidence/<org> liegen — sonst prueft das Aufraeumen den falschen Ort")
	require.NotEmpty(t, entries)

	var memberCount int
	require.NoError(t, s.pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM org_members WHERE org_id = $1::uuid`, orgID).Scan(&memberCount))
	require.Equal(t, 2, memberCount, "Demo-Org hat Admin und Analyst")
	var memberIDs []string
	require.NoError(t, s.pool.QueryRow(ctx,
		`SELECT array_agg(user_id::text) FROM org_members WHERE org_id = $1::uuid`, orgID).Scan(&memberIDs))

	// Eine junge Demo-Org und eine echte Org mit "demo-"-Namen bleiben stehen.
	code, _, _, body = demoLogin(t, s, e)
	require.Equal(t, http.StatusOK, code, body)
	var youngOrg string
	require.NoError(t, s.pool.QueryRow(ctx, `
		SELECT id::text FROM organizations WHERE slug ~ '^demo-[0-9a-f]{8}$' AND id <> $1::uuid`, orgID).Scan(&youngOrg))
	var realOrg string
	require.NoError(t, s.pool.QueryRow(ctx, `
		INSERT INTO organizations (name, slug, created_at) VALUES ('Demo GmbH', 'demo-gmbh', NOW() - INTERVAL '30 days')
		RETURNING id::text`).Scan(&realOrg))
	realUploads := filepath.Join(s.uploadDir, "evidence", realOrg)
	require.NoError(t, os.MkdirAll(realUploads, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(realUploads, "x.txt"), []byte("echt"), 0o600))

	// Verwaister Upload-Ordner (Org existiert nicht mehr) und ein fremder Ordner.
	orphan := filepath.Join(s.uploadDir, "evidence", uuid.NewString())
	require.NoError(t, os.MkdirAll(orphan, 0o755))
	foreign := filepath.Join(s.uploadDir, "evidence", "nicht-loeschen")
	require.NoError(t, os.MkdirAll(foreign, 0o755))

	// Die erste Org altert ueber die Lebensdauer hinaus.
	_, err = s.pool.Exec(ctx, `UPDATE organizations SET created_at = NOW() - INTERVAL '5 hours' WHERE id = $1::uuid`, orgID)
	require.NoError(t, err)

	res, err := demo.CleanupExpired(ctx, s.pool, s.uploadDir, demo.DefaultSessionLifetime)
	require.NoError(t, err)
	assert.Equal(t, 1, res.Orgs)
	assert.EqualValues(t, 2, res.Users)

	var n int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM organizations WHERE id = $1::uuid`, orgID).Scan(&n))
	assert.Zero(t, n, "abgelaufene Demo-Org muss weg sein")
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE id = ANY($1::uuid[])`, memberIDs).Scan(&n))
	assert.Zero(t, n, "die Konten der abgelaufenen Demo-Org muessen geloescht sein")
	_, statErr := os.Stat(orgUploads)
	assert.True(t, os.IsNotExist(statErr), "hochgeladene Dateien der abgelaufenen Demo-Org muessen geloescht sein")
	_, statErr = os.Stat(orphan)
	assert.True(t, os.IsNotExist(statErr), "verwaister Upload-Ordner muss weg sein")

	require.NoError(t, s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM organizations WHERE id IN ($1::uuid, $2::uuid)`,
		youngOrg, realOrg).Scan(&n))
	assert.Equal(t, 2, n, "junge Demo-Org und echte Org duerfen nicht geloescht werden")
	assert.DirExists(t, realUploads)
	assert.DirExists(t, foreign)
}

func TestDemoLoginRefusesAboveOrgCap(t *testing.T) {
	s := startDemoStack(t)
	e := s.tree(t, true, 2)

	for i := 0; i < 2; i++ {
		code, _, _, body := demoLogin(t, s, e)
		require.Equal(t, http.StatusOK, code, body)
	}
	code, _, _, body := demoLogin(t, s, e)
	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.Contains(t, body, "DEMO_CAPACITY_REACHED")
	assert.Contains(t, body, "ausgelastet")

	var n int
	require.NoError(t, s.pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM organizations WHERE slug ~ '^demo-[0-9a-f]{8}$'`).Scan(&n))
	assert.Equal(t, 2, n, "ueber der Obergrenze darf keine weitere Demo-Org entstehen")

	// Nach dem Aufraeumen ist wieder Platz.
	_, err := s.pool.Exec(context.Background(),
		`UPDATE organizations SET created_at = NOW() - INTERVAL '5 hours' WHERE slug ~ '^demo-[0-9a-f]{8}$'`)
	require.NoError(t, err)
	_, err = demo.CleanupExpired(context.Background(), s.pool, s.uploadDir, demo.DefaultSessionLifetime)
	require.NoError(t, err)
	code, _, _, body = demoLogin(t, s, e)
	assert.Equal(t, http.StatusOK, code, body)
}

// Die Obergrenze ist hart: Parallele Anfragen duerfen sie nicht ueberschreiten
// (Advisory-Lock in der Seed-Transaktion serialisiert Zaehlen und Anlegen).
func TestDemoLoginCapHoldsUnderParallelRequests(t *testing.T) {
	s := startDemoStack(t)
	e := s.tree(t, true, 3)
	s.clearRateLimits()

	const parallel = 8 // unter dem IP-Limit von 10 je 5 Minuten
	codes := make(chan int, parallel)
	var wg sync.WaitGroup
	for i := 0; i < parallel; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/demo/login", strings.NewReader(`{"role":"admin"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			codes <- rec.Code
		}()
	}
	wg.Wait()
	close(codes)
	got := map[int]int{}
	for c := range codes {
		got[c]++
	}
	assert.Equal(t, 3, got[http.StatusOK], "genau so viele Starts wie die Obergrenze: %v", got)
	assert.Equal(t, parallel-3, got[http.StatusServiceUnavailable], "der Rest bekommt 503: %v", got)

	var n int
	require.NoError(t, s.pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM organizations WHERE slug ~ '^demo-[0-9a-f]{8}$'`).Scan(&n))
	assert.Equal(t, 3, n)
}
