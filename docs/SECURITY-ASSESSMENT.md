# Vakt — Security-Selbstbewertung

> **Stand der Tabellen „Authentifizierung“ bis „Datenschutz“: 2026-12-20**, statisch gegen den Code von
> v0.46.22 geprüft (kein neuer Pentest). Die Pentest- und Verifikationsergebnisse weiter unten sind
> **historisch (2026-05-24)** und beschreiben den damaligen Produktstand, zu dem noch die inzwischen
> archivierten Module Vakt Scan und Vakt Vault gehörten.

## Zweck

Diese Selbstbewertung dokumentiert den Sicherheitsstand von Vakt für Kunden, die ein Sicherheits-Assessment vor der Einführung durchführen.

## Historische Prüfungen (2026-05-24)

- **Statische Code-Verifikation** — alle TOM-Claims gegen Implementierung geprüft
- **Interner Pentest (Live)** — Black-Box-Test gegen die öffentliche Demo-Instanz; 14 Checks, 13 OK, 1 Infra-Finding (CDN/Demo-Umgebung)
- **Interner Pentest (Lokal, vollständig)** — 21 Checks, alle OWASP-Top-10-kritischen Controls live verifiziert, IDOR mit zwei parallelen Demo-Orgs getestet; 6 Low-Findings identifiziert und behoben; 1 Infra-Finding (CF-Demo) bleibt; keine kritischen oder hohen Findings

## Authentifizierung & Session-Management

| Kriterium | Status | Details |
|-----------|--------|---------|
| Passwort-Hashing | OK | bcrypt, cost 12 (OWASP 2025) |
| Token-Storage | OK | httpOnly-Cookie, SameSite=Strict |
| TOTP/2FA | OK | RFC 6238, Replay-Protection via Redis (90 s Deny-List) |
| Recovery Codes | OK | Einmalig, bcrypt-gehasht |
| Session-Invalidierung | OK | Redis-Deny-List bei Logout; DB-Tabelle `refresh_sessions` für Refresh-Tokens |
| Session-Verwaltung pro Gerät | OK | Aktive Sessions einsehbar und einzeln widerrufbar (Einstellungen → Sitzungen) |
| OIDC/SSO | OK | OAuth2 CSRF-Schutz (state-Parameter, One-Time-Use via Redis) |
| Password-Reset | OK | Time-limited Token, Single-Use |

## API-Sicherheit

| Kriterium | Status | Details |
|-----------|--------|---------|
| Rate Limiting | OK | Redis-basiert. Login: 5/min je (IP, E-Mail) plus 30/min je IP; Registrierung und Passwort-Reset: 5/min je IP; übrige Auth-Endpunkte: 5/min je IP; Ersteinrichtung (`/setup`): 5 Versuche je 5 min und IP; angemeldete Anfragen: fest 300/min je Organisation (nicht konfigurierbar). Zusätzlich Login-Sperre 15 min nach 10 Fehlversuchen je (IP, E-Mail) bzw. 50 je IP (`VAKT_RATELIMIT_IP_MAX`) |
| Input Validation | OK | go-playground/validator auf allen Inputs |
| Org-Isolation | OK | Alle Queries filtern nach org_id |
| RBAC | OK | Admin / SecurityAnalyst / Viewer / AuditorReadOnly / InternalAuditor |
| CSP | OK | `script-src 'self'`; `style-src-elem 'self'`; `style-src-attr 'unsafe-inline'` (Inline-Styles für UI-Framework, keine Inline-Scripts) |
| Security Headers | OK | HSTS 1 Jahr auf API-Antworten über HTTPS (ohne `preload`), X-Frame-Options DENY, X-Content-Type-Options, Referrer-Policy, Permissions-Policy, Cross-Origin-Opener-/Resource-Policy |
| SQL Injection | OK | Parameterisierte Queries (pgx/sqlc), kein String-Concatenation bei Werten |
| XSS | OK | React escaping + CSP `script-src 'self'`, keine `dangerouslySetInnerHTML` |
| SSRF | OK | Webhooks und der Abruf von SAML-Metadaten lehnen Loopback, private Bereiche (RFC 1918/ULA) und Link-Local (inkl. Cloud-Metadaten-Adresse 169.254.169.254) ab; geprüft wird die aufgelöste Adresse beim Verbindungsaufbau (Schutz gegen DNS-Rebinding). Integrations-Collector (Wazuh, Prometheus, Keycloak, GitLab, SonarQube) nutzen denselben Schutz, private Ziele nur per Einstellung je Integration. KI-Endpunkt, SIEM- und Alarm-Ziele dürfen bewusst im internen Netz liegen (lokales Ollama im Standard) |
| IP-Forwarding | OK | `X-Forwarded-For` wird nur ausgewertet wenn `VAKT_TRUSTED_PROXIES` explizit gesetzt ist; sonst direkte IP |

## Infrastruktur & Deployment

| Kriterium | Status | Details |
|-----------|--------|---------|
| Container-Ausführung | OK | API, Worker und Migrate laufen als `nonroot` (UID 65532, distroless/static) — kein Root-Prozess im Container |
| Secrets in Images | OK | Keine Credentials im Image; alle Werte über Umgebungsvariablen zur Laufzeit |
| TLS | OK | Caddy-Frontdoor mit automatischem HTTPS (Let's Encrypt, `VAKT_DOMAIN`); HSTS |
| Healthcheck | OK | Statisch kompilierte Go-Binary `/healthcheck` im Image — kein Shell, kein busybox |

## Datenschutz & Verschlüsselung

| Kriterium | Status | Details |
|-----------|--------|---------|
| Secrets-Verschlüsselung | OK | AES-256-GCM, Key aus VAKT_SECRET_KEY |
| Verschlüsselung at-Rest | Operator-Entscheidung | Dokumentiert in `docs/encryption-at-rest.md`: LUKS-Volume (Bare-Metal), Cloud-Provider-Encryption oder optional pgcrypto. Eine der drei ist DSGVO-Art.-32-Pflicht und Teil der Installations-Checklist. |
| CSRF-Schutz | OK | Double-Submit-Cookie auf allen state-ändernden Endpoints hinter der Anmeldung; SameSite=Strict zusätzlich. Ausgenommen sind Anfragen mit API-Key (`Bearer vakt_…`/`sk_…`), weil sie nicht aus dem Browser kommen |
| Datenhaltung | OK | Vollständig self-hosted, keine Telemetrie, keine Nutzungsdaten. Einzige ausgehende Verbindung: Pro-Lizenz-Erneuerung (nur der Lizenz-Token, ~1×/Jahr, abschaltbar). Vollständige Liste in `SECURITY.md` |
| Audit-Log | OK | Hash-verkettetes Audit-Log je Organisation (Manipulation erkennbar, Prüfung mit `cmd/audit-verify`); Aufbewahrung über `VAKT_AUDIT_RETENTION_YEARS` (Standard 6 Jahre, `0` = nie löschen) |
| DSGVO | Vorlagen | DSFA- und AVV-Vorlagen in der Vorlagenbibliothek, Framework DSGVO Art. 32 TOM (Pro). Verarbeitungsverzeichnis (VVT) und Datenpannen-Register gehörten zum archivierten Modul Vakt Privacy und sind nicht mehr enthalten |
| Data Retention | OK | Konfigurierbares automatisches Löschen alter Daten |

## Statische Verifikation 2026-05-24

> Hinweis (2026-12-05): Historischer Stand vom 2026-05-24. Die Belegstellen unter `vaktvault/` und
> `vaktscan/` sowie die Vault-Prüfungen gehören zu den seit 2026-10-18 archivierten Modulen Vakt Vault
> und Vakt Scan; dieser Code ist im aktuellen Produkt nicht mehr enthalten.
>
> Hinweis (2026-12-20): Weitere Zeilen sind überholt. Die Sperre je Konto (5 Fehlversuche) wurde
> entfernt; heute gelten 10 Fehlversuche je (IP, E-Mail) und 50 je IP, die Rate-Limits stehen in der
> Tabelle „API-Sicherheit“ oben. Der KI-Endpunkt darf heute bewusst private Ziele erreichen (siehe
> SSRF oben). Mehrere Pfade haben sich geändert (z. B. `shared/ai/` → `services/ai/`,
> `shared/middleware/csrf.go` → `auth/csrf.go`). Die beiden unten genannten Dokumente (TOM
> und interner Pentest-Bericht) sind interne Unterlagen und liegen nicht im öffentlichen Repository.

Alle Aussagen im TOM-Dokument (`docs/security/tom.md`) wurden gegen die Go-Implementierung geprüft. Ergebnisse:

| Claim | Verifikation | Fundstelle |
|-------|-------------|------------|
| bcrypt cost 12 (Passwörter) | ✅ Bestätigt | `backend/internal/auth/service.go` → `bcrypt.GenerateFromPassword(…, 12)` |
| AES-256-GCM (Vault-Secrets) | ✅ Bestätigt | `backend/internal/modules/vaktvault/crypto.go` → `cipher.NewGCM` |
| HKDF-Schlüsselableitung pro Projekt | ✅ Bestätigt | `vaktvault/crypto.go` → `hkdf.New(sha256.New, masterKey, projectSalt, nil)` |
| Paseto v4 Local (keine JWT) | ✅ Bestätigt | `backend/internal/auth/token.go` → `paseto.NewV4LocalCipher` |
| httpOnly + SameSite=Strict Cookie | ✅ Bestätigt | `auth/handler.go` → `HttpOnly: true, SameSite: http.SameSiteStrictMode` |
| TOTP Deny-List 90 s (Redis) | ✅ Bestätigt | `auth/service.go` → `SetEX(…, 90*time.Second)` nach TOTP-Verify |
| SCIM-Token SHA-256 (nicht bcrypt) | ✅ Bestätigt (korrigiert) | `admin/handler.go:588-589` → `sha256.Sum256()` + `hex.EncodeToString` — deterministischer Lookup; TOM korrigiert |
| Refresh-Token gehasht (crypto/rand) | ✅ Bestätigt | `auth/service.go` → `crypto/rand.Read` + SHA-256 Hash in `refresh_sessions` |
| Brute-Force: 10 Fehlversuche → 15 min | ✅ Bestätigt (5 Account + 10 IP) | `auth/service.go` → `maxAccountFailures = 5`, `maxIPFailures = 10`; 15-min-Lockout |
| Rate Limit: Auth 10 req/min | ✅ Bestätigt | `shared/middleware/ratelimit.go` → `NewRateLimiter(10, time.Minute)` für Auth-Endpoints |
| SQL Injection: nur parametrisierte Queries | ✅ Bestätigt | `db/queries/` vollständig via sqlc; Audit-Log-Query baut `WHERE col >= $N`-Conditions dynamisch, Werte ausschließlich in `args[]` — kein String-Concat bei Werten |
| SSRF-Schutz (Scanner-Targets) | ✅ Bestätigt | `vaktscan/service.go` → `isPrivateIP()` prüft RFC-1918 + Loopback vor Scan |
| SSRF-Schutz (AI-Endpoint) | ✅ Bestätigt | `shared/ai/client.go` → URL-Validierung gegen private Ranges |
| Prompt-Injection-Separatoren | ✅ Bestätigt | `shared/ai/prompt.go` → `addInjectionGuard()` wraps user content in `<user_content>` tags |
| org_id-Filterung (alle Queries) | ✅ Bestätigt | `db/queries/*.sql` — kein Query ohne `WHERE org_id = $N` in Multi-Tenant-Tabellen |
| CSRF Double-Submit-Cookie | ✅ Bestätigt | `shared/middleware/csrf.go` → `X-CSRF-Token` Header-Vergleich |
| nonroot Container (UID 65532) | ✅ Bestätigt | `Dockerfile` → `USER nonroot:nonroot`, distroless base |

**Dynamisch verifiziert (interner Pentest 2026-05-24, Live-Instanz)** — Details in `docs/security/pentest-intern.md`:
- Brute-Force-Lockout: ✅ 429 nach ~10 Versuchen live bestätigt
- Paseto v4 Token-Format: ✅ live bestätigt (`v4.local.…`)
- Mass Assignment (`org_id`): ✅ live bestätigt (Body-Wert ignoriert)
- SQL Injection Query-Param: ✅ live bestätigt (kein 500)

**Vollständig live verifiziert (interner Pentest 2026-05-24, lokale Instanz)** — Alle nachfolgenden Checks mit zwei parallelen Demo-Orgs und direktem Quellzugriff:
- CORS-Header-Konfiguration: ✅ kein `Access-Control-Allow-Origin: *` bei fremder Origin live bestätigt
- Token-Invalidierung nach Logout: ✅ 401 AUTH_TOKEN_REVOKED nach Logout live bestätigt
- IDOR-Isolation zwischen Orgs (Controls + Vault): ✅ keine Daten offengelegt; org_id-Filter greift korrekt — 4 Low-Findings (falsche HTTP-Statuscodes: 500/200 statt 404) behoben
- Privilege Escalation Analyst→Admin: ✅ 403 AUTH_INSUFFICIENT_ROLE live bestätigt
- CSRF-Schutz: ✅ 403 ohne gültigen X-CSRF-Token live bestätigt
- Vault-Secrets Klartext: ✅ nur bei explizitem Reveal, nie in Listen

**Findings behoben (alle Low, kein Datenverlust):**
- `PATCH /vaktcomply/controls/:id` Cross-Tenant → 500 statt 404 → **behoben** (`repository_controls.go` + `handler_controls.go`)
- `PUT /vaktvault/.../secrets/:key` Cross-Tenant → 500 statt 404 → **behoben** (`vaktvault/handler.go`)
- `GET /vaktvault/.../secrets` Cross-Tenant → 200 leere Liste statt 404 → **behoben** (`vaktvault/service.go`)
- ContextTimeout-ErrorHandler fing alle Fehler ab → **behoben** (`cmd/api/main.go`)
- NIS2-Token in `localStorage` statt `sessionStorage` → **behoben** (`NIS2WizardPage.tsx`)
- `golang.org/x/net` + `x/crypto` veraltete Versionen → **behoben** (`go.mod` bump)

**Offene Findings (kein Produktionsrisiko):**
- X-Frame-Options CF-Demo (SAMEORIGIN statt DENY) — App sendet DENY korrekt; Cloudflare-Proxy überschreibt (CF-Dashboard-Fix ausstehend, kein App-Bug)

**Behobene Findings (nachträglich):**
- esbuild ≤ 0.24.2 via Vite 5.x (GHSA-67mh-4wv8-2f99, Moderate) → **behoben 2026-05-25** — Vite 5 → 6 Upgrade (v6.4.2), vitest 2 → 3; `npm audit --audit-level=high`: 0 Vulnerabilities

## Bekannte Einschränkungen

| Punkt | Status |
|-------|--------|
| Externer Pentest | Noch nicht durchgeführt — ein externer Pentest ist geplant, ein Termin steht noch nicht fest. Historisch: internes Review Mai 2026 abgeschlossen: 17/17 Findings behoben; statische Verifikation + vollständiger Live-Pentest 2026-05-24: alle TOM-Claims bestätigt, 14/14 Checks OK + 6 Low-Findings behoben, 1 Infra-Finding (CF-Demo, kein App-Bug). |
| SOC 2 | Nicht anwendbar (self-hosted) |
| Bug-Bounty-Programm | In Planung |
| Frontend Build-Tool-Advisory (esbuild `GHSA-gv7w-rqvm-qjhr`, high) | **Akzeptiert / Tech-Debt.** Betrifft nur das Build-Tool esbuild (transitiv via vite 6), **nicht das ausgelieferte Bundle** (`npm audit --omit=dev` ohne esbuild-Befund) und nicht ausnutzbar (Deno-only RCE-Vektor via `NPM_CONFIG_REGISTRY`; gebaut wird mit Node/npm). Fix erfordert vite 6→8 (zwei Majors, inkl. `@vitejs/plugin-react`) — ein erzwungenes `esbuild ^0.28.1` auf vite 6 bricht den Build (SRI-Plugin). Übrige Frontend-dev-dep-Advisories (js-yaml, redocly, babel, vite `fs.deny`) wurden 2026-06-16 gefixt. **Re-Check überfällig:** geplant war 2026-12-16; Stand 2026-12-20 unverändert (vite 6, esbuild 0.25). Der Fix bleibt ein eigener, voll E2E-getesteter vite-Major-PR. |
| Frontend-Router-Advisories (react-router 6.x: GHSA-wrjc-x8rr-h8h6, GHSA-7m2v-44vx-v55w, GHSA-337j-9hxr-rhxg, GHSA-x8j4-g9rr-8j87 high) | **Befristet akzeptiert bis 2027-03-01** (Entscheid 2026-12-05). Kein 6.x-Fix, erst react-router 7.18.3. In Vakt nicht ausnutzbar: kein Redirect-Parameter (`?redirect`/`next`/`returnTo`), alle dynamischen Navigationsziele mit festem Pfad-Präfix, kein `redirect()`/Loader, kein SSR; der ReDoS (x8j4) trifft höchstens den Browser-Tab des Opfers. CI nimmt genau diese vier IDs aus (`scripts/check_npm_audit.py`), jede andere high/critical-Lücke bleibt blockierend; Trivy führt x8j4 als CVE-2026-139998 in `.trivyignore` (`exp:2027-03-01`). Follow-up: Upgrade auf react-router v7 vor Ablauf. |

## Responsible Disclosure

security@norvikops.de  
Policy: `SECURITY.md`

## Meldung von Sicherheitslücken

Bitte keine öffentlichen GitHub-Issues für Sicherheitslücken. Nutze den oben genannten Kontakt.
