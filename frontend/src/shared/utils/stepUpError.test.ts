import { describe, it, expect } from 'vitest'
import { ApiError, ForbiddenError } from '../../api/client'
import { stepUpErrorKey } from './stepUpError'
import de from '../../i18n/locales/de.json'
import en from '../../i18n/locales/en.json'
import fr from '../../i18n/locales/fr.json'
import nl from '../../i18n/locales/nl.json'

const CODES = ['MFA_NOT_CONFIGURED', 'MFA_RELOGIN_REQUIRED', 'MFA_TOTP_NEWER_THAN_KEY', 'MFA_ROTATED_KEY_NOT_ACCEPTED']

describe('stepUpErrorKey', () => {
  it.each(CODES)('ordnet %s seinem Schlüssel zu', (code) => {
    expect(stepUpErrorKey(new ForbiddenError('server text', code))).toBe(`errors.${code}`)
  })

  it('ignoriert andere Fehler', () => {
    expect(stepUpErrorKey(new ForbiddenError('x', 'reauth_required'))).toBeUndefined()
    expect(stepUpErrorKey(new ApiError('x', 500))).toBeUndefined()
    expect(stepUpErrorKey(new Error('x'))).toBeUndefined()
  })

  it.each([['de', de], ['en', en], ['fr', fr], ['nl', nl]] as const)('%s hat einen Text je Code', (_lang, locale) => {
    const errors = (locale as unknown as { errors: Record<string, unknown> }).errors
    for (const code of CODES) {
      expect(errors[code], code).toBeTruthy()
    }
  })
})
