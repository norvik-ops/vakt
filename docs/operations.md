# Vakt — Betriebsdokumentation

Zielgruppe: DACH-Systemadministratoren, die eine selbst gehostete Vakt-Instanz betreiben.

---

## 0. SLA-Übersicht (RTO/RPO)

Vakt ist **self-hosted** — die SLAs werden durch das Betriebsmodell des Kunden selbst bestimmt. Vakt liefert die Mechanik (Backups, Healthchecks, Migrations), nicht die Garantien. Die unten genannten Zielwerte gelten für den **Default-Single-Node-Betrieb** mit täglichem Backup. Eine eingebaute Hochverfügbarkeit (mehrere Datenbank-Knoten) gibt es nicht.

| Szenario | RTO | RPO | Bemerkung |
|---|---|---|---|
| API-/Worker-Container-Crash | 30 s | 0 | Docker-Restart-Policy `unless-stopped`; Asynq-Jobs werden retried |
| Redis-Datenverlust | 2 min | offene Jobs | Sitzungen, Job-Queue, Zähler; alle Nutzer müssen sich neu anmelden, noch nicht abgearbeitete Jobs fehlen |
| DB-Korruption (Single-Node) | 30–60 min | bis 24 h | Letztes tägliches Backup (`scripts/backup.sh`) |
| Vollständiger Serververlust | 1–2 h | bis 24 h | Re-Deploy + Backup-Restore |
| Kubernetes-Pod-Eviction (Helm) | 60 s | 0 | Nur mit `api.replicaCount` ≥ 2; das Chart setzt ein PodDisruptionBudget (`pdb.enabled`, Default an), Default ist aber 1 Replica |
| Region-Outage (Cloud) | nicht garantiert | nicht garantiert | Erst mit HA-Story möglich; aktuell „run another instance in another region" |

**Empfehlungen für Customer-SLA-Definitionen:**

- Tägliches Backup ist Pflicht. Wer einen RPO < 24 h braucht, kann `backup.sh` häufiger laufen lassen oder WAL-Archiving (Point-in-Time-Recovery) auf Postgres selbst einrichten. Vakt liefert dafür keine fertige Konfiguration.
- Wer einen RTO < 15 min braucht, muss eine zweite Vakt-Instanz als Hot-Standby vorhalten und manuell umschalten. Eine eingebaute HA-Lösung gibt es nicht.
- Cloud-Provider-Outages sind durch Multi-Region-Deployment des Kunden zu adressieren, nicht durch Vakt selbst.

---

## 1. Backup und Wiederherstellung

### Backup erstellen

Das beiliegende Skript sichert die PostgreSQL-Datenbank **und** das
Uploads-Volume (Evidence-Dateien). Es verschlüsselt den Dump mit GPG (AES-256)
und signiert das Archiv per HMAC-SHA256.

> **Korrigiert 2026-07-30.** Hier stand ein Aufruf mit den Schaltern
> `--db-url`, `--upload-dir`, `--output-dir` und `--passphrase`. **Diese Schalter
> existieren nicht** — `backup.sh` liest seine Konfiguration aus der Umgebung und
> nimmt genau **ein** Argument: das Zielverzeichnis. Der dokumentierte Befehl hätte
> `--db-url` still als Zielverzeichnis interpretiert und alles Übrige ignoriert.

Konfiguration kommt aus der Umgebung (oder aus `.env` im Arbeitsverzeichnis):

```bash
# Tägliches vollständiges Backup — das EINZIGE Argument ist das Zielverzeichnis.
VAKT_DB_URL="postgres://vakt:PASSWORT@localhost:5432/vakt" \
VAKT_SECRET_KEY="$(cat /etc/vakt/secret.key)" \
VAKT_BACKUP_PASSPHRASE_FILE=/etc/vakt/backup.key \
  bash scripts/backup.sh /mnt/backup/vakt
```

Ergebnis sind zwei Dateien in `/mnt/backup/vakt/`:
`vakt-backup-YYYY-MM-DD_HH-MM-SS.tar.gz` und die zugehörige `.tar.gz.sig`.
Ohne die `.sig` verweigert `restore.sh` die Wiederherstellung.

**Datenbank-Zugriff:** Steht Postgres im Compose-Stack, ist es vom Host aus
**nicht** erreichbar (`db-net` ist `internal: true`, kein veröffentlichter Port).
`backup.sh` erkennt das und führt `pg_dump` im DB-Container aus. Bei einer
externen/managed Datenbank nutzt es das Host-Binary. Erzwingen lässt sich das mit
`VAKT_BACKUP_PG_MODE=container|host`.

**Empfohlener Zeitplan:** Täglich um 02:00 Uhr, Aufbewahrung 30 Tage — am besten
über den Wrapper `scripts/backup-cron.sh` (erstellen → verifizieren → optional
off-site → rotieren) statt direkt über `backup.sh`:

```cron
0 2 * * *  root  cd /opt/vakt && VAKT_BACKUP_DIR=/mnt/backup/vakt bash scripts/backup-cron.sh run >> /var/log/vakt-backup.log 2>&1
```

Alternativ gibt es einen Opt-in-Container, der den Zeitplan selbst fährt
(`--profile backup`). **Der braucht einen Internet-Ausgang bei jedem Start** —
er lädt `gpg`/`openssl` und `rclone` (für die Off-Site-Ziele `s3`/`sftp`) nach,
die im Basis-Image fehlen — und läuft in einer
**Air-Gap-Installation nicht**. Dort ist der Host-Cron oben der richtige Weg.

Off-Site-Ziel `sftp`: Der Host-Schlüssel des Servers ist Pflicht
(Einstellungen → System → Backup-Ziel bzw. `BACKUP_DEST_HOST_KEY`). Ohne
passenden Schlüssel lädt Vakt nichts hoch. Ermitteln mit
`ssh-keyscan -t ed25519 <host>` und mit der Angabe des Anbieters abgleichen.
Begründung und Details in
[Konfiguration → Automatische Backups](wiki/configuration.md#automatische-backups-s89-4).

### Wiederherstellung testen (Dry-Run)

> **Ebenfalls korrigiert 2026-07-30:** `restore.sh` kennt kein
> `--backup-file` und kein `--passphrase`. Das Archiv ist ein **Positionsargument**,
> die Passphrase kommt aus der Umgebung. `--dry-run` gibt es wirklich.

```bash
VAKT_SECRET_KEY="$(cat /etc/vakt/secret.key)" \
VAKT_BACKUP_PASSPHRASE_FILE=/etc/vakt/backup.key \
  bash scripts/restore.sh /mnt/backup/vakt/vakt-backup-2026-05-17_02-00-00.tar.gz --dry-run
```

`--dry-run` prüft die HMAC-Signatur, entpackt das Archiv und entschlüsselt den
Schlüssel, spielt aber nichts in die Datenbank ein. Regelmäßiger Dry-Run-Test
(empfohlen: wöchentlich) stellt sicher, dass das Backup lesbar und vollständig
ist. Die `.tar.gz.sig` muss neben dem Archiv liegen.

### Wiederherstellung auf neuem Server

1. Neuen Server provisionieren und Docker + Docker Compose installieren.
2. `.env`-Datei mit identischen Werten (`VAKT_SECRET_KEY`, `POSTGRES_PASSWORD`,
   usw.) übertragen. `restore.sh` prüft die Signatur mit dem `VAKT_SECRET_KEY`, der
   beim Backup aktiv war. Ist die alte `.env` verloren, den Key zuerst aus dem
   Archiv holen ([Backup & Restore → Key aus dem Archiv zurückholen](backup-restore.md#key-aus-dem-archiv-zurückholen)).
3. Backup-Datei **und** ihre `.sig` auf den neuen Server kopieren. Kommt das
   Backup aus dem Off-Site-Ziel, beide Dateien von dort in dasselbe Verzeichnis
   holen (Nextcloud-Oberfläche, `sftp`, `rclone` …). Ohne `.sig` lehnt
   `restore.sh` ab.
4. Stack starten, damit die Datenbank läuft: `docker compose up -d postgres`
5. Wiederherstellung ausführen (Archiv **und** `.sig` müssen beide vorliegen):
   ```bash
   VAKT_SECRET_KEY="$(cat /etc/vakt/secret.key)" \
   VAKT_BACKUP_PASSPHRASE_FILE=/etc/vakt/backup.key \
     bash scripts/restore.sh /path/to/vakt-backup-YYYY-MM-DD_HH-MM-SS.tar.gz
   ```
   Die Evidence-Dateien werden **vor** der Datenbank zurückgespielt, damit ein
   Abbruch beim Datenbank-Schritt sie nicht verliert.
6. Restlichen Stack starten: `docker compose up -d`

---

## 2. Upgrade-Prozess

> **Kanonische Update-Anleitung: [`docs/UPGRADE.md`](UPGRADE.md)** — dort auch, was ein
> `VAKT_TAG`-Pin in der `.env` bewirkt und was nach einem abgebrochenen `docker compose pull`
> zu tun ist (nicht `up -d`, sondern den Pull wiederholen).

### Normales Upgrade (rolling)

```bash
cd /opt/vakt
./scripts/update.sh
```

Von Hand sind es diese Schritte:

```bash
# 1. Auslieferungs-Dateien holen (docker-compose.yml, Caddyfile, scripts/).
#    Ein `docker compose pull` fasst sie NICHT an — Härtungen und Konfigurations-
#    änderungen stecken aber genau dort. Handweg (auch mit Versions-Pin):
#    docs/UPGRADE.md, Schritt 2 — nicht `git pull`.

# 2. Neue Images ziehen
docker compose pull

# 3. Container neu starten (kurze Downtime ~10 s)
#    Ohne Dienstliste: Compose erzeugt genau die Container neu, deren
#    Konfiguration sich in Schritt 1 geändert hat.
docker compose up -d
```

Der `migrate`-Container läuft automatisch vor dem API-Container und wendet alle
neuen Datenbankmigrationen an. Der API-Container startet erst, wenn die
Migration erfolgreich beendet wurde (`depends_on: migrate: condition:
service_completed_successfully`).

### Vor dem Upgrade

- `CHANGELOG.md` auf Breaking Changes prüfen.
- Backup erstellen (siehe Abschnitt 1).
- Bei Major-Versionssprüngen: Upgrade-Anleitung im CHANGELOG lesen.

### Rollback nach fehlgeschlagenem Upgrade

Die Reihenfolge ist wichtig: Erst die Datenbank auf den alten Stand bringen, dann
das alte Image starten. Ein altes Image gegen ein neueres Schema startet nicht
(der `migrate`-Dienst kennt die neueren Migrationen nicht).

1. App-Dienste anhalten: `docker compose stop api worker`
2. Backup aus Schritt „Vor dem Upgrade" **in eine leere Datenbank** einspielen:
   [Restore auf einen Stand vor einem Upgrade](backup-restore.md#restore-auf-einen-stand-vor-einem-upgrade).
   **Das ersetzt alle Daten seit dem Backup.** Ein `restore.sh` über die bestehende
   Datenbank ließe die Tabellen der neuen Migrationen liegen; das nächste Upgrade
   scheiterte dann an „already exists“.
3. Vorherige Version in der `.env` festlegen:
   ```bash
   VAKT_TAG=v0.46.21   # die Version vor dem Upgrade
   ```
4. Altes Image holen und Stack starten:
   ```bash
   docker compose pull
   docker compose up -d
   ```

> **Hinweis:** Ein Rollback der Datenbank ist nur möglich, wenn das Backup vor
> der Migration erstellt wurde. Migrationen sind nicht automatisch rückgängig
> zu machen.

---

## 3. Schlüssel-Rotation (`VAKT_SECRET_KEY`)

> **Warnung:** `VAKT_SECRET_KEY` ist der Masterschlüssel für alle
> verschlüsselten Geheimnisse (TOTP-Secrets, SSO-, SMTP- und LDAP-Zugangsdaten,
> Webhook-Secrets). Den Schlüssel
> **nur** rotieren, wenn er kompromittiert wurde oder dies von internen
> Richtlinien vorgeschrieben wird.

### Was rotiert wird

Das Werkzeug `backend/cmd/rotate-key` entschlüsselt jedes gespeicherte Secret mit
dem alten Schlüssel und verschlüsselt es mit dem neuen. Es arbeitet diese Stellen ab:

- TOTP-Secrets der Nutzer (`totp_secrets.secret`)
- SSO-Client-Secret, SMTP- und LDAP-Passwort, Backup-Passphrase, Backup-Ziel und
  Backup-Benachrichtigungs-Webhook (`org_oidc_configs`, `organizations`)
- SAML-Schlüssel (`org_saml_configs.key_pem`)
- Webhook-Secrets und Alarm-Kanäle (`webhooks`, `notification_channels`)
- GitHub-Token und Cloud-Integrationen (Altdaten)
- Altdaten des archivierten Vakt Vault (`so_secrets`)

Jede Zeile landet in genau einer von vier Gruppen (rotiert, schon mit neuem
Schlüssel, kein Geheimnis enthalten, nicht lesbar). Gibt es nicht lesbare Zeilen,
endet der Lauf mit einem Fehler und nennt sie. Klartexte liegen nur im Arbeitsspeicher.

**Rotation ist ein Offline-Vorgang:** API und Worker sind gestoppt, das Werkzeug
läuft bis zum Ende durch, erst dann wird der Schlüssel getauscht. Bricht ein Lauf
ab, ist die Datenbank gemischt (ein Teil alt, ein Teil neu verschlüsselt). Dann mit
**demselben** Schlüsselpaar erneut starten; bereits rotierte Zeilen erkennt es.
Den alten Schlüssel erst wegwerfen, wenn ein Lauf ohne Fehler endet.

### Voraussetzung: Wo das Werkzeug läuft

`rotate-key` ist **nicht** im Container-Image enthalten. Es liegt als Go-Quelltext
im Repository und braucht eine direkte Verbindung zur Datenbank.

- **Externe Datenbank, die vom Host erreichbar ist, und Go 1.26 auf dem Host:**
  `make rotate-key` (ruft `scripts/rotate-key.sh`, das `go run ./cmd/rotate-key` startet).
- **Standard-Compose-Stack:** Die Datenbank ist vom Host aus nicht erreichbar
  (`db-net` ist `internal: true`). `make rotate-key` scheitert hier. Das Werkzeug
  wird stattdessen in einem Go-Container gebaut und in einem zweiten Container im
  Datenbank-Netz ausgeführt (Schritt 4 unten).

### Ablauf (Compose-Stack)

#### Schritt 1: Backup erstellen (zwingend vor jeder Rotation)

```bash
cd /opt/vakt
make backup
```

Das Backup enthält den **alten** Schlüssel. Es lässt sich nur mit dem alten
Schlüssel in der `.env` wiederherstellen (siehe [Backup & Restore](backup-restore.md)).

#### Schritt 2: Dienste stoppen

```bash
docker compose stop api worker
```

#### Schritt 3: Neuen Schlüssel erzeugen

```bash
openssl rand -hex 32
```

Den Wert sofort sicher ablegen (Passwort-Manager). Den alten Schlüssel noch behalten.

#### Schritt 4: Werkzeug bauen und ausführen

```bash
# 4a. Bauen — in einem Go-Container, der Internet für die Go-Module braucht
mkdir -p /tmp/vakt-rotate
docker run --rm -v "$PWD/backend":/src -v /tmp/vakt-rotate:/out -w /src \
  -e CGO_ENABLED=0 golang:1.26 go build -o /out/rotate-key ./cmd/rotate-key

# 4b. Ausführen — im Datenbank-Netz des Stacks (<projekt>_db-net, prüfen mit
#     `docker network ls | grep db-net`). POSTGRES_PASSWORD und VAKT_SECRET_KEY
#     kommen aus der .env. Das Passwort geht über PGPASSWORD (vom pgx-Treiber
#     gelesen) und steht nicht in der URL — so stören Sonderzeichen wie @ / # ?
#     nicht, die in einer URL kodiert sein müssten.
set -a; . ./.env; set +a
docker run --rm --network vakt_db-net \
  -v /tmp/vakt-rotate/rotate-key:/rotate-key:ro \
  -e PGPASSWORD="$POSTGRES_PASSWORD" \
  -e VAKT_DB_URL="postgres://vakt@postgres:5432/vakt?sslmode=disable" \
  -e VAKT_OLD_SECRET_KEY="$VAKT_SECRET_KEY" \
  -e VAKT_NEW_SECRET_KEY="<neuer Schlüssel aus Schritt 3>" \
  gcr.io/distroless/static-debian12 /rotate-key
```

Am Ende steht `rotate-key: all stages completed`. Steht dort
`at least one stage reported an error`, den Schlüssel **nicht** tauschen: Ausgabe
prüfen und mit demselben Schlüsselpaar erneut ausführen.

Bei externer Datenbank statt 4a/4b:

```bash
# Passwort über PGPASSWORD statt in der URL (Sonderzeichen müssten dort URL-kodiert sein)
PGPASSWORD="<db-passwort>" VAKT_DB_URL="postgres://vakt@<db-host>:5432/vakt" \
  bash scripts/rotate-key.sh --old-key "<alter Schlüssel>" --new-key "<neuer Schlüssel>"
```

Ohne `--new-key` erzeugt das Skript selbst einen Schlüssel und gibt ihn aus.

#### Schritt 5: Schlüssel in der Konfiguration tauschen

In der `.env` `VAKT_SECRET_KEY` auf den neuen Wert setzen (bzw. die Datei hinter
`VAKT_SECRET_KEY_FILE` oder das Kubernetes-Secret).

#### Schritt 6: Stack neu starten und verifizieren

```bash
docker compose up -d
curl -skL http://localhost/health | jq .
rm -f /tmp/vakt-rotate/rotate-key
```

Alle Nutzer werden abgemeldet: Der Schlüssel, mit dem Sitzungs-Token signiert
werden, wird aus `VAKT_SECRET_KEY` abgeleitet und ändert sich mit. Danach mit einem
Konto mit aktivierter 2FA anmelden: Der TOTP-Code muss angenommen werden — damit
ist belegt, dass die Secrets unter dem neuen Schlüssel lesbar sind.

#### Schritt 7: Alten Schlüssel vernichten

Den alten Schlüssel aus Passwort-Manager, `.env`-History und Notizen entfernen —
**aber erst, wenn kein Backup mehr gebraucht wird, das mit ihm erstellt wurde.**
Backups vor der Rotation brauchen den alten Schlüssel zum Wiederherstellen. Nach
der Rotation sofort ein neues Backup erstellen (`make backup`).

### Was das Werkzeug NICHT rotiert

- Redis-Passwort (`REDIS_PASSWORD`) und Postgres-Passwort (`POSTGRES_PASSWORD`) —
  keine von Vakt verschlüsselten Secrets, sie werden von Hand geändert.
- Die Backup-Passphrase für `backup.sh` (sie steht in Ihrer Datei bzw. `.env`).

---

## 4. Disaster Recovery

### Datenbankkorruption

1. API und Worker stoppen: `docker compose stop api worker`
2. Aktuellstes Backup einspielen (siehe Abschnitt 1).
3. Stack neu starten: `docker compose up -d`

**RTO:** ca. 30–60 Minuten je nach Backup-Größe und Netzwerkgeschwindigkeit.
**RPO:** Letztes tägliches Backup (max. 24 Stunden Datenverlust).

### Redis-Datenverlust

Redis enthält Sitzungs-Token, Job-Queues und Zähler (Rate-Limits, Login-Sperren).
Alle Compliance-Daten liegen in PostgreSQL.

1. Redis-Container neu starten: `docker compose restart redis`
2. Worker neu starten: `docker compose restart worker`
   Asynq-Jobs, die sich beim Absturz im `active`-Zustand befanden, werden
   automatisch nach dem konfigurierten Timeout erneut eingereiht (Retry-Policy
   greift).

**Kein Verlust an Compliance-Daten.** Folgen: Alle Nutzer müssen sich neu
anmelden, und Jobs, die noch in der Queue standen, gehen verloren.

### Vollständiger Serververlust

1. Neuen Server provisionieren (Hardware oder VM).
2. Docker + Docker Compose installieren.
3. Repository klonen bzw. Compose-Dateien und `.env` übertragen.
4. Backup einspielen (siehe Abschnitt 1, „Wiederherstellung auf neuem Server").
5. DNS-Eintrag auf neue IP aktualisieren.
6. Stack starten: `docker compose up -d`
7. TLS-Zertifikat neu ausstellen (Caddy/Let's Encrypt erneuert automatisch).

**RTO:** ca. 1–2 Stunden.
**RPO:** Letztes tägliches Backup.

---

## 5. Monitoring

### Wichtige Metriken

| Metrik | Quelle | Warnschwelle |
|---|---|---|
| DB-Verbindungen aktiv | Prometheus `/metrics` | > 80 % des `max_connections`-Werts |
| Redis Queue-Tiefe (`default`) | Asynq-Inspector / Prometheus | > 500 Jobs in Queue |
| API P95-Antwortzeit | Prometheus `/metrics` | > 2 s |
| Worker-Fehlerrate | Asynq-Inspector | > 5 % der Jobs fehlgeschlagen |
| Festplattenauslastung | Host-Monitoring | > 80 % |

### Health-Endpunkte

```
GET /health          → Status mit Komponenten (DB, Redis, KI); 503, wenn DB oder Redis ausfällt
GET /health/ready    → Readiness (prüft DB + Redis; 503 bei Ausfall)
GET /api/v1/admin/health  → Detaillierter Status (erfordert Admin-Sitzung)
```

Von außen über Caddy erreichbar: `/health` und `/health/ready`
(`curl -skL http://localhost/health`, mit eigener Domain `https://<domain>/health`).

### Log-Forwarding

Vakt schreibt strukturierte JSON-Logs nach stdout (zerolog). Die mitgelieferte
`docker-compose.yml` aktiviert für alle langlebigen Services bereits eine
**Log-Rotation** (`json-file`, `max-size: 10m`, `max-file: 5` → max. ~50 MB pro
Service); volllaufende Disks sind damit ausgeschlossen. Der Log-Level lässt sich
per `VAKT_LOG_LEVEL` (`trace|debug|info|warn|error`, Default `info`) steuern.

Für ein Support-Ticket reicht `make support-bundle` (Logs aller Services +
Health + Versionsinfos als Archiv) — siehe
[Support & Diagnose](wiki/support.md). Für langfristige, zentrale Aufbewahrung
über Container-Neustarts hinweg an einen Log-Aggregator weiterleiten:

```bash
# Beispiel: Logs per docker logs in Loki pipen (Promtail/Alloy)
# oder direkt als Docker-Logging-Driver konfigurieren:
# logging:
#   driver: loki
#   options:
#     loki-url: "http://loki:3100/loki/api/v1/push"
```

Für Cloudwatch, Datadog oder Elastic: `docker compose logs -f --no-log-prefix api | <aggregator-agent>`.

### Empfohlene Alert-Schwellwerte

- **Kritisch:** API antwortet nicht auf `/health` (PagerDuty / SMS)
- **Kritisch:** Datenbankverbindungen erschöpft (> 95 %)
- **Warnung:** Redis Queue-Tiefe > 500 Jobs (kann auf abgestürzten Worker
  hinweisen)
- **Warnung:** Fehlerrate API > 1 % (5xx)
- **Info:** Tägliches Backup fehlgeschlagen

---

## 6. Häufige Probleme

### „API startet nicht"

**Symptom:** Container startet und stoppt sofort; Logs zeigen Fehler beim
Hochfahren.

**Mögliche Ursachen:**

1. **Datenbankverbindung fehlgeschlagen**
   ```
   VAKT_DB_URL not set — all routes disabled  /  DB unavailable — all routes disabled
   ```
   Prüfen: `docker compose exec postgres pg_isready -U vakt`

2. **`VAKT_SECRET_KEY` fehlt oder falsche Länge**
   ```
   VAKT_SECRET_KEY is required but not set  /  invalid secret key (hex decode)
   ```
   Der Schlüssel muss ein 64-Zeichen-Hex-String (32 Byte) sein:
   ```bash
   openssl rand -hex 32
   ```

3. **Redis nicht erreichbar**
   ```
   invalid Redis URL — auth/module routes disabled
   ```
   Prüfen: `docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning ping'`

---

### „Migration fehlgeschlagen"

**Symptom:** `migrate`-Container beendet sich mit Exit-Code != 0.

1. **Dirty-Flag prüfen:**
   ```bash
   docker compose exec postgres psql -U vakt -d vakt \
     -c "SELECT version, dirty FROM schema_migrations;"
   ```
   Wenn `dirty = true`: Migration wurde unterbrochen.

2. **Dirty-Flag zurücksetzen** (nur wenn die fehlerhafte Migration vollständig
   manuell rückgängig gemacht oder die DB aus einem Backup wiederhergestellt
   wurde):
   ```sql
   UPDATE schema_migrations SET dirty = false WHERE version = <VERSION>;
   ```

3. **Migration erneut ausführen:**
   ```bash
   docker compose run --rm migrate
   ```

---

### „Benutzer kann sich nicht einloggen"

**Symptom:** Login schlägt fehl, obwohl Passwort korrekt ist.

1. **Login-Sperre prüfen** (Redis): Nach 10 Fehlversuchen je IP und E-Mail bzw.
   50 je IP (`VAKT_RATELIMIT_IP_MAX`) sperrt Vakt für 15 Minuten. Die Zähler:
   ```bash
   docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning --scan --pattern "login_fail_ip*"'
   ```
   Einen Zähler vorzeitig löschen (Schlüssel aus der Ausgabe oben einsetzen):
   ```bash
   docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning DEL "<schluessel>"'
   ```

2. **MFA-Status prüfen** (in DB):
   ```bash
   docker compose exec postgres psql -U vakt -d vakt -c \
     "SELECT u.email, u.is_active, t.enabled AS totp_enabled FROM users u LEFT JOIN totp_secrets t ON t.user_id = u.id WHERE u.email = 'user@example.com';"
   ```
   Hat der Benutzer TOTP aktiv, aber kein Gerät mehr: Ein Admin setzt die 2FA
   über die API zurück (`POST /api/v1/admin/users/<id>/reset-mfa`; eine
   Schaltfläche dafür gibt es in der Oberfläche nicht).

3. **OIDC/SAML:** Wenn SSO konfiguriert ist, prüfen, ob der Identity Provider
   (die unter `CASDOOR_URL` bzw. in der SSO-Konfiguration eingetragene Adresse)
   vom Server aus erreichbar ist.

---

### „Lizenz ungültig" / „License invalid"

**Symptom:** API liefert HTTP 402 mit `"error": "feature_not_available"` (kein
gültiger Pro-Schlüssel) oder `"error": "license_expired"` (abgelaufen, nur noch
lesend). Den Grund nennt das API-Log beim Start:
`docker compose logs api | grep license:`.

1. **Systemzeit prüfen** — das Ablaufdatum wird gegen die Uhr des Servers geprüft:
   ```bash
   timedatectl status
   # NTP aktiv?
   systemctl status systemd-timesyncd
   ```

2. **Lizenzschlüssel in `.env` prüfen:**
   ```bash
   grep VAKT_LICENSE_KEY .env
   ```
   Schlüssel darf keine Leerzeichen oder Zeilenumbrüche enthalten.

3. **Demo-Modus:** Bei `VAKT_DEMO=true` werden Lizenzen ignoriert — kein
   Fehler zu erwarten.
