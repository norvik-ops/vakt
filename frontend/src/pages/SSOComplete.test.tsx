import { describe, it, expect, beforeEach } from 'vitest'
import { render, screen, waitFor, act } from '@testing-library/react'
import { MemoryRouter, Routes, Route, useLocation } from 'react-router-dom'
import SSOComplete from './SSOComplete'
import { useAuthStore } from '../shared/stores/auth'

/**
 * Story sso-lauffaehig G-5: /auth/sso-complete waits for the /auth/me result
 * the SPA start already fetches (hydrate), then goes to / with a user and to
 * /login?error=sso_failed without one. It never decides while hydrating.
 */

let lastLocation = ''
function LocationProbe() {
  const loc = useLocation()
  lastLocation = loc.pathname + loc.search
  return null
}

function PageWithProbe() {
  return (
    <>
      <SSOComplete />
      <LocationProbe />
    </>
  )
}

function renderPage() {
  return render(
    <MemoryRouter initialEntries={['/auth/sso-complete']}>
      <Routes>
        <Route path="/auth/sso-complete" element={<PageWithProbe />} />
        <Route path="/" element={<LocationProbe />} />
        <Route path="/login" element={<LocationProbe />} />
      </Routes>
    </MemoryRouter>,
  )
}

describe('SSOComplete', () => {
  beforeEach(() => {
    lastLocation = ''
    useAuthStore.setState({ user: null, hydrating: true })
  })

  it('waits while /auth/me is still loading', () => {
    renderPage()
    expect(screen.getByRole('status')).toBeTruthy()
    expect(lastLocation).toBe('/auth/sso-complete')
  })

  it('goes to the dashboard once the session is known', async () => {
    renderPage()
    act(() => {
      useAuthStore.setState({
        user: { id: 'u1', email: 'kim@example.com', display_name: 'Kim', roles: ['Viewer'] },
        hydrating: false,
      })
    })
    await waitFor(() => { expect(lastLocation).toBe('/'); })
  })

  it('goes to /login?error=sso_failed when /auth/me found no session', async () => {
    renderPage()
    act(() => {
      useAuthStore.setState({ user: null, hydrating: false })
    })
    await waitFor(() => { expect(lastLocation).toBe('/login?error=sso_failed'); })
  })
})
