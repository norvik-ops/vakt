/**
 * Off-Site-Backup-Ziel SFTP: Der Host-Schlüssel des Servers ist Pflicht.
 * Ohne ihn prüft rclone den Server nicht, und wer sich dazwischenschaltet,
 * bekommt das SFTP-Passwort. Das Formular zeigt das Feld, speichert ohne
 * Schlüssel nicht und schickt den eingetragenen Schlüssel mit. Eine Ablehnung
 * durch den Server (z. B. Fingerprint statt Schlüssel) steht sichtbar da.
 */
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import i18n from '../../../i18n'
import Settings from './Settings'
import { signInAs } from '../../../test-utils/signInAs'

const api = vi.hoisted(() => ({
  puts: [] as Array<Record<string, unknown>>,
  putError: null as Error | null,
}))

vi.mock('../../../api/client', async (orig) => {
  const real = await orig<typeof import('../../../api/client')>()
  return {
    ...real,
    apiFetch: (path: string, init?: RequestInit) => {
      if (path === '/license') return Promise.resolve({ tier: 'community', is_pro: false, features: [] })
      if (path === '/admin/org/backup-dest') {
        if (init?.method === 'PUT') {
          api.puts.push(JSON.parse(init.body as string) as Record<string, unknown>)
          return api.putError ? Promise.reject(api.putError) : Promise.resolve(undefined)
        }
        // Bestehendes SFTP-Ziel aus der Zeit vor dem Pflichtfeld: kein Schlüssel.
        return Promise.resolve({
          type: 'sftp', url: '', user: 'backup', remote_path: '/vakt', has_pass: true,
          endpoint: '', bucket: '', prefix: '', access_key: '', has_secret_key: false,
          host: 'backup.example.com', port: 22, host_key: '', cmd: '',
        })
      }
      return Promise.resolve({})
    },
    registerUnauthorizedHandler: vi.fn(),
  }
})

function renderSystemTab() {
  signInAs('Admin')
  // Die Registerkarte kommt aus dem URL-Hash (Deep-Link #system).
  window.history.replaceState(null, '', '/settings#system')
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/settings']}>
        <Settings />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const KEY = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl'

describe('Backup-Ziel SFTP — Host-Schlüssel ist Pflicht', () => {
  beforeEach(() => {
    api.puts = []
    api.putError = null
  })

  it('zeigt das Feld und speichert ohne Schlüssel nicht', async () => {
    renderSystemTab()
    const field = await screen.findByTestId('backup-dest-host-key')
    expect(field).toHaveValue('')
    fireEvent.click(screen.getByTestId('backup-dest-save'))
    expect(await screen.findByText(i18n.t('settingsPage.backupDestHostKeyRequired'))).toBeInTheDocument()
    expect(api.puts).toHaveLength(0)
  })

  it('schickt den eingetragenen Schlüssel mit', async () => {
    renderSystemTab()
    fireEvent.change(await screen.findByTestId('backup-dest-host-key'), { target: { value: `backup.example.com ${KEY}` } })
    fireEvent.click(screen.getByTestId('backup-dest-save'))
    await waitFor(() => { expect(api.puts).toHaveLength(1) })
    expect(api.puts[0]).toMatchObject({ type: 'sftp', host: 'backup.example.com', host_key: `backup.example.com ${KEY}` })
  })

  it('zeigt die Ablehnung des Servers an', async () => {
    api.putError = new Error('sftp host key is a fingerprint, the public key is required')
    renderSystemTab()
    fireEvent.change(await screen.findByTestId('backup-dest-host-key'), { target: { value: 'SHA256:abc' } })
    fireEvent.click(screen.getByTestId('backup-dest-save'))
    expect(await screen.findByRole('alert')).toHaveTextContent('fingerprint')
  })
})
