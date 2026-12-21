# Security Policy

## Supported Versions

| Version | Supported |
|---------|-----------|
| Latest release | ✅ |
| Older releases | ❌ — please update to the latest release |

Security patches are published for the **current release only**; older versions are not patched
retroactively. This matches section 5 of the [Vakt Pro SLA](https://vakt.norvikops.de/sla).

## Reporting a Vulnerability

**Please do not report security vulnerabilities through public GitHub issues.**

Report security vulnerabilities to: **security@norvikops.de**

Include:
- Description of the vulnerability
- Steps to reproduce
- Potential impact
- (Optional) Suggested fix

We aim to acknowledge receipt within **3 business days** (Monday to Friday, excluding public holidays at the provider's seat). The binding targets are in the [Vakt Pro SLA](https://vakt.norvikops.de/sla), section 4; the table below follows it.

## Scope

### In scope

The following vulnerability classes are in scope for responsible disclosure:

- Authentication bypass (login, session management, token validation)
- Data leakage (cross-organisation data access, information disclosure)
- Remote Code Execution (RCE) — in any component
- CSRF — on state-mutating endpoints
- SQL injection or other injection vulnerabilities
- Privilege escalation (horizontal or vertical)
- Cryptographic weaknesses in secrets storage or token handling
- Server-Side Request Forgery (SSRF) bypasses

### Out of scope

The following are **not** in scope:

- Physical attacks against self-hosted infrastructure
- Denial of Service (DoS/DDoS) attacks
- Social engineering of Norvik staff or customers
- Vulnerabilities requiring physical access to the server
- Issues in third-party dependencies where a fix is not yet available (report upstream)
- Rate limiting on non-sensitive endpoints
- Self-XSS (requires the attacker to already have account access)
- Findings from automated scanners without manual validation and demonstrated impact

## Response targets

NorvikOps is a one-person company. The targets below are sized so that one person can keep them
reliably. They are **targets, not guarantees** — exactly as in the [Vakt Pro SLA](https://vakt.norvikops.de/sla)
(sections 2 and 4), which is the authoritative source if the two ever differ.

| Severity | Acknowledge | Fix target |
|----------|-------------|------------|
| High and critical (CVSS ≥ 7.0) | 3 business days | Patch within **14 calendar days** after confirmation; actively exploited issues as fast as possible |
| Medium / Low / Informational (CVSS < 7.0) | 3 business days | No fixed deadline; fixed in a regular release |

Confirmed vulnerabilities take priority over all other work.

**No bug bounty program is offered.** We credit researchers in release notes unless they prefer to remain anonymous.

## Disclosure Policy

We follow coordinated disclosure. We ask that you:

1. Give us time to fix the issue before public disclosure
2. Avoid accessing or modifying data that does not belong to you
3. Not perform DoS attacks or automated scanning at scale against public infrastructure

We aim to issue a fix and a public advisory (GitHub Security Advisory) within the SLA above.

### Actively exploited vulnerabilities (EU Cyber Resilience Act)

If a vulnerability in Vakt is **actively exploited in the wild**, an additional
regulatory reporting duty applies from **11.09.2026**: as the product's
manufacturer, NorvikOps must report to ENISA / the national CSIRT (early warning
within 24 h, notification within 72 h, final report within 14 days) and inform
affected users. A merely *reported* (not yet exploited) vulnerability follows the
coordinated-disclosure flow above and does not start that clock. The operational
procedure lives in the internal incident-response runbook (CRA Art. 14 section).

## Security Architecture

Vakt is a self-hosted platform. Key security properties:

- All data remains on your infrastructure — no telemetry, no usage tracking. Outbound connections fall into two groups (the BSI CERT-Bund feed, `endoflife.date` and EPSS lookups belonged to Vakt Scan and ended with its archiving on 2026-10-18).

**Connections the default stack makes by itself:**

| Destination | Purpose | Default / how to switch off | Data sent |
|---|---|---|---|
| `registry.ollama.ai` | Downloading the local AI model (`VAKT_AI_MODEL`, default `qwen2.5:7b`) | **On by default:** the `ollama-init` container pulls the model on `docker compose up` (a no-op download once the model is present, but it still checks the registry). `VAKT_AI_PROVIDER=disabled` turns the AI features off; to stop the download as well, start the stack without the two Ollama services: `docker compose up -d --scale ollama=0 --scale ollama-init=0`. | None of your data — a plain model download. |
| `api.norvikops.de` | Fetching the **next licence key** when the current one is running out | On for **Pro**; `VAKT_LICENSE_AUTORENEW=false` | The licence's renewal token, nothing else. **Only inside the last quarter of the key's life** (capped at the last month): your instance then asks daily until the new key arrives — usually **one call a year** on a yearly plan, none at all in between. No instance identifier, no user count, no usage data, no compliance content. Switch it off and we mail you the key instead; your instance then never contacts us. **The Community Edition has no key and never calls at all.** |
| `api.github.com` | Update availability check | **Off by default**; `VAKT_UPDATE_CHECK=true` to enable | None (GET request) |

**Connections to destinations you configure yourself** — none of these exist until an operator sets them up:

| Destination | Purpose | Data sent |
|---|---|---|
| Your own LLM endpoint (`VAKT_AI_PROVIDER=openai` + `VAKT_AI_BASE_URL`, or a per-organisation AI override) | AI features | Compliance excerpts (e.g. control and risk titles) — **data leaves your instance!** Conclude a GDPR-compliant AVV (Art. 28) with the provider. |
| Your SMTP server (`VAKT_SMTP_*`) | Invitations, notifications, reports | The e-mail content |
| Outgoing webhooks (e.g. Slack, Teams, generic HTTP) | Notifications | Event metadata |
| SIEM export, audit syslog (`VAKT_AUDIT_SYSLOG_ADDR`), OpenTelemetry (`OTEL_EXPORTER_OTLP_ENDPOINT`) | Log and audit forwarding to your own systems | Audit and log events |
| Evidence collectors and integrations (AWS, Azure, Entra ID, Intune, GitLab, GitHub, Hetzner, IONOS, Keycloak, SonarQube, Prometheus, Wazuh, LDAP) | Pulling evidence from your own accounts and systems | Your API credentials for that system; Vakt reads, it does not push compliance data |
| Your identity provider (OIDC/SAML) | Single sign-on | Standard SSO protocol messages |
| URLs in control-monitoring checks of type HTTP endpoint (`http_endpoint`) | Checking that a public URL you entered answers with HTTP 2xx (private and internal addresses are rejected) | A plain GET request to that URL; no compliance data |

**Licence lifecycle.** A paid Pro key is valid **through the period you paid for, plus a grace
window** (30 days on a yearly plan, 5 on a monthly one). It is never shorter and never longer, and
that is deliberate in both directions:

- **Never shorter**, so our outage cannot hurt you. If our billing service or our mail is down for
  months, your key carries you anyway — you paid, you keep working. You do not depend on us being up.
- **Never longer**, so a licence can actually be withdrawn: we simply stop issuing keys, and the last
  one runs out. There is no kill switch and there never will be — **a key already in your hands works
  until it expires, and nothing we do can reach into your instance.** That is the same property that
  lets you run Vakt air-gapped.

Renewal is automatic: the renewal token rides inside your signed key, so your instance can fetch the
next one by itself. **It only asks when the key is actually running out** — the last quarter of its
life, capped at a month. On a yearly plan that is about one outbound call a year; the rest of the
time your instance does not contact us at all.

That is a licence renewal, not a heartbeat, and the difference is not wordplay: it is one call a year
versus 365. A daily check-in would be telemetry wearing a different name, and we are not going to do
that and then argue about the label. `VAKT_LICENSE_AUTORENEW=false` switches it off entirely — we
then mail you the key, and your instance never speaks to us. That path is supported, not punished:
running Vakt air-gapped is a legitimate thing to do, and it is half of why people buy it.

- **Paseto v4 tokens** (not JWT — no algorithm confusion attacks); PASETO signing key domain-separated from AES-256-GCM encryption keys via HKDF-SHA256
- **AES-256-GCM** encryption for stored secrets; one HKDF-derived sub-key per purpose (for example sessions, TOTP, webhooks, admin settings)
- **bcrypt cost 12** for password hashing
- **httpOnly cookies** for session tokens — not localStorage
- SSRF protection on all outgoing URLs (AI base URL, webhook URLs)
- Redis-backed login protection in two layers:
  - **Request limit:** at most 5 login attempts per minute per (IP, e-mail) pair and 30 per minute per IP; registration and password reset at most 5 per minute per IP.
  - **Failure lockout:** after **10 failed logins** for the same (IP, e-mail) pair, that pair is locked for 15 minutes. After **50 failed logins** from one IP across all e-mail addresses (`VAKT_RATELIMIT_IP_MAX`), the whole IP is locked for 15 minutes. There is no lockout per account alone, so nobody can lock someone else out by guessing their password.
  - If Redis is unreachable, the lockout check fails closed (login answers 503) unless `VAKT_AUTH_FAIL_OPEN_ON_REDIS_OUTAGE=true` is set. The request limits fail open.
- Append-only audit log in PostgreSQL with a per-organisation SHA-256 hash chain for audit-relevant actions (for example creating, changing, deleting, importing and exporting records, MFA resets); not every write request is logged
- CSP: no `unsafe-inline` in `script-src`
- Passwords: 10 to 72 characters, with at least one uppercase letter, one digit and one special character

## Security Assessment

The current security posture is documented in [`docs/SECURITY-ASSESSMENT.md`](docs/SECURITY-ASSESSMENT.md).

An internal penetration test following our self-pentest checklist (OWASP Top 10 plus Vakt-specific checks) was carried out on 2026-05-24; the results are in the assessment above. An external penetration test by an independent firm is planned; its date will be published in this file.
