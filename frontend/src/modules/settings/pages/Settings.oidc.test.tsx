/**
 * Story sso-lauffaehig Teil B: OIDC per Oberfläche.
 * B-6: Der Hinweis sagt, was der Code tut (Vorrang vor CASDOOR_*), und eine
 *      gesetzte Env-Konfiguration ist sichtbar.
 * B-14: Vor dem Deaktivieren steht, was danach greift — CASDOOR_* mit URL
 *      oder „SSO per OIDC aus“ —, und danach die wirksame Quelle.
 * Außerdem: jedes Speichern schickt die erneute Bestätigung mit (B-10), und
 * Deaktivieren ist ein PUT, kein DELETE.
 */
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import i18n from '../../../i18n'
import Settings from './Settings'
import { signInAs } from '../../../test-utils/signInAs'
import type { components } from '../../../api/generated'
import { ApiError, ForbiddenError, RateLimitedError } from '../../../api/client'

type View = components['schemas']['OrgOIDCConfig']

const api = vi.hoisted(() => ({
  view: {} as View,
  writes: [] as Array<{ method: string; body: Record<string, unknown> }>,
  putError: null as Error | null,
}))

vi.mock('../../../api/client', async (orig) => {
  const real = await orig<typeof import('../../../api/client')>()
  return {
    ...real,
    apiFetch: (path: string, init?: RequestInit) => {
      if (path === '/license') return Promise.resolve({ tier: 'pro', is_pro: true, features: ['sso'] })
      if (path === '/admin/org/oidc-config') {
        const method = init?.method ?? 'GET'
        if (method !== 'GET') {
          const body = init?.body ? (JSON.parse(init.body as string) as Record<string, unknown>) : {}
          api.writes.push({ method, body })
          if (api.putError) return Promise.reject(api.putError)
          const current = api.view
          const next: View = {
            ...current,
            configured: true,
            enabled: body.enabled as boolean,
            effective_source: body.enabled ? 'ui' : current.env_configured ? 'env' : 'none',
            config_version: current.config_version + 1,
          }
          api.view = next
          return Promise.resolve(next)
        }
        return Promise.resolve(api.view)
      }
      return Promise.resolve({})
    },
    registerUnauthorizedHandler: vi.fn(),
  }
})

function view(overrides: Partial<View> = {}): View {
  return {
    configured: true,
    provider_url: 'https://casdoor.example.test',
    client_id: 'vakt-ui',
    enabled: true,
    jit_provisioning: false,
    config_version: 3,
    env_configured: false,
    env_provider_url: '',
    effective_source: 'ui',
    redirect_uri: 'https://vakt.example.test/api/v1/auth/oidc/callback',
    ...overrides,
  }
}

function renderAccessTab() {
  signInAs('Admin')
  window.history.replaceState(null, '', '/settings#access')
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/settings']}>
        <Settings />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('OIDC-Konfiguration in der Oberfläche', () => {
  beforeEach(() => {
    api.writes = []
    api.putError = null
    api.view = view()
  })

  it('B-6: Hinweis nennt den Vorrang, die alte Aussage ist weg, Env wird angezeigt', async () => {
    api.view = view({ env_configured: true, env_provider_url: 'https://env-casdoor.example.test' })
    renderAccessTab()
    const hint = await screen.findByTestId('oidc-hint')
    expect(hint).toHaveTextContent('Ist diese Konfiguration aktiv, hat sie Vorrang vor CASDOOR_*.')
    expect(hint).not.toHaveTextContent('liest diese Werte noch nicht')
    expect(screen.getByTestId('oidc-env-active')).toHaveTextContent('https://env-casdoor.example.test')
    expect(screen.getByTestId('oidc-redirect-uri')).toHaveValue('https://vakt.example.test/api/v1/auth/oidc/callback')
    expect(screen.getByTestId('oidc-effective-source')).toHaveTextContent(i18n.t('settingsPage.oidcEffective_ui'))
  })

  it('B-6: ohne Env kein Env-Hinweis', async () => {
    renderAccessTab()
    await screen.findByTestId('oidc-hint')
    expect(screen.queryByTestId('oidc-env-active')).toBeNull()
  })

  it('B-14: mit Env nennt die Bestätigung CASDOOR_* und die URL, danach gilt env', async () => {
    api.view = view({ env_configured: true, env_provider_url: 'https://env-casdoor.example.test' })
    renderAccessTab()
    fireEvent.change(await screen.findByTestId('oidc-reauth-password'), { target: { value: 'Richtig-1!' } })
    fireEvent.click(screen.getByTestId('oidc-disable'))
    expect(await screen.findByTestId('oidc-disable-confirm-text')).toHaveTextContent(
      'Danach gilt die Konfiguration aus CASDOOR_* (https://env-casdoor.example.test).',
    )
    expect(api.writes).toHaveLength(0)

    fireEvent.click(screen.getByTestId('oidc-disable-confirm'))
    await waitFor(() => { expect(api.writes).toHaveLength(1) })
    expect(api.writes[0]).toEqual({
      method: 'PUT',
      body: {
        provider_url: 'https://casdoor.example.test', client_id: 'vakt-ui',
        enabled: false, jit_provisioning: false, current_password: 'Richtig-1!',
      },
    })
    expect(await screen.findByText(i18n.t('settingsPage.oidcEffective_env'))).toBeInTheDocument()
  })

  it('B-14: ohne Env lautet die Bestätigung „SSO per OIDC aus“, auch über den Schalter', async () => {
    renderAccessTab()
    fireEvent.change(await screen.findByTestId('oidc-reauth-totp'), { target: { value: '123456' } })
    fireEvent.click(screen.getByTestId('oidc-enabled'))
    fireEvent.click(screen.getByTestId('oidc-save'))
    expect(await screen.findByTestId('oidc-disable-confirm-text')).toHaveTextContent('Danach ist SSO per OIDC aus.')
    expect(api.writes).toHaveLength(0)
    fireEvent.click(screen.getByText(i18n.t('settingsPage.oidcCancel')))
    await waitFor(() => { expect(screen.queryByTestId('oidc-disable-confirm-text')).toBeNull() })
    expect(api.writes).toHaveLength(0)
  })

  it('B-10: ohne Passwort oder TOTP-Code ist Speichern gesperrt; JIT und leeres Secret gehen richtig mit', async () => {
    renderAccessTab()
    const save = await screen.findByTestId('oidc-save')
    expect(save).toBeDisabled()
    expect(screen.getByTestId('oidc-disable')).toBeDisabled()

    fireEvent.click(screen.getByTestId('oidc-jit'))
    fireEvent.change(screen.getByTestId('oidc-reauth-password'), { target: { value: 'Richtig-1!' } })
    fireEvent.click(save)
    await waitFor(() => { expect(api.writes).toHaveLength(1) })
    expect(api.writes[0].method).toBe('PUT')
    expect(api.writes[0].body).toEqual({
      provider_url: 'https://casdoor.example.test', client_id: 'vakt-ui',
      enabled: true, jit_provisioning: true, current_password: 'Richtig-1!',
    })
    expect(api.writes[0].body).not.toHaveProperty('client_secret')
    await waitFor(() => { expect(screen.getByTestId('oidc-reauth-password')).toHaveValue('') })
  })

  it('geänderte URL: Secret wird Pflicht, mit Hinweis; gleiche URL mit Schrägstrich nicht', async () => {
    renderAccessTab()
    const url = await screen.findByTestId('oidc-provider-url')
    fireEvent.change(screen.getByTestId('oidc-reauth-password'), { target: { value: 'Richtig-1!' } })
    expect(screen.queryByTestId('oidc-secret-required')).toBeNull()

    fireEvent.change(url, { target: { value: 'https://casdoor.example.test/' } })
    expect(screen.queryByTestId('oidc-secret-required')).toBeNull()
    expect(screen.getByTestId('oidc-save')).toBeEnabled()

    fireEvent.change(url, { target: { value: 'https://other-idp.example.test' } })
    expect(screen.getByTestId('oidc-secret-required')).toHaveTextContent(i18n.t('settingsPage.oidcSecretRequiredAfterUrlChange'))
    expect(screen.getByTestId('oidc-client-secret')).toBeRequired()
    expect(screen.getByTestId('oidc-save')).toBeDisabled()

    fireEvent.change(screen.getByTestId('oidc-client-secret'), { target: { value: 'neues-secret' } })
    fireEvent.click(screen.getByTestId('oidc-save'))
    await waitFor(() => { expect(api.writes).toHaveLength(1) })
    expect(api.writes[0].body).toMatchObject({ provider_url: 'https://other-idp.example.test', client_secret: 'neues-secret' })
  })

  // Review round 3: the text comes from the answer's `code`, translated — not
  // the server's fixed German message.
  it.each([
    ['reauth_totp_setup_required', new ForbiddenError('Server-Text', 'reauth_totp_setup_required'), 'settingsPage.oidcErr_reauth_totp_setup_required'],
    ['reauth_relogin_required', new ForbiddenError('Server-Text', 'reauth_relogin_required'), 'settingsPage.oidcErr_reauth_relogin_required'],
    ['reauth_required', new ForbiddenError('Server-Text', 'reauth_required'), 'settingsPage.oidcErr_reauth_required'],
    ['oidc_secret_required', new ApiError('Server-Text', 422, 'oidc_secret_required'), 'settingsPage.oidcErr_oidc_secret_required'],
    ['ADMIN_VALIDATION_ERROR', new ApiError('Server-Text', 422, 'ADMIN_VALIDATION_ERROR'), 'settingsPage.oidcErr_invalid_url'],
    ['oidc_config_conflict', new ApiError('Server-Text', 409, 'oidc_config_conflict'), 'settingsPage.oidcErr_oidc_config_conflict'],
    ['reauth_unavailable', new ApiError('Server-Text', 503, 'reauth_unavailable'), 'settingsPage.oidcErr_reauth_unavailable'],
    ['429', new RateLimitedError(900), 'settingsPage.oidcErr_reauth_locked'],
    ['MFA_RELOGIN_REQUIRED', new ForbiddenError('Server-Text', 'MFA_RELOGIN_REQUIRED'), 'errors.MFA_RELOGIN_REQUIRED'],
    ['unbekannt', new ApiError('Server-Text', 500, 'ADMIN_OIDC_ERROR'), 'settingsPage.oidcErr_generic'],
  ])('zeigt die Ablehnung des Servers übersetzt (%s)', async (_name, err, key) => {
    api.putError = err
    renderAccessTab()
    fireEvent.change(await screen.findByTestId('oidc-reauth-password'), { target: { value: 'x' } })
    fireEvent.click(screen.getByTestId('oidc-save'))
    const shown = await screen.findByTestId('oidc-error')
    expect(shown).toHaveTextContent(i18n.t(key))
    expect(shown).not.toHaveTextContent('Server-Text')
  })

  it('übersetzt in jeder Sprache (en)', async () => {
    await i18n.changeLanguage('en')
    try {
      api.putError = new ForbiddenError('Server-Text', 'reauth_relogin_required')
      renderAccessTab()
      fireEvent.change(await screen.findByTestId('oidc-reauth-password'), { target: { value: 'x' } })
      fireEvent.click(screen.getByTestId('oidc-save'))
      expect(await screen.findByTestId('oidc-error')).toHaveTextContent('sign out and sign in again')
    } finally {
      await i18n.changeLanguage('de')
    }
  })
})
