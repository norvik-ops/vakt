# pgBouncer — Connection Pooling

pgBouncer is part of the shipped Docker Compose stack. It sits between the
Vakt API/worker and PostgreSQL (both connect to `pgbouncer`, set via
`VAKT_DB_HOST: pgbouncer` in `docker-compose.yml`), multiplexing application
connections into a smaller server-side pool. The `migrate` service connects to
`postgres` directly.

## Why it matters

pgxpool opens up to 25 connections per process by default (`VAKT_DB_MAX_CONNS`),
so API + worker can ask for 50. The bundled Postgres runs with
`max_connections = 50`. pgBouncer caps the server side at `DEFAULT_POOL_SIZE`
(20) per user/database pair, so the client side can be larger than what Postgres
allows. This matters even more when several Vakt instances share one external
Postgres server.

## Configuration (docker-compose.yml)

| Variable | Default | Description |
|---|---|---|
| `POOL_MODE` | `transaction` | Transaction-level pooling — best throughput |
| `DEFAULT_POOL_SIZE` | `20` | Max server connections per user/database pair |
| `MAX_CLIENT_CONN` | `100` | Max simultaneous client connections |
| `IGNORE_STARTUP_PARAMETERS` | `extra_float_digits` | pgx sends this on connect; pgBouncer must ignore it |
| `SERVER_RESET_QUERY` | `DISCARD ALL` | Resets server state between transactions |

## Pool-Sizing Formula

```
DEFAULT_POOL_SIZE = max_postgres_connections / number_of_vakt_instances
```

Example: an external Postgres with `max_connections = 100`, 4 Vakt instances →
`DEFAULT_POOL_SIZE = 25`.

Reserve ~10 connections for direct admin/migration access:
`DEFAULT_POOL_SIZE = (100 - 10) / 4 = 22`

## Transaction Mode and Prepared Statements

Vakt is configured to use `QueryExecModeCacheDescribe` (see `internal/shared/db/db.go`),
which is compatible with pgBouncer transaction mode. Do not change this to
`QueryExecModeCacheStatement` — prepared statements do not survive across
transactions in transaction mode.

## Disabling pgBouncer

Change `VAKT_DB_HOST: pgbouncer` to `VAKT_DB_HOST: postgres` in the `api` and
`worker` services and remove the `pgbouncer` entries from their `depends_on`.
Then mind `max_connections`: with the defaults, API + worker may open up to 50
connections, which is exactly the bundled Postgres limit — lower
`VAKT_DB_MAX_CONNS` accordingly. Changes to `docker-compose.yml` are overwritten
by the next update of the delivery files (see `docs/UPGRADE.md`); keep them in a
`docker-compose.override.yml` instead.

## Monitoring

The pgBouncer admin console (`SHOW pools;`) is not enabled for the `vakt` user
in the shipped stack (no `ADMIN_USERS`/`STATS_USERS` set). Watch the server side
in Postgres instead:
```bash
docker compose exec postgres psql -U vakt -d vakt -c \
  "SELECT state, count(*) FROM pg_stat_activity WHERE datname = 'vakt' GROUP BY state;"
```
