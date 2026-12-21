# Upgrade Guide

This document describes how to upgrade between minor Vakt versions (e.g. 0.5 → 0.6).
Patch releases (0.5.2 → 0.5.3) follow the same procedure but rarely require migration steps.

---

## General Upgrade Procedure

The canonical, step-by-step guide (German) is
[`docs/UPGRADE.md`](https://github.com/norvik-ops/vakt/blob/main/docs/UPGRADE.md).
This page only adds the version notes below. Short form:

```bash
grep '^VAKT_TAG' .env       # 1. pinned version? raise it in .env (or delete the line) first
./scripts/update.sh         # 2. backup, deployment files, images, migration, restart, health check
curl -skL http://localhost/health | jq -r .version   # 3. must show the new version
```

- **`VAKT_TAG` in `.env`:** a pinned version keeps every update on exactly that version,
  silently. Raise or remove it before updating.
- **If `docker compose pull` fails, do not run `docker compose up -d`** — retry the pull.
  Otherwise the old local images start, the `migrate` container fails and the API does not
  come up.

For zero-downtime upgrades in Kubernetes see the Helm section below.

---

## Breaking Changes Format

`CHANGELOG.md` marks breaking changes inline with **Breaking:** in the entry of the release
that introduces them. Steps you have to take before or after the update are described in
[`docs/UPGRADE.md`](https://github.com/norvik-ops/vakt/blob/main/docs/UPGRADE.md), in the
section for that version. A breaking change always states:

- What changed (endpoint, env var, DB column, config key)
- What to do before upgrading (migration, env-var rename, data backfill)
- What happens if you skip the step (hard error, silent regression)

Example:

```
- **Breaking:** VAKT_OLLAMA_* renamed to VAKT_AI_*. Before upgrading: rename the
  variables in your .env. If skipped: AI report generation is silently disabled.
```

---

## Version-specific Notes

### 0.5.x → 0.6.x

No breaking schema changes planned. The upgrade follows the general procedure above.

Key env-var changes introduced in 0.5.x (apply if upgrading from < 0.5):

| Old | New | Notes |
|-----|-----|-------|
| `VAKT_OLLAMA_URL` | `VAKT_AI_BASE_URL` | Rename required |
| `VAKT_OLLAMA_MODEL` | `VAKT_AI_MODEL` | Rename required |
| — | `VAKT_AI_PROVIDER` | New; default `ollama` |
| — | `VAKT_CORS_ORIGINS` | New; default `http://localhost,http://localhost:5173` (in Produktion auf die echte Frontend-Domain setzen; `*` bricht im Nicht-Demo-Modus bewusst ab) |
| — | `VAKT_METRICS_DISABLED` | Opt-out flag; metrics are on by default (set to `true` to disable) |

---

### 0.4.x → 0.5.x

**Breaking:** The Jira integration (`VAKT_JIRA_*` env vars) was removed in 0.5.2.
Remove any Jira env vars from your configuration before upgrading — they are ignored but will produce a startup warning.

**Breaking:** SMTP authentication is now required on ports 587 and 465.
If you use port 587 or 465, set `VAKT_SMTP_USER` and `VAKT_SMTP_PASS`.

**Breaking:** Password minimum length increased from 8 to 10 characters.
Existing passwords are not affected. New passwords (and the setup wizard) now enforce 10 characters + complexity.

---

## Migration Failures

If `docker compose run --rm migrate` fails:

1. Check the migration log — the last applied migration number is printed.
2. Never run `DOWN` migrations in production unless instructed in the changelog.
3. Restore from backup, investigate the failing migration SQL, and re-run.

Back up before every upgrade. `./scripts/update.sh` does this itself; by hand:

```bash
./scripts/backup.sh   # encrypted archive with database, master key and uploads
```

---

## Rollback Strategy

**Rule: the backup taken before the upgrade IS the rollback path.**

Running `DOWN` migrations over many versions is not a supported rollback — Down
migrations over 100+ steps are error-prone and untested. Use the backup instead.

### When to roll back

Roll back if:
- The health check after `update.sh` fails and the service does not recover
- A critical regression is discovered within the first hours after upgrade

### How to roll back

> **The restore overwrites the database.** Everything entered since the backup was taken is
> lost. If the broken version has already been in use, take a fresh backup of the current state
> first (`./scripts/backup.sh`), so nothing is gone for good.

```bash
# 1. Stop the broken version — the database keeps running, the restore needs it
docker compose stop api worker

# 2. Restore the backup taken before the upgrade (needs the .tar.gz and its .sig)
./scripts/restore.sh <backup-file.tar.gz>

# 3. Pin the previous version in .env, then start it
sed -i '/^VAKT_TAG=/d' .env && echo 'VAKT_TAG=v0.X.Y' >> .env
docker compose up -d
```

Replace `v0.X.Y` with the version that was running before the upgrade.
`update.sh` prints it at the start of each run (`Current tag: … (rollback reference)`).
Setting `VAKT_TAG` in `.env` instead of on the command line keeps the pin for later commands.
Remove the line again once a fixed version is out. Details on the restore:
[Backup & Restore](../backup-restore.md).

### If migrations already ran

If `docker compose run --rm migrate` already completed before the failure:

- The DB schema is ahead of the old image. The `migrate` container of the old version
  can fail on start, because the database carries migrations it does not know.
- Restore the DB backup first, then start the old image.
- The backup-before-migrate step in `update.sh` is mandatory for exactly this reason.

### If update.sh backup step failed

If `update.sh` exited at Step 1 (backup failure), no image was pulled and no
migration ran — the current version is still running. Fix the backup issue first.

> **Note:** `down` migrations (`docker compose run --rm migrate down N`) are intended only
> for development environments where schemas are reset frequently. Never use
> `migrate down` as a production rollback path.

---

## Helm / Kubernetes Upgrade

The chart lives in the repository under `helm/vakt/`. There is **no published
chart repository**, so `helm repo add`/`helm repo update` have nothing to fetch —
pull the new revision and install from the working tree.

```bash
# Pull the updated chart
git pull
helm dependency update ./helm/vakt

# Dry-run to preview changes
helm upgrade vakt ./helm/vakt --dry-run -f values.yaml

# Apply
helm upgrade vakt ./helm/vakt -f values.yaml --wait --timeout 5m
```

Rolling updates: the Deployment uses `RollingUpdate` strategy.

The schema migration needs no extra flag. `templates/migrate-job.yaml` is a
`pre-install,pre-upgrade` Helm hook with `hook-weight: "-5"`, so it runs to
completion **before** any API or worker pod is replaced. It is on by default and
switched off — not on — via `migrateJob.enabled=false`, for the case where the
schema is migrated out of band:

```bash
helm upgrade vakt ./helm/vakt -f values.yaml --set migrateJob.enabled=false --wait
```

---

## Recurring Database Maintenance

### audit_log Partition Maintenance

`audit_log` is a range-partitioned table keyed on `created_at`, with one partition per year.
Rows outside the existing partitions fall into `audit_log_default`.

No manual step is needed: a monthly worker job creates the partitions for the current and the
next two years ahead of time. It also drops partitions older than `VAKT_AUDIT_RETENTION_YEARS`
(default 6; `0` keeps all partitions). Choose that value according to your legal retention
period. This only works while the `worker` container is running.

---

## Support

- Issues: GitHub Issues tracker
- Community: GitHub Discussions
- Vakt Pro: e-mail support under the [Vakt Pro SLA](https://vakt.norvikops.de/sla) (first response target: 3 business days; security patches for the current release only). The SLA sets targets, not guarantees.
