# Installation

Diese Anleitung führt dich von null bis zu einer laufenden Vakt-Instanz.

---

## Systemanforderungen

| | Minimum | Empfohlen |
|---|---|---|
| **CPU** | 2 Kerne | 4 Kerne |
| **RAM** | 2 GB (ohne KI-Berater) / 8 GB (mit Standard-Modell qwen2.5:7b) | 4 GB (ohne KI) / 8 GB (mit KI) |
| **Disk** | 20 GB SSD | 40 GB SSD (+5 GB für KI-Modell) |
| **Docker Engine** | 24+ | 24+ |
| **Docker Compose** | v2 | v2 |
| **Betriebssystem** | Linux (empfohlen), macOS, Windows (WSL2) | Linux |

Der KI-Berater läuft standardmäßig lokal via Ollama (CPU, kein GPU, kein Cloud-API-Key). Das Default-Modell `qwen2.5:7b` (Apache 2.0, ~4.5 GB RAM, braucht 8 GB) wird beim ersten `docker compose up` automatisch gezogen — kein manueller Schritt nötig. Deaktivieren: `VAKT_AI_PROVIDER=disabled` in `.env` setzen (siehe [KI deaktivieren](#ki-deaktivieren)). Auf VMs mit < 8 GB RAM auf `qwen2.5:3b` wechseln (`VAKT_AI_MODEL=qwen2.5:3b`, ~1.9 GB RAM).

---

## Docker Compose Quickstart

### 1. Repository klonen

```bash
git clone https://github.com/norvik-ops/vakt
cd vakt
```

### 2. Konfiguration vorbereiten

```bash
cp .env.example .env
```

Dann die drei Geheimnisse setzen. Alle drei stehen in `.env.example` auf dem
Platzhalter `ERSETZEN_SIE_DIESEN_WERT` — der ist im öffentlichen Repository
abgedruckt und damit allgemein bekannt. Der Master-Key wird einmalig gesetzt und
**nach dem ersten Start nicht mehr geändert**:

```bash
sed -i "s/^VAKT_SECRET_KEY=.*/VAKT_SECRET_KEY=$(openssl rand -hex 32)/" .env
sed -i "s/^POSTGRES_PASSWORD=.*/POSTGRES_PASSWORD=$(openssl rand -hex 24)/" .env
sed -i "s/^REDIS_PASSWORD=.*/REDIS_PASSWORD=$(openssl rand -hex 24)/" .env
```

Oder manuell in `.env` eintragen:

```env
VAKT_SECRET_KEY=<Ausgabe von: openssl rand -hex 32>
POSTGRES_PASSWORD=<Ausgabe von: openssl rand -hex 24>
REDIS_PASSWORD=<Ausgabe von: openssl rand -hex 24>
```

### 3. Auf einem Server: Adresse setzen

Lokal zum Ausprobieren überspringst du diesen Schritt. Auf einem Server sind zwei Werte nötig:

```bash
echo 'VAKT_DOMAIN=vakt.example.com' >> .env
sed -i "s|^VAKT_FRONTEND_URL=.*|VAKT_FRONTEND_URL=https://vakt.example.com|" .env
```

- **`VAKT_DOMAIN`** — ohne diesen Wert antwortet Caddy nur auf `localhost`; über die IP oder
  einen anderen Namen kommt eine leere Seite (Details unter [HTTPS](#https)).
- **`VAKT_FRONTEND_URL`** — Links in Einladungs- und Benachrichtigungs-Mails zeigen sonst auf
  `http://localhost:5173`.
- **SMTP** (`VAKT_SMTP_*`) — für Einladungen und Benachrichtigungen auf deinen Mailserver setzen
  (siehe [SMTP](#smtp-für-benachrichtigungen)). Ohne SMTP läuft Vakt, verschickt aber keine Mails.

### 4. Starten

```bash
docker compose up -d
```

Der erste Start dauert einige Minuten (Images laden, Datenbank anlegen, Migrationen). Danach ist Vakt erreichbar — lokal unter `https://localhost` (der Browser warnt vor dem Zertifikat, weil Caddys interne CA im Container liegt), auf dem Server unter deiner Domain. Der Download des KI-Modells läuft im Hintergrund weiter und kann zusätzlich 3–30 Minuten dauern. Datenbankmigrationen laufen automatisch bei jedem Start.

### 5. Ersten Benutzer anlegen

Beim ersten Aufruf leitet Vakt auf `/setup` weiter, den Setup-Wizard. Dort legst du die Organisation und den ersten Admin-Account an. Danach ist der Setup-Wizard dauerhaft deaktiviert.

---

## Umgebungsvariablen — Überblick

Die vollständige Referenz aller Variablen findest du in der [Konfigurationsreferenz](configuration.md). Für den Start sind folgende Variablen relevant:

### Pflichtfelder

| Variable | Beschreibung |
|----------|--------------|
| `VAKT_SECRET_KEY` | 32-Byte Hex-Master-Key (AES-256-GCM) — niemals nach erstem Start ändern |
| `POSTGRES_PASSWORD` | Passwort der Datenbank; gilt ab dem ersten Start des Datenbank-Volumes |
| `REDIS_PASSWORD` | Passwort für Redis |

`scripts/install.sh` erzeugt alle drei. `VAKT_DB_URL` und `VAKT_REDIS_URL` brauchst du nur außerhalb
von Docker Compose; im Compose-Stack setzt `docker-compose.yml` beide Verbindungen selbst.

### Wichtige optionale Felder

| Variable | Standard | Beschreibung |
|----------|----------|--------------|
| `VAKT_MODULES_ENABLED` | `vaktcomply` | Nur noch aus Kompatibilitätsgründen gelesen: Vakt Comply ist das einzige Modul und immer aktiv |
| `AUTO_MIGRATE` | `false` | Nur ohne Docker Compose relevant; im Compose-Stack migriert der `migrate`-Container |
| `VAKT_FRONTEND_URL` | `http://localhost:5173` | Öffentliche URL des Frontends (für E-Mail-Links) |
| `VAKT_AI_PROVIDER` | `ollama` | KI-Provider: `ollama` (Standard, lokal) · `openai` (OpenAI-kompatibel) · `disabled` |
| `VAKT_AI_BASE_URL` | `http://ollama:11434/v1` | API-Endpunkt des KI-Providers |
| `VAKT_AI_MODEL` | `qwen2.5:7b` | Modellname (Default; Apache 2.0; ~4.5 GB RAM, braucht 8 GB; auf kleinen VMs `qwen2.5:3b`) |

### SMTP (für Benachrichtigungen)

| Variable | Standard | Beschreibung |
|----------|----------|--------------|
| `VAKT_SMTP_HOST` | `localhost` | SMTP-Server (der Standard ist ein Platzhalter, der Stack enthält keinen Mailserver) |
| `VAKT_SMTP_PORT` | `1025` | SMTP-Port |
| `VAKT_SMTP_USER` | — | Benutzername (erforderlich für Port 587/465) |
| `VAKT_SMTP_PASS` | — | Passwort (erforderlich für Port 587/465) |
| `VAKT_SMTP_FROM` | `noreply@vakt.local` | Absenderadresse |

---

## KI-Berater einrichten

### Option A: Lokal mit Ollama (Standard, empfohlen)

Der Ollama-Container startet automatisch mit `docker compose up`. Der `ollama-init`-Container zieht das Default-Modell `qwen2.5:7b` beim ersten Start automatisch (~4.5 GB, einmalig). Kein manueller Schritt nötig — nach dem Download steht die KI offline zur Verfügung.

Modell wechseln (optional):

```bash
# In .env anpassen
sed -i "s/^VAKT_AI_MODEL=.*/VAKT_AI_MODEL=phi3.5:mini/" .env

# Stack neu anlegen: ollama-init lädt das neue Modell, api und worker lesen die .env neu
docker compose up -d
```

`docker compose restart` reicht nicht: Es liest die `.env` nicht neu ein.

### Option B: Cloud-Provider (z. B. Mistral AI)

```env
VAKT_AI_PROVIDER=openai
VAKT_AI_BASE_URL=https://api.mistral.ai/v1
VAKT_AI_API_KEY=sk-...
VAKT_AI_MODEL=mistral-small-latest
```

Die Inhalte der KI-Anfragen verlassen dann deinen Server. Dafür brauchst du einen AVV mit dem Anbieter (Art. 28 DSGVO). In der Oberfläche markiert Vakt solche Antworten mit einem „Cloud“-Hinweis.

Alle OpenAI-kompatiblen Endpunkte funktionieren: OpenAI, Mistral, Groq, Ollama, LM Studio, vLLM.

### KI deaktivieren

```env
VAKT_AI_PROVIDER=disabled
```

Damit werden die KI-Funktionen gesperrt. Die Ollama-Dienste laufen aber weiter und belegen RAM. Für den vollen RAM-Gewinn ohne sie starten — die Angabe gehört zu **jedem** `up`, sonst starten sie wieder:

```bash
docker compose up -d --scale ollama=0 --scale ollama-init=0
```

`docker-compose.yml` selbst nicht ändern: Die Datei wird bei jedem Update durch `scripts/update.sh` ersetzt.

---

## HTTPS

Der Stack enthält **Caddy als Frontdoor** mit **automatischem HTTPS** — kein Certbot, keine Cronjobs, keine manuelle Erneuerung.

### Öffentlich erreichbarer Server (automatisches Let's Encrypt)

Domain in `.env` setzen:

```env
VAKT_DOMAIN=vakt.example.com
```

Dann `docker compose up -d`. Caddy terminiert HTTPS auf Port 443, leitet Port 80 automatisch dorthin um und erneuert das Zertifikat ohne Eingriff. Voraussetzung: Ports **80 und 443** sind aus dem Internet erreichbar und die Domain zeigt per DNS auf den Server.

### Interne Installation / eigener TLS-Terminator

Ohne `VAKT_DOMAIN` (Default `localhost`) antwortet Caddy **nur auf den Namen `localhost`** — die Site-Adresse ist ein Host-Matcher. Für Tests **auf dem Rechner selbst** ist das in Ordnung — mit einer Zertifikatswarnung, denn Caddys interne CA liegt im Container und ist deinem Browser unbekannt. Für ein Intranet reicht es **nicht**: Wer den Server über seine IP oder seinen Hostnamen aufruft, trifft die Site gar nicht. Gemessen: Über HTTP kommt ein leeres `200` — eine **weiße Seite** ohne jede Fehlermeldung, also nichts, wonach man suchen könnte. Über HTTPS bricht der TLS-Handshake ab, weil für diese Adresse kein Zertifikat existiert. Es gibt keine Zertifikatswarnung zum Wegklicken. Setze auch intern einen Namen: `VAKT_DOMAIN=vakt.intern.example`.

Terminierst du TLS an einem vorgelagerten Load-Balancer, setze `VAKT_DOMAIN=:80`, dann serviert Caddy nur HTTP.

Anschließend `VAKT_FRONTEND_URL` auf die extern erreichbare URL setzen:

```env
VAKT_FRONTEND_URL=https://vakt.intranet.meine-firma.de
```

---

## LDAP / Active Directory

Vakt kann Benutzerkonten aus einem LDAP/AD synchronisieren:

```env
VAKT_LDAP_URL=ldap://dc.meine-firma.local:389
VAKT_LDAP_BIND_DN=CN=vakt-service,OU=ServiceAccounts,DC=meine-firma,DC=local
VAKT_LDAP_BIND_PASS=<passwort-des-service-accounts>
VAKT_LDAP_BASE_DN=OU=Users,DC=meine-firma,DC=local
VAKT_LDAP_USER_FILTER=(objectClass=person)
VAKT_LDAP_GROUP_FILTER=(objectClass=group)
VAKT_LDAP_TLS=false
```

---

## OIDC / SAML Single Sign-On

SSO ist eine Pro-Funktion. **SAML 2.0** kann Vakt direkt mit dem Identitätsanbieter sprechen (einzurichten unter Einstellungen → Zugriff & SSO). **OIDC** läuft über [Casdoor](https://casdoor.org) als Vermittler; damit lassen sich Azure AD, Okta, Keycloak und Google Workspace einbinden:

```env
CASDOOR_URL=https://auth.meine-firma.de
CASDOOR_CLIENT_ID=vakt-app
CASDOOR_CLIENT_SECRET=<dein-casdoor-client-secret>
```

---

## Updates

Die vollständige, kanonische Anleitung steht in
[`docs/UPGRADE.md`](https://github.com/norvik-ops/vakt/blob/main/docs/UPGRADE.md).
Kurzfassung:

```bash
grep '^VAKT_TAG' .env       # 1. Pin? Dann erst in der .env anheben oder die Zeile löschen
./scripts/update.sh         # 2. Backup, Dateien, Images, Migration, Neustart, Health-Check
curl -skL http://localhost/health | jq -r .version   # 3. muss die neue Version zeigen
```

- **`VAKT_TAG` in der `.env`:** Steht dort eine feste Version, bleibt jedes Update auf genau
  dieser Version — still, ohne Fehlermeldung. Erst anheben (oder die Zeile löschen = `latest`),
  dann updaten.
- **Bricht `docker compose pull` ab, nicht `docker compose up -d` ausführen**, sondern den Pull
  wiederholen. Sonst starten die alten lokalen Images, der `migrate`-Container scheitert, und
  die API startet nicht.

### Update-Benachrichtigungen (opt-in)

Vakt prüft nicht automatisch auf neue Versionen. Wenn du informiert werden möchtest, wenn eine neue Version verfügbar ist, gibt es zwei Möglichkeiten:

**Option 1 — In-App-Banner:** Setze `VAKT_UPDATE_CHECK=true` in deiner `.env`. Vakt prüft dann einmal täglich die [GitHub Releases API](https://github.com/norvik-ops/vakt/releases) und zeigt Administratoren einen Hinweis-Banner in der Oberfläche. Es werden dabei keine Daten gesendet.

**Option 2 — automatisch per Cron:** `./scripts/update.sh` regelmäßig per Cron laufen lassen (Beispiel in der [Deployment-Dokumentation](../setup.md)). Watchtower ist dafür nicht geeignet: **Watchtower aktualisiert ausschließlich Images** laufender Container, der `migrate`-Container läuft dabei nicht, und `docker-compose.yml`, `Caddyfile` und `scripts/` bleiben auf dem alten Stand.

Datenbankmigrationen laufen über den `migrate`-Container, der in `docker-compose.yml` als Abhängigkeit vor `api` und `worker` eingetragen ist. Der Container startet, migriert und beendet sich, bevor `api` und `worker` hochkommen.

> **`AUTO_MIGRATE=false` (Default):** Die API migriert nicht selbst — nur der dedizierte `migrate`-Container tut das. Setze `AUTO_MIGRATE=true` nur in lokalen Entwicklungsumgebungen ohne laufenden `migrate`-Container.

---

## Kubernetes (Helm)

Ein Helm Chart liegt unter `helm/vakt/`. Ein veröffentlichtes Chart-Repository
gibt es nicht — installiert wird aus dem Arbeitsverzeichnis, nach einmaligem
Auflösen der PostgreSQL-/Redis-Subcharts:

```bash
helm dependency update ./helm/vakt

helm install vakt ./helm/vakt \
  --set secrets.secretKey=$(openssl rand -hex 32) \
  --set postgresql.auth.password=$(openssl rand -hex 24) \
  --set ingress.enabled=true \
  --set ingress.host=vakt.meine-firma.de
```

---

## Erste Schritte nach dem Setup

1. **Organisation konfigurieren** — Sector und Bundesland setzen. Die automatische Behördenauswahl, die darauf aufbaut, gibt es nur mit Pro.
2. **Frameworks aktivieren** — In Vakt Comply die relevanten Standards aktivieren (NIS2, ISO 27001, BSI-Grundschutz o. a.).
3. **Benutzer einladen** — Über Einstellungen → Team weitere Teammitglieder einladen.
4. **2FA aktivieren** — Für Admin-Accounts TOTP einrichten (Menü „Mein Account“).
5. **SMTP konfigurieren** — Für Benachrichtigungen einen SMTP-Server eintragen.

---

## Gesundheitsstatus prüfen

```bash
# Liveness (-k: lokales Zertifikat, -L: Weiterleitung auf HTTPS folgen)
curl -skL http://localhost/health

# Readiness (prüft DB und Redis)
curl -skL http://localhost/health/ready
```

Beide Endpunkte antworten mit HTTP 200 wenn alles läuft.

---

## Datensicherung

Für Backups gibt es ein fertiges Skript. Es sichert Datenbank, Master-Key und hochgeladene
Nachweise (Volume `uploads_data`) in einem verschlüsselten, signierten Archiv:

```bash
./scripts/backup.sh   # fragt nach einer Passphrase (mindestens 12 Zeichen)
```

Ein reiner `pg_dump` reicht nicht: Ohne Master-Key und Uploads ist ein Restore unvollständig.
Zeitgesteuerte Backups und den Restore beschreibt [Backup & Restore](../backup-restore.md).
