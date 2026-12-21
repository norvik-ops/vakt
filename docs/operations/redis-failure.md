# Runbook: Redis-Ausfall

Dieses Runbook beschreibt die Diagnose und Behebung eines Redis-Ausfalls in einer Vakt-Instanz.
Redis ist kritisch für Asynq-Job-Queues, Sitzungen (Refresh-Token, Sperrliste) und
Rate-Limiter.

Alle `redis-cli`-Befehle laufen im Redis-Container. Die einfachen Anführungszeichen
sind Absicht: `$REDIS_PASSWORD` wird dort aus der Umgebung des Containers eingesetzt,
nicht aus Ihrer Shell (dort ist die Variable meist leer, und Redis antwortet mit
`NOAUTH`).

---

## Symptome

- Asynq-Jobs werden nicht mehr verarbeitet (keine neuen Tasks in der Queue)
- Login schlägt mit HTTP 503 fehl (die Login-Sperre kann nicht geprüft werden; Vakt
  lehnt dann ab, statt ungeschützt anzumelden)
- `/health` der API meldet `degraded` mit `"redis": {"status": "error"}`
- Der Readiness-Endpunkt des Workers (`/health/ready`) antwortet mit 503
- API-Logs zeigen `redis: connection refused` oder `dial tcp <host>:6379: connect: connection refused`
- Rate-Limiter können nicht zählen

---

## Diagnose

**1. Container-Status prüfen:**

```bash
docker compose ps redis
```

Erwartetes Ergebnis: `running (healthy)`. Bei `Exit` oder `restarting` → direkt zu Neustart-Prozedur.

**2. Letzte Logs:**

```bash
docker compose logs redis --tail=50
```

Häufige Fehler:
- `MISCONF Redis is configured to save RDB snapshots, but it's currently not able to persist on disk` → Disk-Problem
- `Fatal error, can't open config file` → Konfigurations-Fehler beim Start
- `Authentication required` oder `WRONGPASS` → Passwort-Mismatch (siehe unten)

**3. Konnektivität prüfen:**

```bash
docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning ping'
```

Erwartete Antwort: `PONG`. Bei `WRONGPASS` passt das Passwort im Container nicht zu dem,
mit dem Redis gestartet wurde (siehe „Häufige Ursache“ unten).

**4. Replikation / Info:**

```bash
docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning info replication'
```

Bei Standalone-Setup (Standard): `role:master` erwartet. Falls `role:slave` ohne konfigurierten Master → Konfigurationsproblem.

**5. Memory-Auslastung:**

```bash
docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning info memory' | grep used_memory_human
```

Redis läuft mit `--maxmemory 400mb` und `allkeys-lru`: Ist der Speicher voll, verdrängt
es die ältesten Schlüssel, statt abzustürzen.

---

## Neustart-Prozedur

**Schritt 1 — Redis neu starten:**

```bash
docker compose restart redis
```

**Schritt 2 — Konnektivität verifizieren (innerhalb ~10 Sekunden):**

```bash
docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning ping'
# Erwartete Antwort: PONG
```

**Schritt 3 — Worker neu verbinden (Asynq reconnect erzwingen):**

```bash
docker compose restart worker
```

**Schritt 4 — Verify Worker-Readiness** (der Worker-Port ist nicht veröffentlicht; die
Abfrage läuft über den Caddy-Container im selben Netz):

```bash
docker compose exec caddy wget -qO- http://worker:9090/health/ready
# Erwartet: HTTP 200 mit JSON; bei 503 meldet wget einen Fehler
```

**Schritt 5 — Asynq-Queue prüfen (optional):**

```bash
docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning llen "asynq:{default}:pending"'
```

---

## Häufige Ursache: REDIS_PASSWORD nicht gesetzt

Fehlt `REDIS_PASSWORD` in der `.env`, startet der Stack gar nicht: `docker compose`
bricht mit „required variable REDIS_PASSWORD is missing a value“ ab. Compose setzt aus
diesem einen Wert sowohl `requirepass` für Redis als auch die `VAKT_REDIS_URL` für api
und worker. Ein `WRONGPASS` entsteht deshalb fast immer, wenn der Wert geändert wurde,
aber nicht alle drei Container neu erzeugt wurden.

**Prüfen:**

```bash
grep REDIS_PASSWORD .env
```

Nach einer Korrektur alle drei Container mit dem aktuellen Wert neu erzeugen:

```bash
docker compose up -d --force-recreate redis api worker
```

---

## Daten-Recovery bei Volume-Korruption

### RDB-Snapshot (Standard)

Redis speichert Snapshots in `/data/dump.rdb` im Container (Volume
`<projekt>_redis_data`, `<projekt>` = Name des Installationsverzeichnisses).

**Snapshot-Datei prüfen:**

```bash
docker compose exec redis ls -lh /data/dump.rdb
```

**Manuelles Backup des Snapshots:**

```bash
docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning SAVE'
docker compose cp redis:/data/dump.rdb ./redis-dump-$(date +%Y%m%d%H%M%S).rdb
```

### AOF

AOF ist in der Standard-Konfiguration **nicht aktiviert**. Wenn aktiviert, liegt die Datei unter `/data/appendonly.aof`.

### Volume neu erstellen (letzte Option)

Wenn das Volume irreparabel korrupt ist, kann es neu erstellt werden. Das löscht
**nur** den Redis-Datenbestand — keine Compliance-Daten (die liegen in PostgreSQL) und
keine Evidence-Dateien. Wenn möglich vorher den Snapshot sichern (oben). **Konsequenzen:**

| Was geht verloren | Auswirkung |
|-------------------|------------|
| Refresh-Token und Sperrliste | Alle eingeloggten User müssen sich neu anmelden |
| Asynq-Queue (wartende und laufende Tasks) | Nicht mehr verarbeitete Tasks gehen verloren |
| Rate-Limiter- und Login-Sperr-Zähler | Werden zurückgesetzt |
| Periodische Jobs | Der Scheduler reiht sie zum nächsten planmäßigen Zeitpunkt wieder ein |

```bash
# Volume-Namen prüfen (Standard-Installation unter /opt/vakt: vakt_redis_data)
docker volume ls | grep redis_data

docker compose stop api worker redis
docker compose rm -f redis              # entfernt nur den gestoppten Container
docker volume rm vakt_redis_data        # LÖSCHT den Redis-Datenbestand
docker compose up -d                    # legt ein leeres Volume an und startet alles
```

---

## Auswirkung auf Asynq-Queue im Detail

- **Laufende Tasks** (an einen Worker übergeben): Bricht nur der Worker ab, stellt
  Asynq sie nach Ablauf der Bearbeitungsfrist erneut zu (mindestens einmal). Geht der
  Redis-Datenbestand verloren, sind sie weg.
- **Wartende Tasks** (noch in der Queue): Überstehen einen Redis-Neustart über den
  RDB-Snapshot nur, wenn er aktuell ist; nach dem Löschen des Volumes sind sie weg.
- **Periodische Jobs**: Der Scheduler im `worker`-Prozess reiht sie zum nächsten
  planmäßigen Zeitpunkt wieder ein.
- **Eindeutigkeits-Sperren** (`asynq.Unique`): Verhindern, dass derselbe periodische Job
  doppelt eingereiht wird.

Bei Datenverlust in der Queue: Aktionen, die Sie in der Oberfläche angestoßen hatten
(zum Beispiel Exporte oder Berichte), erneut auslösen.

---

## Monitoring

Ein fertiges Monitoring-Bundle liegt Vakt nicht bei. Überwachen Sie in Ihrem
Monitoring `/health` der API (Komponente `redis`) und die Prometheus-Metriken
`vakt_queue_depth` und `vakt_queue_archived` (siehe
[`docs/wiki/monitoring.md`](../wiki/monitoring.md)). Bei wiederholten Ausfällen →
[`redis-ha.md`](redis-ha.md).

---

*Stand: 2026-12-20*
