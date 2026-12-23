import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider, MutationCache } from '@tanstack/react-query'
import { RouterProvider } from 'react-router-dom'
import { router } from './router'
import { useThemeStore } from './shared/stores/theme'
import { useAuthStore } from './shared/stores/auth'
import { ErrorBoundary } from './shared/components/ErrorBoundary'
import { MFAChallengeProvider } from './shared/components/MFAChallengeProvider'
import { FeatureLockedError, MFARequiredError, MFAStepUpError } from './api/client'
import { toast } from './shared/hooks/useToast'
import { describeMissingRole } from './shared/utils/errorMessages'
import { stepUpErrorKey } from './shared/utils/stepUpError'
import { installChunkReloadListener } from './shared/chunkReload'
import i18n from './i18n'
import './index.css'

// Nach einem Deploy einmal neu laden, wenn ein Chunk fehlt (shared/chunkReload.ts).
installChunkReloadListener()

// Apply saved theme before first render
useThemeStore.getState().apply()

// Kick off /auth/me to rehydrate the in-memory user from the httpOnly cookie.
// Replaces the previous localStorage snapshot (audit F032 — no PII at rest).
// AuthGuard renders a spinner until this resolves.
void useAuthStore.getState().hydrate()

const queryClient = new QueryClient({
  defaultOptions: {
    queries: { staleTime: 30_000, retry: 1 },
  },
  mutationCache: new MutationCache({
    onError(error) {
      // Pro-gate and auth errors are handled by ProGate / redirect — skip toast.
      if (error instanceof FeatureLockedError) return
      if (error instanceof MFARequiredError) return
      // Step-up cancelled: the user closed the TOTP prompt — not an error to toast.
      if (error instanceof MFAStepUpError) return
      if (error instanceof Error && error.message === 'Unauthorized') return
      const raw = error instanceof Error ? error.message : 'Ein unbekannter Fehler ist aufgetreten.'
      // An insufficient-role 403 names the missing role; turn it into a sentence
      // that also says where to grant it. Every other message passes through
      // unchanged — this is deliberately not the full humanizeError() mapping,
      // which would rewrite unrelated toasts too.
      // A refused MFA step-up says what to do (sign in again, new API key) —
      // in the user's language, chosen by the answer's code.
      const stepUp = stepUpErrorKey(error)
      toast(stepUp ? i18n.t(stepUp) : (describeMissingRole(raw) ?? raw), 'error')
    },
  }),
})

const rootElement = document.getElementById('root')
if (!rootElement) throw new Error('Root element not found')

createRoot(rootElement).render(
  <StrictMode>
    <ErrorBoundary>
      <QueryClientProvider client={queryClient}>
        <MFAChallengeProvider>
          <RouterProvider router={router} />
        </MFAChallengeProvider>
      </QueryClientProvider>
    </ErrorBoundary>
  </StrictMode>,
)
