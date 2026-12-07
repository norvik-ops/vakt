import { describe, it, expect } from 'vitest'
import { demoErrorKey } from './Login'
import { ApiError } from '../api/client'

// A full demo instance answers POST /demo/login with 503 DEMO_CAPACITY_REACHED.
// The visitor must read "busy, try again in a few minutes", not "unavailable".
describe('demoErrorKey', () => {
  it('maps 503 (demo at capacity) to the busy message', () => {
    expect(demoErrorKey(new ApiError('Die Demo ist gerade ausgelastet.', 503))).toBe('auth.demoBusy')
  })

  it('keeps the generic message for every other failure', () => {
    expect(demoErrorKey(new ApiError('Interner Fehler', 500))).toBe('auth.demoUnavailable')
    expect(demoErrorKey(new Error('network'))).toBe('auth.demoUnavailable')
    expect(demoErrorKey(undefined)).toBe('auth.demoUnavailable')
  })
})
