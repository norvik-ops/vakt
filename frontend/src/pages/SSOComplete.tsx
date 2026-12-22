import { useEffect } from 'react'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { Spinner } from '../components/Spinner'
import { useAuthStore } from '../shared/stores/auth'

/**
 * Landing page after a successful SSO login (story sso-lauffaehig, G-5).
 *
 * The server set the session cookies on the redirect from the identity
 * provider and sent the browser here. The page is static on purpose: on this
 * first top-level load the SameSite=Strict cookies often do not travel with
 * the page request (cookie PoC, ADR-0103), but they do travel with fetch.
 *
 * The SPA start already calls GET /auth/me (main.tsx → hydrate, which also
 * stores the CSRF token). This page waits for that result instead of issuing
 * a second call: a user means the login worked, no user means it did not.
 */
export default function SSOComplete() {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const hydrating = useAuthStore((s) => s.hydrating)
  const user = useAuthStore((s) => s.user)

  useEffect(() => {
    if (hydrating) return
    navigate(user ? '/' : '/login?error=sso_failed', { replace: true })
  }, [hydrating, user, navigate])

  return (
    <div className="flex min-h-screen items-center justify-center gap-3" role="status" aria-live="polite">
      <Spinner />
      <span className="text-sm text-muted-foreground">{t('auth.ssoCompleting')}</span>
    </div>
  )
}
