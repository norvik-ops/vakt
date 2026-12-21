# Redis HA

> **Correction (2026-12-20):** This page used to describe a Redis Sentinel setup with
> `VAKT_REDIS_URL=redis+sentinel://…` and claimed it worked without code changes.
> **That is not the case.** Vakt parses `VAKT_REDIS_URL` with go-redis `ParseURL`,
> which only accepts `redis://`, `rediss://` and `unix://`. A `redis+sentinel://` URL
> is rejected, and the API and worker cannot talk to Redis. Vakt has no Sentinel
> client configuration today.

## What works today

Vakt needs **one** Redis endpoint (`redis://:<password>@<host>:<port>` or `rediss://…`
for TLS). High availability therefore has to sit behind a single, stable address:

- **Managed Redis** with a failover-aware endpoint (the provider keeps the address
  stable and moves it to the new primary on failover).
- **A TCP proxy in front of a Sentinel-managed group** (for example HAProxy with a
  health check that only routes to the node reporting `role:master`). Vakt connects to
  the proxy; the proxy follows the failover.

In both cases, set the URL in the `api` and `worker` services. In the shipped
`docker-compose.yml` these services build `VAKT_REDIS_URL` from `REDIS_PASSWORD` and the
bundled `redis` service; to point them elsewhere, override `VAKT_REDIS_URL` in a
`docker-compose.override.yml` for both services.

## When you need this

Single-node Redis is fine for most self-hosted KMU deployments. Losing Redis costs the
job queue contents and active sessions (users log in again), not compliance data —
see [`redis-failure.md`](redis-failure.md). Consider an HA endpoint when:

- your uptime target does not tolerate a Redis restart, or
- your compliance framework requires no single point of failure for the job queue.

## Verification

After switching the URL, check that the API reaches Redis:

```bash
curl -skL http://localhost/health | jq .components.redis
# {"status": "ok", ...} expected
```

Then trigger a failover on your HA setup and repeat the check; logins must keep working.
