/**
 * Gesamt-Export nur für Admins: Der Server beantwortet GET /export für jede
 * andere Rolle mit 403. Die Karte „Daten exportieren“ in den Einstellungen
 * (Registerkarte Datenschutz) erscheint deshalb nur für Admins — sonst stünde
 * dort ein Knopf, der garantiert fehlschlägt.
 */
import { describe, it, expect, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import i18n from '../../../i18n'
import Settings from './Settings'
import { signInAs } from '../../../test-utils/signInAs'

vi.mock('../../../api/client', async (orig) => {
  const real = await orig<typeof import('../../../api/client')>()
  return {
    ...real,
    apiFetch: (path: string) => {
      if (path === '/license') return Promise.resolve({ tier: 'community', is_pro: false, features: [] })
      return Promise.resolve({})
    },
    registerUnauthorizedHandler: vi.fn(),
  }
})

type Role = 'Admin' | 'SecurityAnalyst' | 'Viewer' | 'AuditorReadOnly' | 'InternalAuditor'

function renderPrivacyTab(role: Role) {
  signInAs(role)
  window.history.replaceState(null, '', '/settings#privacy')
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/settings']}>
        <Settings />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('Gesamt-Export — Karte nur für Admins', () => {
  it('zeigt Admins den Export-Knopf', async () => {
    renderPrivacyTab('Admin')
    expect(await screen.findByText(i18n.t('settingsPage.exportData'))).toBeInTheDocument()
  })

  it.each<Role>(['Viewer', 'SecurityAnalyst', 'AuditorReadOnly', 'InternalAuditor'])(
    'zeigt %s keinen Export-Knopf',
    async (role) => {
      renderPrivacyTab(role)
      // Die Registerkarte ist gerendert (Nachbarkarte sichtbar), nur der Export fehlt.
      expect(await screen.findByText(i18n.t('settingsPage.retentionTitle'))).toBeInTheDocument()
      expect(screen.queryByText(i18n.t('settingsPage.exportData'))).not.toBeInTheDocument()
      expect(screen.queryByText(i18n.t('settingsPage.dataExportTitle'))).not.toBeInTheDocument()
    },
  )
})
