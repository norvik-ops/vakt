import fs from 'node:fs'
import { expect, request, test, type APIRequestContext, type Page } from '@playwright/test'
import {
  SSO, casdoorSignIn, createInvitation, dbCount, expectDashboard, invitationAcceptedAt, me, newSSOPage, secrets,
} from './lib/sso'

/**
 * SSO-Weg SAML, vom Nutzer gestartet, gegen einen echten Casdoor als SAML-IdP (Story
 * sso-lauffaehig, Schritt 4 / Teil C). Belegt im Browser: C-1, die E2E-Anteile von
 * C-2, C-3, C-4, C-6, C-9 (Casdoor mit Standard-Attributen), C-10 und den SAML-Anteil von
 * G-6a (Einladung per SSO, F6).
 *
 * Läuft nach 10-oidc-env.spec.ts (workers: 1, Dateien in Namensreihenfolge): Die
 * Einrichtung (/setup, Pro-Testschlüssel) hat 10 erledigt; läuft diese Datei allein,
 * holt beforeAll sie nach. Direkt-SAML richtet der Test wie ein Admin ein:
 * PUT /admin/org/saml-config mit den Metadaten der Casdoor-Anwendung `vakt-saml`
 * (scripts/ssowege/sso-idp-setup.py).
 */
test.describe.configure({ mode: 'serial' })

const S = secrets()
const SAML_APP = 'admin/vakt-saml'
const SAML_USER = { name: 'sso-saml', email: 'saml-neu@ssowege.test' } as const
// F6 (G-6a): offene Einladung, kein Konto (scripts/ssowege/sso-idp-setup.py).
const SAML_INVITED_USER = { name: 'sso-saml-eingeladen', email: 'saml-eingeladen@ssowege.test' } as const
const ADMIN_USER = 'sso-admin'
const TEXT = {
  saml_assertion_invalid: 'SAML-Assertion ungültig oder abgelaufen.',
  saml_user_not_provisioned: 'Ihr Konto ist noch nicht freigeschaltet. Bitte wenden Sie sich an Ihren Administrator.',
} as const

const entityID = () => `${SSO.baseURL}/api/v1/auth/saml/metadata`
const acsURL = () => `${SSO.baseURL}/api/v1/auth/saml/acs`

/** Was der Happy Path für C-6 hinterlässt: das Formular, das Casdoor an die ACS schickte. */
let recordedForm: string | undefined

let api: APIRequestContext
let csrf = ''
let idpMetadata = ''

async function adminLogin(): Promise<void> {
  const status = (await (await api.get('/api/v1/setup/status')).json()) as { setup_complete?: boolean }
  if (status.setup_complete !== true) {
    const setup = await api.post('/api/v1/setup', {
      data: { org_name: 'SSO-Wege GmbH', admin_email: S.SSO_ADMIN_EMAIL, admin_password: S.SSO_ADMIN_PW },
    })
    expect(setup.status(), 'POST /setup legt den ersten Admin an').toBe(201)
  }
  const login = await api.post('/api/v1/auth/login', { data: { email: S.SSO_ADMIN_EMAIL, password: S.SSO_ADMIN_PW } })
  expect(login.status(), 'Admin-Login mit Passwort').toBe(200)
  csrf = ((await login.json()) as { csrf_token?: string }).csrf_token ?? ''
  const lic = (await (await api.get('/api/v1/license')).json()) as { is_pro?: boolean; features?: string[] }
  if (!lic.is_pro || !(lic.features ?? []).includes('saml_auth')) {
    const key = fs.readFileSync(`${SSO.dir}/license-pro.key`, 'utf8').trim()
    const act = await api.post('/api/v1/license/activate', { data: { key }, headers: { 'X-CSRF-Token': csrf } })
    expect(act.status(), 'Pro-Testschlüssel aktivieren').toBe(200)
  }
}

/** Direkt-SAML speichern wie im Admin-Formular (Einstellungen → Zugang → SAML 2.0). */
async function saveSAMLConfig(jit: boolean): Promise<void> {
  const r = await api.put('/api/v1/admin/org/saml-config', {
    data: { entity_id: entityID(), acs_url: acsURL(), idp_metadata: idpMetadata, enabled: true, jit_provisioning: jit },
    headers: { 'X-CSRF-Token': csrf },
  })
  expect(r.status(), `saml-config speichern (JIT ${jit ? 'an' : 'aus'})`).toBe(200)
}

test.beforeAll(async () => {
  api = await request.newContext({ baseURL: SSO.baseURL })
  await adminLogin()
  // Metadaten vom Host aus holen (127.0.0.1): fetch-metadata der API würde den Namen
  // `casdoor` per SSRF-Schutz ablehnen. Ein Admin kopiert sie genauso ins Formular.
  const casdoor = new URL(SSO.casdoorURL)
  casdoor.hostname = '127.0.0.1'
  const idp = await request.newContext()
  const meta = await idp.get(`${casdoor.origin}/api/saml/metadata?application=${SAML_APP}`)
  expect(meta.status(), 'Casdoor-Metadaten der Anwendung vakt-saml').toBe(200)
  idpMetadata = await meta.text()
  expect(idpMetadata).toContain('IDPSSODescriptor')
  await idp.dispose()
  await saveSAMLConfig(false)
})
test.afterAll(async () => { await api.dispose() })

const usersCount = () => dbCount('SELECT count(*) FROM users')
const usersWith = (email: string) => dbCount(`SELECT count(*) FROM users WHERE lower(email) = lower('${email}')`)
const sessionsOf = (email: string) =>
  dbCount(`SELECT count(*) FROM refresh_sessions s JOIN users u ON u.id = s.user_id WHERE lower(u.email) = lower('${email}')`)

async function expectLoginError(page: Page, text: string): Promise<void> {
  await expect(page.getByText(text)).toBeVisible()
  await expect(page).toHaveURL(/\/login$/)
  await expect(page.getByRole('heading', { name: 'Dashboard' })).toHaveCount(0)
}

/** Login-Seite → „Mit SAML anmelden" → Casdoor-Anmeldeseite der SAML-Anwendung. */
async function clickSAMLButton(page: Page): Promise<void> {
  await page.goto('/login')
  const button = page.getByRole('link', { name: 'Mit SAML anmelden' })
  await expect(button).toBeVisible()
  await button.click()
  await page.waitForURL((u) => u.toString().startsWith(`${SSO.casdoorURL}/login/saml/authorize/${SAML_APP}`))
  await expect(page.locator('input[type=password]').first()).toBeVisible()
}

test('C-11 sso/methods meldet SAML, sobald Direkt-SAML aktiv ist', async () => {
  const r = await api.get('/api/v1/auth/sso/methods')
  expect(r.status()).toBe(200)
  expect(await r.json()).toStrictEqual({ oidc: true, saml: true })
})

test('C-10 JIT aus: unbekannter SAML-Nutzer wird abgelehnt, users bleibt unverändert', async ({ browser }) => {
  const ctx = await browser.newContext()
  const page = await newSSOPage(ctx)
  const users = usersCount()
  await clickSAMLButton(page)
  const acs = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/v1/auth/saml/acs')
  await casdoorSignIn(page, SAML_USER.name, S.SSO_USER_NEU_PW)
  const r = await acs
  expect(r.status()).toBe(302)
  expect(r.headers()['location']).toBe('/login?error=saml_user_not_provisioned')
  await expectLoginError(page, TEXT.saml_user_not_provisioned)
  expect(usersCount(), 'C-10: kein Konto angelegt').toBe(users)
  expect((await ctx.cookies()).some((c) => c.name === 'access_token')).toBe(false)
  await ctx.close()
})

test('G-6a Einladung per Direkt-SAML (JIT aus): Konto mit der Rolle der Einladung', async ({ browser }) => {
  const invited = SAML_INVITED_USER
  expect(usersWith(invited.email), 'Vorbedingung: kein Konto').toBe(0)
  const invitationID = await createInvitation(api, csrf, invited.email, 'InternalAuditor')
  const users = usersCount()

  const ctx = await browser.newContext()
  const page = await newSSOPage(ctx)
  await clickSAMLButton(page)
  const acs = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/v1/auth/saml/acs')
  await casdoorSignIn(page, invited.name, S.SSO_USER_NEU_PW)
  expect((await acs).headers()['location'], 'G-6a: ACS nimmt die Einladung an').toBe('/auth/sso-complete')
  await expectDashboard(page)
  const who = await me(page)
  expect(who.body?.email).toBe(invited.email)
  expect(who.body?.roles, 'G-6a: Rolle aus der Einladung').toStrictEqual(['InternalAuditor'])
  expect(usersCount(), 'genau ein Konto angelegt').toBe(users + 1)
  expect(dbCount(`SELECT count(*) FROM users WHERE lower(email) = lower('${invited.email}') AND oidc_provider = 'saml_direct'`),
    'Konto an Direkt-SAML gebunden').toBe(1)
  expect(await invitationAcceptedAt(api, invitationID), 'accepted_at gesetzt').toBeTruthy()
  await ctx.close()
})

test('C-1 Klick auf „Mit SAML anmelden" → Casdoor → Dashboard; C-2, C-3, C-4, C-9', async ({ browser }) => {
  const ctx = await browser.newContext()
  const page = await newSSOPage(ctx)
  const users = usersCount()
  const sessionsBefore = sessionsOf(S.SSO_ADMIN_EMAIL)
  const navigated: string[] = []
  page.on('framenavigated', (f) => { if (f === page.mainFrame()) navigated.push(f.url()) })

  // ── C-2: Einstieg antwortet 302 auf den IdP (HTTP-Redirect-Binding) ──
  const initiate = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/v1/auth/saml/initiate')
  await clickSAMLButton(page)
  const ini = await initiate
  expect(ini.status(), 'C-2: initiate antwortet mit 302').toBe(302)
  const idp = new URL(ini.headers()['location'] ?? '')
  expect(`${idp.origin}${idp.pathname}`).toBe(`${SSO.casdoorURL}/login/saml/authorize/${SAML_APP}`)
  expect(idp.searchParams.get('SAMLRequest')).toBeTruthy()

  // ── C-4: saml_req_id trägt Secure, auch über http://localhost ──
  const reqCookie = (await ctx.cookies()).find((c) => c.name === 'saml_req_id')
  expect(reqCookie, 'C-2: Cookie saml_req_id gesetzt').toBeDefined()
  expect(reqCookie).toMatchObject({ httpOnly: true, secure: true, sameSite: 'None', path: '/api/v1/auth/saml' })

  // ── Casdoor-Anmeldung, Rückweg per POST an die ACS ──
  const acsRequest = page.waitForRequest((r) => new URL(r.url()).pathname === '/api/v1/auth/saml/acs' && r.method() === 'POST')
  const acs = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/v1/auth/saml/acs')
  await casdoorSignIn(page, ADMIN_USER, S.SSO_USER_ADMIN_PW)
  recordedForm = (await acsRequest).postData() ?? undefined
  expect(recordedForm ?? '').toContain('SAMLResponse=')
  const r = await acs

  // C-3: Sitzungs-Cookies, 302 auf /auth/sso-complete, kein JSON.
  expect(r.status(), 'C-3: ACS antwortet mit 302').toBe(302)
  expect(r.headers()['location']).toBe('/auth/sso-complete')
  const setCookies = (await r.headersArray()).filter((h) => h.name.toLowerCase() === 'set-cookie').map((h) => h.value)
  const accessSet = setCookies.find((v) => v.startsWith('access_token='))
  expect(accessSet, 'G-4: Set-Cookie access_token').toBeDefined()
  expect(accessSet).toMatch(/;\s*HttpOnly/i)
  expect(accessSet).toMatch(/;\s*SameSite=Strict/i)
  expect(setCookies.some((v) => v.startsWith('csrf_token=')), 'G-4: Set-Cookie csrf_token').toBe(true)
  expect(r.headers()['content-type'] ?? '').not.toContain('json')

  // C-1 / C-9: Dashboard als SAML-Nutzer; Casdoor schickt die E-Mail als „Email".
  await expectDashboard(page)
  expect(navigated.some((u) => new URL(u).pathname === '/auth/sso-complete')).toBe(true)
  const who = await me(page)
  expect(who.status).toBe(200)
  expect(who.body?.email).toBe(S.SSO_ADMIN_EMAIL)
  expect(who.body?.roles).toContain('Admin')
  expect(usersCount(), 'bestehendes Konto verknüpft, nicht neu angelegt').toBe(users)

  const cookies = await ctx.cookies()
  const token = cookies.find((c) => c.name === 'access_token')?.value ?? ''
  expect(token.length).toBeGreaterThan(20)
  expect(cookies.some((c) => c.name === 'saml_req_id'), 'saml_req_id nach der ACS gelöscht').toBe(false)
  for (const u of navigated) {
    expect(u.includes(token) || /access_token|refresh_token/i.test(u), `Token in URL ${new URL(u).pathname}`).toBe(false)
  }
  expect(sessionsOf(S.SSO_ADMIN_EMAIL), 'genau eine neue Sitzung').toBe(sessionsBefore + 1)
  expect(dbCount(`SELECT count(*) FROM login_history WHERE source = 'saml_direct' AND result = 'ok' AND lower(email) = lower('${S.SSO_ADMIN_EMAIL}')`),
    'login_history: ein Eintrag saml_direct/ok').toBe(1)
  await ctx.close()
})

test('C-6 dieselbe echte Casdoor-Antwort ohne Cookie saml_req_id → saml_assertion_invalid, keine Sitzung', async ({ browser }) => {
  expect(recordedForm, 'Vorbedingung: Happy Path hat das ACS-Formular aufgezeichnet').toBeDefined()
  if (!recordedForm) return
  const sessions = sessionsOf(S.SSO_ADMIN_EMAIL)

  // Anderer Browser, kein Cookie — wie ein vom IdP gestarteter Login oder ein Angreifer,
  // der die Antwort abgegriffen hat.
  const ctx = await browser.newContext()
  const page = await newSSOPage(ctx)
  const resp = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/v1/auth/saml/acs')
  await page.goto('/login')
  await page.evaluate(({ action, body }) => {
    const form = document.createElement('form')
    form.method = 'POST'
    form.action = action
    for (const [k, v] of new URLSearchParams(body)) {
      const input = document.createElement('input')
      input.type = 'hidden'
      input.name = k
      input.value = v
      form.appendChild(input)
    }
    document.body.appendChild(form)
    form.submit()
  }, { action: '/api/v1/auth/saml/acs', body: recordedForm })
  const r = await resp
  expect(r.status()).toBe(302)
  expect(r.headers()['location']).toBe('/login?error=saml_assertion_invalid')
  await expectLoginError(page, TEXT.saml_assertion_invalid)
  expect((await ctx.cookies()).some((c) => c.name === 'access_token'), 'kein access_token-Cookie').toBe(false)
  expect(sessionsOf(S.SSO_ADMIN_EMAIL), 'keine weitere Sitzung').toBe(sessions)
  await ctx.close()
})

test('C-10 JIT an: neuer SAML-Nutzer wird als Viewer angelegt und landet im Dashboard', async ({ browser }) => {
  await saveSAMLConfig(true)
  expect(usersWith(SAML_USER.email), 'Vorbedingung: Nutzer gibt es noch nicht').toBe(0)
  const ctx = await browser.newContext()
  const page = await newSSOPage(ctx)
  await clickSAMLButton(page)
  await casdoorSignIn(page, SAML_USER.name, S.SSO_USER_NEU_PW)
  await expectDashboard(page)
  const who = await me(page)
  expect(who.status).toBe(200)
  expect(who.body?.email).toBe(SAML_USER.email)
  expect(who.body?.roles).toStrictEqual(['Viewer'])
  expect(usersWith(SAML_USER.email), 'C-10: genau ein Konto angelegt').toBe(1)
  await ctx.close()
})

/**
 * Review PR #366: Vakt fragt die NameID im Format `unspecified` an und bindet das
 * Konto an sie. Ein zweiter echter Login desselben Nutzers nach dem Abmelden muss
 * im selben Konto landen — sonst schickt der IdP wechselnde NameIDs, und die
 * Kontobindung lehnt ab (saml_provision_failed).
 */
test('NameID stabil: zweiter Casdoor-SAML-Login nach Abmelden landet im selben Konto', async ({ browser }) => {
  const ctx = await browser.newContext()
  const page = await newSSOPage(ctx)
  await clickSAMLButton(page)
  await casdoorSignIn(page, SAML_USER.name, S.SSO_USER_NEU_PW)
  await expectDashboard(page)
  expect((await me(page)).body?.email).toBe(SAML_USER.email)
  // Abmelden wie die SPA: POST /auth/logout mit CSRF-Token.
  const out = await page.evaluate(async () => {
    const m = /(?:^|;\s*)csrf_token=([^;]+)/.exec(document.cookie)
    const r = await fetch('/api/v1/auth/logout', {
      method: 'POST', credentials: 'include',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': m ? decodeURIComponent(m[1]) : '' },
      body: '{}',
    })
    return r.status
  })
  expect(out, 'Abmelden').toBeLessThan(300)
  expect((await me(page)).status, 'nach dem Abmelden keine Sitzung').toBe(401)
  await ctx.close()

  // Neuer Browser (auch ohne Casdoor-Sitzung): echter zweiter Login.
  const ctx2 = await browser.newContext()
  const page2 = await newSSOPage(ctx2)
  const acs = page2.waitForResponse((r) => new URL(r.url()).pathname === '/api/v1/auth/saml/acs')
  await clickSAMLButton(page2)
  await casdoorSignIn(page2, SAML_USER.name, S.SSO_USER_NEU_PW)
  expect((await acs).headers()['location'], 'zweiter Login nicht abgelehnt (NameID stabil)').toBe('/auth/sso-complete')
  await expectDashboard(page2)
  expect((await me(page2)).body?.email).toBe(SAML_USER.email)
  expect(usersWith(SAML_USER.email), 'genau ein Konto mit dieser E-Mail').toBe(1)
  expect(dbCount(`SELECT count(*) FROM users WHERE lower(email) = lower('${SAML_USER.email}') AND oidc_provider = 'saml_direct'`),
    'Konto an Direkt-SAML gebunden').toBe(1)
  await ctx2.close()
})
