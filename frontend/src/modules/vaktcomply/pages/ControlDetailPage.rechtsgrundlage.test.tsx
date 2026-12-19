/**
 * FA-06: Die Detailansicht zeigt die Rechtsgrundlage einer Kontrolle
 * (heute nur NIS2: NIS2-RL · BSIG n.F. · DVO-Anhang), sonst keine Zeile.
 */
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import i18n from '../../../i18n'
import ControlDetailPage from './ControlDetailPage'
import { signInAs } from '../../../test-utils/signInAs'
import type { Control } from '../types'

const SOURCE = 'NIS2-RL Art. 23 Abs. 4 lit. a · BSIG § 32 Abs. 1 Nr. 1 · Orientierung: DVO (EU) 2024/2690 Anhang Nr. 3'

let mockControl: Control

vi.mock('../hooks/useControls', () => ({
  useControl: () => ({ data: mockControl, isLoading: false }),
  useAddEvidence: () => ({ mutate: vi.fn(), isPending: false }),
  useUploadEvidence: () => ({ mutate: vi.fn(), isPending: false }),
  useCollectEvidence: () => ({ mutate: vi.fn(), isPending: false }),
  useExportControl: () => () => {},
  useUpdateControl: () => ({ mutate: vi.fn(), isPending: false }),
}))

vi.mock('../hooks/useEvidence', () => ({
  useEvidence: () => ({ data: [], isLoading: false }),
  useReviewEvidence: () => ({ mutate: vi.fn(), isPending: false }),
}))

vi.mock('../hooks/useFrameworks', () => ({
  useFrameworkControls: () => ({ data: [], isLoading: false }),
  useFramework: () => ({ data: undefined }),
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
      <MemoryRouter initialEntries={['/vaktcomply/controls/ctrl-1?frameworkId=fw-1']}>
        <Routes>
          <Route path="/vaktcomply/controls/:id" element={<ControlDetailPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const label = () => i18n.t('vaktcomply.controlDetailPage.regulationSourceLabel')

beforeEach(() => {
  signInAs('SecurityAnalyst')
  mockControl = {
    id: 'ctrl-1', framework_id: 'fw-1', control_id: 'NIS2-B.5', title: 'Meldung an Behörde innerhalb 24 Stunden',
    description: '', domain: 'Incident Handling', status: 'missing', not_applicable: false,
  }
})

describe('ControlDetailPage — Rechtsgrundlage', () => {
  it('zeigt regulation_source mit Beschriftung', () => {
    mockControl.regulation_source = SOURCE
    renderPage()
    expect(screen.getByText(label())).toBeInTheDocument()
    expect(screen.getByText(SOURCE)).toBeInTheDocument()
  })

  it('zeigt keine Zeile ohne regulation_source', () => {
    renderPage()
    expect(screen.queryByText(label())).not.toBeInTheDocument()
  })
})
