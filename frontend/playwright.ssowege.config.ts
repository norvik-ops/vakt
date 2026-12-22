import { defineConfig, devices } from '@playwright/test'

/**
 * SSO-Wege — echter OIDC-Klickweg gegen einen echten Casdoor (Story sso-lauffaehig
 * 5.11, X-1/X-2). Zusatzweg, KEIN Kernweg: getrennte Konfiguration, eigenes
 * Verzeichnis frontend/ssowege/. playwright.kernwege.config.ts sammelt nur
 * kernwege/NN-*.spec.ts ein und sieht diese Dateien nie.
 *
 * Läuft gegen die Instanz aus scripts/ssowege/ssowege.sh — direkt nur über
 * `make sso-wege` starten, die Umgebung (SSO_*) setzt das Skript.
 *
 * Kein Trace, kein Video, kein HTML-Bericht: Alle drei zeichnen getippte Werte auf
 * (Casdoor-Passwort).
 * Die Geheimnisse sind je Lauf zufällig, gehören aber trotzdem in kein Artefakt
 * (PROCESS.md P10). Screenshots bei Fehlern bleiben — Passwortfelder sind dort maskiert.
 */
const baseURL = process.env.SSO_BASE_URL
const casdoorURL = process.env.SSO_CASDOOR_URL
if (!baseURL || !casdoorURL) {
  throw new Error('SSO_BASE_URL/SSO_CASDOOR_URL fehlen — SSO-Wege nur über `make sso-wege` starten (scripts/ssowege/ssowege.sh).')
}
// Casdoor heißt für Browser und API gleich (CASDOOR_URL). Die API erreicht den Namen
// über das Compose-Netz; der Browser auf dem Host über diese Abbildung auf 127.0.0.1.
const casdoorHost = new URL(casdoorURL).hostname

export default defineConfig({
  testDir: './ssowege',
  testMatch: /\d\d-.*\.spec\.ts$/,
  fullyParallel: false,
  workers: 1,
  // Kein Retry: ein Weg, der nur beim zweiten Versuch grün wird, ist nicht grün.
  retries: 0,
  forbidOnly: true,
  timeout: 120_000,
  expect: { timeout: 15_000 },
  outputDir: './ssowege-results/artifacts',
  // Nur `list`: Der HTML-Bericht führt jeden Schritt mit seinen Argumenten auf, also
  // auch das ins Casdoor-Formular getippte Passwort.
  reporter: [['list']],
  use: {
    ...devices['Desktop Chrome'],
    baseURL,
    locale: 'de-DE',
    timezoneId: 'Europe/Berlin',
    trace: 'off',
    video: 'off',
    screenshot: 'only-on-failure',
    launchOptions: {
      args: [`--host-resolver-rules=MAP ${casdoorHost} 127.0.0.1`],
    },
  },
})
