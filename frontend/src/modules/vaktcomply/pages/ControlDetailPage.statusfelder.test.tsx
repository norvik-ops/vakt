/**
 * Reifegrad und Verantwortlicher schicken keine Statusfelder (Review PR #254).
 *
 * Vorher rechneten handleOwnerSave und handleMaturityChange manual_status aus dem
 * wirksamen Status zurück. Bei manual_status='not_implemented' (Sammeländerung)
 * oder 'partial' (NIS2-Assistent) wich das vom gespeicherten Wert ab; das Backend
 * wertete es bei Freigabepflicht als Statusänderung und antwortete 403. Seit die
 * Statusfelder im PATCH optional sind (fehlt = unverändert), lässt die Oberfläche
 * sie hier weg. Backend-Gegenstück: control_status_approval_real_test.go.
 */
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import i18n from '../../../i18n'
import ControlDetailPage from './ControlDetailPage'
import { signInAs } from '../../../test-utils/signInAs'
import type { Control, Framework } from '../types'

const CONTROL: Control = {
  id: 'ctrl-b1',
  framework_id: 'fw-x',
  control_id: 'B.1',
  title: 'Sammelweise auf nicht umgesetzt gesetzt',
  description: '',
  domain: 'B',
  status: 'missing',
  not_applicable: false,
  owner: 'Alt',
  maturity_score: 1,
}

const TISAX: Framework = {
  id: 'fw-x', org_id: 'org-1', name: 'TISAX', is_builtin: true, version: '2023',
  created_at: '2024-01-01T00:00:00Z',
}

let mockFramework: Framework | undefined
const updateMutate = vi.fn()

vi.mock('../hooks/useControls', () => ({
  useControl: () => ({ data: CONTROL, isLoading: false }),
  useAddEvidence: () => ({ mutate: vi.fn(), isPending: false }),
  useUploadEvidence: () => ({ mutate: vi.fn(), isPending: false }),
  useCollectEvidence: () => ({ mutate: vi.fn(), isPending: false }),
  useExportControl: () => () => {},
  useUpdateControl: () => ({ mutate: updateMutate, isPending: false }),
}))

vi.mock('../hooks/useEvidence', () => ({
  useEvidence: () => ({ data: [], isLoading: false }),
  useReviewEvidence: () => ({ mutate: vi.fn(), isPending: false }),
}))

vi.mock('../hooks/useFrameworks', () => ({
  useFrameworkControls: () => ({ data: [], isLoading: false }),
  useFramework: () => ({ data: mockFramework }),
}))

vi.mock('../hooks/useTasks', () => ({
  useTasks: () => ({ data: [], isLoading: false }),
  useCreateTask: () => ({ mutate: vi.fn(), isPending: false }),
  useUpdateTask: () => ({ mutate: vi.fn(), isPending: false }),
  useDeleteTask: () => ({ mutate: vi.fn(), isPending: false }),
}))

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/vaktcomply/controls/ctrl-b1?frameworkId=fw-x']}>
        <Routes>
          <Route path="/vaktcomply/controls/:id" element={<ControlDetailPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const k = (key: string) => i18n.t(`vaktcomply.controlDetailPage.${key}`)

function expectNoStatusFields(payload: Record<string, unknown>) {
  expect(payload).not.toHaveProperty('not_applicable')
  expect(payload).not.toHaveProperty('reason')
  expect(payload).not.toHaveProperty('manual_status')
}

beforeEach(() => {
  updateMutate.mockReset()
  mockFramework = undefined
})

describe('ControlDetailPage — keine Statusfelder bei Reifegrad und Verantwortlichem', () => {
  it('handleOwnerSave schickt nur den Verantwortlichen', () => {
    signInAs('SecurityAnalyst')
    renderPage()
    fireEvent.click(screen.getByTitle(k('ownerLabel')))
    fireEvent.change(screen.getByPlaceholderText(k('ownerPlaceholder')), { target: { value: 'Erika Muster' } })
    fireEvent.click(screen.getByRole('button', { name: k('ownerSave') }))

    expect(updateMutate).toHaveBeenCalledTimes(1)
    const payload = updateMutate.mock.calls[0][0] as Record<string, unknown>
    expect(payload).toMatchObject({ controlId: 'ctrl-b1', owner: 'Erika Muster' })
    expectNoStatusFields(payload)
  })

  it('handleMaturityChange schickt nur den Reifegrad', () => {
    signInAs('SecurityAnalyst')
    mockFramework = TISAX
    renderPage()
    fireEvent.click(screen.getByTestId('maturity-radio-2'))

    expect(updateMutate).toHaveBeenCalledTimes(1)
    const payload = updateMutate.mock.calls[0][0] as Record<string, unknown>
    expect(payload).toMatchObject({ controlId: 'ctrl-b1', maturity_score: 2 })
    expectNoStatusFields(payload)
  })
})
