# Monitoring deiner Vakt-Instanz

Vakt ships with three monitoring surfaces out of the box:
a Prometheus-compatible `/metrics` endpoint, structured JSON logs (zerolog),
and OpenTelemetry distributed traces (opt-in).
This page documents what is real and reachable — not what is merely planned.

---

## Monitoring-Bundle (nicht im öffentlichen Repository)

> **Hinweis (2026-12-13):** Ein fertiger Observability-Stack (Loki, Promtail, Tempo, Prometheus,
> Grafana mit `docker-compose.observability.yml` und `observability/`) existiert nur intern und ist
> **nicht** Teil des öffentlichen Repositorys. Die früher hier beschriebenen Befehle
> (`-f docker-compose.observability.yml --profile observability`) funktionieren in einer
> Self-Hosted-Installation deshalb nicht.

Für eigenes Monitoring binden Sie Ihre vorhandenen Werkzeuge an die Schnittstellen an, die jede
Instanz mitbringt:

- **Metriken:** den Prometheus-Endpunkt `/metrics` (Bearer-Auth über `VAKT_METRICS_TOKEN`, siehe
  Abschnitt "Prometheus Metrics" unten) mit Ihrem eigenen Prometheus abfragen.
- **Logs:** die strukturierten JSON-Logs der Container (`docker compose logs`) mit Ihrem
  Log-Collector einsammeln.
- **Traces:** OpenTelemetry über `OTEL_EXPORTER_OTLP_ENDPOINT` an Ihren eigenen Collector senden
  (opt-in, siehe unten).

---

## Health Endpoints

Both the **API** (`:8080`) and the **Worker** (`:9090`) expose health routes. Neither port
is published on the host: only Caddy publishes 80/443, and it forwards `/api/*` and
`/health*` to the API. Everything else is reachable only from inside the Docker network.
The API and worker images are distroless (no shell, no `curl`); the examples below use
the Caddy container, which sits in the same network and has `wget`.

### API

| Endpoint | Auth | Purpose |
|---|---|---|
| `GET /health` | None | Status with components (`db`, `redis`, `ai`), `version`, `demo`; `"status":"ok"`, or 503 with `degraded`/`down` when Redis or the DB fails |
| `GET /health/ready` | None | Readiness — checks DB + Redis; returns 503 if either is down |

```bash
# Via Caddy from the host (with your own domain: https://<domain>/health).
# -L follows Caddy's HTTP→HTTPS redirect, -k accepts the internal certificate on localhost.
curl -skL http://localhost/health | jq .
curl -skL http://localhost/health/ready | jq .
```

### Worker

The worker runs a lightweight HTTP health server on **`:9090`** (Docker-internal only, not exposed via Caddy).

| Endpoint | Auth | Purpose |
|---|---|---|
| `GET /health` | None | Liveness |
| `GET /health/ready` | None | Readiness — checks DB + Redis |
| `GET /health/queue` | None | JSON snapshot of all Asynq queue depths and stats |

Note: the worker's `/health` is a pure liveness check and stays `ok` even when Redis is
down; use `/health/ready` to detect that.

```bash
# From within the Docker network, via the Caddy container
docker compose exec caddy wget -qO- http://worker:9090/health/queue | jq .
```

---

## Prometheus Metrics

### Access

`/metrics` is served by the API on port `:8080` and is **IP-allowlisted** to loopback
and the private ranges Docker uses (`172.16.0.0/12`, `10.0.0.0/8`). `192.168.0.0/16` is
**not** on the list. Caddy does not route `/metrics`, and port 8080 is not published —
scraping has to happen from a container inside the stack's network.

```bash
# Quick check from inside the network, via the Caddy container
docker compose exec caddy wget -qO- http://api:8080/metrics | head

# With the optional Bearer token (set VAKT_METRICS_TOKEN to restrict access)
docker compose exec caddy wget -qO- --header "Authorization: Bearer <VAKT_METRICS_TOKEN>" \
  http://api:8080/metrics | head
```

### Configuration

Metrics are **enabled by default**.

```env
# To disable metrics (e.g. on resource-constrained instances):
VAKT_METRICS_DISABLED=true

# Optional: require a Bearer token for /metrics (still IP-allowlisted)
VAKT_METRICS_TOKEN=<random-secret>
```

### Real Metric Names

These are all metrics emitted by a running Vakt instance (verified against `metrics/handler.go`).
`vakt_findings_total`, `vakt_dsr_open_total` and `vakt_dsr_overdue_total` went with the archived Scan and
Privacy modules:

| Metric | Type | Description |
|---|---|---|
| `vakt_score_current` | gauge | Current aggregate security score (0–100) |
| `vakt_backup_age_hours` | gauge | Hours since last recorded backup (999 = never) |
| `vakt_organizations_total` | gauge | Total organisations on this instance |
| `vakt_active_sessions_total` | gauge | Active user sessions |
| `vakt_db_pool_in_use` | gauge | pgxpool connections currently checked out |
| `vakt_db_pool_idle` | gauge | pgxpool idle connections |
| `vakt_queue_depth{queue}` | gauge | Asynq pending + active jobs per queue |
| `vakt_queue_retry{queue}` | gauge | Jobs waiting for a retry after a failure |
| `vakt_queue_archived{queue}` | gauge | Jobs given up on after all retries |
| `vakt_open_risks_total{org_id}` | gauge | Open risks per organisation |
| `vakt_open_capas_total{org_id}` | gauge | Open or in-progress CAPAs per organisation |
| `vakt_overdue_capas_total{org_id}` | gauge | Overdue CAPAs per organisation |
| `vakt_open_incidents_total{org_id}` | gauge | Open security incidents per organisation |
| `vakt_controls_total{org_id,framework_id}` | gauge | Total controls per org and framework |
| `vakt_controls_implemented{org_id,framework_id}` | gauge | Implemented controls per org and framework |
| `vakt_asynq_jobs_total{task_type,result}` | counter | Background job completions by type and result (ok/error) |
| `vakt_asynq_jobs_duration_ms_sum{task_type}` | gauge | Sum of job durations (ms) per task type |
| `vakt_asynq_jobs_duration_ms_max{task_type}` | gauge | Max job duration (ms) per task type |

### Prometheus Scrape Configuration

Run Prometheus as a container attached to the stack's app network
(`<projekt>_app-net`, check with `docker network ls | grep app-net`; for an
installation in `/opt/vakt` it is `vakt_app-net`). The network is `internal`, so a
Prometheus on the host or elsewhere cannot reach the targets directly.

```yaml
# prometheus.yml
scrape_configs:
  - job_name: vakt-api
    static_configs:
      - targets: ["api:8080"]        # Compose service name
    metrics_path: /metrics
    authorization:                   # only if VAKT_METRICS_TOKEN is set
      type: Bearer
      credentials: "<VAKT_METRICS_TOKEN>"
    scrape_interval: 60s

  # Worker metrics — exposes vakt_worker_up gauge (1=healthy, 0=degraded).
  # dns_sd_configs finds every replica when WORKER_REPLICAS > 1.
  - job_name: vakt-worker
    dns_sd_configs:
      - names: ["worker"]
        type: A
        port: 9090
    metrics_path: /metrics
    scrape_interval: 30s
```

---

## OpenTelemetry Traces (opt-in)

Distributed traces (spans) are exported via OTLP/HTTP when
`OTEL_EXPORTER_OTLP_ENDPOINT` is set. If the variable is absent, tracing is
a no-op — no traces leave the instance.

```env
# Export to a local Tempo/Jaeger/etc instance
OTEL_EXPORTER_OTLP_ENDPOINT=http://tempo:4318

# Optional: add auth headers for a collector that requires them
OTEL_EXPORTER_OTLP_HEADERS=Authorization=Basic <base64>
```

HTTP handlers of the API are instrumented via `otelecho.Middleware`; the worker
does not export traces. The service name is `vakt-api` (override with
`OTEL_SERVICE_NAME`). Traces leave the instance only to the endpoint you configure.

---

## Structured Logs

All log output is JSON (zerolog) to stdout. Example:

```json
{"level":"info","method":"GET","uri":"/api/v1/vaktcomply/controls","status":200,"latency":8.1,"time":"2026-06-01T08:00:01Z","message":"request"}
```

Fields: `level`, `time`, `message`, plus fields depending on the entry (`error`,
`org_id`, …). Access-log lines carry `method`, `uri`, `status` and `latency` (ms).

**Log level** is set via `VAKT_LOG_LEVEL` (default `info`). Valid values: `trace`, `debug`, `info`, `warn`, `error`.

For log aggregation (Loki, ELK, CloudWatch): use `docker compose logs --follow
--no-log-prefix api worker` to tail, or configure a Docker logging driver (in a
`docker-compose.override.yml`, so updates of the delivery files do not overwrite it).
Logs are written to stdout only (no files); the shipped compose file rotates them
(`json-file`, 10 MB × 5 per service).

---

## Recommended Alert Rules

These expressions are validated against real metric names. Add them to `prometheus/rules/vakt.yml`:

```yaml
groups:
  - name: vakt
    rules:

      # API not reachable
      - alert: VaktAPIDown
        expr: up{job="vakt-api"} == 0
        for: 2m
        labels:
          severity: critical
        annotations:
          summary: "Vakt API not reachable"
          description: "The /metrics endpoint has been unreachable for 2 minutes."

      # DB connection pool near exhaustion (default pool size: 25)
      - alert: VaktDBPoolHigh
        expr: vakt_db_pool_in_use > 20
        for: 5m
        labels:
          severity: warning
        annotations:
          summary: "Vakt DB connection pool > 80% used"
          description: "{{ $value }} of ~25 pool connections are in use."

      # Asynq job queue backing up
      - alert: VaktQueueDepthHigh
        expr: vakt_queue_depth{queue="default"} > 200
        for: 10m
        labels:
          severity: warning
        annotations:
          summary: "Vakt default queue depth high"
          description: "{{ $value }} jobs pending in the default queue."

      # Backup overdue (no backup recorded in 26 hours)
      - alert: VaktBackupOverdue
        expr: vakt_backup_age_hours > 26
        for: 1m
        labels:
          severity: warning
        annotations:
          summary: "Vakt backup overdue"
          description: "Last backup was {{ $value | printf \"%.0f\" }} hours ago."
```

---

## Sizing & HA Reference

### Single-Node (recommended for self-hosted)

Vakt runs as a single-node stack by design. All state is in PostgreSQL and Redis;
the API and Worker are stateless and can be restarted freely.

| Component | RAM | Notes |
|---|---|---|
| api | 128–256 MB | Stateless; scales horizontally (Redis-backed sessions) |
| worker | ~200 MB | Horizontal skalierbar via `WORKER_REPLICAS`. Asynq stellt jeden Task mindestens einmal zu (nicht „genau einmal“). |
| frontend | 32–64 MB | Static nginx; scales freely |
| PostgreSQL | 512 MB–2 GB | Primary bottleneck; monitor with `pg_stat_activity` |
| Redis | 64–256 MB | Queue + session store; persistence optional |
| Ollama (AI, opt-in) | 5–8 GB | `qwen2.5:7b` default (~4.5 GB live RAM, needs 8 GB; `qwen2.5:3b` ~1.9 GB on small VMs); disable with `VAKT_AI_PROVIDER=disabled` |
| **Total (without Ollama)** | **~1 GB** | Fits on a 2 GB VPS |
| **Total (with Ollama)** | **~6–9 GB** | 8 GB RAM minimum for `qwen2.5:7b` (e.g. Hetzner CX32); below 8 GB use `qwen2.5:3b` or `VAKT_AI_PROVIDER=disabled` |

### pgbouncer

Docker Compose includes `pgbouncer` as a connection pool sidecar.
The Helm chart does **not** include pgbouncer — use an external pgbouncer Helm chart
or tune `VAKT_DB_MAX_CONNS` to match your PostgreSQL `max_connections`.

### High Availability

| Component | HA Strategy |
|---|---|
| API | Multiple replicas (stateless, Redis-backed) |
| Worker | Horizontal scaling via `WORKER_REPLICAS`. Asynq (Redis-backed) hands each task to one worker at a time; after a crash or timeout it is delivered again (at-least-once, not exactly-once). See "Worker skalieren" below. |
| PostgreSQL | Streaming replication or managed DB (RDS, Hetzner Managed PostgreSQL) |
| Redis | Managed Redis or a proxy in front of a Sentinel group — Vakt needs one stable endpoint; `redis+sentinel://` URLs are not supported (see [`redis-ha.md`](../operations/redis-ha.md)) |

---

## Worker skalieren

Der Worker ist zustandslos — alle Jobs werden über Redis/Asynq koordiniert. Der
Zeitplaner für periodische Jobs läuft in jeder Replica; doppelte Einreihung verhindert
die Eindeutigkeits-Sperre von Asynq (`asynq.Unique`).
Asynq gibt jeden Task gleichzeitig nur an einen Worker, auch wenn mehrere Replicas laufen.
Bricht ein Worker ab oder läuft ein Task in eine Zeitüberschreitung, wird er erneut zugestellt:
Die Zusage ist **mindestens einmal**, nicht „genau einmal“.

### Schnellstart

```bash
# 3 Worker-Replicas starten
WORKER_REPLICAS=3 docker compose up -d

# Status prüfen
docker compose ps worker
```

### Kapazitätsplanung

| Parameter | Formel | Beispiel (3 Replicas) |
|---|---|---|
| Parallele Tasks gesamt | `VAKT_WORKER_CONCURRENCY` × `WORKER_REPLICAS` | 8 × 3 = 24 |
| Redis `maxclients` (Minimum) | `VAKT_WORKER_CONCURRENCY` × `WORKER_REPLICAS` + Reserve | 24 + 10 = 34 |
| RAM-Bedarf (Worker) | ~200 MB × `WORKER_REPLICAS` | ~600 MB |

Redis `maxclients` lässt sich prüfen mit:
```bash
docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning CONFIG GET maxclients'
```

### Hinweise

- `WORKER_HEALTH_PORT` (Standard `9090`) muss pro Replica eindeutig sein, wenn mehrere
  Worker auf demselben Host mit gemappten Ports laufen. Im Docker-Netzwerk ist das
  kein Problem — jede Replica bekommt eine eigene IP.
- Die Prometheus-Scrape-Config oben (`dns_sd_configs` auf den Dienstnamen `worker`)
  findet alle Replicas, weil der Name im Docker-Netz auf jeden Worker-Container auflöst.
- Für `docker compose` (ohne Swarm) ist `deploy.replicas` ab Compose Spec v3.4
  unterstützt.
