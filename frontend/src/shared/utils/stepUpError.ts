import type { components } from '../../api/generated'
import { ApiError, ForbiddenError } from '../../api/client'

/**
 * The 403 codes of the MFA step-up for sensitive actions (openapi.yaml
 * MFAStepUpErrorCode). The server sends an English sentence; the page shows its
 * own translated one, chosen by `code`.
 */
export type StepUpErrorCode = components['schemas']['MFAStepUpErrorCode']

const STEP_UP_KEYS: Record<StepUpErrorCode, string> = {
  MFA_NOT_CONFIGURED: 'errors.MFA_NOT_CONFIGURED',
  MFA_RELOGIN_REQUIRED: 'errors.MFA_RELOGIN_REQUIRED',
  MFA_TOTP_NEWER_THAN_KEY: 'errors.MFA_TOTP_NEWER_THAN_KEY',
  MFA_ROTATED_KEY_NOT_ACCEPTED: 'errors.MFA_ROTATED_KEY_NOT_ACCEPTED',
}

/** The i18n key for a step-up refusal, or undefined for any other error. */
export function stepUpErrorKey(err: unknown): string | undefined {
  const code = err instanceof ForbiddenError || err instanceof ApiError ? err.code : undefined
  if (code === undefined || !(code in STEP_UP_KEYS)) return undefined
  return STEP_UP_KEYS[code as StepUpErrorCode]
}
