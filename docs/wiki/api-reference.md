# API Reference

Vakt exposes a REST API at `/api/v1`. The full machine-readable spec lives in [`backend/internal/shared/apidocs/openapi.yaml`](../../backend/internal/shared/apidocs/openapi.yaml) (OpenAPI 3.0.3).

## Base URL

```
https://<your-vakt-host>/api/v1
```

## Authentication

All endpoints (except `POST /auth/login`, `POST /auth/register`, and health checks) require a **Paseto v4** bearer token. `POST /auth/register` only works once, for the very first account of a fresh instance; afterwards it answers `403 AUTH_REGISTRATION_DISABLED`.

```http
Authorization: Bearer <token>
```

Obtain a token:

```bash
curl -X POST https://vakt.example.com/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -c cookies.txt \
  -d "{\"email\":\"admin@example.com\",\"password\":\"$VAKT_PASSWORD\"}"
```

Response (the server also sets the cookies `access_token` and `csrf_token`):
```json
{
  "access_token": "v4.local.xxxx",
  "refresh_token": "...",
  "expires_in": 3600,
  "session_id": "...",
  "csrf_token": "...",
  "user": { "id": "...", "email": "admin@example.com", "display_name": "...", "roles": ["Admin"] }
}
```

If the account has two-factor authentication enabled, the response carries only
`{"mfa_required": true, "mfa_token": "...", "user": {...}}`. Send the `mfa_token`
plus a TOTP or backup code to `POST /auth/2fa/login-verify` to get the session.

**CSRF with a session token.** Write requests (`POST`/`PUT`/`PATCH`/`DELETE`) that
authenticate with a Paseto session token must send the double-submit CSRF pair:
the `csrf_token` cookie **and** the same value in the `X-CSRF-Token` header.
Without it the API answers `403` (`CSRF_MISSING`, `CSRF_HEADER_MISSING` or
`CSRF_MISMATCH`). Requests authenticated with an API key (`Bearer vakt_…` or
`Bearer sk_…`) are exempt — for scripts and integrations, use an API key.

For programmatic access, create a long-lived **API Key** in Settings → API Keys (Pro). API keys use the same `Authorization: Bearer` header.

### API-Key scopes

A key carries one or more scopes that gate which module paths it may call:

| Scope | Grants |
|-------|--------|
| _(empty, personal `vakt_…` key)_ | Full user-level access |
| `admin` | Full access to all modules (role `Admin`) |
| `vaktcomply` (or wildcard `vaktcomply.*`) | Read-write access to the module (role `SecurityAnalyst`) |
| `vaktcomply:ro` | **Read-only** access — `GET`/`HEAD` only (role `Viewer`) |

Read-only keys (`:ro` suffix) are rejected with `403 AUTH_READONLY_KEY` on any
write method (`POST`/`PUT`/`PATCH`/`DELETE`). Use them for dashboards, monitoring
or auditor-export jobs that must never mutate state. The same module name works
in bare (`vaktcomply`), wildcard (`vaktcomply.*`) and read-only
(`vaktcomply:ro`) form. `vaktcomply` is the only module since the others were
archived (2026-10-23).

## Pagination

`limit` defaults to 25 and is capped at 100. There are two modes:

**Cursor mode** — default for the framework controls list
(`/vaktcomply/frameworks/:id/controls`) and the risk list (`/vaktcomply/risks`).
Pass `?limit=25`, then `?cursor=<next_cursor>&limit=25` for the next page:

```json
{
  "data": [...],
  "pagination": { "limit": 25, "next_cursor": "…", "has_more": true }
}
```

**Offset mode** — `?page=1&limit=25`. Used by the asset, incident and policy
lists. On the two cursor endpoints above, `?page=` still works but is
**deprecated**: those responses carry `Deprecation: true` and
`Sunset: 2027-01-01`. Switch to the cursor before that date.

```json
{
  "data": [...],
  "pagination": { "page": 1, "limit": 25, "total": 120, "total_pages": 5 }
}
```

## Error format

```json
{ "error": "human-readable message", "code": "ERROR_CODE" }
```

Common HTTP status codes: `400` (validation), `401` (unauthenticated), `403` (forbidden), `404` (not found), `429` (rate limited).

## Rate limiting

- Authenticated requests: **300 req/min per organisation** (fixed one-minute window in Redis; answer `429 {"code":"RATE_LIMIT_EXCEEDED"}`)
- Login (`/auth/login`): request limit **5 req/min per (IP, email)** plus **30 req/min per IP** across all emails — colleagues behind one office NAT do not block each other. Requests without a readable JSON email count at 5 req/min per IP. Answer: `429 {"code":"AUTH_RATE_LIMIT"}`
- Register and password reset (`/auth/register`, `/auth/password-reset/*`): **5 req/min per IP**
- Login (`/auth/login`), additionally: failure-based lockout — **10 failed attempts per (IP, email)** → 15 min block (only that account, NAT-safe); secondary **50 failed attempts per IP** total (`VAKT_RATELIMIT_IP_MAX`)

Rate-limit headers on authenticated requests: `X-RateLimit-Limit`, `X-RateLimit-Remaining`, `X-RateLimit-Reset`.

---

## Endpoints by module

### Auth

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/auth/login` | Obtain Paseto token |
| `POST` | `/auth/register` | Register new account |
| `POST` | `/auth/password-reset/request` | Send reset e-mail |
| `POST` | `/auth/password-reset/confirm` | Set new password |

### Vakt Comply (`vaktcomply`)

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/vaktcomply/frameworks` | List installed frameworks |
| `POST` | `/vaktcomply/frameworks/:name/enable` | Enable framework (NIS2, ISO27001, BSI, EU AI Act, …) |
| `GET` | `/vaktcomply/frameworks/:id` | Get framework with score |
| `DELETE` | `/vaktcomply/frameworks/:id` | Remove framework |
| `GET` | `/vaktcomply/frameworks/:id/controls` | List controls (cursor pagination) |
| `GET` | `/vaktcomply/frameworks/:id/report` | Readiness report |
| `GET` | `/vaktcomply/frameworks/:id/export-pdf` | PDF export (Pro) |
| `GET` | `/vaktcomply/frameworks/:id/gaps` | Gap analysis |
| `GET` | `/vaktcomply/controls/:id` | Get control |
| `PATCH` | `/vaktcomply/controls/:id` | Update control status, owner, maturity, due date |
| `GET` | `/vaktcomply/controls/export/xlsx` | Export controls as XLSX |
| `GET` | `/vaktcomply/assets` | List assets (paginated; old path `/vaktscan/assets` stays as an alias) |
| `POST` | `/vaktcomply/assets` | Create asset |
| `GET` | `/vaktcomply/assets/:id` | Get asset |
| `PUT` | `/vaktcomply/assets/:id` | Update asset |
| `DELETE` | `/vaktcomply/assets/:id` | Delete asset |
| `POST` | `/vaktcomply/assets/import/csv` | Bulk import via CSV |
| `GET` | `/vaktcomply/risks` | List risks (cursor pagination) |
| `POST` | `/vaktcomply/risks` | Create risk |
| `GET` | `/vaktcomply/risks/:id` | Get risk |
| `PATCH` | `/vaktcomply/risks/:id` | Update risk |
| `GET` | `/vaktcomply/risks/export/xlsx` | Export risks as XLSX |
| `GET` | `/vaktcomply/incidents` | List incidents |
| `POST` | `/vaktcomply/incidents` | Create incident |
| `GET` | `/vaktcomply/incidents/:id` | Get incident |
| `PATCH` | `/vaktcomply/incidents/:id` | Update incident |

### Webhooks

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/webhooks` | List webhooks |
| `POST` | `/webhooks` | Create webhook |
| `PUT` | `/webhooks/:id` | Update webhook |
| `DELETE` | `/webhooks/:id` | Delete webhook |
| `POST` | `/webhooks/:id/test` | Send test ping |

Events that are sent: `incident.created`, `incident.status_changed`, `control.status_changed`. The names `finding.created` and `finding.severity_changed` still exist from the archived Scan module, but nothing triggers them anymore.

Payloads are HMAC-SHA256 signed with the `X-Vakt-Signature` header when a secret is set.

### Notifications

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/notifications/preferences` | Get current user's preferences |
| `PUT` | `/notifications/preferences` | Update preferences |

## Example: create an asset

```bash
# API key from Settings → API Keys (Pro); API keys need no CSRF token.
API_KEY="vakt_…"

curl -X POST https://vakt.example.com/api/v1/vaktcomply/assets \
  -H "Authorization: Bearer $API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "Production API",
    "type": "web_app",
    "external_url": "https://api.example.com",
    "criticality": "critical",
    "environment": "prod",
    "tags": ["prod", "internet-facing"]
  }'
```

`type` is one of `server`, `container`, `web_app`, `database`, `repo`;
`criticality` one of `low`, `medium`, `high`, `critical`.

With a Paseto session token instead of an API key, send the cookies from the
login and the CSRF header (see [Authentication](#authentication)):

```bash
CSRF=$(grep csrf_token cookies.txt | awk '{print $7}')
curl -X POST https://vakt.example.com/api/v1/vaktcomply/assets \
  -b cookies.txt -H "X-CSRF-Token: $CSRF" \
  -H "Content-Type: application/json" \
  -d '{"name": "Production API", "type": "web_app", "criticality": "critical"}'
```

## Example: update a control status

```bash
curl -X PATCH https://vakt.example.com/api/v1/vaktcomply/controls/$CONTROL_ID \
  -H "Authorization: Bearer $API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"manual_status": "implemented", "owner": "IT-Leitung"}'
```

Fields: `manual_status` (`in_progress`, `implemented`, or `""` to fall back to the
computed status), `not_applicable` plus `reason`, `maturity_score` (0–3), `owner`
(free text, max. 200 characters), `due_date` (`YYYY-MM-DD`). Unknown fields are
ignored silently. If the organisation requires approval for status changes, the
API answers `403 CK_APPROVAL_REQUIRED`; the change then needs an approval request
on the control page.

---

## API Deprecation Policy

Vakt follows a deliberate deprecation cycle so that integrations built against the API
have time to adapt before fields or endpoints are removed.

### Fields (response / request body)

1. **Mark:** The field is marked `deprecated: true` in the embedded `openapi.yaml`
   for at least **2 minor releases** before removal.
2. **Remove:** Fields are removed only in a `major` version or a dedicated
   `/v2` endpoint group — never silently in a minor release.
3. **Changelog:** Every deprecation and removal is listed under
   `### Deprecated` / `### Removed` in `CHANGELOG.md`.

### Endpoints (paths)

- Endpoints are deprecated and removed on the same schedule as fields.
- Deprecated endpoints and deprecated request modes return a `Deprecation: true`
  response header, plus `Sunset: <date>` when a removal date is set, or a
  `Link: <…>; rel="successor-version"` header that points to the replacement.
- The replacement endpoint (if any) is referenced in the OpenAPI `description`
  and in the changelog.

### Versioning

The API is currently at `/api/v1`. A `/v2` endpoint group will be introduced
when breaking changes accumulate. `/v1` will remain supported for at least
**6 months** after `/v2` launch before being sunset.

### How to check

```bash
# Inspect deprecated fields in the embedded spec (served as YAML only):
curl -s https://vakt.example.com/api/v1/openapi.yaml | grep -n -B3 'deprecated: true'
```
