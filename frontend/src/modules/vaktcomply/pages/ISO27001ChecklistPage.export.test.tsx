import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'

import ISO27001ChecklistPage from './ISO27001ChecklistPage'
import { useDownloadFrameworkPDF } from '../hooks/useFrameworks'

/**
 * Codex-Kernwege 2026-12-22, Befund 3 und 6 (Kernweg 9).
 *
 * Befund 3: Der Knopf „Audit-Paket exportieren (ZIP)“ der ISO-Seite rief
 * /frameworks/:id/audit-package.zip — ohne hochgeladene Belegdateien. Er muss den
 * Haupt-Export /vaktcomply/export/audit-package rufen, den Kernweg 9 prüft.
 *
 * Befund 6: Die Download-Hooks prüften res.ok nicht. Eine 402-Antwort (Pro fehlt)
 * wurde als .zip/.pdf gespeichert. Jetzt: kein Download, Lizenz-Sperre sichtbar.
 */

const toastMock = vi.fn()
vi.mock('../../../shared/hooks/useToast', () => ({
  toast: (...args: unknown[]) => { toastMock(...args) },
}))

vi.mock('../hooks/useFrameworks', async (importActual) => ({
  ...(await importActual<typeof import('../hooks/useFrameworks')>()),
  useFrameworks: () => ({ data: [{ id: 'fw-iso-0001', name: 'ISO 27001' }] }),
}))

const origCreateObjectURL = URL.createObjectURL.bind(URL)
const origRevokeObjectURL = URL.revokeObjectURL.bind(URL)
let fetchMock: ReturnType<typeof vi.fn<typeof fetch>>
let clickSpy: ReturnType<typeof vi.spyOn>
let createObjectURLMock: ReturnType<typeof vi.fn>

function respond(status: number, body: BodyInit, contentType: string) {
  fetchMock.mockImplementation(() =>
    Promise.resolve(new Response(body, { status, headers: { 'Content-Type': contentType } })),
  )
}

const locked402 = JSON.stringify({
  error: 'feature_not_available',
  message: 'This feature requires Vakt Pro.',
  feature: 'audit_pdf',
})

function renderPage() {
  render(<MemoryRouter><ISO27001ChecklistPage /></MemoryRouter>)
}

beforeEach(() => {
  toastMock.mockReset()
  fetchMock = vi.fn<typeof fetch>()
  vi.stubGlobal('fetch', fetchMock)
  createObjectURLMock = vi.fn(() => 'blob:stub')
  URL.createObjectURL = createObjectURLMock as unknown as typeof URL.createObjectURL
  URL.revokeObjectURL = () => { /* nichts freizugeben */ }
  clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => { /* keine Navigation in jsdom */ })
})

afterEach(() => {
  URL.createObjectURL = origCreateObjectURL
  URL.revokeObjectURL = origRevokeObjectURL
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('ISO-27001-Seite: Audit-Paket-Export (Befund 3)', () => {
  it('sagt sichtbar, dass das Paket alle aktiven Frameworks enthält', () => {
    renderPage()
    const button = screen.getByRole('button', { name: 'Audit-Paket exportieren (ZIP, alle Frameworks)' })
    const hint = screen.getByText(/enthält alle aktiven Frameworks samt hochgeladener Belegdateien/)
    expect(hint).toBeVisible()
    expect(button.getAttribute('aria-describedby')).toBe(hint.id)
  })

  it('ruft den Haupt-Export mit Belegdateien, nicht den Framework-Export', async () => {
    respond(200, new Blob(['PK']), 'application/zip')
    renderPage()
    fireEvent.click(screen.getByRole('button', { name: /Audit-Paket exportieren/ }))

    await waitFor(() => { expect(clickSpy).toHaveBeenCalledTimes(1) })
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(fetchMock.mock.calls[0][0]).toBe('/api/v1/vaktcomply/export/audit-package')
    expect(toastMock).not.toHaveBeenCalled()
  })

  it('speichert bei einem Serverfehler nichts und meldet den Fehler', async () => {
    respond(500, JSON.stringify({ error: 'export failed' }), 'application/json')
    renderPage()
    fireEvent.click(screen.getByRole('button', { name: /Audit-Paket exportieren/ }))

    await waitFor(() => { expect(toastMock).toHaveBeenCalledWith('export failed', 'error') })
    expect(createObjectURLMock).not.toHaveBeenCalled()
    expect(clickSpy).not.toHaveBeenCalled()
  })
})

describe('ISO-27001-Seite: Lizenz-Sperre statt kaputter Datei (Befund 6)', () => {
  it('SoA-Export mit 402: kein Download, Pro-Sperre wird angezeigt', async () => {
    respond(402, locked402, 'application/json')
    renderPage()
    expect(screen.queryByTestId('feature-lock-pro')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /SoA exportieren/ }))

    expect(await screen.findByTestId('feature-lock-pro')).toBeInTheDocument()
    expect(fetchMock.mock.calls[0][0]).toBe('/api/v1/vaktcomply/frameworks/fw-iso-0001/soa.pdf')
    expect(createObjectURLMock).not.toHaveBeenCalled()
    expect(clickSpy).not.toHaveBeenCalled()
    expect(toastMock).not.toHaveBeenCalled()
  })

  it('Framework-PDF ohne Seiten-Sperre: 402 ergibt Lizenz-Toast und keinen Download', async () => {
    respond(402, locked402, 'application/json')
    const ok = await useDownloadFrameworkPDF()('fw-iso-0001', 'ISO 27001')

    expect(ok).toBe(false)
    expect(fetchMock.mock.calls[0][0]).toBe('/api/v1/vaktcomply/frameworks/fw-iso-0001/export-pdf')
    expect(createObjectURLMock).not.toHaveBeenCalled()
    expect(clickSpy).not.toHaveBeenCalled()
    expect(toastMock).toHaveBeenCalledTimes(1)
    expect(toastMock.mock.calls[0][1]).toBe('error')
    // Nicht der rohe Fehlerschlüssel aus dem 402-Body.
    expect(toastMock.mock.calls[0][0]).not.toBe('feature_not_available')
  })
})
