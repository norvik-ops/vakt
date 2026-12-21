/**
 * Audit-Log nur für Admin, AuditorReadOnly und InternalAuditor — dieselben Rollen,
 * die GET /audit-log auf dem Server zulässt (audit.ReadRoles). Viewer und
 * SecurityAnalyst sehen die Sperrseite, und es geht keine Anfrage raus, die der
 * Server ohnehin mit 403 beantworten würde.
 */
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import i18n from '../i18n'
import AuditLogPage from './AuditLogPage'
import { signInAs } from '../test-utils/signInAs'

const calls = vi.hoisted(() => ({ paths: [] as string[] }))

vi.mock('../api/client', async (orig) => {
  const real = await orig<typeof import('../api/client')>()
  return {
    ...real,
    apiFetch: (path: string) => {
      calls.paths.push(path)
      return Promise.resolve({ entries: [], total: 0 })
    },
    registerUnauthorizedHandler: vi.fn(),
  }
})

type Role = 'Admin' | 'SecurityAnalyst' | 'Viewer' | 'AuditorReadOnly' | 'InternalAuditor'

function renderPage(role: Role) {
  signInAs(role)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/settings/audit-log']}>
        <AuditLogPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('Audit-Log — Zugriff nach Rolle', () => {
  beforeEach(() => { calls.paths = [] })

  it.each<Role>(['Admin', 'AuditorReadOnly', 'InternalAuditor'])('%s sieht das Audit-Log', async (role) => {
    renderPage(role)
    await waitFor(() => { expect(calls.paths.some((p) => p.startsWith('/audit-log'))).toBe(true) })
    expect(screen.queryByText(i18n.t('auditLog.noAccess'))).not.toBeInTheDocument()
  })

  it.each<Role>(['Viewer', 'SecurityAnalyst'])('%s sieht die Sperrseite und fragt nicht an', async (role) => {
    renderPage(role)
    expect(await screen.findByText(i18n.t('auditLog.noAccess'))).toBeInTheDocument()
    expect(calls.paths.filter((p) => p.startsWith('/audit-log'))).toHaveLength(0)
  })
})
