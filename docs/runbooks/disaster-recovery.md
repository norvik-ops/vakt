# Disaster Recovery Playbook

> Audience: on-call operator of a self-hosted Vakt instance.
> Scope: full or partial loss of the production environment.
> Companion docs: [backup-restore.md](../backup-restore.md) (mechanics) ·
> [encryption-at-rest.md](../encryption-at-rest.md) (key model).

This playbook is the end-to-end Disaster Recovery walkthrough: RTO / RPO
targets, Master-Key handling during recovery, and a failure-scenario decision tree.

Service names below are those of the shipped `docker-compose.yml`: `api`,
`worker`, `postgres`, `redis`, `caddy`. Run all commands from the installation
directory (where `.env` lives).

---

## Targets

| Metric | Target | How it's met |
|--------|--------|--------------|
| RPO (Recovery Point Objective) | **≤ 24 h** | Daily 02:00 `scripts/backup.sh` (`pg_dump --format=custom` + evidence files + encrypted key) |
| RTO (Recovery Time Objective) | **≤ 4 h** | Full restore on warm hardware: ~30 min DB + 30 min image pull + 30 min DNS + reserve |
| Backup retention | 30 d daily | `scripts/backup-cron.sh` rotation (`VAKT_BACKUP_RETENTION_DAYS`, default 30) |
| Restore test cadence | Quarterly | ISO 27001 A.8.13, recorded in Vakt Comply → Interne Audits |

A customer who needs faster RPO/RTO needs PITR (WAL streaming) or a hot
standby — both supported by stock PostgreSQL, neither bundled by Vakt's
default compose. They are documented at the bottom under
[Advanced postures](#advanced-postures).

---

## Verified restore drills

| Date | Scope | Result | Measured RTO |
|------|-------|--------|--------------|
| 2026-06-15 | **DB-level end-to-end drill** (`scripts/restore_drill.sh`): `backup.sh` against a live Postgres → `restore.sh` into a **separate fresh** Postgres → data round-trip verified (2/2 rows) → tampered archive rejected | ✅ pass | **~0.1 s** (DB restore + verify of a small dataset) |
| 2026-06-15 | **Script-level drill** (`scripts/restore_test.sh`): HMAC verification, Master-Key decryption, no key leak to stdout, no `/tmp` key-file residue, tampered-archive rejection | ✅ pass | n/a |
| _<fill in>_ | **Full machine-level drill** — fresh VM incl. image pull + DNS, see procedure below | _<pass/fail>_ | _<minutes from "machine empty" to "/health green">_ |

> **What's verified vs. what's left to the operator:** the DB-level drill above
> is a real `backup.sh` → `restore.sh` → verify cycle against fresh Postgres with
> a measured restore time, and runs reproducibly via `scripts/restore_drill.sh`
> (requires Docker). The **DB-restore RTO scales with dataset size**; the ~0.1 s
> above is for a tiny test set. Before a production go-live, run the **full
> machine-level drill** below on a fresh VM (which additionally includes image
> pull + DNS) with your real data volume and record that end-to-end RTO in the
> third row — that is the number that maps to the ≤ 4 h target.

### Full machine-level drill procedure

1. **Take a backup** on the live (or a representative) host:
   `./scripts/backup.sh /backups/vakt`
2. **Start the clock.** On a fresh VM with Docker + Compose but no Vakt
   data, clone the deployment repo, place the backup archive + `.sig`, and
   create a `.env` whose `VAKT_SECRET_KEY` is the key that was active when the
   backup was taken (restore.sh verifies the signature with it).
3. **Start the database only:** `docker compose up -d postgres`
4. **Verify + restore:**
   `./scripts/restore.sh /backups/vakt/vakt-backup-<DATE>.tar.gz`
   (passphrase via `VAKT_BACKUP_PASSPHRASE` / `VAKT_BACKUP_PASSPHRASE_FILE` for
   automation, or interactive prompt).
5. **Boot the stack:** `docker compose up -d`.
6. **Stop the clock** when `curl -fskL http://localhost/health` returns `200`
   (with your own domain: `https://<domain>/health`).
   That elapsed time is your measured **RTO** — record it above.
7. **Negative test:** corrupt a copy of the archive (append a byte) and confirm
   `restore.sh` **rejects** it on the HMAC check (`signature mismatch`).

### Master-Key handling during restore

`restore.sh` needs `VAKT_SECRET_KEY` in `.env` **before** it starts: the archive
signature (`.tar.gz.sig`) is an HMAC derived from the key that was active at
backup time. With a different key the script stops with `HMAC signature mismatch`
and touches nothing. In practice this means: the `.env` must carry the backup's
key, and the copy of the key inside the archive (`secret.key.enc`) is not used
to recover a lost key automatically.

If the key is lost, extract it by hand with the backup passphrase, then run
`restore.sh`:

```bash
tar -xzf vakt-backup-<DATE>.tar.gz ./secret.key.enc
openssl enc -d -aes-256-cbc -pbkdf2 -in secret.key.enc   # prompts for the passphrase
shred -u secret.key.enc
```

`restore.sh` itself decrypts the backed-up key only to verify the passphrase and
never echoes it to stdout/logs (not even in `--dry-run`). A `umask 077` at the
top of the script protects all temp files it creates.

---

## Scenario triage

Use this table first. Each row links to a step-by-step section below.

| Symptom | Severity | Section |
|---------|---------|---------|
| App container restart-loops, DB is fine | Low | [1. App-only recovery](#1-app-only-recovery) |
| DB corrupt or accidentally dropped, host intact | Medium | [2. DB-only restore](#2-db-only-restore) |
| Host lost (disk failure, VM gone) | High | [3. Host rebuild](#3-host-rebuild) |
| Master-key compromised | Critical | [4. Key rotation](#4-key-rotation-after-compromise) |
| Backup archive corrupt or missing | Critical | [5. Last-resort](#5-last-resort) |

---

## 1. App-only recovery

The DB still has all data; the app or worker is sick.

```bash
docker compose ps                                # which containers are unhealthy?
docker compose logs --tail 200 api
docker compose pull api worker                   # if a bad image was rolled out
docker compose up -d --force-recreate api worker
curl -skL http://localhost/health | jq           # 200 + demo:false + version:vX.Y
```

If the issue is a bad migration: an older image cannot start against the newer
schema (its `migrate` step does not know the newer migrations). Roll back by
restoring the pre-upgrade backup **into a freshly created, empty database** and
pinning the previous release in `.env` (`VAKT_TAG=v0.x.y`), then
`docker compose pull && docker compose up -d`. Do not run `restore.sh` over the
upgraded database: `pg_restore --clean --if-exists` only drops objects that are in
the dump, so tables and types created by the newer migrations stay behind, and the
next upgrade fails with "already exists" and a dirty schema. Procedure (back up,
rename the current DB, create an empty one, restore, keep the old DB until
verified): [backup-restore.md](../backup-restore.md#restore-auf-einen-stand-vor-einem-upgrade).
Every migration ships a `.down.sql` and `/migrate down <n>` exists, but do NOT
run it blindly in production — a down migration can drop columns and their data.
The backup is the supported way back. Then file an issue.

---

## 2. DB-only restore

Host is fine, DB is corrupt / dropped / rolled back too far.

```bash
# 1. Stop API + Worker so they don't write during restore. postgres keeps running.
docker compose stop api worker

# 2. Pick the freshest verified backup. The passphrase is REQUIRED: backup.sh
#    always encrypts the dump, so without it backup-verify.sh cannot check the
#    dump and exits 1 rather than claiming "verification passed".
ls -lt /backups/vakt/vakt-backup-*.tar.gz | head -5
VAKT_BACKUP_PASSPHRASE_FILE=/etc/vakt/backup.key \
  ./scripts/backup-verify.sh /backups/vakt/vakt-backup-<DATE>.tar.gz

# 3. Restore. Needs the backup's VAKT_SECRET_KEY in .env (see "Master-Key
#    handling" above), prompts for the backup passphrase, then asks [y/N].
#    This DROPS the current database objects and replaces them with the backup.
./scripts/restore.sh /backups/vakt/vakt-backup-<DATE>.tar.gz

# 4. Bring the app back (migrate runs first and lifts the schema if needed).
docker compose up -d
curl -skL http://localhost/health | jq
```

If the backup predates the last upgrade, use the empty-database procedure from
section 1 instead of step 3 — otherwise objects from the newer migrations remain.

Data loss window = time since the last 02:00 UTC dump (≤ 24 h).
Document the restore as an audit record in Vakt Comply.

---

## 3. Host rebuild

Whole VM lost. Point the DNS name at the new host; Caddy requests a new
Let's Encrypt certificate on first start (the old `caddy_data` volume is gone).

```bash
# 1. Provision the new host with Docker + Compose.
# 2. Clone the deployment repo.
git clone https://github.com/norvik-ops/vakt.git /opt/vakt && cd /opt/vakt

# 3. Recreate .env from your copy of the old one (same VAKT_SECRET_KEY,
#    POSTGRES_PASSWORD, REDIS_PASSWORD, VAKT_DOMAIN, …). No copy of the key?
#    Extract it from the archive first (see "Master-Key handling" above).
cp .env.example .env && chmod 600 .env
nano .env   # old values: VAKT_SECRET_KEY (same as in the backup), POSTGRES_PASSWORD, REDIS_PASSWORD, VAKT_DOMAIN

# 4. Place the freshest backup AND its .sig on the new host.
mkdir -p /backups/vakt
scp old-backup-host:/backups/vakt/vakt-backup-<DATE>.tar.gz* /backups/vakt/

# 5. Start only the database, verify, restore.
docker compose up -d postgres
#    backup-verify.sh needs the passphrase (see §2) — without it: exit 1.
VAKT_BACKUP_PASSPHRASE_FILE=/etc/vakt/backup.key \
  ./scripts/backup-verify.sh /backups/vakt/vakt-backup-<DATE>.tar.gz
./scripts/restore.sh        /backups/vakt/vakt-backup-<DATE>.tar.gz

# 6. Boot the stack.
docker compose pull
docker compose up -d
curl -skL https://<host>/health
```

DNS / TLS / firewall is half the work — keep an infra-as-code (Ansible /
Terraform) copy of the host configuration. The Vakt repo only ships the
application; the host posture (firewall rules, fail2ban, any reverse proxy in
front of the bundled Caddy, monitoring agents) is the operator's responsibility.

Smoke-test after rebuild: `curl -sk https://<host>/health | jq '.status, .version'`,
then log in through the UI and open the dashboard.

---

## 4. Key rotation after compromise

Master Key (VAKT_SECRET_KEY) leaked, suspected leaked, or rotated on schedule.

The key encrypts TOTP seeds, SSO/SMTP/LDAP credentials, backup destination
credentials, webhook secrets, SAML keys and the left-over data of the archived
Vault module (so_secrets). The rotation tool (`backend/cmd/rotate-key`)
decrypts each value with the old key and re-encrypts it with the new one.
There is **no global transaction**: rows are committed one by one, so the run is
an offline operation (API and worker stopped) and an interrupted run is resumed
by re-running with the **same** key pair.

`rotate-key` is **not** part of the container image, and in the Compose stack
the database is not reachable from the host. The full, step-by-step procedure
(build the tool in a Go container, run it inside the stack's database network)
is in [`docs/operations.md` → Schlüssel-Rotation](../operations.md#3-schlüssel-rotation-vakt_secret_key).
Outline:

1. Take a fresh backup BEFORE rotation (`./scripts/backup.sh /backups/vakt`).
   It can only be restored with the OLD key in `.env`.
2. `docker compose stop api worker`
3. Generate a new key (`openssl rand -hex 32`) and store it in your secrets manager.
4. Build and run `rotate-key` with `VAKT_OLD_SECRET_KEY` / `VAKT_NEW_SECRET_KEY`
   until it reports `all stages completed`.
5. Set `VAKT_SECRET_KEY` in `.env` to the new key, `docker compose up -d`.
   All users are signed out (the session-token key is derived from the master key).
6. Verify: log in with a 2FA-enabled account; the TOTP code must be accepted.
7. Take ANOTHER backup with the new key (`./scripts/backup.sh /backups/vakt`).
8. Destroy the old key from operator-side stores once no backup taken with it
   is needed any more.

Regression coverage: `backend/internal/integration_test/rotate_key_real_test.go`
boots a real Postgres, seeds every encrypted column, runs `cmd/rotate-key`
as a child process, and asserts every row decrypts under the new derived
key — and only under that one. The test fails CI if a future refactor
breaks the HKDF chain.

---

## 5. Last-resort

The freshest archive is corrupt and no copy survived.

1. **Check off-site copy** — if you sync to MinIO / S3 / rclone target,
   pull the previous day's archive from there.
2. **Check filesystem snapshots** — ZFS / Btrfs / LVM snapshots on the
   backup host often hold older copies.
3. **No backup at all** — accept partial loss and rebuild from:
   - Source: still in Git (`norvik-ops/vakt` mirror).
   - Org configuration: re-onboard the customer; no shortcut.
   - Compliance evidence: lost permanently if no backup. Inform customer
     and document in their incident register (Vakt Comply → Incidents).
   - Encrypted secrets (TOTP, integration credentials): lost. Users re-enrol
     2FA; admins re-enter integration credentials.

Document the incident in `Vakt Comply → Internal Audits` with a copy of
this section + the actual decisions taken, for the next ISMS review.

---

## Advanced postures

For customers with stricter RPO / RTO targets than the defaults.

| Requirement | Solution | Where to start |
|-------------|----------|----------------|
| RPO ≤ 5 min | PostgreSQL WAL archiving (`pg_basebackup` + `archive_command`) to S3 / MinIO. PITR via `recovery_target_time`. | Stock Postgres docs |
| RTO ≤ 1 h | Hot standby (`primary_conninfo` + streaming replication), promote with `pg_ctl promote`. | Stock Postgres docs |
| Geo-redundancy | Two-region active-passive: WAL ship + standby in second region, fail over via DNS. | Customer-specific; out of bundled scope |

These postures need ops work outside the Vakt repo (storage, network,
monitoring). The Vakt app itself is stateless beyond Postgres, the uploads
volume (evidence files) and the master key, so any vanilla Postgres HA pattern
works — the uploads volume needs its own replication or backup.

---

## Quarterly DR exercise

Every 90 days, on a staging instance. Its `.env` needs the production
`VAKT_SECRET_KEY` for the restore (signature check):

```bash
# 1. Pull yesterday's production backup and its .sig.
scp 'prod:/backups/vakt/vakt-backup-<DATE>.tar.gz*' /tmp/
# 2. Run the full restore path (section 2).
./scripts/restore.sh /tmp/vakt-backup-<DATE>.tar.gz
# 3. Compare counts with production.
docker compose exec postgres psql -U vakt -c \
  "SELECT (SELECT COUNT(*) FROM ck_controls) AS controls,
          (SELECT COUNT(*) FROM ck_evidence) AS evidence,
          (SELECT COUNT(*) FROM ck_risks) AS risks;"
```

Record the run in Vakt Comply → Interne Audits with the date, who ran it,
and the row counts vs. production. Auditors expect this trail for ISO
27001 A.8.13.
