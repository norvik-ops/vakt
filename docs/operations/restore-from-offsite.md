# Runbook: Restore from Off-Site Backup

**Ziel:** Vollständige Wiederherstellung einer Vakt-Instanz aus einem Off-Site-Backup auf
einem frischen Server.

**Voraussetzungen:**
- Zugriff auf das Off-Site-Ziel (Nextcloud, S3, SFTP oder eigenes Ziel)
- die Backup-Passphrase (`VAKT_BACKUP_PASSPHRASE`) aus Ihrer sicheren Ablage
- der `VAKT_SECRET_KEY`, der beim Backup aktiv war — oder, falls er verloren ist, die
  Passphrase, um ihn aus dem Archiv zu holen (Schritt 3)
- Ihre Kopie der alten `.env` (`POSTGRES_PASSWORD`, `REDIS_PASSWORD`, `VAKT_DOMAIN` …),
  soweit vorhanden

Was ein Archiv von `scripts/backup.sh` enthält: `db.pgdump.gpg` (GPG-verschlüsselter
Datenbank-Dump), `uploads.tar.gz` (Evidence-Dateien), `secret.key.enc` (der
`VAKT_SECRET_KEY`, mit der Passphrase verschlüsselt) und `manifest.json`. Daneben liegt
die Signatur `….tar.gz.sig` (HMAC aus dem `VAKT_SECRET_KEY`). Wiederhergestellt wird
mit `scripts/restore.sh`, nicht von Hand.

---

## 1. Archiv und Signatur herunterladen

Immer **beide** Dateien holen — ohne `.sig` verweigert `restore.sh` die Wiederherstellung.

```bash
mkdir -p /backups/vakt && cd /backups/vakt

# Beispiel S3 (rclone oder aws-cli, je nach Ihrem Ziel):
aws s3 cp s3://<bucket>/<prefix>/vakt-backup-YYYY-MM-DD_HH-MM-SS.tar.gz ./
aws s3 cp s3://<bucket>/<prefix>/vakt-backup-YYYY-MM-DD_HH-MM-SS.tar.gz.sig ./

# Beispiel SFTP:
sftp -P <port> <user>@<backup-host> <<'EOF'
cd <remote-pfad>
get vakt-backup-YYYY-MM-DD_HH-MM-SS.tar.gz
get vakt-backup-YYYY-MM-DD_HH-MM-SS.tar.gz.sig
EOF
```

Bei Nextcloud beide Dateien über die Oberfläche oder WebDAV herunterladen.
Neuestes Archiv wählen — der Dateiname enthält Datum und Uhrzeit.

---

## 2. Frische Instanz vorbereiten

```bash
git clone https://github.com/norvik-ops/vakt.git /opt/vakt
cd /opt/vakt
cp .env.example .env && chmod 600 .env
nano .env   # Werte der alten Instanz eintragen, siehe unten
```

In der `.env` die Werte der alten Instanz eintragen: mindestens `VAKT_SECRET_KEY`
(derselbe wie beim Backup), `POSTGRES_PASSWORD`, `REDIS_PASSWORD`, `VAKT_DOMAIN`.
`VAKT_DB_URL` muss gesetzt sein (die Skripte prüfen das); im Compose-Stack nutzen die
Container ihn nicht, sie verbinden sich über den Dienstnamen `postgres`.

---

## 3. Key aus dem Archiv holen (nur wenn der alte Key fehlt)

```bash
tar -xzf /backups/vakt/vakt-backup-YYYY-MM-DD_HH-MM-SS.tar.gz ./secret.key.enc
openssl enc -d -aes-256-cbc -pbkdf2 -in secret.key.enc   # fragt nach der Backup-Passphrase
shred -u secret.key.enc
```

Den ausgegebenen Wert als `VAKT_SECRET_KEY` in die `.env` eintragen.

---

## 4. Datenbank starten und Archiv prüfen

```bash
docker compose up -d postgres

# Signatur, Passphrase und Dump prüfen, ohne etwas zu ändern
./scripts/restore.sh /backups/vakt/vakt-backup-YYYY-MM-DD_HH-MM-SS.tar.gz --dry-run
```

---

## 5. Wiederherstellen

```bash
./scripts/restore.sh /backups/vakt/vakt-backup-YYYY-MM-DD_HH-MM-SS.tar.gz
```

Das Skript fragt nach der Passphrase und vor dem Einspielen nach `[y/N]`. Es stellt
zuerst die Evidence-Dateien in das Volume `<projekt>_uploads_data` wieder her
(`<projekt>` = Name des Installationsverzeichnisses, hier `vakt`), dann die Datenbank
mit `pg_restore --clean --if-exists`, und zählt danach die Tabellen als Gegenprobe.

---

## 6. Vollständigen Stack starten

```bash
docker compose up -d
docker compose logs -f migrate api   # migrate läuft zuerst durch, dann startet api
```

Der DNS-Eintrag muss auf den neuen Server zeigen; Caddy holt das TLS-Zertifikat beim
ersten Start neu.

---

## 7. Funktionstest

```bash
# Health-Check (mit eigener Domain: https://<domain>/health)
curl -skL http://localhost/health | jq '.status, .version, .demo'
```

Danach im Browser mit einem bekannten Konto anmelden und das Dashboard öffnen. Ein
Konto mit aktivierter 2FA belegt zusätzlich, dass der `VAKT_SECRET_KEY` stimmt: Der
TOTP-Code muss angenommen werden.

---

## Troubleshooting

**`HMAC signature mismatch`:** Der `VAKT_SECRET_KEY` in der `.env` ist nicht der Key,
der beim Backup aktiv war — oder das Archiv ist beschädigt. Key wie in Schritt 3 aus dem
Archiv holen und erneut versuchen. Passt er dann immer noch nicht, ist das Archiv
beschädigt: ein älteres Archiv nehmen.

**`Signature file not found`:** Die `.tar.gz.sig` fehlt oder liegt nicht neben dem
Archiv. Vom Off-Site-Ziel nachladen.

**`pg_restore` meldet „role does not exist“:** Die Datenbank-Rolle des Stacks heißt
`vakt` (`POSTGRES_USER` in `docker-compose.yml`) und wird beim ersten Start des
`postgres`-Containers angelegt. Tritt der Fehler auf, wurde der Dump aus einer
Datenbank mit anderem Rollennamen erstellt. Rolle anlegen und Restore wiederholen:
```bash
docker compose exec postgres psql -U vakt -d vakt -c "CREATE ROLE <rollenname>;"
```

**2FA-Codes werden nicht angenommen, SMTP-/SSO-Zugangsdaten funktionieren nicht:**
Der `VAKT_SECRET_KEY` stimmt nicht mit dem Key überein, mit dem diese Secrets
verschlüsselt wurden. Den richtigen Key für das Backup-Datum eintragen und den
Stack neu starten.

**Evidence-Dateien fehlen:** Prüfen, ob das Volume existiert und den erwarteten
Namen hat:
```bash
docker volume ls | grep uploads_data
```
Liegt das Installationsverzeichnis anders als auf dem alten Server, hat das Volume
einen anderen Präfix. `restore.sh` aus dem Installationsverzeichnis aufrufen (oder
`COMPOSE_PROJECT_NAME` setzen), damit Restore und Stack dasselbe Volume benutzen.
Meldet `restore.sh`, dass das Archiv keine Evidence-Dateien enthält (`uploads:
unchecked`), wurden sie beim Backup nicht mitgesichert und müssen aus einer anderen
Sicherung kommen.

---

## Timing (grobe Orientierung, nicht gemessen)

| Schritt | Abhängig von |
|---------|-------------|
| Download | Archivgröße und Bandbreite |
| Images ziehen (`docker compose up`) | Bandbreite; beim ersten Start zusätzlich der KI-Modell-Download (läuft im Hintergrund) |
| `restore.sh` | Größe von Dump und Evidence-Dateien |
| Stack starten + Health-Check | wenige Minuten |

Die tatsächliche Wiederherstellungszeit messen Sie mit einer Übung auf einem frischen
Server ([Disaster Recovery → Full machine-level drill](../runbooks/disaster-recovery.md#full-machine-level-drill-procedure)).
