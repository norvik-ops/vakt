/**
 * Die Auditor-Rollen lesen das Audit-Log, kommen aber nicht in die Administration,
 * wo Admins es finden. Für sie steht deshalb ein eigener Eintrag unter SYSTEM.
 * Viewer und SecurityAnalyst bekommen ihn nicht (Server: 403).
 */
import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, it, expect, vi } from 'vitest'
import { SidebarNav } from './SidebarNav'
import { signInAs } from '../../test-utils/signInAs'

vi.mock('react-i18next', () => ({
  useTranslation: () => ({ t: (k: string) => k }),
}))

type Role = 'Admin' | 'SecurityAnalyst' | 'Viewer' | 'AuditorReadOnly' | 'InternalAuditor'

const HOME = '/'

function renderNav(role: Role) {
  signInAs(role)
  return render(
    <MemoryRouter initialEntries={[HOME]}>
      <nav aria-label="Hauptnavigation">
        <SidebarNav
          pathname={HOME}
          collapsed={false}
          isUserPro={false}
          isAdminOrOwner={role === 'Admin'}
          overdueCount={0}
          autoEvidenceCount={0}
          pendingApprovalCount={0}
          onNavigate={() => undefined}
        />
      </nav>
    </MemoryRouter>,
  )
}

describe('SidebarNav — Audit-Log-Eintrag nach Rolle', () => {
  it.each<Role>(['AuditorReadOnly', 'InternalAuditor'])('%s bekommt den Eintrag', (role) => {
    renderNav(role)
    expect(screen.getByRole('link', { name: 'auditLog.title' })).toHaveAttribute('href', '/settings/audit-log')
  })

  it.each<Role>(['Viewer', 'SecurityAnalyst'])('%s bekommt ihn nicht', (role) => {
    renderNav(role)
    expect(screen.queryByRole('link', { name: 'auditLog.title' })).not.toBeInTheDocument()
  })

  it('Admin erreicht das Audit-Log über die Administration, ohne doppelten Eintrag', () => {
    renderNav('Admin')
    expect(screen.getByRole('link', { name: 'nav.administration' })).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'auditLog.title' })).not.toBeInTheDocument()
  })
})
