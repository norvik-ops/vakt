# Backup & Restore

> ISO 27001 A.8.13 — Informationssicherung  
> Zielgruppe: Systemadministratoren selbst gehosteter Vakt-Instanzen

---

## Überblick

Vakt speichert alle Compliance-Daten in PostgreSQL und die hochgeladenen
Evidence-Dateien im Docker-Volume `<projekt>_uploads_data`. Zusätzlich existiert ein
**VAKT\_SECRET\_KEY** (AES-256-Master-Key), der alle verschlüsselt gespeicherten
Secrets schützt (TOTP-Seeds, SMTP- und LDAP-Passwörter, SSO-Client-Secrets,
Zugangsdaten des Backup-Ziels). Dieser Key muss separat und sicher aufbewahrt
werden — ohne ihn sind diese Secrets nicht wiederherstellbar.

`<projekt>` ist der Compose-Projektname, standardmäßig der Name des
Installationsverzeichnisses in Kleinbuchstaben (`/opt/vakt` → `vakt_uploads_data`).

| Datei | Inhalt | Backup-Methode |
|---|---|---|
| PostgreSQL | Alle Anwendungsdaten | `pg_dump --format=custom`, GPG-verschlüsselt (AES256) |
| Volume `<projekt>_uploads_data` | Evidence-Dateien | `tar.gz` im Archiv (braucht Docker-Zugriff) |
| `VAKT_SECRET_KEY` | Master-Verschlüsselungsschlüssel | AES-256-CBC-verschlüsselt im Archiv |
| Redis | Job-Queue, Sitzungen (Refresh-Token), Rate-Limit-Zähler | Kein Backup nötig — bei Verlust fehlen noch nicht abgearbeitete Jobs, und alle Benutzer melden sich neu an |

---

## Schnellstart

### Backup erstellen

```bash
# Im Vakt-Projektverzeichnis ausführen (wo .env liegt)
./scripts/backup.sh /backups/vakt
```

Das Skript:

1. Lädt automatisch `.env` (`VAKT_DB_URL` und `VAKT_SECRET_KEY` müssen dort stehen)
2. Erstellt einen PostgreSQL-Custom-Format-Dump (`pg_dump --format=custom --compress=9`).
   Im Compose-Stack läuft `pg_dump` im `postgres`-Container, weil die Datenbank
   vom Host aus nicht erreichbar ist (`VAKT_BACKUP_PG_MODE=auto`).
3. Verschlüsselt den Dump mit GPG (AES256) und der Backup-Passphrase
   (`VAKT_BACKUP_PASSPHRASE`, `VAKT_BACKUP_PASSPHRASE_FILE` oder interaktiv, min. 12 Zeichen)
4. Packt das Volume `<projekt>_uploads_data` als `uploads.tar.gz` ein
5. Verschlüsselt den `VAKT_SECRET_KEY` mit derselben Passphrase (AES-256-CBC)
6. Schreibt `manifest.json` und packt alles als `vakt-backup-YYYY-MM-DD_HH-MM-SS.tar.gz`
7. Signiert das Archiv mit einem HMAC aus dem `VAKT_SECRET_KEY` (`….tar.gz.sig`)

### Backup verifizieren (Dry-Run)

```bash
# Die Passphrase ist PFLICHT: backup.sh verschlüsselt den Dump immer, und ohne
# sie kann backup-verify.sh die Dump-Integrität nicht prüfen. Es bricht dann mit
# exit 1 ab, statt "verification passed" zu melden — die HMAC-Signatur beweist
# nur, dass das Archiv unverändert ist, nicht dass der Dump brauchbar ist.
VAKT_BACKUP_PASSPHRASE_FILE=/etc/vakt/backup.key \
  ./scripts/backup-verify.sh /backups/vakt/vakt-backup-2026-05-18_020000.tar.gz
```

Alternativ `VAKT_BACKUP_PASSPHRASE=<passphrase>` direkt, oder die Zeile
`VAKT_BACKUP_PASSPHRASE=…` in der `.env` im Arbeitsverzeichnis — das Skript lädt
sie automatisch. Die Datei-Variante ist vorzuziehen: sie taucht in keiner
Prozessliste und in keiner Shell-History auf.

Prüft Archiv-Integrität und Dump-Vollständigkeit, ohne die Datenbank zu
berühren. **Empfohlen: wöchentlich ausführen.**

### Restore durchführen

```bash
./scripts/restore.sh /backups/vakt/vakt-backup-2026-05-18_020000.tar.gz
```

**Voraussetzungen:**

- Die `.tar.gz.sig` liegt neben dem Archiv. Ohne sie bricht das Skript ab.
- In der `.env` steht der `VAKT_SECRET_KEY`, der **beim Backup aktiv war**. Das
  Skript prüft die Signatur mit diesem Key; mit einem anderen Key bricht es mit
  „HMAC signature mismatch“ ab, bevor es etwas anfasst. Ist der Key verloren,
  siehe „Key aus dem Archiv zurückholen“ unten.
- Der `postgres`-Container läuft (`docker compose up -d postgres`).

**Ablauf:**

```bash
# 1. Archiv und Passphrase prüfen, ohne etwas zu ändern
./scripts/restore.sh /backups/vakt/vakt-backup-2026-05-18_020000.tar.gz --dry-run

# 2. App-Dienste anhalten, damit während des Restores niemand schreibt
docker compose stop api worker

# 3. Wiederherstellen — LÖSCHT die Objekte der aktuellen Datenbank und ersetzt sie
#    durch den Stand des Backups. Das Skript fragt vorher nach [y/N].
./scripts/restore.sh /backups/vakt/vakt-backup-2026-05-18_020000.tar.gz

# 4. Stack wieder starten (der migrate-Dienst hebt das Schema auf die laufende Version)
docker compose up -d
```

Das Skript prüft die Signatur, entschlüsselt Dump und Key, entpackt die
Evidence-Dateien in das Volume `<projekt>_uploads_data` (Dateien mit gleichem
Namen werden überschrieben, andere bleiben liegen) und stellt die Datenbank mit
`pg_restore --clean --if-exists` wieder her. Danach zählt es die Tabellen als
Gegenprobe.

### Key aus dem Archiv zurückholen

Ist der alte `VAKT_SECRET_KEY` verloren (zum Beispiel nach einem Neuaufbau des
Servers), liegt er verschlüsselt im Archiv. `restore.sh` holt ihn in diesem Fall
nicht selbst heraus, weil es zuerst die Signatur mit dem Key prüft. Von Hand:

```bash
tar -xzf vakt-backup-2026-05-18_020000.tar.gz ./secret.key.enc
openssl enc -d -aes-256-cbc -pbkdf2 -in secret.key.enc   # fragt nach der Backup-Passphrase
shred -u secret.key.enc
```

Den ausgegebenen Wert als `VAKT_SECRET_KEY` in die `.env` eintragen, dann
`restore.sh` wie oben ausführen.

### Restore auf einen Stand vor einem Upgrade

`restore.sh` stellt mit `pg_restore --clean --if-exists` wieder her. Das entfernt nur
Objekte, die **im Dump** stehen. Tabellen, Typen oder Indizes, die eine neuere Migration
nach dem Backup angelegt hat, bleiben in der Datenbank liegen. Die alte Version läuft
damit zunächst, aber das **nächste Upgrade** fährt dieselbe Migration erneut und scheitert
an „already exists“; die Datenbank steht dann auf „dirty“.

Stammt das Backup von **vor** einem Upgrade (Rollback, oder ein Backup, das älter ist
als die zuletzt eingespielte Version), deshalb in eine frisch angelegte, leere Datenbank
wiederherstellen. Die bisherige Datenbank wird dabei nicht gelöscht, sondern umbenannt
und bleibt als Rückfall liegen. Dafür braucht der Server Platz für eine zweite Kopie.

```bash
# 1. Jetzigen Stand sichern (falls doch noch etwas daraus gebraucht wird)
make backup

# 2. Alles anhalten, was eine Verbindung zur Datenbank hält. postgres läuft weiter.
docker compose stop api worker pgbouncer

# 3. Bisherige Datenbank umbenennen und eine leere neu anlegen
docker compose exec postgres psql -U vakt -d postgres \
  -c 'ALTER DATABASE vakt RENAME TO vakt_vor_restore;'
docker compose exec postgres createdb -U vakt -O vakt vakt

# 4. Backup einspielen (fragt nach der Passphrase und bestätigt mit y/N)
bash scripts/restore.sh backups/vakt-backup-<datum>_<uhrzeit>.tar.gz

# 5. Bei einem Rollback: vorherige Version in der .env festlegen (VAKT_TAG=v0.x.y),
#    dann die Images dieser Version holen und starten. (Ein normales Update läuft
#    dagegen über ./scripts/update.sh, das auch die Auslieferungs-Dateien erneuert.)
docker compose pull
docker compose up -d
curl -skL http://localhost/health | jq .status
```

Läuft die Instanz und stimmen die Daten, die alte Datenbank entfernen. Dieser Befehl
löscht **nur** `vakt_vor_restore`, also den Stand von vor dem Restore:

```bash
docker compose exec postgres dropdb -U vakt vakt_vor_restore
```

Schlägt der Restore fehl, geht es zurück zum alten Stand: die leere `vakt` mit
`dropdb -U vakt vakt` entfernen und `vakt_vor_restore` wieder in `vakt` umbenennen
(api, worker und pgbouncer müssen dabei gestoppt sein).

---

## Geplantes Backup (Cron)

Auf dem Produktivserver als `root` oder dem Deploy-Nutzer einrichten. Zuerst die
Schlüsseldatei anlegen — ohne sie läuft der Job jede Nacht ins Leere (siehe
Hinweis unter dem Cron-Block):

```bash
# Passphrase (min. 12 Zeichen) einmalig hinterlegen, nur für root lesbar
mkdir -p /etc/vakt
install -m 600 /dev/null /etc/vakt/backup.key
read -r -s -p 'Backup-Passphrase: ' P && printf '%s' "$P" > /etc/vakt/backup.key; unset P; echo
```

Dann `crontab -e`:

```cron
# Täglich um 02:00 Uhr. VAKT_BACKUP_PASSPHRASE_FILE ist PFLICHT: backup.sh
# verschlüsselt den Dump immer und fragt die Passphrase sonst interaktiv ab —
# ein Cronjob hat aber kein Terminal, das Skript endet dann mit exit 1
# ("No passphrase provided"). Ohne die Zuweisung entsteht also KEIN Backup.
0 2 * * * cd /opt/vakt && VAKT_BACKUP_PASSPHRASE_FILE=/etc/vakt/backup.key ./scripts/backup.sh /backups/vakt >> /var/log/vakt-backup.log 2>&1

# Wöchentliche Verifikation des letzten Backups (Sonntag 03:00) — dieselbe
# Passphrase, aus demselben Grund (backup-verify.sh entschlüsselt den Dump).
0 3 * * 0 cd /opt/vakt && VAKT_BACKUP_PASSPHRASE_FILE=/etc/vakt/backup.key ./scripts/backup-verify.sh $(ls -t /backups/vakt/vakt-backup-*.tar.gz | head -1) >> /var/log/vakt-backup-verify.log 2>&1
```

> **Hinweis zum nicht-interaktiven Betrieb:** `backup.sh` fragt die Passphrase
> nur dann interaktiv ab, wenn es an einem Terminal läuft (`[ -t 0 ]`). Cron,
> systemd-Timer und der Opt-in-Scheduler aus `docker-compose.backup.yml` haben
> keins — dort ist `VAKT_BACKUP_PASSPHRASE_FILE` (oder `VAKT_BACKUP_PASSPHRASE`,
> bzw. die Zeile in der `.env` im Arbeitsverzeichnis) die einzige Quelle. Fehlt
> sie, bricht das Skript mit exit 1 ab, statt ein unverschlüsseltes oder halbes
> Archiv zu schreiben. Die Datei-Variante ist vorzuziehen: sie taucht in keiner
> Prozessliste auf. Prüfbar gehalten von `scripts/backup_doc_calls_test.sh` —
> die Cron-Zeilen oben werden dort ausgeführt, nicht nur gelesen.

---

## Aufbewahrungsempfehlung

| Umgebung | Häufigkeit | Aufbewahrung |
|---|---|---|
| Produktion | Täglich | 30 Tage |
| Staging | Wöchentlich | 4 Wochen |

Ältere Backups automatisch löschen (Beispiel für 30 Tage):

```bash
find /backups/vakt -name "vakt-backup-*.tar.gz" -mtime +30 -delete
```

---

## Backup-Test (quartalsweise, ISMS-Nachweis)

ISO 27001 A.8.13 fordert regelmäßige Restore-Tests. Vorgehen:

1. Backup vom Produktivsystem erstellen
2. Auf einer Test-Instanz einspielen. Deren `.env` braucht dafür den
   `VAKT_SECRET_KEY` der Produktion (siehe „Restore durchführen“):
   ```bash
   ./scripts/restore.sh /backups/vakt/vakt-backup-DATUM.tar.gz
   ```
3. Datenintegrität prüfen: Anzahl Controls, Risiken und Incidents vergleichen
4. Testergebnis als Audit-Eintrag in Vakt (Vakt Comply → Interne Audits) dokumentieren

---

## Sicherheitshinweise

- **VAKT\_SECRET\_KEY liegt nie im Klartext im Archiv** — das Skript
  verschlüsselt ihn immer mit Ihrer Passphrase.
- **Passphrase separat aufbewahren** — z.B. in einem Passwort-Manager oder
  physisch gesichertem Tresor. Ohne die Passphrase sind Dump und Key nicht
  entschlüsselbar; das Backup ist dann wertlos.
- **Backup-Medien verschlüsseln** — bei Übertragung auf externe Träger
  (`rsync`, S3 etc.) zusätzliche Transportverschlüsselung verwenden.
- **Zugriffsrechte** — Backup-Verzeichnis nur für den Backup-Nutzer lesbar:
  ```bash
  chmod 700 /backups/vakt
  ```

---

## Externe Backup-Übertragung (optional)

Das Backup-Skript selbst überträgt keine Daten — kein Cloud-Zwang, kein
Phone-Home. Übertragung auf externe Medien liegt in der Verantwortung des
Administrators:

```bash
# Beispiel: rsync auf NFS-Share
rsync -av /backups/vakt/ backup-server:/mnt/offsite/vakt/

# Beispiel: rclone auf S3-kompatiblen Storage (self-hosted MinIO)
rclone copy /backups/vakt/ minio:vakt-backups/
```

Immer das Archiv **und** die `.tar.gz.sig` übertragen — ohne Signatur lehnt
`restore.sh` die Wiederherstellung ab. Die geführten Off-Site-Ziele des
Backup-Wrappers (`scripts/backup-cron.sh`: `nextcloud`, `s3`, `sftp`) laden beide
Dateien hoch; für einen Restore beide wieder in dasselbe Verzeichnis holen.

Beim Ziel `sftp` lädt der Wrapper nur hoch, wenn der Server den eingetragenen
Host-Schlüssel vorzeigt (Einstellungen → System → Backup-Ziel →
Host-Schlüssel, oder `BACKUP_DEST_HOST_KEY`). Ermitteln:
`ssh-keyscan -t ed25519 <host>` (anderer Port: `-p <port>`), Ausgabe mit der
Angabe des Anbieters abgleichen. Fehlt der Schlüssel oder passt er nicht,
meldet der Lauf den Off-Site-Push als fehlgeschlagen und nennt den Grund.

---

## Skript-Referenz

| Skript | Zweck |
|---|---|
| `scripts/backup.sh [output-dir]` | Vollständiges Backup (DB, Evidence-Dateien, Key) |
| `scripts/restore.sh <backup-file.tar.gz> [--dry-run] [--target-url <url>]` | Wiederherstellung. `--dry-run` prüft nur. `--target-url` lenkt den Restore in eine andere Datenbank, wirkt aber nur mit `VAKT_BACKUP_PG_MODE=host`; im Container-Weg geht der Restore immer in die Datenbank des Stacks |
| `scripts/backup-verify.sh <backup-file.tar.gz>` | Archiv-Verifikation ohne DB-Eingriff — **braucht die Passphrase** (`VAKT_BACKUP_PASSPHRASE[_FILE]` oder `.env`), sonst exit 1 |

Alle Skripte lesen `.env` automatisch, wenn die Datei im aktuellen Verzeichnis
liegt. Steht `VAKT_BACKUP_PASSPHRASE` dort, genügt der nackte Aufruf aus dem
Vakt-Verzeichnis; ein Cronjob mit eigenem Arbeitsverzeichnis braucht die
Zuweisung explizit.
