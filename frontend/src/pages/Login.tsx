import { useState, useEffect, type FormEvent } from 'react'
import { useNavigate, useSearchParams, Link } from 'react-router-dom'
import { Spinner } from '../components/Spinner'
import { Building2, KeyRound } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { apiFetch, ApiError, setSessionId, setCsrfToken } from '../api/client'
import { useAuthStore } from '../shared/stores/auth'
import { useDemoMode } from '../shared/hooks/useDemoMode'
import { toast } from '../shared/hooks/useToast'
import { useFieldValidation, required, minLength, email as emailRule } from '../shared/hooks/useFieldValidation'
import { FieldError } from '../shared/components/FieldError'
import { Button } from '../components/ui/button'
import { Input } from '../components/ui/input'
import { Label } from '../components/ui/label'
import { Card, CardContent, CardHeader, CardTitle } from '../components/ui/card'

// Sprint 16 S16-2: Manual-Types ersetzt durch generierte Types aus
// backend/internal/shared/apidocs/openapi.yaml. Regenerieren via
// `npm run api-types` — Drift wird in CI via `npm run api-types:check`
// detektiert (siehe ADR-0017).
import type { components } from '../api/generated'
import type { ApiRequest } from '../api/contract'

type LoginResponse = components['schemas']['LoginResponse']
type SSOMethodsResponse = components['schemas']['SSOMethodsResponse']

type DemoRole = { label: string; role: 'admin' | 'analyst' }

/**
 * Backup codes as auth.GenerateBackupCodes() issues them: two groups of four
 * uppercase hex digits joined by a dash (`hex1 + "-" + hex2`, backend/internal/
 * auth/totp.go:52-54). The dash is accepted optionally here because people
 * retype these from paper; everything else about the string is the secret.
 */
const BACKUP_CODE_RE = /^[0-9A-F]{4}-?[0-9A-F]{4}$/

type DemoErrorKey = 'auth.demoBusy' | 'auth.demoUnavailable'

/**
 * Which message a failed demo start shows. 503 means the instance holds as
 * many demo sessions as it allows (VAKT_DEMO_MAX_ORGS) — that is "come back in
 * a few minutes", not "the demo is broken".
 */
export function demoErrorKey(err: unknown): DemoErrorKey {
  return err instanceof ApiError && err.status === 503 ? 'auth.demoBusy' : 'auth.demoUnavailable'
}

/**
 * Every code the server may put into /login?error=… (story sso-lauffaehig,
 * table 5.8) and the text it shows. The saml_* codes stay as the wiki documents
 * them. A code not in this table shows auth.ssoError.sso_failed (G-17).
 */
export const LOGIN_ERROR_KEYS: Readonly<Record<string, string>> = {
  sso_rate_limited: 'auth.ssoError.sso_rate_limited',
  sso_unavailable: 'auth.ssoError.sso_unavailable',
  sso_state_invalid: 'auth.ssoError.sso_state_invalid',
  sso_cancelled: 'auth.ssoError.sso_cancelled',
  sso_no_email: 'auth.ssoError.sso_no_email',
  sso_account_inactive: 'auth.ssoError.sso_account_inactive',
  sso_email_not_verified: 'auth.ssoError.sso_email_not_verified',
  sso_user_not_provisioned: 'auth.ssoError.sso_user_not_provisioned',
  sso_failed: 'auth.ssoError.sso_failed',
  saml_assertion_invalid: 'auth.samlAssertionInvalid',
  saml_missing_email: 'auth.samlMissingEmail',
  saml_user_not_provisioned: 'auth.samlUserNotProvisioned',
  saml_provision_failed: 'auth.samlProvisionFailed',
}

/**
 * R1-14cA-03 — build the /auth/2fa/login-verify body for whatever the user
 * typed into the second-factor field.
 *
 * The page used to send `{mfa_token, code}` unconditionally. The backend takes
 * EITHER `code` (a TOTP, validated against the shared secret) OR `backup_code`
 * (bcrypt-compared against the stored hashes) — see totp_handler.go:365-379 and
 * validateSecondFactor at :437. A backup code arriving in `code` therefore went
 * down the TOTP branch, failed ValidateTOTP and came back 422, every time.
 *
 * That made the backup codes unredeemable in exactly the situation they exist
 * for: the account settings page hands them out with the words "falls Sie
 * keinen Zugriff auf Ihre Authenticator-App haben". Whoever lost their device
 * was locked out. The documented fallback /auth/2fa/recovery is no way around
 * it either — it needs a full session, and at this point in the login there is
 * only an mfa_pending token.
 *
 * The two formats do not overlap: a TOTP is six digits, a backup code is eight
 * hex characters. Nothing here has to be guessed from context, so the user is
 * not asked to declare which kind of code they are holding.
 *
 * bcrypt compares the raw bytes, so the dash and the upper case travel with the
 * value rather than being normalised away for display.
 */
export function secondFactorBody(
  mfaToken: string,
  typed: string,
): ApiRequest<'/auth/2fa/login-verify', 'post'> {
  const value = typed.trim()
  const candidate = value.toUpperCase()
  if (BACKUP_CODE_RE.test(candidate)) {
    const backupCode = candidate.includes('-')
      ? candidate
      : `${candidate.slice(0, 4)}-${candidate.slice(4)}`
    return { mfa_token: mfaToken, backup_code: backupCode }
  }
  return { mfa_token: mfaToken, code: value }
}

export default function Login() {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const setAuth = useAuthStore((s) => s.setAuth)
  const isDemo = useDemoMode()
  const [email, setEmail] = useState('')
  const [ssoMethods, setSsoMethods] = useState<SSOMethodsResponse>({ oidc: false, saml: false })
  const [demoStarting, setDemoStarting] = useState<DemoRole['role'] | null>(null)
  const [demoError, setDemoError] = useState<DemoErrorKey | null>(null)

  // Demo roles are static — no need to fetch /demo/start on mount any more.
  // The actual session is created server-side when the user clicks the role
  // button (audit F041: password never enters the DOM).
  const demoRoles: DemoRole[] = [
    { label: 'Admin', role: 'admin' },
    { label: 'Analyst', role: 'analyst' },
  ]

  useEffect(() => {
    document.title = isDemo ? 'Vakt Demo' : 'Vakt'
  }, [isDemo])

  // story sso-lauffaehig G-1/G-2/C-11: the buttons follow GET /auth/sso/methods,
  // which already accounts for licence, demo mode and configuration. Community
  // gets both false, so it never sees a button that would end in an error.
  useEffect(() => {
    apiFetch<SSOMethodsResponse>('/auth/sso/methods')
      .then((data) => { setSsoMethods({ oidc: data.oidc, saml: data.saml }) })
      .catch(() => { /* no answer: the button stays hidden */ })
  }, [])

  async function handleDemoLogin(role: DemoRole['role']) {
    setDemoStarting(role)
    setDemoError(null)
    try {
      const data = await apiFetch<LoginResponse>('/demo/login', {
        method: 'POST',
        body: JSON.stringify({ role }),
      })
      setAuth(data.user)
      if ('session_id' in data && typeof data.session_id === 'string') {
        setSessionId(data.session_id)
      }
      setCsrfToken(data.csrf_token)
      navigate('/')
    } catch (err) {
      const key = demoErrorKey(err)
      setDemoError(key)
      toast(t(key), { variant: 'error', duration: 10000 })
    } finally {
      setDemoStarting(null)
    }
  }

  const [searchParams, setSearchParams] = useSearchParams()

  const [password, setPassword] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(false)
  // S124-1: second-stage MFA. mfaToken is set once the password step returns
  // mfa_required; the UI then asks for the TOTP/backup code.
  const [mfaToken, setMfaToken] = useState<string | null>(null)
  const [mfaCode, setMfaCode] = useState('')

  // story sso-lauffaehig G-15/G-17: the SSO routes end every failure with a
  // redirect to /login?error=<code>. Show the translated text inline and drop
  // the parameter so a reload does not show it again. An unknown code gets the
  // general sso_failed text — the raw value from the URL is never displayed.
  useEffect(() => {
    const code = searchParams.get('error')
    if (!code) return
    const key = Object.prototype.hasOwnProperty.call(LOGIN_ERROR_KEYS, code)
      ? LOGIN_ERROR_KEYS[code]
      : 'auth.ssoError.sso_failed'
    setError(t(key))
    const next = new URLSearchParams(searchParams)
    next.delete('error')
    setSearchParams(next, { replace: true })
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  const emailValidation = useFieldValidation(email, [required, emailRule])
  const passwordValidation = useFieldValidation(password, [required, minLength(10)])

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    if (emailValidation.error || passwordValidation.error || !email || !password) return
    setError(null)
    setLoading(true)
    try {
      const data = await apiFetch<LoginResponse>('/auth/login', {
        method: 'POST',
        body: JSON.stringify({ email, password }),
      })
      // S124-1: two-stage login. When the account has MFA enabled the password
      // yields no session — only a short-lived mfa_token. Switch to the code step.
      if (data.mfa_required && data.mfa_token) {
        setMfaToken(data.mfa_token)
        setLoading(false)
        return
      }
      finishLogin(data)
    } catch (err) {
      setError(err instanceof Error ? err.message : t('auth.loginFailed'))
    } finally {
      setLoading(false)
    }
  }

  function finishLogin(data: LoginResponse) {
    setAuth(data.user)
    if ('session_id' in data && typeof data.session_id === 'string') {
      setSessionId(data.session_id)
    }
    setCsrfToken(data.csrf_token)
    navigate('/')
  }

  async function handleMfaSubmit(e: FormEvent) {
    e.preventDefault()
    if (!mfaCode || !mfaToken) return
    setError(null)
    setLoading(true)
    try {
      const data = await apiFetch<LoginResponse>('/auth/2fa/login-verify', {
        method: 'POST',
        body: JSON.stringify(secondFactorBody(mfaToken, mfaCode)),
      })
      finishLogin(data)
    } catch (err) {
      setError(err instanceof Error ? err.message : t('auth.mfaInvalidCode'))
    } finally {
      setLoading(false)
    }
  }

  return (
    <div className="min-h-screen flex items-center justify-center bg-bg p-4">
      <a
        href="#login-main"
        className="sr-only focus:not-sr-only focus:absolute focus:top-4 focus:left-4 z-50 bg-background px-4 py-2 rounded-lg border font-medium"
      >
        {t('nav.skipToContent')}
      </a>
      <main id="login-main" className="w-full max-w-sm space-y-4">
        <Card>
          <CardHeader>
            <div className="flex items-center gap-2.5 mb-2">
              <img src="/logo.svg" alt="Vakt" className="w-9 h-9 shrink-0" />
              <div>
                <span className="font-semibold text-[16px] text-brand">Vakt</span>
                <p className="text-xs text-secondary mt-0.5">Security & Compliance Platform</p>
              </div>
            </div>
            <CardTitle>{t('auth.signIn')}</CardTitle>
          </CardHeader>
          <CardContent>
            {mfaToken ? (
              // S124-1: second-stage MFA prompt (shown after a correct password on
              // an MFA-enabled account). No session exists until the code verifies.
              <form onSubmit={(e) => { void handleMfaSubmit(e) }} className="space-y-4">
                <p className="text-sm text-secondary">{t('auth.mfaPrompt')}</p>
                <div className="space-y-1">
                  <Label htmlFor="mfa-code">{t('auth.mfaCodeLabel')}</Label>
                  {/* inputMode is "text", not "numeric": a backup code is hex
                      with a dash and cannot be typed on a numeric keypad. */}
                  <Input
                    id="mfa-code"
                    type="text"
                    inputMode="text"
                    autoComplete="one-time-code"
                    autoCapitalize="characters"
                    spellCheck={false}
                    value={mfaCode}
                    onChange={(e) => { setMfaCode(e.target.value) }}
                    placeholder="123456"
                    required
                    autoFocus
                    aria-invalid={!!error}
                    aria-describedby="mfa-code-hint"
                  />
                  <p id="mfa-code-hint" className="text-xs text-secondary">
                    {t('auth.mfaBackupHint')}
                  </p>
                </div>
                {error && (
                  <p id="login-error" role="alert" className="text-sm text-red-600">{error}</p>
                )}
                <Button type="submit" className="w-full" disabled={loading || !mfaCode}>
                  {loading ? <Spinner /> : t('auth.mfaVerify')}
                </Button>
                <button
                  type="button"
                  className="text-xs text-secondary hover:underline w-full text-center"
                  onClick={() => { setMfaToken(null); setMfaCode(''); setError(null) }}
                >
                  {t('auth.mfaBack')}
                </button>
              </form>
            ) : (
            <form onSubmit={(e) => { void handleSubmit(e) }} className="space-y-4">
              {/* WCAG 3.3.2: required attribute + aria-required communicates required fields */}
              <div className="space-y-1">
                <Label htmlFor="email">{t('auth.emailLabel')}</Label>
                <Input
                  id="email"
                  type="email"
                  value={email}
                  onChange={(e) => { setEmail(e.target.value); }}
                  placeholder={t('auth.emailPlaceholder')}
                  required
                  aria-required="true"
                  aria-describedby={error ? 'login-error' : undefined}
                  aria-invalid={!!error || !!emailValidation.error}
                  autoFocus
                />
                <FieldError error={emailValidation.error} />
              </div>
              <div className="space-y-1">
                <Label htmlFor="password">{t('auth.passwordLabel')}</Label>
                <Input
                  id="password"
                  type="password"
                  value={password}
                  onChange={(e) => { setPassword(e.target.value); }}
                  required
                  aria-required="true"
                  aria-describedby={error ? 'login-error' : undefined}
                  aria-invalid={!!error || !!passwordValidation.error}
                />
                <FieldError error={passwordValidation.error} />
                <div className="text-right">
                  <Link
                    to="/auth/forgot-password"
                    className="text-xs text-secondary hover:text-primary hover:underline"
                  >
                    {t('auth.forgotPassword')}
                  </Link>
                </div>
              </div>
              {/* WCAG 3.3.1 + 4.1.3: role="alert" announces errors immediately to screen readers */}
              {error && <p id="login-error" role="alert" aria-live="assertive" className="text-sm text-red-600">{error}</p>}
              <Button type="submit" className="w-full" disabled={loading}>
                {loading ? t('auth.signingIn') : t('auth.signIn')}
              </Button>
            </form>
            )}

            {!mfaToken && (ssoMethods.oidc || ssoMethods.saml) && (
              <>
                <div className="relative my-4">
                  <div className="absolute inset-0 flex items-center">
                    <span className="w-full border-t border-border" />
                  </div>
                  <div className="relative flex justify-center text-xs">
                    <span className="bg-card px-2 text-secondary">{t('auth.orSeparator')}</span>
                  </div>
                </div>
                <div className="space-y-2">
                  {/* S121-F1 (F2-UI): /auth/sso is not a route — the OIDC entry point
                      is the backend redirect endpoint GET /api/v1/auth/oidc/initiate. */}
                  {ssoMethods.oidc && (
                    <a
                      href="/api/v1/auth/oidc/initiate"
                      className="flex items-center justify-center gap-2 w-full rounded-md border border-border bg-surface px-4 py-2 text-sm font-medium text-primary hover:bg-muted transition-colors"
                    >
                      {/* WCAG 1.1.1: icon is decorative, link text names the element */}
                      <Building2 className="w-4 h-4 shrink-0" aria-hidden="true" />
                      {t('auth.ssoButton')}
                    </a>
                  )}
                  {/* story sso-lauffaehig C-1/C-2: a plain link, so the browser
                      follows the backend's 302 to the IdP. */}
                  {ssoMethods.saml && (
                    <a
                      href="/api/v1/auth/saml/initiate"
                      className="flex items-center justify-center gap-2 w-full rounded-md border border-border bg-surface px-4 py-2 text-sm font-medium text-primary hover:bg-muted transition-colors"
                    >
                      <KeyRound className="w-4 h-4 shrink-0" aria-hidden="true" />
                      {t('auth.samlButton')}
                    </a>
                  )}
                </div>
              </>
            )}
          </CardContent>
        </Card>

        {isDemo && (
          <>
            <Card className="border-brand/30 bg-brand/5">
              <CardContent className="pt-4 pb-4 space-y-3">
                <p className="text-xs font-semibold text-brand uppercase tracking-wide">{t('auth.demoCredentials')}</p>
                <p className="text-xs text-secondary">{t('auth.demoHint')}</p>
                {demoRoles.map((r) => (
                  <button
                    key={r.role}
                    type="button"
                    onClick={() => { void handleDemoLogin(r.role) }}
                    disabled={demoStarting !== null}
                    className="w-full text-left rounded-md border border-border bg-surface px-3 py-2 hover:bg-muted transition-colors disabled:opacity-60 disabled:cursor-wait flex items-center justify-between"
                  >
                    <span className="text-xs font-medium">{r.label}</span>
                    {demoStarting === r.role && <Spinner size="sm" className="w-3.5 h-3.5" />}
                  </button>
                ))}
                {demoError && (
                  <div className="space-y-1.5">
                    <p className="text-xs text-red-500">{t(demoError)}</p>
                    <a
                      href="https://github.com/norvik-ops/vakt/blob/main/docs/guides/getting-started.md"
                      target="_blank"
                      rel="noopener noreferrer"
                      className="text-xs text-brand underline hover:text-brand/80"
                    >
                      {t('auth.demoUnavailableInstall')}
                    </a>
                  </div>
                )}
              </CardContent>
            </Card>

            <div className="rounded-lg border border-amber-500/50 bg-amber-500/20 px-3 py-2.5 text-center">
              <p className="text-xs font-semibold text-amber-400 uppercase tracking-wide">Demo-Umgebung</p>
              <p className="text-[11px] text-amber-300/80 mt-1">
                {t('auth.demoDisclaimer')}
              </p>
            </div>
          </>
        )}
      </main>
    </div>
  )
}
