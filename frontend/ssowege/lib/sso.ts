import fs from 'node:fs'
import { execFileSync } from 'node:child_process'
import { expect, type APIRequestContext, type BrowserContext, type Page } from '@playwright/test'

/**
 * Helfer der SSO-Wege (frontend/ssowege/). Eigene Kopie, kein Import aus
 * frontend/kernwege/: Die SSO-Wege hängen von keiner Kernweg-Datei ab (X-1).
 *
 * Geheimnisse liest der Test aus der Datei, deren PFAD in SSO_SECRETS steht — nie aus
 * Umgebungswerten, nie in Testtitel, Meldungen oder expect-Vergleiche (ein
 * fehlgeschlagenes toBe druckt beide Werte).
 */

function need(name: string): string {
  const v = process.env[name]
  if (!v) throw new Error(`${name} fehlt — SSO-Wege nur über \`make sso-wege\` starten.`)
  return v
}

export const SSO = {
  get baseURL() { return need('SSO_BASE_URL') },
  get casdoorURL() { return need('SSO_CASDOOR_URL') },
  get dir() { return need('SSO_DIR') },
  get envFile() { return need('SSO_ENV_FILE') },
  get compose() { return need('SSO_COMPOSE').split(' ') },
  get callbackURL() { return `${need('SSO_BASE_URL')}/api/v1/auth/oidc/callback` },
}

export interface Secrets {
  SSO_ADMIN_EMAIL: string
  SSO_ADMIN_PW: string
  SSO_CLIENT_ID: string
  /** Teil B: der Admin trägt es in der Oberfläche ein (B-1) und die Spec stellt CASDOOR_* wieder her. */
  SSO_CLIENT_SECRET: string
  SSO_USER_ADMIN_PW: string
  SSO_USER_NEU_PW: string
}

export function secrets(): Secrets {
  const out: Record<string, string> = {}
  for (const line of fs.readFileSync(need('SSO_SECRETS'), 'utf8').split('\n')) {
    const i = line.indexOf('=')
    if (i > 0) out[line.slice(0, i)] = line.slice(i + 1)
  }
  for (const k of ['SSO_ADMIN_EMAIL', 'SSO_ADMIN_PW', 'SSO_CLIENT_ID', 'SSO_CLIENT_SECRET', 'SSO_USER_ADMIN_PW', 'SSO_USER_NEU_PW']) {
    if (!out[k]) throw new Error(`secrets.env: ${k} fehlt`)
  }
  return out as unknown as Secrets
}

/** Casdoor-Nutzer des OIDC-Wegs aus scripts/ssowege/sso-idp-setup.py. */
export const CASDOOR_USERS = {
  admin: { name: 'sso-admin', display: 'Sabine Admin (SSO)' },
  neu: { name: 'sso-neu', display: 'Nora Neu (SSO)', email: 'neu@ssowege.test' },
  // F6 (G-6a): hat eine offene Vakt-Einladung, kein Konto. Passwort wie sso-neu.
  eingeladen: { name: 'sso-eingeladen', display: 'Ida Eingeladen (SSO)', email: 'eingeladen@ssowege.test' },
  // Teil B (B-7): unbekannt, nur für OIDC per Oberfläche. Passwort wie sso-neu.
  uiNeu: { name: 'sso-ui-neu', display: 'Uta UI-Neu (SSO)', email: 'ui-neu@ssowege.test' },
} as const

/** Einladung anlegen wie im Team-Dialog (POST /admin/invitations, Admin-Sitzung mit CSRF). */
export async function createInvitation(api: APIRequestContext, csrf: string, email: string, role: string): Promise<string> {
  const r = await api.post('/api/v1/admin/invitations', { data: { email, role }, headers: { 'X-CSRF-Token': csrf } })
  expect(r.status(), `Einladung für ${email} anlegen`).toBe(201)
  return ((await r.json()) as { id: string }).id
}

/** accepted_at der Einladung aus GET /admin/invitations (null = offen). */
export async function invitationAcceptedAt(api: APIRequestContext, id: string): Promise<string | null | undefined> {
  const r = await api.get('/api/v1/admin/invitations')
  expect(r.status()).toBe(200)
  const list = (await r.json()) as { id: string; accepted_at: string | null }[]
  return list.find((i) => i.id === id)?.accepted_at
}

/** Texte der Login-Seite zu den Fehlercodes (de.json auth.ssoError.*). */
export const SSO_ERROR_TEXT = {
  sso_state_invalid: 'Die SSO-Anmeldung ist abgelaufen oder wurde in einem anderen Fenster gestartet.',
  sso_cancelled: 'Die Anmeldung beim Identitätsanbieter wurde abgebrochen.',
  sso_user_not_provisioned: 'Für Sie gibt es noch kein Konto in Vakt.',
  sso_failed: 'Die SSO-Anmeldung ist fehlgeschlagen.',
} as const

// ── Stack und Datenbank ──────────────────────────────────────────────────────
export function compose(args: string[]): string {
  const [cmd, ...base] = SSO.compose
  return execFileSync(cmd, [...base, ...args], { encoding: 'utf8', stdio: ['pipe', 'pipe', 'pipe'] })
}

/**
 * Eine Zahl aus der Vakt-Datenbank. Nur für Belege, die die Oberfläche nicht zeigt
 * („keine zweite Sitzung", „users unverändert") — der Test liest, er schreibt nie.
 */
export function dbCount(sql: string): number {
  const out = compose(['exec', '-T', 'postgres', 'psql', '-U', 'vakt', '-d', 'vakt', '-tA', '-c', sql]).trim()
  const n = Number(out)
  if (!Number.isInteger(n)) throw new Error(`dbCount: keine Zahl für ${sql}`)
  return n
}

export async function waitForHealthy(api: APIRequestContext, timeoutMs = 90_000): Promise<void> {
  const deadline = Date.now() + timeoutMs
  while (Date.now() < deadline) {
    try {
      const r = await api.get('/health', { timeout: 3000 })
      if (r.ok()) return
    } catch {
      // API startet noch
    }
    await new Promise((res) => setTimeout(res, 1000))
  }
  throw new Error('API wurde nach dem Neustart nicht wieder gesund')
}

// ── Browser ──────────────────────────────────────────────────────────────────
/**
 * Frischer Kontext wie ein neuer Nutzer: Produkttour gilt als erledigt (Teil keines
 * SSO-Wegs), „Was ist neu" wird weggeklickt, sobald es erscheint.
 */
export async function newSSOPage(context: BrowserContext): Promise<Page> {
  await context.addInitScript(() => { localStorage.setItem('vakt_tour_completed', '1') })
  const page = await context.newPage()
  await page.addLocatorHandler(page.getByRole('dialog', { name: /^Was ist neu in Vakt/ }), async (d) => {
    await d.getByRole('button', { name: 'Verstanden' }).click({ timeout: 2000 }).catch(() => undefined)
  }, { noWaitAfter: true })
  return page
}

/** Login-Seite → Klick auf „Mit SSO anmelden" → Casdoor-Anmeldeseite. */
export async function clickSSOButton(page: Page): Promise<void> {
  await page.goto('/login')
  const button = page.getByRole('link', { name: 'Mit SSO anmelden' })
  await expect(button).toBeVisible()
  await button.click()
  await page.waitForURL((u) => u.toString().startsWith(`${SSO.casdoorURL}/login/oauth/authorize`))
  await expect(page.locator('input[type=password]').first()).toBeVisible()
}

/**
 * Anmeldung im Casdoor-Formular (Benutzername + Passwort). Casdoor zeigt die Seite in
 * der Browsersprache (de-DE): Feld „Benutzername", Knopf „Anmelden".
 */
export async function casdoorSignIn(page: Page, username: string, password: string): Promise<void> {
  await page.getByRole('textbox', { name: /^(Benutzername|Username)$/ }).fill(username)
  await page.locator('input[type=password]').first().fill(password)
  await page.getByRole('button', { name: /^(Anmelden|Sign In)$/ }).click()
}

/** Wartet auf das Dashboard (nach /auth/sso-complete → /). */
export async function expectDashboard(page: Page): Promise<void> {
  await page.waitForURL((u) => u.pathname === '/', { timeout: 30_000 })
  await expect(page.getByRole('heading', { name: 'Dashboard', level: 1 })).toBeVisible({ timeout: 20_000 })
}

export interface Me { email: string; display_name: string; roles: string[] }

/** GET /auth/me aus der Seite heraus — mit den Cookies des Browsers, wie die SPA. */
export async function me(page: Page): Promise<{ status: number; body: Me | null }> {
  return page.evaluate(async () => {
    const r = await fetch('/api/v1/auth/me', { credentials: 'include' })
    return { status: r.status, body: r.ok ? ((await r.json()) as Me) : null }
  })
}

/**
 * Schreibender Aufruf aus der Seite heraus. withCsrf = wie apiFetch: X-CSRF-Token aus
 * dem Cookie csrf_token (Double-Submit). Ohne → Gegenprobe, dass das Token zählt.
 */
export async function pageWrite(page: Page, url: string, data: unknown, withCsrf: boolean): Promise<number> {
  return page.evaluate(async ({ url, data, withCsrf }) => {
    const m = /(?:^|;\s*)csrf_token=([^;]+)/.exec(document.cookie)
    const headers: Record<string, string> = { 'Content-Type': 'application/json' }
    if (withCsrf && m) headers['X-CSRF-Token'] = decodeURIComponent(m[1])
    const r = await fetch(url, { method: 'POST', credentials: 'include', headers, body: JSON.stringify(data) })
    return r.status
  }, { url, data, withCsrf })
}
