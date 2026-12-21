# Operator Runbook — Vakt

Zielgruppe: Systemadministratoren selbst gehosteter Vakt-Instanzen.

---

## 1. Production-Deployment-Checkliste

Vor dem ersten Produktiv-Start oder nach einem Bare-Metal-Neuaufbau:

### Pflicht-Checks

- [ ] **VAKT_SECRET_KEY gesetzt** — Pflicht: mindestens 32 Byte, also 64 Hex-Zeichen:
  ```bash
  grep '^VAKT_SECRET_KEY=' .env | cut -d= -f2 | tr -d '\n' | wc -c
  # Ausgabe muss mindestens 64 sein
  # Generieren: openssl rand -hex 32
  ```
  Wenn Key leer oder zu kurz: API-Container startet nicht (Fatal-Log).

- [ ] **TLS konfiguriert** — der Stack bringt Caddy auf Port 80/443 mit und holt
  das Let's-Encrypt-Zertifikat selbst. Dafür in der `.env` die Domain setzen und
  den DNS-Eintrag auf den Server zeigen lassen:
  ```bash
  VAKT_DOMAIN=vakt.example.com
  ```
  Keinen zweiten Caddy oder nginx auf dem Host starten — Port 80/443 sind belegt.
  Eigener Reverse-Proxy davor: [`docs/wiki/reverse-proxy.md`](../wiki/reverse-proxy.md).

- [ ] **HTTPS-Zertifikat gültig** — Ablauf > 30 Tage:
  ```bash
  echo | openssl s_client -connect vakt.example.com:443 2>/dev/null \
    | openssl x509 -noout -dates
  ```

- [ ] **Backup-Cron aktiv** — täglicher pg_dump (02:00 Uhr empfohlen):
  ```cron
  0 2 * * * cd /opt/vakt && VAKT_BACKUP_PASSPHRASE_FILE=/etc/vakt/backup.key ./scripts/backup.sh /backups/vakt >> /var/log/vakt-backup.log 2>&1
  ```
  Die Passphrase ist Pflicht: `backup.sh` verschlüsselt den Dump immer und fragt
  sonst am Terminal nach — im Cron gibt es keins, der Lauf endet dann mit rc=1
  und ohne Archiv. Datei mit `chmod 600` anlegen.
  Dokumentation: [`docs/operations/backup-restore.md`](backup-restore.md)

- [ ] **Update-Cron konfiguriert** — Watchtower oder manueller Pull-Cron:
  ```bash
  # Watchtower (automatische Image-Updates):
  docker run -d --name watchtower \
    -v /var/run/docker.sock:/var/run/docker.sock \
    containrrr/watchtower --interval 86400

  # Oder: manueller wöchentlicher Update-Cron
  # 0 3 * * 0 cd /opt/vakt && VAKT_BACKUP_PASSPHRASE_FILE=/etc/vakt/backup.key ./scripts/update.sh >> /var/log/vakt-update.log 2>&1
  ```
  **Watchtower aktualisiert ausschließlich Images.** `docker-compose.yml`,
  `Caddyfile` und `scripts/` bleiben dabei auf dem Stand der Erstinstallation —
  Härtungsänderungen, die dort stecken, kommen nie an. Wer Watchtower nutzt,
  braucht zusätzlich einen Weg für die Auslieferungs-Dateien (`./scripts/update.sh`
  bzw. der Handweg aus [`docs/UPGRADE.md`](../UPGRADE.md), Schritt 2).

- [ ] **Firewall** — Port 80/443 offen, Port 5432/6379 nicht von außen erreichbar
- [ ] **Redis-Passwort gesetzt** — `REDIS_PASSWORD` in der `.env` (ohne startet Compose nicht); daraus baut Compose `requirepass` und die `VAKT_REDIS_URL` für api und worker
- [ ] **SMTP konfiguriert** — für Benachrichtigungen und Policy-Akzeptanz-Mails: `VAKT_SMTP_*` setzen

- [ ] **Monitoring eingerichtet** (empfohlen) — Vakt liefert `/health` und
  Prometheus-Metriken; ein fertiges Monitoring-Bundle liegt nicht bei. Anleitung:
  [`docs/wiki/monitoring.md`](../wiki/monitoring.md)

---

## 2. Häufige Probleme

> **Restore / Datenverlust / Host-Verlust:** Für diese Szenarien → [`docs/runbooks/disaster-recovery.md`](../runbooks/disaster-recovery.md). Dieser Abschnitt deckt nur Fix-in-place-Szenarien ohne Restore.

---

### Disk voll — Postgres geht read-only / Container crashen

**Symptom:** Container crashen mit `No space left on device`; PostgreSQL antwortet mit
`ERROR: could not write to file` oder geht in Read-Only-Modus; API gibt 500 für Schreiboperationen.

**Diagnose:**
```bash
# Freien Speicher auf dem Host prüfen
df -h

# Größten Speicherfresser finden (Docker-Volumes)
du -sh /var/lib/docker/volumes/*

# Docker-Log-Größe prüfen (häufig unterschätzt)
du -sh /var/lib/docker/containers/*/

# Dangling Images und Build-Cache
docker system df
```

**Lösung:**
```bash
# 1. Sofort: Alten Build-Cache + Dangling Images entfernen (sicher, kein Datenverlust)
docker image prune -f
docker builder prune -f

# 2. Alte Logs truncaten (Datei bleibt, Inhalt wird geleert — sicher während Container läuft)
truncate -s 0 /var/lib/docker/containers/<container-id>/*-json.log

# 3. Alte Backups aufräumen — LÖSCHT Archive. Vorher prüfen, dass neuere Backups
#    vorhanden und verifiziert sind (backup-verify.sh). Standard-Aufbewahrung von
#    backup-cron.sh: 30 Tage (VAKT_BACKUP_RETENTION_DAYS).
ls -lh /backups/vakt/
find /backups/vakt/ -name "vakt-backup-*.tar.gz*" -mtime +30 -print   # erst ansehen
find /backups/vakt/ -name "vakt-backup-*.tar.gz*" -mtime +30 -delete  # dann löschen

# 4. Nach Bereinigung: Postgres und API neu starten
docker compose restart postgres api
```

**Prävention:**
- Die mitgelieferte `docker-compose.yml` rotiert die Logs ihrer Dienste bereits
  (`max-size: 10m`, `max-file: 5`). Für andere Container auf dem Host:
  Log-Rotation in `/etc/docker/daemon.json`:
  ```json
  { "log-driver": "json-file", "log-opts": { "max-size": "50m", "max-file": "3" } }
  ```
- Disk-Auslastungs-Alert bei > 80 % in Ihrem Host-Monitoring (z. B. Prometheus `node_filesystem_avail_bytes`).

---

### Last-Spike / Performance-Einbruch

**Symptom:** Hohe API-Latenzen, `/health` gibt `degraded` zurück, Requests timeouten.

API- und Worker-Port sind nicht auf dem Host veröffentlicht. Die Abfragen unten
laufen deshalb über den Caddy-Container, der im selben Netz hängt (`wget` ist dort
vorhanden; die API- und Worker-Images haben weder Shell noch `curl`).

**Diagnose:**
```bash
# Metriken über /metrics (Header nur nötig, wenn VAKT_METRICS_TOKEN gesetzt ist)
docker compose exec caddy wget -qO- --header "Authorization: Bearer <VAKT_METRICS_TOKEN>" \
  http://api:8080/metrics | grep -E "vakt_queue_depth|vakt_db_pool"

# Aktive DB-Connections
docker compose exec postgres psql -U vakt -c \
  "SELECT state, count(*) FROM pg_stat_activity WHERE datname='vakt' GROUP BY state;"

# Langsame Queries (sortiert nach Total-Zeit). Geht nur, wenn pg_stat_statements
# in shared_preload_libraries geladen ist — im Standard-Stack ist es das nicht,
# die Abfrage endet dort mit einem Fehler.
docker compose exec postgres psql -U vakt -c \
  "SELECT query, calls, total_exec_time::int/1000 AS total_s, mean_exec_time::int AS mean_ms
   FROM pg_stat_statements ORDER BY total_exec_time DESC LIMIT 10;"

# Worker-Queue-Tiefe je Queue
docker compose exec caddy wget -qO- http://worker:9090/health/queue \
  | jq 'to_entries[] | {queue: .key, pending: .value.pending, active: .value.active}'
```

**Lösung:**
```bash
# Kurzfristig: API-Container neu starten (beendet blockierte Goroutinen)
docker compose restart api

# Wenn der DB-Pool erschöpft ist (vakt_db_pool_in_use nahe VAKT_DB_MAX_CONNS, Default 25):
docker compose exec postgres psql -U vakt -c \
  "SELECT pg_terminate_backend(pid) FROM pg_stat_activity
   WHERE datname='vakt' AND state='idle' AND query_start < NOW() - INTERVAL '5 min';"
```

**Langfristig:** Für Profiling → [Performance-Profiling (pprof)](#performance-profiling-pprof). Für Skalierung → [`docs/operations/scaling.md`](scaling.md).

---

### Queue-Backlog / Worker hängt

**Symptom:** Asynq-Jobs stauen sich (E-Mails/Evidence-Sync verzögert), Worker-Logs zeigen
keine neuen Jobs, `vakt_queue_depth` in Prometheus steigt.

**Diagnose:**
```bash
# Queue-Snapshot vom Worker-Health-Endpoint
docker compose exec caddy wget -qO- http://worker:9090/health/queue | jq .

# Worker-Logs auf Fehler prüfen
docker compose logs worker --tail=50 | grep '"level":"error"'

# Redis erreichbar? (einfache Anführungszeichen: das Passwort wird im Container eingesetzt)
docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning ping'
```

**Was der Queue-Snapshot bedeutet:**
- `pending` > 0 + `active` = 0 → Worker läuft nicht oder hängt
- `retry` > 10 → wiederholte Job-Fehler (Fehlermeldung im Worker-Log lesen)
- `archived` wächst → permanente Fehler, Jobs werden nicht mehr retried

**Lösung:**
```bash
# Worker neu starten (die Jobs liegen in Redis und bleiben erhalten)
docker compose restart worker
```

Archivierte (endgültig fehlgeschlagene) Jobs ansehen oder löschen: Das Worker-Image
enthält kein `asynq`-Kommandozeilenwerkzeug. Wer das braucht, startet es separat im
App-Netz des Stacks (`<projekt>_app-net`) gegen `redis:6379` mit dem `REDIS_PASSWORD`.
Die Fehlermeldung des Jobs steht im Worker-Log.

**Prävention:** In Ihrem Monitoring auf `vakt_queue_depth` und `vakt_queue_archived`
alarmieren (zum Beispiel Warnung bei > 200 wartenden Jobs über 10 Minuten).

---

### "DB Connection refused" beim Start

**Symptom:** API-Container-Logs zeigen `connection refused` oder `dial tcp ... connect: connection refused`

**Ursache:** PostgreSQL noch nicht vollständig bereit, als API-Container startet.

**Lösung:**
```bash
# PostgreSQL-Status prüfen
docker compose ps postgres
docker compose logs postgres | tail -20

# Wenn postgres healthy ist, API neu starten:
docker compose restart api

# Falls postgres nicht startet — Volume-Problem? (ohne -v: Volumes bleiben erhalten)
docker compose down
docker compose up -d postgres
# Auf "database system is ready to accept connections" warten
docker compose up -d
```

**Langfristig:** Der `healthcheck` in `docker-compose.yml` stellt sicher, dass `api` erst startet, wenn `postgres` healthy ist. Bei Problemen `depends_on.postgres.condition: service_healthy` prüfen.

---

### "Redis NOAUTH" oder "WRONGPASS"

**Symptom:** Logs zeigen `NOAUTH Authentication required` oder `WRONGPASS`

**Ursache:** Im Standard-Stack setzt Compose das Redis-Passwort (`requirepass`)
und die `VAKT_REDIS_URL` von api und worker beide aus `REDIS_PASSWORD` in der
`.env`. Eine `VAKT_REDIS_URL` in der `.env` wird dort überschrieben. Ein Mismatch
entsteht typischerweise, wenn `REDIS_PASSWORD` geändert wurde, aber nicht alle
Container neu erzeugt wurden.

**Lösung:**
```bash
# REDIS_PASSWORD in der .env prüfen (nicht leer, keine Leerzeichen)
grep '^REDIS_PASSWORD=' .env

# Redis, API und Worker mit dem aktuellen Wert neu erzeugen
# (restart reicht nicht — er übernimmt geänderte Variablen nicht)
docker compose up -d --force-recreate redis api worker
```

---

### "AI model download stuck"

**Symptom:** KI-Funktionen antworten nicht, `/health` zeigt die KI-Komponente nicht als `ok`

**Ursache:** Der `ollama-init`-Container zieht das Standard-Modell (`qwen2.5:7b`, ~4.5 GB). Das ist kein Fehler — je nach Bandbreite dauert das **3–30 Minuten**.

**Diagnose:**
```bash
docker compose logs ollama-init --follow
```

Erwartet sind Fortschrittszeilen von `ollama pull` für das Modell aus `VAKT_AI_MODEL`
(Standard `qwen2.5:7b`).

**Lösung:** Warten. Die Plattform läuft ohne KI-Funktionen währenddessen normal;
KI-Anfragen schlagen fehl, bis das Modell verfügbar ist.

**Falls Download steckengeblieben ist (> 60 min ohne Fortschritt):**
```bash
docker compose restart ollama ollama-init
```

---

### "Demo-Login zeigt Fehler" / Demo-Credentials funktionieren nicht

**Symptom:** Im Demo-Modus zeigt die Login-Seite keine Rollen-Schaltflächen
(Admin/Analyst), oder ein Klick darauf endet mit einem Fehler.

Ein Klick auf eine Rolle ruft `POST /api/v1/demo/login`. Die API legt dafür eine
eigene Demo-Organisation an und meldet den Besucher serverseitig an; ein Passwort
erreicht den Browser nie.

**Diagnose:**
```bash
# Schritt 1: Ist der Demo-Modus aktiv?
curl -skL http://localhost/health | jq .demo

# Schritt 2: API-Log beim Klick ansehen
docker compose logs api --tail=50 | grep -i demo

# Schritt 3: Migrationen gelaufen?
docker compose logs migrate | tail -20
```

**Häufige Ursachen:**
- `VAKT_DEMO=true` nicht gesetzt → `.env` prüfen, dann `docker compose up -d`
- Höchstzahl gleichzeitiger Demo-Organisationen erreicht (`VAKT_DEMO_MAX_ORGS`, Standard 50)
- Migrationen fehlgeschlagen → `docker compose logs migrate` prüfen
- PostgreSQL-Connection-Problem → siehe "DB Connection refused"

> Demo-Zugänge sind **niemals statisch** — sie werden je Besucher erzeugt und laufen nach 4 Stunden ab.

---

### API antwortet mit 500 für alle Requests

**Symptom:** Alle API-Endpoints geben HTTP 500 zurück

**Diagnose:**
```bash
docker compose logs api | tail -50
# Auf "level":"error" oder "level":"fatal" achten
```

**Häufige Ursachen:**
- Fehlende oder falsche `VAKT_SECRET_KEY` → API startet nicht vollständig
- Datenbank-Schema nicht aktuell → `docker compose run --rm migrate up`
- Redis nicht erreichbar → Anmeldung schlägt standardmäßig fehl (fail-closed);
  `/health` zeigt `redis: error`

---

### Hohe Memory-Nutzung / OOM-Kills

**Symptom:** Container werden vom OOM-Killer beendet

**Diagnose:**
```bash
docker stats
# Der Ollama-Container braucht mit dem Standardmodell qwen2.5:7b rund 4,5 GB
# (Limit im Compose-Stack: 8 GB)
```

**Lösung:**
- Ohne KI: 2 GB RAM, empfohlen 4 GB
- Mit dem Standardmodell `qwen2.5:7b`: 8 GB RAM
- Wenig RAM: kleineres Modell (`VAKT_AI_MODEL=qwen2.5:3b`, ~1,9 GB) oder KI
  abschalten: `VAKT_AI_PROVIDER=disabled` in der `.env` und die Dienste weglassen,
  ohne die Compose-Datei zu ändern:
  `docker compose up -d --scale ollama=0 --scale ollama-init=0`

<a id="pprof"></a>
### Performance-Profiling (pprof)

**Wann:** Memory-Leak-Verdacht über Tage/Wochen, CPU-Hotpath, Goroutine-Leck.

pprof ist **standardmäßig aus**. Aktivieren via `VAKT_PPROF_ENABLED=true` in der
`.env`, dann `docker compose up -d api`. Der pprof-Server lauscht **nur** auf
`127.0.0.1:6060` **im API-Container** — weder von außen noch vom Host aus
erreichbar, und das Image hat kein `curl`. Zugriff über einen Hilfscontainer, der
das Netz des API-Containers mitbenutzt:

```bash
API=$(docker compose ps -q api)

# Goroutine-Dump (Leak-Suche)
docker run --rm --network "container:$API" curlimages/curl -s \
  "http://127.0.0.1:6060/debug/pprof/goroutine?debug=1" | head -40

# Heap-Profil als Datei holen und lokal mit Go öffnen
docker run --rm --network "container:$API" curlimages/curl -s \
  http://127.0.0.1:6060/debug/pprof/heap > heap.pb.gz
go tool pprof -http=:8081 heap.pb.gz   # interaktive Web-UI

# CPU-Profil über 30 s unter Last
docker run --rm --network "container:$API" curlimages/curl -s \
  "http://127.0.0.1:6060/debug/pprof/profile?seconds=30" > cpu.pb.gz
```

Nach der Diagnose `VAKT_PPROF_ENABLED` wieder auf `false` setzen.

### audit_log-Partitionen & Aufbewahrung

`audit_log` ist jahresweise partitioniert. Ein monatlicher Worker-Job
(`audit:partition_maint`, 1. des Monats 03:30 UTC) legt die Partitionen für das
laufende + die nächsten zwei Jahre an und **droppt** Partitionen, die älter als
`VAKT_AUDIT_RETENTION_YEARS` (Default 6) sind. Eine `DEFAULT`-Partition fängt
alles außerhalb der Bereiche, sodass Inserts nie fehlschlagen.

```bash
# Aktuelle Partitionen anzeigen
docker compose exec postgres psql -U vakt -c \
  "SELECT inhrelid::regclass FROM pg_inherits WHERE inhparent='audit_log'::regclass ORDER BY 1;"
```

**Vor dem Droppen archivieren** (wenn gesetzlich/forensisch nötig): die alte
Partition vor dem Job-Lauf sichern, dann erst verfallen lassen:

```bash
docker compose exec postgres pg_dump -U vakt -t audit_log_2020 vakt > audit_log_2020.sql
```

Wer gar nicht droppen will: `VAKT_AUDIT_RETENTION_YEARS=0` (Vorab-Anlage läuft
weiter, nichts wird entfernt).

---

## 3. Log-Interpretation

Vakt verwendet **zerolog** für strukturiertes JSON-Logging. Jede Zeile ist ein JSON-Objekt.

### Format

```json
{"level":"info","method":"POST","uri":"/api/v1/vaktcomply/controls","status":201,"latency":12.4,"time":"2026-05-24T10:23:45Z","message":"request"}
```

### Wichtige Felder

| Feld | Bedeutung |
|---|---|
| `level` | `trace`, `debug`, `info`, `warn`, `error`, `fatal` |
| `time` | Zeitstempel (RFC3339) |
| `message` | Kurztext |
| `error` | Fehlermeldung (bei level error/fatal) |
| `method`, `uri`, `status` | Zugriffslog je Request (`uri` mit geschwärzten Token-Parametern) |
| `latency` | Antwortzeit des Requests in Millisekunden |

Weitere Felder hängen von der Meldung ab (zum Beispiel `org_id`, `stage`, `reason`).

### Log-Level-Bedeutung

| Level | Bedeutung | Aktion nötig? |
|---|---|---|
| `info` | Normalbetrieb | Nein |
| `warn` | Unerwarteter Zustand, aber handled | Beobachten |
| `error` | Fehler aufgetreten, Request fehlgeschlagen | Ja — untersuchen |
| `fatal` | Kritischer Fehler, Prozess beendet | Sofort — der Container startet in einer Schleife neu, bis die Ursache behoben ist |

### Nützliche Log-Befehle

```bash
# Nur Fehler anzeigen:
docker compose logs api 2>&1 | grep '"level":"error"'

# Worker-Job-Fehler:
docker compose logs worker 2>&1 | grep '"level":"error"'

# Alle Requests mit Latenzen > 1 s:
docker compose logs --no-log-prefix api 2>&1 | grep '"message":"request"' | \
  jq -c 'select(.latency > 1000)'
```

---

## 4. Upgrade-Prozedur

Vor jedem Upgrade: Backup erstellen.

```bash
# Standard-Upgrade — nimmt die Auslieferungs-Dateien mit
./scripts/update.sh
```

Von Hand sind es diese Schritte; Schritt 1 ist der, den ein reines
`docker compose pull` auslässt:

```bash
# docker-compose.yml, Caddyfile, scripts/: Handweg aus docs/UPGRADE.md, Schritt 2
VAKT_BACKUP_PASSPHRASE_FILE=/etc/vakt/backup.key ./scripts/backup.sh /backups/vakt
docker compose pull
docker compose run --rm migrate up
docker compose up -d
```

Vollständige Anleitung: [`docs/operations/upgrade.md`](upgrade.md)

---

## 5. Notfall-Kontakte

- GitHub Issues (öffentlich): https://github.com/norvik-ops/vakt/issues
- Security-Meldungen: security@norvikops.de (nicht öffentlich melden)
- Dokumentation: vakt.norvikops.de/docs
