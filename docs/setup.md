# Vakt — Deployment Guide

> Selbst-gehostete Security & Compliance Dokumentationsplattform. Alle Daten bleiben in deiner eigenen Infrastruktur.

---

## 1. Voraussetzungen

### Software

Vakt benötigt **Docker Engine 24+** und **Docker Compose v2**.

> **Wichtig: Compose v1 vs. v2**
> Docker Compose v1 war ein separates Python-Tool (`docker-compose`). Seit Docker Desktop 3.6 und Docker Engine 23+ ist Compose v2 direkt in Docker integriert und wird als `docker compose` (ohne Bindestrich) aufgerufen. Stelle sicher, dass du die neue Version verwendest:
> ```bash
> docker compose version   # sollte "Docker Compose version v2.x.x" ausgeben
> ```

**Empfohlene Betriebssysteme:**
- Ubuntu 22.04 LTS (empfohlen)
- Debian 12 (Bookworm)
- Rocky Linux 9 / AlmaLinux 9

### Netzwerk

- Port **80** (HTTP) und **443** (HTTPS) müssen von außen erreichbar sein
- Eine öffentliche IP-Adresse oder ein DNS-Eintrag für HTTPS

### Systemanforderungen

| Ressource | Minimum | Empfohlen | Mit KI-Berater (Standard) |
|---|---|---|---|
| CPU | 2 Kerne | 4 Kerne | 4 Kerne (kein GPU nötig) |
| RAM | 2 GB | 4 GB | 8 GB (für qwen2.5:7b) |
| Disk | 20 GB SSD | 40 GB SSD | 40 GB SSD + ~5 GB für das KI-Modell |
| Betriebssystem | Linux 64-bit | Ubuntu 22.04 LTS | Ubuntu 22.04 LTS |

> **Hinweis:** Der KI-Berater läuft **standardmäßig** lokal via Ollama auf der CPU — kein GPU, kein Cloud-API-Key nötig. Das Default-Modell `qwen2.5:7b` (~4.5 GB) wird beim ersten `docker compose up` automatisch geladen. Deaktivieren: `VAKT_AI_PROVIDER=disabled` in `.env`. Details: [Abschnitt 9](#9-ki-compliance-berater-konfigurieren).

---

## 2. Schnellstart

```bash
# 1. Docker installieren (Ubuntu / Debian)
curl -fsSL https://get.docker.com | sh
sudo usermod -aG docker $USER   # Neuanmeldung danach erforderlich

# 2. Vakt klonen
git clone https://github.com/norvik-ops/vakt
cd vakt

# 3. Konfiguration
cp .env.example .env

# Secret Key + Passwörter generieren und automatisch eintragen:
sed -i "s/^VAKT_SECRET_KEY=.*/VAKT_SECRET_KEY=$(openssl rand -hex 32)/" .env
sed -i "s/^POSTGRES_PASSWORD=.*/POSTGRES_PASSWORD=$(openssl rand -hex 24)/" .env
sed -i "s/^REDIS_PASSWORD=.*/REDIS_PASSWORD=$(openssl rand -hex 24)/" .env

# 4. Starten
docker compose up -d

# 5. Status prüfen (alle Container sollten "healthy" sein)
docker compose ps
```

Nach dem Start ist Vakt erreichbar unter:

- **https://localhost** — aber nur auf dem Server selbst, solange `VAKT_DOMAIN` nicht gesetzt ist. Der Browser warnt dabei vor dem Zertifikat (Caddys interne CA liegt im Container, dein Browser kennt sie nicht).
- **https://deine-domain** — von außen erst, nachdem `VAKT_DOMAIN` gesetzt ist (siehe Abschnitt 3).

Wenn `VAKT_DEMO=true` gesetzt wurde, zeigt die Login-Seite die Buttons **Admin** und **Analyst**. Jeder Klick legt eine eigene Demo-Organisation an und meldet dich ohne Passwort an; sie wird nach 4 Stunden automatisch gelöscht. Details: [Demo-Modus](wiki/demo-mode.md).

> **Hinweis:** Demo-Modus **niemals** in Produktionsumgebungen mit echten Daten aktivieren.

---

## 3. Produktions-Deployment

### HTTPS (automatisch via Caddy)

Der Stack enthält **Caddy als Frontdoor** — es holt und erneuert Let's-Encrypt-Zertifikate **vollautomatisch**, ohne Certbot oder Cronjobs. Du musst nur deine Domain setzen:

```bash
# In .env:
VAKT_DOMAIN=vakt.example.com
```

Danach `docker compose up -d`. Caddy terminiert HTTPS auf Port 443 und leitet HTTP (Port 80) automatisch dorthin um. Voraussetzung: Ports **80 und 443** sind aus dem Internet erreichbar (für die ACME-Domain-Validierung) und die Domain zeigt per DNS auf den Server.

#### Fallback-Verhalten ohne `VAKT_DOMAIN` ⚠️

Ohne `VAKT_DOMAIN` (Default `localhost`) antwortet Caddy **nur auf den Namen `localhost`** — die Site-Adresse ist ein Host-Matcher. Auf dem Rechner selbst ist das in Ordnung — mit einer Zertifikatswarnung, denn Caddys interne CA liegt im Container und ist deinem Browser unbekannt. **Auf einem Remote-Server erreicht dich niemand**, und zwar ohne brauchbare Fehlermeldung:

- `http://<server-ip>` → **leeres `200`**: eine weiße Seite, kein Fehler, kein Statuscode, nach dem man suchen könnte (gemessen gegen `caddy:2`)
- `https://<server-ip>` → für diese Adresse existiert kein Zertifikat, der **TLS-Handshake bricht ab** (`ERR_SSL_*`) — es gibt **keine** Zertifikatswarnung zum Wegklicken
- Einziger Zugang: `https://localhost` auf dem Server selbst (nicht praktikabel)

**Lösung:** `VAKT_DOMAIN` MUSS gesetzt sein, damit Caddy ein echtes Let's-Encrypt-Zertifikat holt. Die Domain ist dabei **nicht optional** — sie ist die Voraussetzung für einen Betrieb, der von außen erreichbar ist.

#### Betrieb hinter eigenem TLS-Terminator

Falls du bereits einen anderen HTTPS-Reverse-Proxy (nginx, HAProxy, Cloudflare, …) betreibst, der TLS terminiert, kann Caddy auf HTTP reduziert werden:

```bash
# In .env:
VAKT_DOMAIN=:80
```

Danach serviert Caddy nur HTTP — der Upstream-Terminator kümmert sich um HTTPS. Die Routing-Regeln stehen im `Caddyfile` im Projektverzeichnis.

### Firewall einrichten (ufw)

```bash
ufw allow 22/tcp    # SSH
ufw allow 80/tcp    # HTTP (wird von Caddy zu HTTPS weitergeleitet)
ufw allow 443/tcp   # HTTPS
ufw enable
ufw status
```

---

## 4. Datenbankmigrationen

Vakt verwendet [golang-migrate](https://github.com/golang-migrate/migrate) für versionierte Datenbankmigrationen.

**Migrationen laufen automatisch** — ein dedizierter `migrate`-Container führt alle ausstehenden Migrationen aus, bevor `api` und `worker` starten. Die Startreihenfolge wird über `depends_on` in `docker-compose.yml` erzwungen: `api` und `worker` warten, bis `migrate` erfolgreich abgeschlossen ist.

Es ist kein manuelles Eingreifen und keine `AUTO_MIGRATE`-Umgebungsvariable erforderlich.

**Manuelle Migration** (z. B. um den Zeitpunkt bei größeren Updates selbst zu kontrollieren):

```bash
# Backup zuerst (verschlüsselt, mit Master-Key und Uploads; fragt nach einer Passphrase)
./scripts/backup.sh

# Migration manuell ausführen
docker compose run --rm migrate
```

> Vor jeder Migration ein Backup anlegen. Nach einem fehlgeschlagenen Update lässt sich so der Ausgangszustand wiederherstellen.

> **Erstmaliger Einsatz der neuen migrate-Service-Konfiguration:** Wer noch eine ältere `docker-compose.yml` ohne den `migrate`-Service verwendet, führt einmalig `docker compose run --rm migrate` manuell aus und startet danach mit `docker compose up -d`.

---

## 5. Backups

Für Backups gibt es fertige Skripte. Sie sichern mehr als ein reiner `pg_dump`: Datenbank,
Master-Key (`VAKT_SECRET_KEY`) und hochgeladene Nachweise, verschlüsselt und signiert.
Ohne den Master-Key sind verschlüsselte Felder (2FA, SMTP-Passwort, Integrationen) nach einem
Restore unlesbar.

```bash
# Backup erstellen (fragt nach einer Passphrase, mindestens 12 Zeichen)
./scripts/backup.sh

# Backup prüfen, ohne etwas zu ändern
./scripts/restore.sh <archiv.tar.gz> --dry-run
```

> **Achtung beim Restore:** `./scripts/restore.sh <archiv.tar.gz>` **überschreibt** die
> Datenbank der Instanz mit dem Stand des Archivs. Alles, was danach eingegeben wurde, ist
> weg. Vorher ein frisches Backup des aktuellen Stands ziehen.

Zeitgesteuerte Backups, Off-Site-Ziele und den vollständigen Restore beschreibt
[Backup & Restore](backup-restore.md). Archive am besten außerhalb des Servers ablegen.

---

## 6. Update-Benachrichtigungen

Vakt prüft **nicht automatisch** auf Updates. Es gibt zwei opt-in Mechanismen:

### Option 1 — In-App-Banner (empfohlen)

Aktiviere in deiner `.env`:
```
VAKT_UPDATE_CHECK=true
```

Vakt prüft einmal täglich gegen die [GitHub Releases API](https://github.com/norvik-ops/vakt/releases), ob eine neuere Version verfügbar ist. Administratoren und Eigentümer sehen dann einen Hinweis-Banner in der Oberfläche. Dabei werden **keine Daten gesendet** — es ist ein einfacher GET-Request gegen die öffentliche GitHub-API, ohne Instanz-ID oder sonstige Informationen.

### Option 2 — automatische Updates per Cron (statt Watchtower)

Für automatische Updates empfehlen wir `scripts/update.sh` per Cron statt Watchtower:

```cron
# /etc/cron.d/vakt-update  (sonntags 03:00)
0 3 * * 0 root cd /opt/vakt && ./scripts/update.sh >> /var/log/vakt-update.log 2>&1
```

`update.sh` legt vorher ein Backup an und braucht dafür ohne Terminal eine hinterlegte
Passphrase (`VAKT_BACKUP_PASSPHRASE_FILE`, siehe [Backup & Restore](backup-restore.md)).
Ohne sie bricht das Skript ab, statt ohne Backup zu aktualisieren.

> **Warum nicht Watchtower?** **Watchtower aktualisiert ausschließlich Images** laufender Container.
> Der `migrate`-Container läuft dabei nicht — neue Datenbankmigrationen fehlen dann, und die
> neue Version startet gegen ein altes Schema. Außerdem bleiben `docker-compose.yml`,
> `Caddyfile` und `scripts/` auf dem alten Stand. Watchtower erkennt Container zudem an ihrem
> echten Namen (bei Docker Compose z. B. `vakt-api-1`), nicht am Dienstnamen `api`.

### Manuelle Updates

```bash
./scripts/update.sh
```

Von Hand — Schritt 1 ist der, den ein reines `docker compose pull` auslässt:

```bash
# docker-compose.yml, Caddyfile, scripts/ gehören zur Installation, nicht zu
# den Images. Handweg (auch mit Versions-Pin): docs/UPGRADE.md, Schritt 2
docker compose pull
docker compose up -d
```

---

## 7. Updates (manuell / automatisch)

> **Kanonische Update-Anleitung: [`docs/UPGRADE.md`](UPGRADE.md)** — dort auch, was ein
> `VAKT_TAG`-Pin in der `.env` bewirkt und was nach einem abgebrochenen `docker compose pull`
> zu tun ist (nicht `up -d`, sondern den Pull wiederholen).

Hier ist beschrieben, was zu tun ist, wenn ein neues Feature oder eine neue Version ausgerollt werden soll.

---

### Automatisch

Siehe Abschnitt 6, Option 2: `scripts/update.sh` per Cron. Danach die Logs prüfen:

```bash
docker compose logs migrate
docker compose ps
```

---

### Manuell / nach einem eigenen Build

1. **Neuesten Stand holen:**
   ```bash
   git pull
   ```

2. **Images aktualisieren** — eine der beiden Varianten:
   ```bash
   docker compose build          # selbst bauen (für lokale Änderungen)
   # ODER
   docker compose pull           # fertige Images von GHCR holen
   ```

3. **Dienste neu starten:**
   ```bash
   docker compose up -d
   ```
   `docker compose up -d` startet den `migrate`-Container automatisch zuerst — `api` und `worker` warten, bis die Migrationen abgeschlossen sind.

4. **Migrationen prüfen:**
   ```bash
   docker compose logs -f migrate
   ```
   Der Container sollte mit Exit-Code 0 beendet sein und alle Migrationen als erfolgreich melden.

5. **Alle Container prüfen:**
   ```bash
   docker compose ps
   ```
   Alle Container sollten den Status `healthy` bzw. `running` haben.

---

### Sonderfall: Erstmaliger Einsatz der neuen migrate-Service-Konfiguration

Wer noch eine ältere `docker-compose.yml` **ohne** den `migrate`-Service hat, führt einmalig folgendes aus:

```bash
docker compose run --rm migrate   # Migrationen einmalig manuell anstoßen
docker compose up -d              # Danach normal starten
```

Ab diesem Zeitpunkt läuft `migrate` bei jedem `docker compose up -d` automatisch.

---

## 8. Admin-CLI

> **Hinweis (2026-12-13):** Ein Admin-Werkzeug (`cmd/admin`) ist derzeit **nicht** Teil der
> Auslieferung: Das Docker-Image enthält nur `api`, `worker`, `migrate` und `healthcheck`, und der
> Quellcode des Werkzeugs liegt nicht im öffentlichen Repository. Die früher hier genannten Befehle
> (`docker compose exec api /admin …`, `go run ./cmd/admin`) funktionieren in einer
> Self-Hosted-Installation deshalb nicht. Benutzer verwalten Sie in der Web-Oberfläche
> unter **Einstellungen → Team** (`/settings/team`) (Admin-Rolle).

---

## 9. KI-Compliance-Berater konfigurieren

Vakt enthält einen KI-Berater, der auf Basis der echten Compliance-Lücken priorisierte Handlungsempfehlungen generiert ("Was soll ich diese Woche tun?"). Er läuft **standardmäßig** lokal auf der CPU — kein GPU, kein Cloud-Account nötig.

### Standard: Ollama lokal (kein GPU, kein API-Key)

Ollama startet automatisch mit `docker compose up`. Das Default-Modell wird beim ersten Start einmalig vom `ollama-init`-Container gezogen (~4.5 GB) — kein manueller Schritt nötig.

Zum Wechseln des Modells `VAKT_AI_MODEL` in der `.env` setzen und den Stack neu anlegen:

```bash
sed -i "s/^VAKT_AI_MODEL=.*/VAKT_AI_MODEL=qwen2.5:3b/" .env
docker compose up -d   # ollama-init lädt das neue Modell; api und worker lesen die .env neu
```

`docker compose restart` reicht nicht: Es liest die `.env` nicht neu ein.

Empfohlene CPU-taugliche Modelle (kein VRAM nötig):

| Modell | Stärke |
|---|---|
| `qwen2.5:7b` | Standard — beste DE-Compliance-Qualität (~4.5 GB) |
| `qwen2.5:3b` | Leichter — für Server mit < 8 GB RAM (~1.9 GB) |
| `phi3.5:mini` | Sehr schnell, gutes Reasoning (~2.3 GB) |
| `llama3.2:3b` | Gutes Deutsch, schnell (~2.0 GB) |

Das Modell wird einmalig in das Volume `ollama_models` geladen und bleibt über Updates hinweg erhalten.

### KI deaktivieren

```env
VAKT_AI_PROVIDER=disabled
```

Die Ollama-Dienste laufen dann weiter und belegen RAM. Ohne sie starten (bei jedem `up` angeben):

```bash
docker compose up -d --scale ollama=0 --scale ollama-init=0
```

### Alternative: externer Anbieter

Beispiel [Mistral AI](https://mistral.ai) (Sitz in Paris). Die Inhalte der KI-Anfragen verlassen
dann deinen Server; dafür brauchst du einen AVV mit dem Anbieter (Art. 28 DSGVO):

```env
VAKT_AI_PROVIDER=openai
VAKT_AI_BASE_URL=https://api.mistral.ai/v1
VAKT_AI_API_KEY=sk-...
VAKT_AI_MODEL=mistral-small-latest
```

Funktioniert auch mit OpenAI, Groq, LM Studio oder jedem anderen OpenAI-kompatiblen Anbieter.

---

## 10. Pro-Lizenz aktivieren

Vakt Community ist kostenlos und für immer nutzbar. **Pro** schaltet spezialisierte Frameworks und weitere Funktionen frei (z. B. SSO, Prüfberichte als PDF, NIS2-Meldeassistent) — Bestellung über [vakt.norvikops.de](https://vakt.norvikops.de/#preise): Kauf auf Rechnung, Zahlung per Überweisung, kein Zahlungsanbieter.

Nach dem Kauf bekommst du deinen License Key per E-Mail. Aktiviert wird er einmal von Hand:

### Aktivieren

1. License Key aus der Kauf-E-Mail kopieren.
2. In Vakt einloggen (Admin), **Einstellungen → Lizenz** öffnen.
3. Key einfügen → **Aktivieren**.

### Verlängerung: automatisch (Standard) oder per Mail

**Automatisch (Standard für Pro):** Der Erneuerungs-Token steckt im signierten Key selbst — du konfigurierst nichts. Die Instanz holt sich den nächsten Key von `api.norvikops.de`, **wenn der aktuelle zur Neige geht**: nur im letzten Viertel seiner Laufzeit, höchstens im letzten Monat. Bei einer Jahreslizenz ist das etwa **ein Aufruf pro Jahr**, dazwischen kein einziger. Übertragen wird ausschließlich der Lizenz-Token, keine Geschäfts- oder Nutzungsdaten. In Umgebungen mit strikter Egress-Kontrolle (ISO 27001 / NIS2) `api.norvikops.de:443` in die Whitelist eintragen.

**Ohne ausgehende Verbindung:** `VAKT_LICENSE_AUTORENEW=false` setzen. Dann spricht die Instanz nie mit uns; bei jeder Verlängerung kommt der neue Key per Mail — unter **Einstellungen → Lizenz** einfügen, fertig.

Die Community Edition hat keinen Key und ruft nie an. Details: [Konfiguration → Lizenz](wiki/configuration.md#lizenz-vakt-pro).

---

## 11. Monitoring

### Health-Endpunkte

| Endpunkt | Beschreibung | Verwendung |
|---|---|---|
| `GET /health` | Liveness-Check | Kubernetes liveness probe |
| `GET /health/ready` | Readiness-Check (DB + Redis) | Kubernetes readiness probe, Load Balancer |

### Prometheus-Metriken

Die API liefert `/metrics` auf ihrem internen Port 8080, der Worker auf Port 9090. Beide Ports
sind im Docker-Compose-Stack **nicht** auf dem Host veröffentlicht, und Caddy leitet `/metrics`
nicht nach außen. Abfragen sind nur aus dem Docker-Netzwerk möglich (Loopback und interne
Adressen); optional zusätzlich mit Bearer-Token (`VAKT_METRICS_TOKEN`). Ein Prometheus muss also
im selben Docker-Netzwerk laufen. Details: [Monitoring](wiki/monitoring.md).

---

## 12. Kubernetes (Helm)

Das Chart liegt im Repository unter `helm/vakt/`. Ein veröffentlichtes
Chart-Repository gibt es nicht — installiert wird aus dem Arbeitsverzeichnis.
Die PostgreSQL- und Redis-Subcharts müssen einmal aufgelöst werden:

```bash
helm dependency update ./helm/vakt

helm install vakt ./helm/vakt \
  --set secrets.secretKey=$(openssl rand -hex 32) \
  --set postgresql.auth.password=$(openssl rand -hex 24)
```

Der Chart bringt PostgreSQL und Redis als Subcharts mit (`postgresql.enabled`,
`redis.enabled`, beide Default `true`) und baut die Verbindungs-URLs selbst.
Wer eine **externe** Datenbank betreibt, schaltet die Subcharts ab und setzt die
URLs direkt:

```bash
helm install vakt ./helm/vakt \
  --set secrets.secretKey=$(openssl rand -hex 32) \
  --set postgresql.enabled=false \
  --set redis.enabled=false \
  --set secrets.dbUrl='postgres://vakt:<db-passwort>@postgres:5432/vakt?sslmode=require' \
  --set secrets.redisUrl=redis://redis:6379
```

`postgresql.auth.password` steht in der Vorlage auf `MUST_BE_OVERRIDDEN`; der
Install-Hook des Charts bricht bei diesem Wert ab. Alle verfügbaren Helm-Werte
sind in `helm/vakt/values.yaml` dokumentiert.

---

## 13. Troubleshooting

### Container-Logs anzeigen

```bash
docker compose logs -f api       # API-Logs
docker compose logs -f worker    # Worker-Logs
docker compose logs -f postgres  # Datenbank-Logs
```

### Häufige Probleme

**Datenbank nicht erreichbar beim Start**

```bash
# Healthcheck-Status aller Container prüfen
docker compose ps

# PostgreSQL-Logs anzeigen
docker compose logs postgres
```

Der API-Container startet erst, wenn PostgreSQL als `healthy` gemeldet ist. Das dauert normalerweise 5–15 Sekunden.

**Migrationen fehlgeschlagen**

```bash
docker compose logs migrate
```

Häufige Ursache: Das Datenbank-Passwort passt nicht. Im Docker-Compose-Stack zählt dafür `POSTGRES_PASSWORD`, nicht `VAKT_DB_URL` (siehe unten).

**DB unavailable — all routes disabled**

```
{"level":"warn","message":"DB unavailable — all routes disabled"}
```

Die API deaktiviert alle Routes wenn sie die Datenbank nicht erreicht. Ursache ist fast immer ein Passwort-Mismatch zwischen `.env` und der PostgreSQL-Volume.

Diagnose:

```bash
docker compose logs api | head -5
```

Fix — DB-Passwort aktualisieren:

```bash
# 1. Starkes Passwort in .env setzen
nano .env   # POSTGRES_PASSWORD=<neues_passwort>

# 2. DB-User-Passwort anpassen
docker compose exec postgres psql -U vakt -c \
  "ALTER USER vakt WITH PASSWORD '<neues_passwort>';"

# 3. Stack neu anlegen (pgbouncer, migrate, api und worker lesen das neue Passwort)
docker compose up -d
```

> **Wichtig:** Das Passwort in der PostgreSQL-Volume wird beim ersten Start des DB-Containers gesetzt und danach **nicht** automatisch geändert, selbst wenn `.env` aktualisiert wird. Nach einer Volume-Neuerstellung oder einem Passwort-Wechsel muss der `ALTER USER`-Befehl manuell ausgeführt werden.

**migrate-Container schlägt fehl**

```bash
# Logs des migrate-Containers prüfen
docker compose logs migrate

# Sicherstellen, dass PostgreSQL healthy ist
docker compose ps postgres
```

Wenn PostgreSQL noch nicht bereit ist, einfach erneut versuchen:

```bash
docker compose run --rm migrate
```

Starte erst danach `api` und `worker` mit `docker compose up -d`.

**Port bereits belegt**

```bash
ss -tlnp | grep :80
ss -tlnp | grep :443
```

Den blockierenden Prozess beenden oder Vakt auf einem anderen Port starten (Port-Zuordnung des `caddy`-Service in `docker-compose.yml` anpassen).

**Secret Key fehlt oder ist der Standard-Wert**

```bash
grep VAKT_SECRET_KEY .env
```

Der Wert darf nicht der Platzhalter aus `.env.example` (`ERSETZEN_SIE_DIESEN_WERT`) sein. Neuen Key generieren:

```bash
openssl rand -hex 32
```

> Den generierten Key sicher aufbewahren. Wird er nach dem ersten Start geändert, sind alle verschlüsselten Daten in der Datenbank nicht mehr lesbar.
