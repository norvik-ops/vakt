import fs from 'node:fs'
import { expect, request, test, type APIRequestContext, type Page, type Response } from '@playwright/test'
import {
  CASDOOR_USERS, SSO, SSO_ERROR_TEXT, casdoorSignIn, clickSSOButton, compose, createInvitation, dbCount,
  expectDashboard, invitationAcceptedAt, me, newSSOPage, pageWrite, secrets, waitForHealthy,
} from './lib/sso'

/**
 * SSO-Weg OIDC per Umgebungsvariable gegen einen echten Casdoor (Story
 * sso-lauffaehig, Schritt 3c / A3). Belegt im Browser: A-1, die E2E-Anteile von
 * G-1, G-4, G-5, G-6a (Einladung per SSO, F6), G-8, G-9, G-10, G-11, G-15 (ein Fall), A-2, A-5
 * und A-8.
 *
 * Eigene Einrichtung (X-1): beforeAll legt über /setup den ersten Admin an und
 * aktiviert den Pro-Testschlüssel, den ssowege.sh mit internal/license/generator
 * geprägt hat. Casdoor hat ssowege.sh über sso-idp-setup.py eingerichtet.
 *
 * Die Tests bauen aufeinander auf (seriell): JIT ist zuerst aus (Standard, F2), der
 * letzte Test schaltet es per Umgebungsvariable an und startet die API neu.
 */
test.describe.configure({ mode: 'serial' })

const S = secrets()
const RISK = { title: 'SSO-Wege Testrisiko', likelihood: 2, impact: 2, treatment: 'mitigate' }

/** Was der Happy Path für die Replay-Prüfung (A-5) hinterlässt. */
let replay: { callbackURL: string; stateCookie: string } | undefined

let api: APIRequestContext
/** CSRF-Token der Admin-Sitzung von `api` (Passwort-Login in beforeAll). */
let adminCsrf = ''
test.beforeAll(async () => {
  api = await request.newContext({ baseURL: SSO.baseURL })
  const status = await api.get('/api/v1/setup/status')
  expect(status.ok()).toBe(true)
  const setup = await api.post('/api/v1/setup', {
    data: { org_name: 'SSO-Wege GmbH', admin_email: S.SSO_ADMIN_EMAIL, admin_password: S.SSO_ADMIN_PW },
  })
  expect(setup.status(), 'POST /setup legt den ersten Admin an').toBe(201)

  // Pro aktivieren wie ein Admin: Passwort-Login, dann /license/activate mit CSRF.
  const login = await api.post('/api/v1/auth/login', { data: { email: S.SSO_ADMIN_EMAIL, password: S.SSO_ADMIN_PW } })
  expect(login.status(), 'Admin-Login mit Passwort').toBe(200)
  const csrf = ((await login.json()) as { csrf_token?: string }).csrf_token ?? ''
  adminCsrf = csrf
  const key = fs.readFileSync(`${SSO.dir}/license-pro.key`, 'utf8').trim()
  const act = await api.post('/api/v1/license/activate', { data: { key }, headers: { 'X-CSRF-Token': csrf } })
  expect(act.status(), 'Pro-Testschlüssel aktivieren').toBe(200)
  const lic = (await act.json()) as { is_pro: boolean; features: string[] }
  expect(lic.is_pro).toBe(true)
  expect(lic.features).toContain('sso')
})
test.afterAll(async () => { await api.dispose() })

const usersCount = () => dbCount('SELECT count(*) FROM users')
// Sitzungen stehen in refresh_sessions (auth/service.go); die Tabelle sessions aus 001 nutzt
// der Login nicht mehr.
const sessionsOf = (email: string) =>
  dbCount(`SELECT count(*) FROM refresh_sessions s JOIN users u ON u.id = s.user_id WHERE lower(u.email) = lower('${email}')`)

/** Fehlerseite: Login-Seite zeigt den übersetzten Text und entfernt ?error= (G-15). */
async function expectLoginError(page: Page, text: string): Promise<void> {
  await expect(page.getByText(text)).toBeVisible()
  await expect(page).toHaveURL(/\/login$/)
  await expect(page.getByRole('heading', { name: 'Dashboard' })).toHaveCount(0)
}

test('G-1 sso/methods meldet OIDC an, SAML aus, ohne Secrets — G-3 /health folgt', async () => {
  const r = await api.get('/api/v1/auth/sso/methods')
  expect(r.status()).toBe(200)
  expect(await r.json()).toStrictEqual({ oidc: true, saml: false })
  const h = (await (await api.get('/health')).json()) as { sso_enabled: boolean }
  expect(h.sso_enabled).toBe(true)
})

test('G-5 Abschlussseite ohne Sitzung landet auf /login mit sso_failed', async ({ browser }) => {
  const ctx = await browser.newContext()
  const page = await newSSOPage(ctx)
  await page.goto('/auth/sso-complete')
  await expectLoginError(page, SSO_ERROR_TEXT.sso_failed)
  await ctx.close()
})

test('G-9 JIT aus: unbekannter Casdoor-Nutzer wird abgelehnt, users bleibt unverändert', async ({ browser }) => {
  const users = usersCount()
  const ctx = await browser.newContext()
  const page = await newSSOPage(ctx)
  await clickSSOButton(page)
  await casdoorSignIn(page, CASDOOR_USERS.neu.name, S.SSO_USER_NEU_PW)
  await page.waitForURL((u) => u.toString().startsWith(`${SSO.baseURL}/login`))
  await expectLoginError(page, SSO_ERROR_TEXT.sso_user_not_provisioned)
  expect(usersCount(), 'G-9: keine Zeile in users').toBe(users)
  expect(sessionsOf(CASDOOR_USERS.neu.email), 'G-22: keine Sitzung').toBe(0)
  expect((await ctx.cookies()).some((c) => c.name === 'access_token'), 'kein access_token-Cookie').toBe(false)
  await ctx.close()
})

test('A-1 Klick auf „Mit SSO anmelden" → Casdoor → Dashboard; G-4 Cookies, G-5 Schreibaufruf, A-2 Weiterleitung', async ({ browser }) => {
  const ctx = await browser.newContext()
  const page = await newSSOPage(ctx)
  const users = usersCount()
  const sessionsBefore = sessionsOf(S.SSO_ADMIN_EMAIL)

  // Jede Seite, die der Browser als Dokument lädt, und jede URL der Hauptseite.
  const documents: { url: string; status: number; type: string }[] = []
  const navigated: string[] = []
  page.on('response', (r: Response) => {
    if (r.request().resourceType() === 'document') {
      documents.push({ url: r.url(), status: r.status(), type: r.headers()['content-type'] ?? '' })
    }
  })
  page.on('framenavigated', (f) => { if (f === page.mainFrame()) navigated.push(f.url()) })

  // ── A-2: Einstieg antwortet 302 auf die Casdoor-Autorisierungs-URL ──
  const initiate = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/v1/auth/oidc/initiate')
  await clickSSOButton(page)
  const ini = await initiate
  expect(ini.status(), 'A-2: initiate antwortet mit 302').toBe(302)
  const authorize = new URL(ini.headers()['location'] ?? '')
  expect(`${authorize.origin}${authorize.pathname}`).toBe(`${SSO.casdoorURL}/login/oauth/authorize`)
  expect(authorize.searchParams.get('client_id') === S.SSO_CLIENT_ID, 'A-2: client_id ist die aus CASDOOR_CLIENT_ID').toBe(true)
  expect(authorize.searchParams.get('redirect_uri')).toBe(SSO.callbackURL)
  expect(authorize.searchParams.get('response_type')).toBe('code')
  const state = authorize.searchParams.get('state') ?? ''
  expect(state).toMatch(/^[0-9a-f]{32}$/)
  // A-3 nebenbei: oidc_state bindet den State an diesen Browser.
  const stateCookie = (await ctx.cookies()).find((c) => c.name === 'oidc_state')
  expect(stateCookie, 'A-3: Cookie oidc_state gesetzt').toBeDefined()
  expect(stateCookie?.value === state, 'A-3: oidc_state = state der Anfrage').toBe(true)
  expect(stateCookie).toMatchObject({ httpOnly: true, sameSite: 'Lax', path: '/api/v1/auth/oidc' })

  // ── Casdoor-Anmeldung, Rückweg ──
  const callback = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/v1/auth/oidc/callback')
  await casdoorSignIn(page, CASDOOR_USERS.admin.name, S.SSO_USER_ADMIN_PW)
  const cb = await callback

  // G-4: 302 auf /auth/sso-complete, Sitzungs-Cookies wie beim Passwort-Login.
  expect(cb.status(), 'G-4: Rückweg antwortet mit 302').toBe(302)
  expect(cb.headers()['location']).toBe('/auth/sso-complete')
  const setCookies = (await cb.headersArray()).filter((h) => h.name.toLowerCase() === 'set-cookie').map((h) => h.value)
  const accessSet = setCookies.find((v) => v.startsWith('access_token='))
  expect(accessSet, 'G-4: Set-Cookie access_token').toBeDefined()
  expect(accessSet).toMatch(/;\s*HttpOnly/i)
  expect(accessSet).toMatch(/;\s*SameSite=Strict/i)
  expect(accessSet).toMatch(/;\s*Path=\/api\/v1(;|$)/i)
  expect(setCookies.some((v) => v.startsWith('csrf_token=')), 'G-4: Set-Cookie csrf_token').toBe(true)
  replay = { callbackURL: cb.url(), stateCookie: state }

  // A-1 / G-5: Abschlussseite → Dashboard als SSO-Nutzer.
  await expectDashboard(page)
  expect(navigated.some((u) => new URL(u).pathname === '/auth/sso-complete'), 'G-5: über /auth/sso-complete').toBe(true)
  const who = await me(page)
  expect(who.status).toBe(200)
  expect(who.body?.email).toBe(S.SSO_ADMIN_EMAIL)
  // G-11: bestehendes lokales Konto mit bestätigter IdP-E-Mail wird verknüpft — kein neues Konto.
  expect(usersCount(), 'G-11: verknüpft, nicht neu angelegt').toBe(users)
  // G-10: ein Admin bleibt Admin.
  expect(who.body?.roles).toContain('Admin')
  await expect(page.getByRole('link', { name: /Benutzerprofil öffnen/ })).toContainText(who.body?.display_name || S.SSO_ADMIN_EMAIL)

  // Cookies im Browser (G-4): access_token HttpOnly/Strict/Path, csrf_token lesbar.
  const cookies = await ctx.cookies()
  const access = cookies.find((c) => c.name === 'access_token')
  expect(access).toMatchObject({ httpOnly: true, sameSite: 'Strict', path: '/api/v1' })
  expect(cookies.find((c) => c.name === 'csrf_token')?.httpOnly).toBe(false)
  expect(cookies.some((c) => c.name === 'oidc_state'), 'oidc_state nach dem Rückweg gelöscht').toBe(false)

  // G-4 / A-1: kein Token in einer URL, keine Seite zeigt JSON.
  const token = access?.value ?? ''
  expect(token.length).toBeGreaterThan(20)
  for (const u of [...navigated, ...documents.map((d) => d.url)]) {
    expect(u.includes(token) || /access_token|refresh_token/i.test(u), `Token in URL ${new URL(u).pathname}`).toBe(false)
  }
  for (const d of documents) {
    expect(d.type.includes('json'), `A-1: Seite ${new URL(d.url).pathname} (HTTP ${d.status}) ist JSON`).toBe(false)
  }
  expect((await page.content()).includes(token), 'kein Token im Seiteninhalt').toBe(false)

  // G-5: schreibender Aufruf mit CSRF-Token gelingt; ohne Token nicht (Gegenprobe).
  expect(await pageWrite(page, '/api/v1/vaktcomply/risks', RISK, false), 'ohne X-CSRF-Token abgelehnt').toBe(403)
  expect(await pageWrite(page, '/api/v1/vaktcomply/risks', RISK, true), 'G-5: Schreibaufruf mit CSRF-Token').toBe(201)

  expect(sessionsOf(S.SSO_ADMIN_EMAIL), 'genau eine neue Sitzung').toBe(sessionsBefore + 1)
  expect(dbCount(`SELECT count(*) FROM login_history WHERE source = 'oidc' AND result = 'ok' AND lower(email) = lower('${S.SSO_ADMIN_EMAIL}')`),
    'login_history: ein Eintrag oidc/ok').toBe(1)
  await ctx.close()
})

test('A-5 Replay derselben Callback-URL, auch mit Original-Cookie oidc_state → sso_state_invalid, keine zweite Sitzung', async ({ browser }) => {
  expect(replay, 'Vorbedingung: Happy Path hat die Callback-URL aufgezeichnet').toBeDefined()
  if (!replay) return
  const sessions = sessionsOf(S.SSO_ADMIN_EMAIL)

  // Angreifer: fremder Browser mit dem Original-Cookie und derselben URL (code + state).
  const ctx = await browser.newContext()
  await ctx.addCookies([{ name: 'oidc_state', value: replay.stateCookie, domain: 'localhost', path: '/api/v1/auth/oidc', httpOnly: true, sameSite: 'Lax' }])
  const page = await newSSOPage(ctx)
  const resp = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/v1/auth/oidc/callback')
  await page.goto(replay.callbackURL)
  const r = await resp
  expect(r.status()).toBe(302)
  expect(r.headers()['location']).toBe('/login?error=sso_state_invalid')
  await expectLoginError(page, SSO_ERROR_TEXT.sso_state_invalid)
  expect((await ctx.cookies()).some((c) => c.name === 'access_token'), 'kein access_token-Cookie').toBe(false)
  expect((await me(page)).status).toBe(401)

  // Zweiter Aufruf ohne Cookie (anderes Fenster) — ebenfalls abgelehnt.
  await ctx.clearCookies()
  await page.goto(replay.callbackURL)
  await expectLoginError(page, SSO_ERROR_TEXT.sso_state_invalid)

  expect(sessionsOf(S.SSO_ADMIN_EMAIL), 'A-5: keine zweite Sitzung').toBe(sessions)
  await ctx.close()
})

test('A-8 Abbruch beim IdP (error=access_denied) → sso_cancelled, State verbraucht, neuer Versuch klappt sofort', async ({ browser }) => {
  const users = usersCount()
  const ctx = await browser.newContext()
  const page = await newSSOPage(ctx)
  await clickSSOButton(page)
  const state = new URL(page.url()).searchParams.get('state') ?? ''
  expect(state).toMatch(/^[0-9a-f]{32}$/)

  // Casdoor hat keinen Abbrechen-Knopf, der zurückleitet. Der Browser ruft deshalb den
  // Rückweg so auf, wie ein IdP ihn nach RFC 6749 4.1.2.1 bei Abbruch aufruft.
  await page.goto(`${SSO.callbackURL}?error=access_denied&error_description=user+cancelled&state=${state}`)
  await expectLoginError(page, SSO_ERROR_TEXT.sso_cancelled)
  expect((await ctx.cookies()).some((c) => c.name === 'access_token')).toBe(false)
  expect(usersCount(), 'A-8: kein Nutzer angelegt').toBe(users)

  // Der State ist verbraucht: derselbe State mit Original-Cookie → sso_state_invalid.
  await ctx.addCookies([{ name: 'oidc_state', value: state, domain: 'localhost', path: '/api/v1/auth/oidc', httpOnly: true, sameSite: 'Lax' }])
  await page.goto(`${SSO.callbackURL}?code=unbenutzt&state=${state}`)
  await expectLoginError(page, SSO_ERROR_TEXT.sso_state_invalid)

  // Neuer Versuch sofort: ganz normal über den Knopf.
  await clickSSOButton(page)
  await casdoorSignIn(page, CASDOOR_USERS.admin.name, S.SSO_USER_ADMIN_PW)
  await expectDashboard(page)
  expect((await me(page)).body?.email).toBe(S.SSO_ADMIN_EMAIL)
  await ctx.close()
})

test('G-6a Einladung per SSO (JIT aus): Konto mit der Rolle der Einladung, Einladung angenommen', async ({ browser }) => {
  const invited = CASDOOR_USERS.eingeladen
  const users = usersCount()
  expect(dbCount(`SELECT count(*) FROM users WHERE lower(email) = lower('${invited.email}')`), 'Vorbedingung: kein Konto').toBe(0)
  // Wie ein Admin im Team-Dialog; Groß- und Kleinschreibung der Adresse zählt nicht.
  const invitationID = await createInvitation(api, adminCsrf, invited.email.toUpperCase(), 'SecurityAnalyst')
  expect(await invitationAcceptedAt(api, invitationID), 'Einladung ist offen').toBeNull()

  const ctx = await browser.newContext()
  const page = await newSSOPage(ctx)
  await clickSSOButton(page)
  await casdoorSignIn(page, invited.name, S.SSO_USER_NEU_PW)
  await expectDashboard(page)

  const who = await me(page)
  expect(who.status).toBe(200)
  expect(who.body?.email).toBe(invited.email)
  expect(who.body?.roles, 'G-6a: Rolle aus der Einladung, nicht Viewer').toStrictEqual(['SecurityAnalyst'])
  await expect(page.getByRole('link', { name: /Benutzerprofil öffnen/ })).toContainText(invited.display)
  expect(usersCount(), 'G-6a: genau ein Konto angelegt, obwohl JIT aus ist').toBe(users + 1)
  expect(dbCount(`SELECT count(*) FROM users WHERE lower(email) = lower('${invited.email}') AND password_hash IS NULL AND is_active`),
    'Konto ohne Passwort, aktiv').toBe(1)
  expect(await invitationAcceptedAt(api, invitationID), 'G-6a: accepted_at gesetzt').toBeTruthy()
  // Die Rolle zählt: ein SecurityAnalyst darf schreiben (ein Viewer nicht, G-10).
  expect(await pageWrite(page, '/api/v1/vaktcomply/risks', { ...RISK, title: 'Eingeladen per SSO' }, true), 'Schreibaufruf als SecurityAnalyst').toBe(201)
  await ctx.close()
})

test('G-8 JIT an (CASDOOR_JIT_PROVISIONING=true): neuer Nutzer wird Viewer, sieht seinen Namen — G-10 Viewer darf nicht schreiben', async ({ browser }) => {
  // JIT per Umgebungsvariable einschalten und die API neu starten — wie ein Betreiber.
  const env = fs.readFileSync(SSO.envFile, 'utf8')
  fs.writeFileSync(SSO.envFile, env.replace(/^CASDOOR_JIT_PROVISIONING=.*$/m, 'CASDOOR_JIT_PROVISIONING=true'))
  compose(['up', '-d', '--no-build', '--no-deps', '--force-recreate', 'api'])
  await waitForHealthy(api)

  const users = usersCount()
  const ctx = await browser.newContext()
  const page = await newSSOPage(ctx)
  await clickSSOButton(page)
  await casdoorSignIn(page, CASDOOR_USERS.neu.name, S.SSO_USER_NEU_PW)
  await expectDashboard(page)

  const who = await me(page)
  expect(who.body?.email).toBe(CASDOOR_USERS.neu.email)
  expect(who.body?.roles).toStrictEqual(['Viewer'])
  // G-5: das Dashboard zeigt den Namen des SSO-Nutzers (aus Casdoor).
  await expect(page.getByRole('link', { name: /Benutzerprofil öffnen/ })).toContainText(CASDOOR_USERS.neu.display)
  expect(usersCount(), 'G-8: genau ein Konto angelegt').toBe(users + 1)
  // Verifikationsliste V24-a (OIDC-Hälfte): users.role ist 'viewer', das Admin-Panel bleibt zu.
  expect(dbCount(`SELECT count(*) FROM users WHERE lower(email) = lower('${CASDOOR_USERS.neu.email}') AND role = 'viewer'`),
    'V24-a: users.role = viewer').toBe(1)
  expect(await page.evaluate(async () => (await fetch('/api/v1/admin/users', { credentials: 'include' })).status),
    'V24-a: GET /admin/users als SSO-Viewer').toBe(403)

  // G-10: ein per JIT angelegter Viewer kann nichts schreiben — auch mit CSRF-Token.
  expect(await pageWrite(page, '/api/v1/vaktcomply/risks', { ...RISK, title: 'SSO-Viewer darf nicht' }, true), 'G-10: Viewer-Schreibaufruf').toBe(403)
  await ctx.close()
})
