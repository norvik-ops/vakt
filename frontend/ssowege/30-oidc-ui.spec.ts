import fs from 'node:fs'
import { expect, request, test, type APIRequestContext, type Browser, type Page } from '@playwright/test'
import {
  CASDOOR_USERS, SSO, SSO_ERROR_TEXT, casdoorSignIn, clickSSOButton, compose, dbCount, expectDashboard, me,
  newSSOPage, pageWrite, secrets, waitForHealthy,
} from './lib/sso'

/**
 * SSO-Weg OIDC per Oberfläche gegen einen echten Casdoor (Story sso-lauffaehig,
 * Schritt 6 / Teil B). Belegt im Browser: B-1 (Einrichten ohne CASDOOR_*), die
 * E2E-Anteile von B-3 (Deaktivieren → Env bzw. kein Knopf), B-7 (JIT der Oberfläche)
 * und B-14 (Bestätigung nennt, was danach greift).
 *
 * Läuft nach 10 und 20 (workers: 1, Namensreihenfolge). Läuft die Datei allein, holt
 * beforeAll /setup und den Pro-Testschlüssel nach. Die Tests bauen aufeinander auf
 * (seriell). CASDOOR_* wird geleert und am Ende wiederhergestellt — wie ein Betreiber:
 * .env ändern, API neu starten.
 */
test.describe.configure({ mode: 'serial' })

const S = secrets()
const RISK = { title: 'SSO-Wege Teil B', likelihood: 2, impact: 2, treatment: 'mitigate' }
const TEXT = {
  hint: 'Ist diese Konfiguration aktiv, hat sie Vorrang vor CASDOOR_*.',
  effectiveUI: 'Der Login nutzt gerade diese Konfiguration.',
  effectiveEnv: 'Der Login nutzt gerade die Konfiguration aus CASDOOR_*.',
  effectiveNone: 'SSO per OIDC ist gerade aus.',
  disableNone: 'Danach ist SSO per OIDC aus.',
  disableEnv: (url: string) => `Danach gilt die Konfiguration aus CASDOOR_* (${url}).`,
} as const

let api: APIRequestContext
let csrf = ''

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
  if (!lic.is_pro || !(lic.features ?? []).includes('sso')) {
    const key = fs.readFileSync(`${SSO.dir}/license-pro.key`, 'utf8').trim()
    const act = await api.post('/api/v1/license/activate', { data: { key }, headers: { 'X-CSRF-Token': csrf } })
    expect(act.status(), 'Pro-Testschlüssel aktivieren').toBe(200)
  }
}

/** CASDOOR_* setzen oder leeren und die API neu starten — wie ein Betreiber. */
async function setEnvOIDC(on: boolean): Promise<void> {
  const values: Record<string, string> = on
    ? { CASDOOR_URL: SSO.casdoorURL, CASDOOR_CLIENT_ID: S.SSO_CLIENT_ID, CASDOOR_CLIENT_SECRET: S.SSO_CLIENT_SECRET }
    : { CASDOOR_URL: '', CASDOOR_CLIENT_ID: '', CASDOOR_CLIENT_SECRET: '' }
  let env = fs.readFileSync(SSO.envFile, 'utf8')
  for (const [k, v] of Object.entries(values)) {
    env = env.replace(new RegExp(`^${k}=.*$`, 'm'), `${k}=${v}`)
  }
  fs.writeFileSync(SSO.envFile, env)
  compose(['up', '-d', '--no-build', '--no-deps', '--force-recreate', 'api'])
  await waitForHealthy(api)
}

async function oidcAdvertised(): Promise<boolean> {
  const r = await api.get('/api/v1/auth/sso/methods')
  expect(r.status()).toBe(200)
  return ((await r.json()) as { oidc: boolean }).oidc
}

/** Admin im Browser (Sitzung aus dem Passwort-Login von `api`), Einstellungen → Zugriff & SSO. */
async function openOIDCSettings(browser: Browser): Promise<Page> {
  const ctx = await browser.newContext({ storageState: await api.storageState() })
  const page = await newSSOPage(ctx)
  await page.goto('/settings#access')
  await expect(page.getByTestId('oidc-hint')).toBeVisible({ timeout: 30_000 })
  return page
}

async function confirmWithPassword(page: Page): Promise<void> {
  await page.getByTestId('oidc-reauth-password').fill(S.SSO_ADMIN_PW)
}

async function saveAndWait(page: Page, click: () => Promise<void>): Promise<void> {
  const put = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/v1/admin/org/oidc-config' && r.request().method() === 'PUT')
  await click()
  expect((await put).status(), 'PUT /admin/org/oidc-config').toBe(200)
}

/**
 * GET /auth/me nach einem SSO-Login. Diese Datei schickt viele Auth-Anfragen von
 * einer IP; das Ratenlimit kann /auth/me kurz mit 429 beantworten. Abgewartet wird
 * nur 429 — danach muss genau 200 kommen, sonst schlägt der Test fehl.
 */
async function meAfterLogin(page: Page): Promise<Awaited<ReturnType<typeof me>>> {
  let who = await me(page)
  await expect.poll(async () => { who = await me(page); return who.status }, {
    message: '/auth/me nach dem SSO-Login', timeout: 70_000, intervals: [2_000, 5_000, 10_000],
  }).not.toBe(429)
  expect(who.status, '/auth/me nach dem SSO-Login').toBe(200)
  return who
}

const configVersion = () => dbCount('SELECT COALESCE(max(config_version), 0) FROM org_oidc_configs')

/**
 * Login per OIDC-Knopf als `sso-neu`. Nicht als `sso-admin`: Nach 20-saml.spec.ts ist das
 * Admin-Konto an die Direkt-SAML-Identität gebunden, und ein OIDC-Login hängt es bewusst
 * nicht um (identityConflict). `sso-neu` hat 10-oidc-env.spec.ts per JIT (G-8) angelegt
 * und an den Casdoor-Issuer gebunden — derselbe Issuer wie die Oberflächen-Konfiguration.
 */
async function expectOIDCLogin(browser: Browser): Promise<void> {
  const user = CASDOOR_USERS.neu
  expect(dbCount(`SELECT count(*) FROM users WHERE lower(email) = lower('${user.email}') AND oidc_provider LIKE 'casdoor:%'`),
    'Vorbedingung: sso-neu hat ein OIDC-Konto (10-oidc-env.spec.ts, G-8)').toBe(1)
  const ctx = await browser.newContext()
  const login = await newSSOPage(ctx)
  await clickSSOButton(login)
  await casdoorSignIn(login, user.name, S.SSO_USER_NEU_PW)
  await expectDashboard(login)
  const who = await meAfterLogin(login)
  expect(who.body?.email).toBe(user.email)
  expect(who.body?.roles).toStrictEqual(['Viewer'])
  await ctx.close()
}

test.beforeAll(async () => {
  api = await request.newContext({ baseURL: SSO.baseURL })
  await adminLogin()
})
test.afterAll(async () => { await api.dispose() })

test('B-1 ohne CASDOOR_*: kein Knopf; Admin richtet OIDC in der Oberfläche ein (mit erneuter Bestätigung) → Knopf → Login', async ({ browser }) => {
  await setEnvOIDC(false)
  expect(await oidcAdvertised(), 'ohne CASDOOR_* und ohne Oberfläche kein OIDC').toBe(false)
  const anon = await newSSOPage(await browser.newContext())
  await anon.goto('/login')
  await expect(anon.getByRole('link', { name: 'Mit SSO anmelden' })).toHaveCount(0)
  await anon.context().close()

  const page = await openOIDCSettings(browser)
  await expect(page.getByTestId('oidc-hint')).toContainText(TEXT.hint)
  await expect(page.getByTestId('oidc-env-active')).toHaveCount(0)
  await expect(page.getByTestId('oidc-redirect-uri')).toHaveValue(SSO.callbackURL)
  await page.getByTestId('oidc-provider-url').fill(SSO.casdoorURL)
  await page.getByTestId('oidc-client-id').fill(S.SSO_CLIENT_ID)
  await page.getByTestId('oidc-client-secret').fill(S.SSO_CLIENT_SECRET)
  // B-10: ohne erneute Bestätigung lässt sich nicht speichern.
  await expect(page.getByTestId('oidc-save')).toBeDisabled()
  await confirmWithPassword(page)
  await saveAndWait(page, () => page.getByTestId('oidc-save').click())
  await expect(page.getByTestId('oidc-effective-source')).toHaveText(TEXT.effectiveUI)
  expect(configVersion(), 'B-13: erste Version').toBe(1)
  // B-11: ein Audit-Eintrag (ohne Secret belegt der Int-Test; das Secret gehört in keine Kommandozeile).
  expect(dbCount(`SELECT count(*) FROM audit_log WHERE action = 'oidc_config_updated'`)).toBe(1)
  await page.context().close()

  expect(await oidcAdvertised(), 'B-1: die Oberfläche allein reicht').toBe(true)
  await expectOIDCLogin(browser)
})

test('B-7 JIT der Oberfläche aus: unbekannter Nutzer abgelehnt; JIT an: Viewer, der nicht schreiben darf', async ({ browser }) => {
  const user = CASDOOR_USERS.uiNeu
  const users = () => dbCount(`SELECT count(*) FROM users WHERE lower(email) = lower('${user.email}')`)
  expect(users(), 'Vorbedingung: kein Konto').toBe(0)

  const refused = await newSSOPage(await browser.newContext())
  await clickSSOButton(refused)
  await casdoorSignIn(refused, user.name, S.SSO_USER_NEU_PW)
  await refused.waitForURL((u) => u.toString().startsWith(`${SSO.baseURL}/login`))
  await expect(refused.getByText(SSO_ERROR_TEXT.sso_user_not_provisioned)).toBeVisible()
  expect(users(), 'B-7/G-9: JIT aus → kein Konto').toBe(0)
  await refused.context().close()

  const page = await openOIDCSettings(browser)
  await expect(page.getByTestId('oidc-jit')).not.toBeChecked()
  await page.getByTestId('oidc-jit').click()
  await confirmWithPassword(page)
  await saveAndWait(page, () => page.getByTestId('oidc-save').click())
  expect(configVersion(), 'B-13: JIT umschalten ist eine neue Version').toBe(2)
  await page.context().close()

  const ctx = await browser.newContext()
  const login = await newSSOPage(ctx)
  await clickSSOButton(login)
  await casdoorSignIn(login, user.name, S.SSO_USER_NEU_PW)
  await expectDashboard(login)
  const who = await meAfterLogin(login)
  expect(who.body?.email).toBe(user.email)
  expect(who.body?.roles, 'B-7/G-8: JIT an → Viewer').toStrictEqual(['Viewer'])
  expect(users()).toBe(1)
  expect(await pageWrite(login, '/api/v1/vaktcomply/risks', RISK, true), 'G-10: Viewer darf nicht schreiben').toBe(403)
  await ctx.close()
})

test('B-3/B-14 ohne CASDOOR_*: Deaktivieren nennt „SSO per OIDC aus“, danach kein Knopf', async ({ browser }) => {
  const page = await openOIDCSettings(browser)
  await confirmWithPassword(page)
  await page.getByTestId('oidc-disable').click()
  await expect(page.getByTestId('oidc-disable-confirm-text')).toHaveText(TEXT.disableNone)
  await saveAndWait(page, () => page.getByTestId('oidc-disable-confirm').click())
  await expect(page.getByTestId('oidc-effective-source')).toHaveText(TEXT.effectiveNone)
  await page.context().close()

  expect(await oidcAdvertised(), 'B-3: ohne Env und ohne aktive Oberfläche kein OIDC').toBe(false)
  const anon = await newSSOPage(await browser.newContext())
  await anon.goto('/login')
  await expect(anon.getByRole('link', { name: 'Mit SSO anmelden' })).toHaveCount(0)
  await anon.context().close()
})

test('B-3/B-14 mit CASDOOR_*: Deaktivieren nennt CASDOOR_* mit URL, danach gilt env und der Login geht', async ({ browser }) => {
  await setEnvOIDC(true)
  let page = await openOIDCSettings(browser)
  await expect(page.getByTestId('oidc-env-active')).toContainText(SSO.casdoorURL)
  await expect(page.getByTestId('oidc-effective-source')).toHaveText(TEXT.effectiveEnv)
  // Oberfläche wieder aktivieren (Vorrang vor CASDOOR_*).
  await page.getByTestId('oidc-enabled').click()
  await confirmWithPassword(page)
  await saveAndWait(page, () => page.getByTestId('oidc-save').click())
  await expect(page.getByTestId('oidc-effective-source')).toHaveText(TEXT.effectiveUI)
  await page.context().close()

  page = await openOIDCSettings(browser)
  await confirmWithPassword(page)
  await page.getByTestId('oidc-disable').click()
  await expect(page.getByTestId('oidc-disable-confirm-text')).toHaveText(TEXT.disableEnv(SSO.casdoorURL))
  await saveAndWait(page, () => page.getByTestId('oidc-disable-confirm').click())
  await expect(page.getByTestId('oidc-effective-source')).toHaveText(TEXT.effectiveEnv)
  await page.context().close()

  expect(await oidcAdvertised(), 'B-3: CASDOOR_* greift wieder').toBe(true)
  await expectOIDCLogin(browser)
})
