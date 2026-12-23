import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter, Routes, Route, useLocation } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import i18n from '../i18n'
import Login, { LOGIN_ERROR_KEYS } from './Login'
import { mockApiServer, type ApiServerHandle } from '../test-utils/apiServer'
import de from '../i18n/locales/de.json'
import en from '../i18n/locales/en.json'
import fr from '../i18n/locales/fr.json'
import nl from '../i18n/locales/nl.json'

/**
 * Story sso-lauffaehig, step 3b (A2), login page:
 *   G-1/G-2 — the SSO button follows GET /auth/sso/methods (licence-aware),
 *             not /health; Community gets no button.
 *   G-15    — every error code shows a translated text and the parameter
 *             leaves the URL.
 *   G-17    — an unknown code shows the general sso_failed text, never the raw value.
 *
 * The real apiFetch runs against a stubbed fetch (mockApiServer), so a page
 * that asked the wrong endpoint would fail here, not get a fixture.
 */

let lastLocation = ''
function LocationProbe() {
  const loc = useLocation()
  lastLocation = loc.pathname + loc.search
  return null
}

function LoginWithProbe() {
  return (
    <>
      <Login />
      <LocationProbe />
    </>
  )
}

function renderLogin(entry = '/login') {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={[entry]}>
        <Routes>
          <Route path="/login" element={<LoginWithProbe />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

// FieldError renders empty role="alert" containers for the form fields, so
// the page-level message is found by its id (aria-describedby target).
async function findLoginError(): Promise<HTMLElement> {
  return waitFor(() => {
    const el = document.getElementById('login-error')
    if (!el) throw new Error('no #login-error yet')
    expect(el.getAttribute('role')).toBe('alert')
    return el
  })
}

function askedMethods(server: ApiServerHandle): boolean {
  return server.requests.some((r) => r.url.startsWith('/api/v1/auth/sso/methods'))
}

const SSO_CODES = [
  'sso_rate_limited', 'sso_unavailable', 'sso_state_invalid', 'sso_cancelled', 'sso_no_email',
  'sso_account_inactive', 'sso_email_not_verified', 'sso_user_not_provisioned', 'sso_failed',
]

describe('Login — SSO button from /auth/sso/methods', () => {
  let server: ApiServerHandle

  afterEach(() => {
    server.restore()
    vi.unstubAllGlobals()
  })

  it('shows the button when oidc is true and links to the backend entry', async () => {
    server = mockApiServer({
      'GET /health': { body: { status: 'ok', demo: false, sso_enabled: true } },
      'GET /auth/sso/methods': { body: { oidc: true, saml: false } },
    })
    renderLogin()
    const link = await screen.findByRole('link', { name: 'Mit SSO anmelden' })
    expect(link.getAttribute('href')).toBe('/api/v1/auth/oidc/initiate')
    expect(askedMethods(server)).toBe(true)
  })

  it('shows no button on Community even if /health would say otherwise', async () => {
    server = mockApiServer({
      // An older backend reported sso_enabled from CASDOOR_URL alone. The page
      // must not trust it — sso/methods is the only source.
      'GET /health': { body: { status: 'ok', demo: false, sso_enabled: true } },
      'GET /auth/sso/methods': { body: { oidc: false, saml: false } },
    })
    renderLogin()
    await waitFor(() => { expect(askedMethods(server)).toBe(true); })
    expect(screen.queryByRole('link', { name: 'Mit SSO anmelden' })).toBeNull()
  })

  it('shows no button when sso/methods does not answer', async () => {
    server = mockApiServer({ 'GET /auth/sso/methods': { status: 500, body: { error: 'x' } } })
    renderLogin()
    await waitFor(() => { expect(askedMethods(server)).toBe(true); })
    expect(screen.queryByRole('link', { name: 'Mit SSO anmelden' })).toBeNull()
    expect(screen.queryByRole('link', { name: 'Mit SAML anmelden' })).toBeNull()
  })
})

/**
 * Story sso-lauffaehig, step 4 (Teil C), C-1/C-11: the SAML button follows
 * sso/methods.saml and links to the backend entry, which answers 302 to the IdP.
 */
describe('Login — SAML button from /auth/sso/methods', () => {
  let server: ApiServerHandle

  afterEach(() => {
    server.restore()
    vi.unstubAllGlobals()
  })

  it('shows only the SAML button when saml is true and oidc false', async () => {
    server = mockApiServer({ 'GET /auth/sso/methods': { body: { oidc: false, saml: true } } })
    renderLogin()
    const link = await screen.findByRole('link', { name: 'Mit SAML anmelden' })
    expect(link.getAttribute('href')).toBe('/api/v1/auth/saml/initiate')
    expect(screen.queryByRole('link', { name: 'Mit SSO anmelden' })).toBeNull()
    expect(screen.getByText('oder')).toBeTruthy()
  })

  it('shows both buttons when both ways are available', async () => {
    server = mockApiServer({ 'GET /auth/sso/methods': { body: { oidc: true, saml: true } } })
    renderLogin()
    expect((await screen.findByRole('link', { name: 'Mit SAML anmelden' })).getAttribute('href'))
      .toBe('/api/v1/auth/saml/initiate')
    expect(screen.getByRole('link', { name: 'Mit SSO anmelden' }).getAttribute('href'))
      .toBe('/api/v1/auth/oidc/initiate')
  })

  it('shows no SAML button when saml is false (C-11)', async () => {
    server = mockApiServer({ 'GET /auth/sso/methods': { body: { oidc: true, saml: false } } })
    renderLogin()
    await screen.findByRole('link', { name: 'Mit SSO anmelden' })
    expect(screen.queryByRole('link', { name: 'Mit SAML anmelden' })).toBeNull()
  })

  it('shows neither button nor separator when both are false', async () => {
    server = mockApiServer({ 'GET /auth/sso/methods': { body: { oidc: false, saml: false } } })
    renderLogin()
    await waitFor(() => { expect(askedMethods(server)).toBe(true); })
    expect(screen.queryByRole('link', { name: 'Mit SAML anmelden' })).toBeNull()
    expect(screen.queryByText('oder')).toBeNull()
  })
})

describe('Login — error codes on /login?error=…', () => {
  let server: ApiServerHandle

  beforeEach(() => {
    lastLocation = ''
    server = mockApiServer({ 'GET /auth/sso/methods': { body: { oidc: false, saml: false } } })
  })
  afterEach(() => {
    server.restore()
    vi.unstubAllGlobals()
  })

  it.each(SSO_CODES)('%s shows its German text and leaves the URL', async (code) => {
    renderLogin(`/login?error=${code}`)
    const alert = await findLoginError()
    expect(alert.textContent).toBe((de.auth.ssoError as Record<string, string>)[code])
    await waitFor(() => { expect(lastLocation).toBe('/login'); })
  })

  it('keeps other query parameters when it removes error', async () => {
    renderLogin('/login?next=%2Fsettings&error=sso_cancelled')
    await findLoginError()
    await waitFor(() => { expect(lastLocation).toBe('/login?next=%2Fsettings'); })
  })

  it('shows the documented SAML texts for the saml_* codes', async () => {
    renderLogin('/login?error=saml_missing_email')
    expect((await findLoginError()).textContent).toBe(de.auth.samlMissingEmail)
  })

  it.each(['totally_unknown', '<img src=x onerror=alert(1)>', 'toString', '__proto__'])(
    'unknown code %j shows the general text, never the raw value (G-17)',
    async (code) => {
      renderLogin(`/login?error=${encodeURIComponent(code)}`)
      const alert = await findLoginError()
      expect(alert.textContent).toBe(de.auth.ssoError.sso_failed)
      expect(document.body.textContent).not.toContain(code)
      await waitFor(() => { expect(lastLocation).toBe('/login'); })
    },
  )

  it('shows no alert without an error parameter', async () => {
    renderLogin('/login')
    await waitFor(() => { expect(askedMethods(server)).toBe(true); })
    expect(document.getElementById('login-error')).toBeNull()
  })

  it('renders the English text when the language is English', async () => {
    await i18n.changeLanguage('en')
    try {
      renderLogin('/login?error=sso_account_inactive')
      expect((await findLoginError()).textContent).toBe(en.auth.ssoError.sso_account_inactive)
    } finally {
      await i18n.changeLanguage('de')
    }
  })
})

describe('Login — every error code is translated in de, en, fr and nl', () => {
  const locales = { de, en, fr, nl } as const

  function lookup(tree: unknown, key: string): unknown {
    return key.split('.').reduce<unknown>(
      (node, part) => (node && typeof node === 'object' ? (node as Record<string, unknown>)[part] : undefined),
      tree,
    )
  }

  it('maps every server code of table 5.8 to a key', () => {
    for (const code of SSO_CODES) expect(LOGIN_ERROR_KEYS[code]).toBeDefined()
  })

  it.each(Object.keys(locales))('%s has a non-empty text for every key', (lang) => {
    const tree = locales[lang as keyof typeof locales]
    for (const key of [...Object.values(LOGIN_ERROR_KEYS), 'auth.ssoCompleting', 'auth.ssoButton', 'auth.samlButton']) {
      const value = lookup(tree, key)
      expect(typeof value === 'string' && value.length > 0, `${lang}: ${key}`).toBe(true)
    }
  })
})
