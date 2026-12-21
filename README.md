# Vakt

**Self-hosted Security & Compliance Platform — NIS2 and ISO 27001, plus BSI-Grundschutz and EU AI Act with Pro. Containers up in a few minutes. Local AI by default — your data stays on your server unless you configure otherwise.**

![License: ELv2](https://img.shields.io/badge/license-Elastic_License_2.0-blue)
![Go](https://img.shields.io/badge/go-1.26%2B-blue)
![Docker](https://img.shields.io/badge/docker-compose%20v2-blue)

> **Support and updates:** Vakt Pro per the [SLA](https://vakt.norvikops.de/sla) (e-mail, target first response within 3 business days); Community is best-effort via GitHub Issues. How releases are versioned and how to upgrade safely is described in the [Upgrade Guide](docs/UPGRADE.md). As a self-hosted product, **backups/restore are your responsibility** (scripts + runbook included). Feedback welcome: [hello@norvikops.de](mailto:hello@norvikops.de)

**Try it locally** — create `.env` from `.env.example`, set three secrets, run `docker compose up -d` and open [http://localhost](http://localhost) (all steps: [Quick Start](#quick-start)). No sign-up, no cloud.

![Vakt walkthrough: dashboard, frameworks, controls, evidence, SoA and audit report](docs/wiki/assets/screenshots/vakt-platform-walkthrough.webp)

---

## What is Vakt?

Vakt is a **self-hosted, source-available** compliance documentation platform for SMEs in the DACH region. It helps IT security officers implement and document NIS2, ISO 27001, BSI IT-Grundschutz, GDPR (Art. 32 TOM), and more — **by default without sending any data outside your own infrastructure**.

**Why self-hosted?** Compliance data (risk registers, incident records, audit evidence) is among the most sensitive data your organisation holds. Sending it to a US cloud compliance platform creates regulatory exposure (SCHREMS II, GDPR Art. 44+) and strategic risk. Vakt keeps the data on your own server — including the AI advisor, which by default runs via Ollama on that server.

**Why source-available?** Business continuity. An ISMS platform is critical infrastructure. With ELv2, the full source code is auditable and you can keep running Vakt independently if we ever disappear — no data held hostage, no vendor lock-in.

Free-to-self-host alternative to compliance platforms such as Vanta, Drata, or DataGuard. Feature sets differ (e.g. continuous automated monitoring, SOC 2), so compare before you switch. Those vendors don't publish pricing (contact-sales only); aggregated real-contract data ([Vendr](https://www.vendr.com/marketplace/vanta), July 2026) puts the median at ~$20,000/year for Vanta and ~$24,900/year for Drata. Deploy Vakt with a single `docker compose up`: the containers are up **within a few minutes**, depending on bandwidth and hardware (image download included). The bundled local AI advisor takes longer on first start (downloads the ~4.5 GB `qwen2.5:7b` model — 3–30 minutes depending on bandwidth); the platform is usable meanwhile. Initial configuration (domain, `.env`, first admin account) takes longer than the container start.

---

## Modules

> **Vakt is an ISMS.** It ships one module, **Vakt Comply**, including the asset inventory. The former
> add-on modules (Scan, Vault, Aware, Privacy, HR) were archived on 2026-10-18 to keep the product
> focused and fully tested; their tables stay in the database. See
> [docs/wiki/configuration.md](docs/wiki/configuration.md#archivierte-module).

| Module | Description |
|---|---|
| 📊 **Vakt Comply** | Compliance hub: control tracking, gap analysis, asset inventory, risk register, incident register, policy templates (12 German policy templates, plus DPIA and data processing agreement templates), auditor portal, audit package export (ZIP), AI-generated reports, NIS2 registration wizard, Trust Center |

**Platform features:**

- Webhook alerting — Slack, Teams, generic webhooks with HMAC signing
- In-app notifications and weekly email digest (open risks and CAPAs)
- Prometheus metrics endpoint
- Global search
- Data retention policies
- 2FA / TOTP
- Session management
- Public Trust Pages

---

## Screenshots

<table>
<tr>
<td align="center"><b>Dashboard</b></td>
<td align="center"><b>Frameworks</b></td>
</tr>
<tr>
<td><img src="docs/wiki/assets/screenshots/vakt-01-dashboard.webp" alt="Dashboard" width="480"/></td>
<td><img src="docs/wiki/assets/screenshots/vakt-02-frameworks.webp" alt="Frameworks" width="480"/></td>
</tr>
<tr>
<td align="center"><b>Controls</b></td>
<td align="center"><b>Evidence on a control</b></td>
</tr>
<tr>
<td><img src="docs/wiki/assets/screenshots/vakt-03-kontrollen.webp" alt="Controls" width="480"/></td>
<td><img src="docs/wiki/assets/screenshots/vakt-04-nachweise.webp" alt="Evidence on a control" width="480"/></td>
</tr>
<tr>
<td align="center"><b>Statement of Applicability (SoA)</b></td>
<td align="center"><b>Audit report (PDF)</b></td>
</tr>
<tr>
<td><img src="docs/wiki/assets/screenshots/vakt-05-soa.webp" alt="Statement of Applicability" width="480"/></td>
<td><img src="docs/wiki/assets/screenshots/vakt-06-audit-bericht.webp" alt="Audit report PDF" width="480"/></td>
</tr>
</table>

---

## Quick Start

### Local (development / testing)

```bash
git clone https://github.com/norvik-ops/vakt
cd vakt
cp .env.example .env

# Generate the three secrets (all required — .env.example ships them as the
# literal placeholder ERSETZEN_SIE_DIESEN_WERT, which is printed in this public
# repository and therefore known to everyone):
sed -i "s/^VAKT_SECRET_KEY=.*/VAKT_SECRET_KEY=$(openssl rand -hex 32)/" .env
sed -i "s/^POSTGRES_PASSWORD=.*/POSTGRES_PASSWORD=$(openssl rand -hex 24)/" .env
sed -i "s/^REDIS_PASSWORD=.*/REDIS_PASSWORD=$(openssl rand -hex 24)/" .env

docker compose up -d
```

Open [http://localhost](http://localhost) in your browser. Caddy redirects to `https://localhost` with a certificate from its own internal CA. That CA lives inside the container and is not trusted by your browser, so expect a certificate warning on this local address; for a server, use a real domain (below).

> **First login (without demo mode):** Open [http://localhost/setup](http://localhost/setup) to create your first admin account.
> With `VAKT_DEMO=true` the login screen shows buttons to sign in as a demo admin or analyst instead (no credentials to copy).

### Remote deployment (production)

For a server with a public domain, set `VAKT_DOMAIN` in your `.env` before starting:

```bash
echo 'VAKT_DOMAIN=vakt.example.com' >> .env
# Links in invitation and notification e-mails use this URL (default: http://localhost:5173)
sed -i "s|^VAKT_FRONTEND_URL=.*|VAKT_FRONTEND_URL=https://vakt.example.com|" .env
docker compose up -d
```

Then open `https://vakt.example.com`. On first start you are taken to `/setup`, where you create the first admin account.

To send invitations and notifications, point the `VAKT_SMTP_*` variables in `.env` at your own mail server (see [configuration](docs/wiki/configuration.md)). Without SMTP, Vakt runs, but sends no e-mail.

Caddy will automatically fetch a Let's Encrypt certificate for your domain (ports 80 and 443 must be reachable from the internet). **Without `VAKT_DOMAIN`, Caddy only answers to the name `localhost`.** Reaching the server by IP then does not work — and not with a click-through certificate warning. Measured: `http://server-ip` returns an empty `200` (a blank page, nothing that looks like an error), and `https://server-ip` has no certificate for that address, so the TLS handshake is aborted (`ERR_SSL_*`). Expect a blank page or a connection error, never a security prompt you can accept. Always use a real domain for production. See [Deployment Guide](docs/setup.md) for details.

**Just want to try it out first?** Run with demo mode — no user account setup needed:

```bash
VAKT_DEMO=true docker compose up -d
```

This needs the `.env` from the standard setup above (secrets generated). The variable only applies to this start; to keep demo mode across restarts, put `VAKT_DEMO=true` into `.env` instead. Demo mode is for a local try-out only, never for an instance with real compliance data.

The login screen then shows two buttons, **Admin** and **Analyst**. Each click creates a separate demo organisation with sample data for that visitor and signs you in; it is deleted automatically after 4 hours. No password is shown or needed.

When you're ready to set up your real instance, start from an empty database: demo organisations stay in the database once demo mode is off (they are only cleaned up while it is on), and the `/setup` wizard only runs while there is no organisation at all. If this installation has only ever run the demo, `docker compose down -v` removes it together with **all** its volumes — database, uploads, certificates and the downloaded AI model. Never run that on an instance with real data. Then start without `VAKT_DEMO` and open `/setup`.

> **Migrations** run automatically on every `docker compose up -d` — a dedicated `migrate` container applies all pending migrations before the API and worker start.

---

## System Requirements

| | Minimum | Recommended | With AI Advisor (default) |
|---|---|---|---|
| **CPU** | 2 cores | 4 cores | 4 cores — no GPU needed |
| **RAM** | 2 GB | 4 GB | 8 GB (for qwen2.5:7b; 2 GB if AI disabled) |
| **Disk** | 20 GB SSD | 40 GB SSD | 40 GB SSD + ~5 GB for AI model |
| **Docker Engine** | 24+ | 24+ | 24+ |

The AI advisor runs locally via Ollama on CPU — no GPU, no cloud API key required, and **Community since v0.6.x** (no Pro license needed). It starts **by default**: `ollama-init` pulls `qwen2.5:7b` (Apache 2.0, ~4.5 GB RAM, needs 8 GB) automatically on first launch — no manual step. To disable, set `VAKT_AI_PROVIDER=disabled`. On smaller VMs switch to `qwen2.5:3b` (~1.9 GB, set `VAKT_AI_MODEL=qwen2.5:3b`), or use `phi3.5:mini` (Microsoft, MIT) or the Mistral EU API.

---

## Pricing

| | **Community** | **Pro** |
|---|:---:|:---:|
| **Price** | Free | €299/month · €2,990/year (net\*) |
| **Hosted by** | You | You |
| **Self-hosted** | ✅ | ✅ |
| **No telemetry** | ✅ | ✅ |
| **Unlimited users** | ✅ | ✅ |

\* Net prices for businesses. Tax treatment depends on your country of establishment and is shown at checkout: German customers are charged 19 % VAT, EU businesses with a verified VAT ID are invoiced under the reverse-charge mechanism, and no German VAT applies outside the EU.

### Compliance Frameworks

| Framework | Community | Pro |
|---|:---:|:---:|
| NIS2 | ✅ | ✅ |
| ISO 27001 | ✅ | ✅ |
| GDPR Art. 32 (TOM) | — | ✅ |
| CIS Controls v8.1 | — | ✅ |
| KRITIS-DachG | — | ✅ |
| BSI C5 | — | ✅ |
| ISO 27017 | — | ✅ |
| ISO 27018 | — | ✅ |
| BSI IT-Grundschutz | — | ✅ |
| EU AI Act | — | ✅ |
| EU CRA | — | ✅ |


### Features

| Feature | Community | Pro |
|---|:---:|:---:|
| AI Compliance Advisor (local) | Unlimited | Unlimited |
| Evidence versioning | ✅ | ✅ |
| Webhook integrations | ✅ | ✅ |
| LDAP / Active Directory user sync | ✅ | ✅ |
| IP allowlist for admin endpoints | ✅ | ✅ |
| MFA for sensitive actions | ✅ | ✅ |
| Statement of Applicability as PDF (with approval) | ✅ | ✅ |
| Audit package ZIP (CSV + original evidence files) | ✅ | ✅ |
| Audit-ready report PDFs (framework, audit, BSI reports, executive summary), SoA as Word/Excel | — | ✅ |
| SSO / OIDC | — | ✅ |
| SAML 2.0 | — | ✅ |
| NIS2 reporting assistant | — | ✅ |
| Supplier portal | — | ✅ |
| SCIM provisioning | — | ✅ |
| SIEM export (Splunk, Elastic, Webhook) | — | ✅ |

**Get a license key:** [request a quote](https://vakt.norvikops.de/angebot) — you receive the invoice by email together with a provisional licence key (45 days for the annual plan, 14 days for the monthly plan), so you can start right away; once your payment arrives, the key for the full term follows automatically. Activate it in **Settings → License**. Payment is by bank transfer; no payment processor sits between you and us.

---

## Compared to

Vakt is self-hosted and source-available (ELv2); the AI advisor runs locally by default. Please check the feature set of other products directly with their vendors — we do not publish a feature-by-feature comparison.

verinice users: Vakt can import `.vna` exports — no rebuilding from scratch.

---

## Configuration

The most important environment variables:

| Variable | Default | Description |
|---|---|---|
| `VAKT_SECRET_KEY` | — | 32-byte hex master encryption key (required) |
| `POSTGRES_PASSWORD` | — | Database password (required for the Docker Compose stack) |
| `REDIS_PASSWORD` | — | Redis password (required for the Docker Compose stack) |
| `VAKT_DB_URL` | — | PostgreSQL connection string. Only needed outside Docker Compose: the Compose stack ignores it and connects with `POSTGRES_PASSWORD` |
| `VAKT_REDIS_URL` | — | Redis connection string. Only needed outside Docker Compose: the Compose stack builds it from `REDIS_PASSWORD` |
| `VAKT_DOMAIN` | `localhost` | Public domain; Caddy fetches a Let's Encrypt certificate for it |
| `VAKT_FRONTEND_URL` | `http://localhost:5173` | Public URL used in links in e-mails |
| `VAKT_MODULES_ENABLED` | `vaktcomply` | Compatibility only — `vaktcomply` is the single module and always on; names of archived modules are ignored and logged as a warning |
| `AUTO_MIGRATE` | `false` | Lets the API run pending migrations on startup. Not needed with Docker Compose, where the `migrate` container does this on every start |
| `VAKT_DEMO` | `false` | Demo mode for a local try-out: the login page offers demo sign-in buttons, each creating a temporary demo organisation |
| `VAKT_AI_PROVIDER` | `ollama` | AI provider: `ollama` (default, local) · `openai` (OpenAI-compatible) · `disabled` |
| `VAKT_AI_BASE_URL` | `http://ollama:11434/v1` | Base URL of the AI API (OpenAI-compatible) |
| `VAKT_AI_API_KEY` | — | API key for the AI provider |
| `VAKT_AI_MODEL` | `qwen2.5:7b` | Model name (e.g. `mistral-small-latest` for a cloud provider) |
| `VAKT_SMTP_HOST` | `localhost` | SMTP host for notifications, invitations and policy acceptance mails |
| `VAKT_SMTP_PORT` | `1025` | SMTP port |
| `VAKT_SMTP_USER` | — | SMTP username (required for port 587/465) |
| `VAKT_SMTP_PASS` | — | SMTP password (required for port 587/465) |
| `VAKT_SMTP_FROM` | `noreply@vakt.local` | Sender address for notification and invitation emails |

See [`docs/wiki/configuration.md`](docs/wiki/configuration.md) for the full reference.

---

## AI Compliance Advisor

Vakt includes a built-in AI advisor that analyses your organisation's real compliance gaps and answers "What should I do this week?" — specific to your data, running entirely on your server.

Runs **by default** via a local Ollama container (CPU-only, no GPU, no API key, no Pro license). There is **no request limit** in any edition; a per-minute rate limit and an optional daily token budget protect your server. Default model is `qwen2.5:7b` (Apache 2.0, ~4.5 GB RAM, needs 8 GB, best German compliance quality). The model is pulled automatically by the `ollama-init` container on first launch — no manual step. To disable: set `VAKT_AI_PROVIDER=disabled`. On VMs with less than 8 GB RAM, switch to `qwen2.5:3b` (~1.9 GB).

To switch to a different model:

```bash
docker compose exec ollama ollama pull phi3.5:mini
sed -i "s/^VAKT_AI_MODEL=.*/VAKT_AI_MODEL=phi3.5:mini/" .env
docker compose up -d
```

Use `docker compose up -d`, not `docker compose restart`: a restart keeps the old container configuration and does not read the changed `.env`.

**Model alternatives** (all CPU-only, choose based on your RAM budget):

| Model | RAM | License | Note |
|-------|-----|---------|------|
| `qwen2.5:7b` | 4.5 GB | Apache 2.0 | Default — best DE compliance quality |
| `qwen2.5:3b` | 1.9 GB | Apache 2.0 | Lighter — for servers with < 8 GB RAM |
| `llama3.2:1b` | 1.3 GB | Llama Comm. | Most economical |
| `llama3.2:3b` | 2.0 GB | Llama Comm. | Meta, balanced |
| `phi3.5:mini` | 2.3 GB | MIT | Microsoft, structured outputs |
| `gemma2:2b` | 1.6 GB | Gemma Terms | Google, more restrictive license |

You can point Vakt at an external OpenAI-compatible provider instead (e.g. Mistral AI EU, OpenAI). **Then your data leaves your server:** every AI request — including control, risk and incident content — goes to that provider. You need a data processing agreement with it (GDPR Art. 28), and for providers outside the EU additional transfer safeguards. In the UI, Vakt only marks answers from an external provider with a "Cloud" badge; it does not ask for confirmation before sending.

```env
VAKT_AI_BASE_URL=https://api.mistral.ai/v1
VAKT_AI_API_KEY=sk-...
VAKT_AI_MODEL=mistral-small-latest
```

To disable entirely: `VAKT_AI_PROVIDER=disabled`

---

## Architecture

```mermaid
graph TD
    Browser["User Browser"] -->|HTTPS| Caddy["Caddy\n(automatic HTTPS)"]
    Caddy -->|/api/*| API["API Service\n(Go / Echo v4)"]
    Caddy -->|/*| SPA["Frontend SPA\n(React / Vite, static files)"]
    API --> DB["PostgreSQL 16"]
    API --> Redis["Redis 7\n(Queue · Sessions)"]
    Redis --> Worker["Worker\n(Go / Asynq)"]
    API --> Ollama["Ollama\n(Local LLM — optional)"]
    Worker --> Ollama
    Worker --> DB
```

All services run in Docker containers. **No telemetry, no usage tracking, no analytics.** None of the outbound connections carries your compliance data unless you point it at a target yourself. The full list, with what each one sends, is in [SECURITY.md](SECURITY.md#security-architecture). In short:

- `registry.ollama.ai` — **on by default:** `ollama-init` downloads the local AI model on `docker compose up`. A plain model download, none of your data. `VAKT_AI_PROVIDER=disabled` turns AI off; to skip the download too, start without the Ollama services (`docker compose up -d --scale ollama=0 --scale ollama-init=0`).
- `api.norvikops.de` (**Pro only**) — fetches the next licence key when yours is running out. **Only in the last quarter of the key's life** (capped at the last month), daily until the new key arrives — usually **one call a year** on an annual plan, none in between. Sends the licence token, nothing else. `VAKT_LICENSE_AUTORENEW=false` to switch it off; we then mail you the key. **Community Edition never calls at all.**
- `api.github.com` — update check, **off by default** (`VAKT_UPDATE_CHECK=true`), a plain GET.

Everything else that leaves your network goes to a target you configured yourself: your SMTP server, webhooks, SIEM/syslog/OpenTelemetry, evidence collectors for your cloud and tools, your identity provider, your own LLM endpoint. With the model download skipped, Pro auto-renewal off and none of those targets configured, Vakt makes no outbound connection at all.

---

## Development

```bash
# Backend — API server
cd backend && go run ./cmd/api

# Backend — background worker
cd backend && go run ./cmd/worker

# Frontend
cd frontend && npm install && npm run dev

# Tests and linting
make test
make lint
```

---

## Deployment

See [`docs/wiki/installation.md`](docs/wiki/installation.md) for:

- Automatic HTTPS with Let's Encrypt (bundled Caddy)
- PostgreSQL backup strategies
- Kubernetes deployment via Helm chart (`/helm/vakt`)
- Upgrade procedure between versions

IT service providers and consultants run Vakt with **one separate instance per customer** — on the customer's infrastructure or on their own (own data centre or own cloud account), allowed by the [additional permission for IT service providers](LICENSE-ZUSATZ-IT-DIENSTLEISTER.md): see [`docs/wiki/msp-onboarding.md`](docs/wiki/msp-onboarding.md). A shared multi-customer instance or an open SaaS offering for arbitrary third parties is not permitted. Running Vakt must be part of an IT, security or consulting service for that customer; Vakt is not advertised or sold as a standalone product.

### Key Links

| | |
|---|---|
| Product Site | [vakt.norvikops.de](https://vakt.norvikops.de) |
| CHANGELOG | [CHANGELOG.md](CHANGELOG.md) |
| Security | [SECURITY.md](SECURITY.md) |
| Getting Started | [docs/guides/getting-started.md](docs/guides/getting-started.md) |
| Troubleshooting | [docs/wiki/troubleshooting.md](docs/wiki/troubleshooting.md) |

---

## Contributing

Issues and pull requests are welcome.

- Run `make lint` before opening a PR
- Write tests for service-layer functions with domain invariants — especially auth, crypto, compliance, and migration logic; plain view components need no unit tests
- Do not commit secrets — use `.env.example` as a template
- Respect module isolation: Vakt Comply owns the `ck_` tables plus `vb_assets`; never write to tables of the archived modules (`vb_` other than `vb_assets`, `so_`, `sr_`, `po_`, `hr_`)

---

## License

[Elastic License 2.0 (ELv2)](LICENSE) — the source code is publicly available for reading and auditing. Self-hosting for your own organization is free and unrestricted. You may not offer Vakt as a hosted or managed service to third parties; IT service providers may run one separate instance per customer under the [additional permission for IT service providers](LICENSE-ZUSATZ-IT-DIENSTLEISTER.md) (German, authoritative; English summary included). No telemetry, no usage tracking. A Pro instance contacts `api.norvikops.de` only to fetch its next licence key, and only in the last quarter of the key's life (at most 30 days, about once a year on an annual plan) — renewal token only, no business data. On by default for Pro, off with `VAKT_LICENSE_AUTORENEW=false`; the Community Edition never calls.
