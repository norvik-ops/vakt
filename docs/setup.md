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

- **http://deine-server-ip** (nach HTTPS-Einrichtung: https://deine-domain.com)

Wenn `VAKT_DEMO=true` gesetzt wurde, legt die Login-Seite beim ersten Aufruf automatisch eine eigene ephemere Demo-Organisation an und zeigt die generierten Zugangsdaten (Admin + Analyst) direkt im Login-Formular an. Die Passwörter sind 16-stellige Zufallswerte; jede Demo-Session lebt 4 Stunden und wird dann automatisch gelöscht. Details: [Demo-Modus](wiki/demo-mode.md).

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

Ohne `VAKT_DOMAIN` (Default `localhost`) antwortet Caddy **nur auf den Namen `localhost`** — die Site-Adresse ist ein Host-Matcher. Auf dem Rechner selbst ist das in Ordnung (Caddy nutzt seine interne CA, lokal vertrauenswürdig). **Auf einem Remote-Server erreicht dich niemand**, und zwar ohne brauchbare Fehlermeldung:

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
# Backup zuerst (immer empfohlen)
docker compose exec postgres pg_dump -U vakt vakt > backup_pre_migration_$(date +%Y%m%d).sql

# Migration manuell ausführen
docker compose run --rm migrate
```

> Vor jeder Migration ein Backup anlegen. Nach einem fehlgeschlagenen Update lässt sich so der Ausgangszustand wiederherstellen.

> **Erstmaliger Einsatz der neuen migrate-Service-Konfiguration:** Wer noch eine ältere `docker-compose.yml` ohne den `migrate`-Service verwendet, führt einmalig `docker compose run --rm migrate` manuell aus und startet danach mit `docker compose up -d`.

---

## 5. Backups

### Manuelles Backup

```bash
# PostgreSQL-Dump erstellen
docker compose exec postgres pg_dump -U vakt vakt > backup_$(date +%Y%m%d).sql

# Backup einspielen (Restore)
cat backup_20260511.sql | docker compose exec -T postgres psql -U vakt vakt
```

### Automatisches tägliches Backup (crontab)

```bash
# crontab -e
0 2 * * * cd /opt/vakt && docker compose exec postgres pg_dump -U vakt vakt > /backups/backup_$(date +\%Y\%m\%d).sql
```

Backups am besten auf einem separaten Volume oder externen Speicher ablegen.

---

## 6. Update-Benachrichtigungen

Vakt prüft **nicht automatisch** auf Updates. Es gibt zwei opt-in Mechanismen:

### Option 1 — In-App-Banner (empfohlen)

Aktiviere in deiner `.env`:
```
VAKT_UPDATE_CHECK=true
```

Vakt prüft einmal täglich gegen die [GitHub Releases API](https://github.com/norvik-ops/vakt/releases), ob eine neuere Version verfügbar ist. Administratoren und Eigentümer sehen dann einen Hinweis-Banner in der Oberfläche. Dabei werden **keine Daten gesendet** — es ist ein einfacher GET-Request gegen die öffentliche GitHub-API, ohne Instanz-ID oder sonstige Informationen.

### Option 2 — Watchtower (automatische Updates)

Watchtower aktualisiert Docker-Container automatisch, wenn ein neues Image verfügbar ist. Aktiviere es in `docker-compose.yml`:

```yaml
watchtower:
  image: containrrr/watchtower:latest
  volumes:
    - /var/run/docker.sock:/var/run/docker.sock
  command: --schedule "0 0 3 * * *" --cleanup api worker
  restart: unless-stopped
```

> Nur für nicht-kritische Instanzen oder wenn du den Update-Pfad getestet hast.

> **Watchtower aktualisiert ausschließlich Images.** `docker-compose.yml`,
> `Caddyfile` und `scripts/` bleiben dabei auf dem Stand deiner Erstinstallation
> — Härtungs- und Konfigurationsänderungen aus neuen Versionen greifen also
> nicht. Wer Watchtower nutzt, braucht zusätzlich einen Weg für diese Dateien:
> `./scripts/update.sh` bzw. der Handweg aus [`docs/UPGRADE.md`](UPGRADE.md),
> Schritt 2.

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

### Automatisch (wenn Watchtower läuft)

Watchtower holt nächtlich neue Images von GHCR, startet betroffene Container neu und der `migrate`-Service läuft dabei automatisch zuerst.

> **Watchtower aktualisiert ausschließlich Images.** `docker-compose.yml`, `Caddyfile`
> und `scripts/` bleiben auf dem Stand deiner Installation. Zwischen v0.42.48 und
> v0.42.49 lagen allein in der Compose-Datei 112 geänderte Zeilen — die Umstellung auf
> Docker-Secrets, `cap_drop` und `no-new-privileges`. Härtungen, die dort stecken,
> erreichen eine Watchtower-Installation nie. Es ist also **nicht** nichts zu tun:
> hole die Auslieferungs-Dateien zusätzlich nach, entweder mit `./scripts/update.sh`
> (das macht beides) oder von Hand wie in [`docs/UPGRADE.md`](UPGRADE.md), Schritt 2.

Danach die Logs prüfen:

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

   > **Hinweis für Profile-basierte Deployments (Demo/Staging):** Wenn deine `docker-compose.yml` Docker Compose Profiles verwendet (`profiles: [demo]`, `profiles: [staging]`), muss das `--profile`-Flag bei jedem Befehl angegeben werden:
   > ```bash
   > docker compose pull
   > VAKT_DEMO=true docker compose up -d
   > ```
   > Ohne `--profile` werden nur die Default-Services (z. B. Caddy) gestartet — die App-Container werden ignoriert.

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

### Neue Feature-Entwicklung (als Entwickler)

1. Feature entwickeln, committen und pushen:
   ```bash
   git commit -m "feat: ..."
   git push origin main
   ```

2. CI baut neue Docker-Images und veröffentlicht sie auf GHCR.

3. Auf dem Live-Server holt **Watchtower** die neuen Images automatisch — aber nur die
   Images. **Watchtower aktualisiert ausschließlich Images**; `docker-compose.yml`,
   `Caddyfile` und `scripts/` bleiben stehen. Vollständig ist deshalb:
   ```bash
   git pull --ff-only && docker compose pull && docker compose up -d
   ```
   oder in einem Schritt `./scripts/update.sh`.

4. `migrate` läuft automatisch beim Neustart — keine manuelle Migration nötig.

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

Zum Wechseln des Modells:

```bash
docker compose exec ollama ollama pull qwen2.5:3b
```

Empfohlene CPU-taugliche Modelle (kein VRAM nötig):

| Modell | Stärke |
|---|---|
| `qwen2.5:7b` | Standard — beste DE-Compliance-Qualität (~4.5 GB) |
| `qwen2.5:3b` | Leichter — für Server mit < 16 GB RAM (~1.9 GB) |
| `phi3.5:mini` | Sehr schnell, gutes Reasoning (~2.3 GB) |
| `llama3.2:3b` | Gutes Deutsch, schnell (~2.0 GB) |

Das Modell wird einmalig in das Volume `ollama_models` geladen und bleibt über Updates hinweg erhalten.

### KI deaktivieren

```env
VAKT_AI_PROVIDER=disabled
```

### Alternative: Cloud-Provider (EU, DSGVO-freundlich)

[Mistral AI](https://mistral.ai) (Paris) — ca. **€0,001 pro Anfrage**, keine US-Datenweitergabe:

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

**Ohne ausgehende Verbindung:** `VAKT_LICENSE_AUTORENEW=false` setzen. Dann spricht die Instanz nie mit uns; bei jeder Verlängerung (und bei Umwandlung der Testphase in ein bezahltes Abo) kommt der neue Key per Mail — unter **Einstellungen → Lizenz** einfügen, fertig.

Die Community Edition hat keinen Key und ruft nie an. Details: [Konfiguration → Lizenz](wiki/configuration.md#lizenz-vakt-pro).

---

## 11. Monitoring

### Health-Endpunkte

| Endpunkt | Beschreibung | Verwendung |
|---|---|---|
| `GET /health` | Liveness-Check | Kubernetes liveness probe |
| `GET /health/ready` | Readiness-Check (DB + Redis) | Kubernetes readiness probe, Load Balancer |

### Prometheus-Metriken

```
http://localhost:8080/metrics
```

Für Produktionsmonitoring empfehlen wir **Grafana + Prometheus**. Eine fertige `docker-compose.monitoring.yml` mit vorkonfigurierten Dashboards ist in Planung.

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
  --set secrets.dbUrl=postgres://vakt:PASSWORT@postgres:5432/vakt?sslmode=require \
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

Häufige Ursache: `VAKT_DB_URL` ist falsch konfiguriert oder der Datenbankbenutzer hat keine ausreichenden Rechte.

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

# 3. API neu starten
docker compose up -d api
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
