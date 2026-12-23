# Konfigurationsreferenz

Alle Konfigurationswerte werden über Umgebungsvariablen gesetzt. In Docker-Deployments wird die Datei `.env` im Projektverzeichnis verwendet (`env_file: .env` in `docker-compose.yml`). Eine Vorlage aller Variablen mit Kommentaren liegt in `.env.example`.

---

## Datenbank

| Variable | Pflicht | Standard | Beschreibung |
|----------|---------|----------|--------------|
| `VAKT_DB_URL` | Außerhalb von Compose: Ja | — | PostgreSQL-Verbindungsstring. Format: `postgres://user:pass@host:5432/db?sslmode=disable`. **Im Docker-Compose-Stack wirkungslos:** `docker-compose.yml` leert die Variable für `migrate`, `api` und `worker` und verbindet sich stattdessen über `VAKT_DB_HOST` (`postgres` bzw. `pgbouncer`) und das Docker-Secret aus `POSTGRES_PASSWORD`. |
| `VAKT_DB_MAX_CONNS` | — | `25` | Maximale Größe des PostgreSQL-Connection-Pools pro API-/Worker-Prozess. Siehe „Pool-Sizing" unten. |
| `POSTGRES_PASSWORD` | Ja (Compose) | — | Passwort für den PostgreSQL-Container. `docker-compose.yml` reicht es als Docker-Secret (`/run/secrets/postgres_password`) weiter, es gibt keinen Standardwert. `scripts/install.sh` erzeugt es, wenn der Platzhalter aus `.env.example` noch drinsteht. Wird nur beim **ersten** Start des Datenbank-Volumes als Passwort gesetzt; eine spätere Änderung in der `.env` ändert das Passwort in der Datenbank nicht. |

### DSN aus Komponenten (Secret-Mount statt Klartext)

Wer das DB-Passwort **nicht** im Klartext in `environment:` stehen haben will,
setzt statt `VAKT_DB_URL` die Einzelteile. Der Grund: Docker Compose kann ein
Secret nicht in eine andere Variable interpolieren — eine fertige `VAKT_DB_URL`
mit eingebettetem Passwort lässt sich also nicht aus einem Secret zusammenbauen.
Ist `VAKT_DB_URL` gesetzt, gewinnt sie; die Komponenten werden dann ignoriert.

| Variable | Pflicht | Default | Beschreibung |
|----------|---------|---------|--------------|
| `VAKT_DB_HOST` | — | `localhost` | Hostname des PostgreSQL-Servers. `docker-compose.yml` setzt `postgres` (Dienstname). |
| `VAKT_DB_PORT` | — | `5432` | Port. |
| `VAKT_DB_USER` | — | `vakt` | Benutzername. |
| `VAKT_DB_NAME` | — | `vakt` | Datenbankname. |
| `VAKT_DB_SSLMODE` | — | `disable` | `disable`, `require`, `verify-full` … |
| `VAKT_DB_PASSWORD` | — | — | Passwort als Klartext-Variable. **Nur für Entwicklung** — landet in `docker inspect`. |
| `VAKT_DB_PASSWORD_FILE` | — | — | Pfad auf eine Datei mit dem Passwort (z. B. `/run/secrets/db_password`). Hat Vorrang vor `VAKT_DB_PASSWORD`. |
| `VAKT_SECRET_KEY_FILE` | — | — | Pfad auf eine Datei mit dem Master-Key, alternativ zu `VAKT_SECRET_KEY`. Gleiche Begründung: kein Schlüssel im Klartext-Environment. |

**Beispiel (Docker-Secret):**

```yaml
services:
  api:
    environment:
      VAKT_DB_HOST: postgres
      VAKT_DB_PASSWORD_FILE: /run/secrets/db_password
      VAKT_SECRET_KEY_FILE: /run/secrets/vakt_secret_key
    secrets: [db_password, vakt_secret_key]
secrets:
  db_password:
    file: ./secrets/db_password.txt
  vakt_secret_key:
    file: ./secrets/vakt_secret_key.txt
```

**Beispiel (Betrieb außerhalb von Docker Compose):**

```env
VAKT_DB_URL=postgres://vakt:<dein-db-passwort>@db.intern.example:5432/vakt?sslmode=require
```

### Pool-Sizing & Multi-Replica (PgBouncer) — wichtig ab 2 Replikas

`VAKT_DB_MAX_CONNS` (Default **25**) ist die Pool-Größe **pro API-/Worker-Prozess**.
Die **Gesamtzahl** der Client-Verbindungen ist:

```
VAKT_DB_MAX_CONNS × (API-Replikas + Worker-Replikas)
```

**Im Docker-Compose-Stack** verbinden sich `api` und `worker` über den mitgelieferten
**PgBouncer** (Transaction-Pooling, `MAX_CLIENT_CONN=100`, `DEFAULT_POOL_SIZE=20`).
PostgreSQL selbst läuft dort mit `max_connections=50`. Die Summe oben muss unter
**100** bleiben: Mit je einer API- und Worker-Instanz sind das 2 × 25 = 50. Wer
`WORKER_REPLICAS` erhöht, senkt `VAKT_DB_MAX_CONNS` entsprechend (Beispiel: 1 API +
3 Worker → höchstens 25 je Prozess, besser 20 für Reserve).

**Ohne PgBouncer** (eigene Datenbank, Kubernetes) muss die Summe unter der
`max_connections` der Datenbank bleiben (PostgreSQL-Standard 100), mit Reserve für
Migrationen und Admin-Zugriffe. Der Pool ist PgBouncer-Transaction-Mode-kompatibel
(`QueryExecModeCacheDescribe`, keine serverseitigen Prepared Statements); in
Kubernetes kann ein externes PgBouncer-Chart davorgeschaltet werden
(`helm/vakt/values.yaml` → `api.env.VAKT_DB_MAX_CONNS`).

---

## Redis

| Variable | Pflicht | Standard | Beschreibung |
|----------|---------|----------|--------------|
| `VAKT_REDIS_URL` | Außerhalb von Compose: Ja | — | Redis-Verbindungsstring. Format: `redis://host:6379` oder `redis://:passwort@host:6379`. **Im Docker-Compose-Stack wirkungslos:** `docker-compose.yml` setzt für `api` und `worker` `redis://:${REDIS_PASSWORD}@redis:6379`, ein Wert in der `.env` wird überschrieben. |
| `REDIS_PASSWORD` | Ja (Compose) | — | Passwort für den Redis-Container (`--requirepass`). `docker compose` bricht ohne diesen Wert ab. Von `install.sh` generiert. |

**Beispiel:**

```env
VAKT_REDIS_URL=redis://:<dein-redis-passwort>@redis:6379
REDIS_PASSWORD=<dein-redis-passwort>
```

---

## Sicherheit

| Variable | Pflicht | Standard | Beschreibung |
|----------|---------|----------|--------------|
| `VAKT_SECRET_KEY` | Ja | — | 32-Byte Hex-Master-Key für AES-256-GCM-Verschlüsselung aller Secrets in der Datenbank. Generieren: `openssl rand -hex 32`. **Nie nach dem ersten Start ändern.** |
| `VAKT_ADMIN_ALLOWED_IPS` | — | — (offen) | Komma-separierte CIDRs/IPs, die auf **alle** `/api/v1/admin/*`-Endpunkte zugreifen dürfen, z. B. `10.0.0.0/8,192.168.1.0/24`. Eine nackte IP wird als Einzelhost gewertet (`/32`, IPv6 `/128`). Leer = keine Beschränkung aus dieser Variable. Wird **einmal beim Start** gelesen — eine Änderung wirkt erst nach Neustart der API. Zweiter, unabhängiger Mechanismus mit **derselben** Reichweite: die org-weite Allowlist, die ein Admin über die API setzt (`PUT /api/v1/admin/org/ip-allowlist`; eine Oberfläche gibt es dafür noch nicht, siehe „IP-Allowlist — Aussperr-Recovery" weiter unten). Beide ersetzen einander nicht; konfigurierte Listen müssen beide passiert werden. Wirksam nur mit korrekt gesetztem `VAKT_TRUSTED_PROXIES`. |
| `VAKT_SCIM_ALLOWED_IPS` | — | — (offen) | Komma-separierte CIDRs/IPs, die auf `/api/v1/scim/v2/*` zugreifen dürfen. Eine nackte IP wird als Einzelhost gewertet (`/32`, IPv6 `/128`). Leer = keine Beschränkung. SCIM traegt den vollen Nutzer-Lebenszyklus: `PATCH`/`DELETE /Users` sind Deprovisionierung und Rollenzuweisung. Die eigene Bearer-Auth ist fuer einen IdP-Push die richtige Authentifizierung, aber kein Netz-Guard — ein geleaktes SCIM-Token wirkt sonst von jeder Adresse. Hier gehoeren die Ausgangs-Bereiche des eigenen Identitaetsanbieters hinein (Entra ID und Okta veroeffentlichen ihre). Bewusst **nicht** `VAKT_ADMIN_ALLOWED_IPS`: Bueronetz und IdP-Rechenzentrum sind fast disjunkte Adressmengen, die Wiederverwendung wuerde die Admin-Oberflaeche aufmachen, um SCIM hereinzulassen. Ist die Variable gesetzt, laesst sich aber kein Eintrag lesen, ist SCIM **zu** — eine Liste aus Tippfehlern ist keine Erlaubnis. Wird **einmal beim Start** gelesen. Wirksam nur mit korrekt gesetztem `VAKT_TRUSTED_PROXIES`. |
| `VAKT_CORS_ORIGINS` | **Prod: Ja** | `http://localhost,http://localhost:5173` | Komma-separierte Liste erlaubter Cross-Origin-Quellen, z. B. `https://vakt.meine-firma.de`. **In Produktion zwingend auf die echte Frontend-Domain setzen.** Der Wert `*` (alle Origins) wird zusammen mit Session-Cookies nur im Demo-Modus (`VAKT_DEMO=true`) akzeptiert — im Nicht-Demo-Modus **bricht der Start mit `*` bewusst ab** (Fail-Closed). |
| `VAKT_FORCE_SECURE_COOKIES` | — | `false` | Wenn `true`, tragen alle Session-/CSRF-Cookies das `Secure`-Attribut **unabhängig** von TLS/`X-Forwarded-Proto`. Empfehlung für Produktion hinter einem TLS-terminierenden Reverse-Proxy: `=true` — schützt als hartes Sicherheitsnetz gegen einen fehlkonfigurierten Proxy, der `X-Forwarded-Proto: https` nicht setzt (CWE-614). |
| `VAKT_DOMAIN` | — | `localhost` | Domain für den eingebauten **Caddy**-Frontdoor. Auf die öffentliche Domain setzen (z. B. `vakt.example.com`) → Caddy holt und erneuert automatisch ein Let's-Encrypt-Zertifikat (Ports **80+443** müssen aus dem Internet erreichbar sein). Default `localhost` = HTTPS mit einem Zertifikat von Caddys interner CA (nur für Tests auf dem Rechner selbst; die CA liegt im Container, der Browser warnt deshalb). `:80` = nur HTTP (Betrieb hinter eigenem TLS-Terminator). Wird von Caddy/Compose gelesen, nicht vom Backend. |
| `VAKT_RATELIMIT_IP_MAX` | — | `50` | Sekundäre IP-Sperre beim Login: wie viele Fehlversuche **von einer einzelnen IP** (egal welche Email) innerhalb von 15 Minuten erlaubt sind. Primäre Sperre ist pro (IP, Email)-Paar (Threshold 10). Erhöhen für Corporate-NAT-Umgebungen (viele Nutzer hinter einer IP), senken für strengere Absicherung. Gilt für `POST /api/v1/auth/login`. Unabhängig davon begrenzt ein festes Anfrage-Limit Login-Versuche auf 5/min je (IP, Email) und 30/min je IP (nicht konfigurierbar). |
| `VAKT_AUTH_FAIL_OPEN_ON_REDIS_OUTAGE` | — | `false` | Ist Redis nicht erreichbar, kann die Login-Sperre nicht geprüft werden. Standard: Login antwortet dann mit 503 (fail-closed), damit während eines Redis-Ausfalls niemand ungebremst Passwörter durchprobiert. `true` lässt Logins in diesem Fall ohne Sperrprüfung zu — eine bewusste, audit-relevante Abwägung. |
| `VAKT_TRUSTED_PROXIES` | **Prod: Ja** | — (Compose-Stack: `172.16.0.0/12`) | Komma-separierte CIDR-Liste der Reverse-Proxies, deren `X-Forwarded-For`-Header die API glaubt. **Ohne diesen Wert läuft die API im Direct-IP-Modus**: hinter nginx/Caddy sehen dann alle IP-basierten Schutzmechanismen (Rate-Limits, sekundärer Login-Lockout, `VAKT_ADMIN_ALLOWED_IPS`) nur die Proxy-IP — ein einzelner Angreifer kann so den Login für alle Nutzer sperren. Das Root-`docker-compose.yml` setzt als Default das Docker-Bridge-Netz `172.16.0.0/12`; bei eigenem Proxy dessen IP/Netz eintragen. Nur die Proxy-Adressen eintragen, nie ganze öffentliche Netze (sonst werden XFF-Header spoofbar). |
| `VAKT_AUDIT_SYSLOG_ADDR` | — | — (aus) | **Opt-in.** Ziel `host:port` eines kunden-eigenen Syslog-/SIEM-Servers, an den Audit-Log-Ereignisse (Login, Rollenwechsel, Offboarding, Export …) ausgeleitet werden. Leer = kein ausgehender Traffic. **Datenschutz:** Der Endpunkt wird vom Kunden konfiguriert (analog Outgoing-Webhooks/SMTP) — der Kunde trägt die Verantwortung für die Datenweitergabe. **Kein Norvik-Relay** — die Daten gehen direkt an deinen Server, nie über uns. Der Audit-Schreibpfad wird nie blockiert (asynchron, Drop-Zähler `vakt_audit_forward_dropped`). |
| `VAKT_AUDIT_SYSLOG_PROTO` | — | `tcp` | Transport: `tcp` oder `tcp+tls` (TLS 1.2+). |
| `VAKT_AUDIT_SYSLOG_FORMAT` | — | `rfc5424` | Nachrichtenformat: `rfc5424` (Syslog) oder `cef` (ArcSight CEF). |
| `VAKT_AUDIT_SYSLOG_ALLOW_PRIVATE` | — | `false` | Erlaubt ein Ziel in privaten/Loopback-Netzen (RFC1918/IMDS), z. B. ein SIEM im selben LAN. Default: solche Ziele werden als SSRF-Schutz abgelehnt. |

**Beispiel:**

```env
VAKT_SECRET_KEY=$(openssl rand -hex 32)   # Beispiel — echten Wert generieren!
VAKT_CORS_ORIGINS=https://vakt.meine-firma.de
VAKT_FORCE_SECURE_COOKIES=true            # Produktion hinter HTTPS-Proxy
```

> **Wichtig:** Der Master-Key wird zur AES-256-GCM-Verschlüsselung aller Secrets (TOTP-Seeds, SMTP- und LDAP-Passwörter, Integrations- und Webhook-Secrets, OIDC-Client-Secrets) verwendet. API-Keys werden nicht verschlüsselt, sondern nur als SHA-256-Hash gespeichert. Wird der Key nach dem ersten Deployment geändert, sind alle verschlüsselten Daten dauerhaft unlesbar. Key sicher in einem Passwortmanager oder Vault aufbewahren, niemals in Git committen.

---

## Anwendung

| Variable | Pflicht | Standard | Beschreibung |
|----------|---------|----------|--------------|
| `VAKT_API_PORT` | — | `8080` | Port, auf dem der API-Server innerhalb des Containers lauscht. |
| `VAKT_INTERNAL_PORT` | — | `8081` | Interner Port für `/api/v1/internal/*`-Routen (z. B. Backup-Config). Niemals über den Reverse-Proxy exponieren — Docker-interner Zugriff (z. B. `backup-cron.sh`) via `VAKT_INTERNAL_API_URL`. |
| `VAKT_INTERNAL_API_URL` | — | `http://api:8081` | URL des internen API-Ports (`api` ist der Dienstname in `docker-compose.yml`). Nur in `backup-cron.sh` relevant — überschreiben wenn das Skript außerhalb des Docker-Netzwerks läuft (z. B. Host-Cron). |
| `APP_VERSION` | — | `0.1.0` | Versionsnummer für `/health`, **nur bei selbst gebauten Images ohne eingebaute Version**. Die veröffentlichten Images tragen ihre Version fest im Programm; dort wird dieser Wert ignoriert. |
| `VAKT_MODULES_ENABLED` | — | `vaktcomply` | Aus Kompatibilitätsgründen weiter gelesen. Vakt Comply ist das einzige Modul und immer aktiv; die früheren Module `vaktscan`, `vaktvault`, `vaktaware`, `vaktprivacy`, `vakthr` sind archiviert und lösen beim Start eine Warnung aus. Siehe [Archivierte Module](#archivierte-module). |
| `AUTO_MIGRATE` | — | `false` | Wenn `true`, führt der API-Container beim Start automatisch ausstehende Datenbankmigrationen aus. Im Docker-Compose-Stack nicht nötig: Dort migriert der `migrate`-Container bei jedem `docker compose up -d`, unabhängig von dieser Variable. |
| `VAKT_DEMO` | — | `false` | Wenn `true`: Die Login-Seite bietet Demo-Anmelde-Buttons (`POST /api/v1/demo/login`); jeder Klick legt eine eigene Demo-Org mit Beispieldaten an. **Nur für Test-/Demo-Umgebungen — niemals mit echten Compliance-Daten.** Schreibzugriffe sind dann auf eine Allowlist beschränkt (siehe [Demo-Modus](demo-mode.md)). Der Compose-Stack reicht den Wert an `api` und `worker` durch, aus `.env` oder aus der Shell (`VAKT_DEMO=true docker compose up -d`). |
| `VAKT_DEMO_MAX_ORGS` | — | `50` | Nur bei `VAKT_DEMO=true`: Höchstzahl gleichzeitig bestehender Demo-Orgs. Darüber antwortet `/demo/login` mit 503 „Demo gerade ausgelastet". |
| `VAKT_DEMO_SESSION_HOURS` | — | `4` | Nur bei `VAKT_DEMO=true`: Lebensdauer einer Demo-Org in Stunden, danach werden Org, Konten und Uploads gelöscht. Höchstens 4 — die Login-Seite verspricht „nach 4 Stunden gelöscht"; größere Werte werden auf 4 gekappt. |
| `VAKT_FRONTEND_URL` | — | `http://localhost:5173` | Öffentlich erreichbare URL des Frontends. Wird für E-Mail-Links in Benachrichtigungen und Policy-Akzeptanz-E-Mails verwendet. In Produktion auf die echte Domain setzen. |
| `VAKT_UPLOAD_DIR` | — | `/data/uploads` | Verzeichnis für hochgeladene Dateien (Evidence-Anhänge). Im Docker-Compose-Stack als Volume `uploads_data` gemountet — nicht als Host-Pfad ändern. |
| `VAKT_WORKER_CONCURRENCY` | — | `8` | Anzahl paralleler Asynq-Hintergrund-Jobs im Worker-Container. Bei vielen gleichzeitigen Reports ggf. erhöhen, auf kleinen VMs senken. |
| `WORKER_HEALTH_PORT` | — | `9090` | Port des Worker-internen Health-Endpoints (`/health`, `/health/ready`, `/metrics`). Nur im Docker-Netzwerk erreichbar — nicht extern exponiert. |
| `WORKER_REPLICAS` | — | `1` | Anzahl Worker-Replicas für horizontale Skalierung (`deploy.replicas` in docker-compose.yml). Jede Replica benötigt ~200 MB RAM. Redis `maxclients` muss ≥ `VAKT_WORKER_CONCURRENCY` × `WORKER_REPLICAS` sein. Asynq gibt jeden Task gleichzeitig nur an einen Worker; nach Abbruch oder Zeitüberschreitung wird er erneut zugestellt (mindestens einmal, nicht genau einmal). |

**Beispiel:**

```env
VAKT_API_PORT=8080
VAKT_MODULES_ENABLED=vaktcomply
AUTO_MIGRATE=false
VAKT_FRONTEND_URL=https://vakt.meine-firma.de
VAKT_UPLOAD_DIR=/data/uploads
```

> **`VAKT_DEMO=true` nur für Test-/Demo-Umgebungen:** Jeder, der die Login-Seite
> erreicht, kann sich ohne Passwort eine Demo-Org anlegen — **niemals** in
> Produktion mit echten Compliance-Daten. Für den produktiven Einsatz eine leere
> Datenbank verwenden: Demo-Orgs werden nur aufgeräumt, solange der Demo-Modus an
> ist, und der Einrichtungsassistent `/setup` läuft nur ohne jede Organisation
> (Details: [Demo-Modus](demo-mode.md#demo-modus-deaktivieren)).

---

## SMTP (Benachrichtigungen)

SMTP wird für Benachrichtigungs-E-Mails und Policy-Akzeptanz-Links (Vakt Comply) benötigt.

| Variable | Pflicht | Standard | Beschreibung |
|----------|---------|----------|--------------|
| `VAKT_SMTP_HOST` | — | `localhost` | Hostname des SMTP-Servers. Der Standard ist nur ein Platzhalter: Der Docker-Compose-Stack enthält keinen Mailserver. |
| `VAKT_SMTP_PORT` | — | `1025` | SMTP-Port. `587` für STARTTLS, `465` für SSL/TLS. `1025` ist der Port des Test-Mailservers Mailpit, der nur in der Entwicklungsumgebung (`docker-compose.dev.yml`) läuft. |
| `VAKT_SMTP_USER` | — | — | SMTP-Benutzername. Erforderlich für Port 587/465. |
| `VAKT_SMTP_PASS` | — | — | SMTP-Passwort. Erforderlich für Port 587/465. |
| `VAKT_SMTP_FROM` | — | `noreply@vakt.local` | Absenderadresse für alle E-Mails. Muss eine gültige Adresse sein, die der SMTP-Server akzeptiert. |

**Beispiel Entwicklung (Mailpit aus `docker-compose.dev.yml`):**

```env
VAKT_SMTP_HOST=localhost
VAKT_SMTP_PORT=1025
VAKT_SMTP_FROM=vakt@beispiel.de
```

**Beispiel Produktion:**

```env
VAKT_SMTP_HOST=smtp.mein-anbieter.de
VAKT_SMTP_PORT=587
VAKT_SMTP_USER=vakt@meine-firma.de
VAKT_SMTP_PASS=<smtp-passwort>
VAKT_SMTP_FROM=vakt@meine-firma.de
```

---

## KI-Berater (Standard — lokal via Ollama)

Vakt enthält einen integrierten KI-Compliance-Berater, der lokal via Ollama läuft — **standardmäßig aktiv**. Das Default-Modell `qwen2.5:7b` (~4.5 GB, Apache 2.0, CPU-tauglich) wird beim ersten `docker compose up` automatisch geladen — kein GPU, kein Cloud-API-Key, kein manueller Schritt nötig. Auf VMs mit < 8 GB RAM `qwen2.5:3b` verwenden. Deaktivieren: `VAKT_AI_PROVIDER=disabled` in `.env` setzen.

Der KI-Berater hat in keiner Edition eine Mengengrenze (seit 2026-12-06; vorher 25 Anfragen im Monat in Community). Den Server schützen das Rate-Limit je Minute und die optionale Tages-Token-Quote unten.

> **Datenschutz bei externer KI:** Nur der Standard (lokales Ollama) hält alle Daten auf deinem Server. Zeigt `VAKT_AI_BASE_URL` auf einen externen Anbieter (z. B. Mistral, OpenAI), sendet Vakt die Inhalte der KI-Anfragen dorthin — Kontrollen, Risiken, Vorfälle und deine Fragen. Dafür brauchst du einen AVV mit dem Anbieter (DSGVO Art. 28), bei Anbietern außerhalb der EU zusätzlich Maßnahmen für die Drittlandübermittlung. In der Oberfläche markiert Vakt Antworten eines externen Anbieters nur mit einem „Cloud"-Hinweis; eine Rückfrage vor dem Senden gibt es nicht. Die Entscheidung liegt bei dir.

| Variable | Pflicht | Standard | Beschreibung |
|----------|---------|----------|--------------|
| `VAKT_AI_PROVIDER` | — | `ollama` | KI-Provider. `ollama` = lokales Ollama (Standard). `openai` = andere OpenAI-kompatible Endpunkte (z.B. Mistral). `disabled` schaltet den Berater ab. |
| `VAKT_AI_BASE_URL` | — | `http://ollama:11434/v1` | API-Basisendpunkt des Providers. |
| `VAKT_AI_API_KEY` | — | — | API-Key des Providers. Für lokale Provider (Ollama, LM Studio) leer lassen. |
| `VAKT_AI_MODEL` | — | `qwen2.5:7b` | Modellname (Default; auf VMs mit < 8 GB RAM `qwen2.5:3b`). |
| `VAKT_AI_REPORT_TIMEOUT` | — | `120` | HTTP-Timeout für KI-Report-Generierung in Sekunden. Bei langsamen lokalen Modellen erhöhen. |
| `VAKT_AI_RATE_LIMIT_RPM` | — | `30` | Max. KI-Anfragen pro Minute und Organisation. |
| `VAKT_AI_DAILY_TOKEN_LIMIT_PER_ORG` | — | `0` | Tägliches Token-Budget pro Organisation. `0` = unbegrenzt. |
| `VAKT_AI_CACHE_TTL_SECONDS` | — | `3600` | Cache-Dauer identischer KI-Antworten (Key = `sha256(Modell+Prompt)`). `0` = Cache aus. |
| `VAKT_AI_COST_PER_MTOKEN_IN_MICRO_EUR` | — | `0` | Kosten pro 1 Mio. Input-Tokens in Mikro-EUR (Kosten-Tracking bei Cloud-Providern). Lokales Ollama = `0`. |
| `VAKT_AI_COST_PER_MTOKEN_OUT_MICRO_EUR` | — | `0` | Kosten pro 1 Mio. Output-Tokens in Mikro-EUR. Lokales Ollama = `0`. |
| `VAKT_AI_FAIL_OPEN_ON_OUTAGE` | — | `false` | Wenn `true`, lassen die KI-Rate-Limit-/Quota-Checks bei Redis-/Postgres-Ausfall „fail open" (KI bleibt erreichbar statt zu blocken). Audit-relevante Abwägung — Default sicher (`false`). |

**Standard (Ollama, lokal):**

```env
VAKT_AI_PROVIDER=ollama
VAKT_AI_BASE_URL=http://ollama:11434/v1
VAKT_AI_MODEL=qwen2.5:7b
```

Das Modell wird beim ersten Start automatisch von `ollama-init` geladen — kein manueller `ollama pull` nötig.

**Beispiel Mistral AI (EU-Server, DSGVO-freundlich):**

```env
VAKT_AI_PROVIDER=openai
VAKT_AI_BASE_URL=https://api.mistral.ai/v1
VAKT_AI_API_KEY=sk-...
VAKT_AI_MODEL=mistral-small-latest
```

**KI deaktivieren:**

```env
VAKT_AI_PROVIDER=disabled
```

---

## Update-Benachrichtigungen (optional)

| Variable | Pflicht | Standard | Beschreibung |
|----------|---------|----------|--------------|
| `VAKT_UPDATE_CHECK` | — | `false` | Aktiviert den täglichen Check auf neue Vakt-Versionen via GitHub Releases API. Zeigt Admins und Eigentümern ein Banner in der UI wenn eine neue Version verfügbar ist. Es werden keine Daten gesendet — nur ein lesender GET-Request an die öffentliche GitHub-API, ohne Instanz-ID oder Telemetrie. |

**Env-Var (Boot-Default):**

```env
VAKT_UPDATE_CHECK=true
```

**UI-Toggle (Admin-only, überschreibt die Env-Var, persistiert in Redis):**

Admins können die Update-Prüfung auch zur Laufzeit unter **Einstellungen → Updates** ein- und ausschalten, ohne die Instanz neu zu starten. Der Redis-Wert hat Vorrang vor der Env-Var; wird er gelöscht, gilt wieder der Env-Var-Default.

---

## Observability (optional)

| Variable | Pflicht | Standard | Beschreibung |
|----------|---------|----------|--------------|
| `VAKT_METRICS_DISABLED` | — | `false` | Wenn `true`, wird der Prometheus-`/metrics`-Endpunkt deaktiviert. |
| `VAKT_PPROF_ENABLED` | — | `false` | Wenn `true`, wird ein Go-pprof-Server auf `127.0.0.1:6060` gestartet — im `api`-Container, also weder vom Host noch aus dem Netz erreichbar. Nur für Diagnose; nie im Internet exponieren. |
| `VAKT_AUDIT_RETENTION_YEARS` | — | `6` | Aufbewahrung der `audit_log`-Jahres-Partitionen. Ein monatlicher Worker-Job legt kommende Partitionen an und droppt Partitionen, die älter als dieser Wert sind. `0` = nichts droppen (Vorab-Anlage läuft weiter). |
| `VAKT_LOG_LEVEL` | — | `info` | Globales Log-Level (`trace`, `debug`, `info`, `warn`, `error`). Ungültige Werte fallen auf `info` zurück. |
| `VAKT_SLO_UPTIME` | — | `99.9` | Ziel-Verfügbarkeit (%) für die Fehlerbudget-Berechnung. |
| `VAKT_SLO_P99_LATENCY_MS` | — | `500` | Ziel-p99-Latenz (ms) für die Fehlerbudget-Berechnung. |

---

## Benutzerverwaltung & Rollen

Vakt unterscheidet zwischen der kostenlosen **Community Edition** mit fünf festen Rollen und der **Pro**-Edition mit granularen Modul-Berechtigungen.

### Community-Rollen

| Rolle (Name in der Oberfläche / API) | Rechte |
|-------|--------|
| **Administrator** (`Admin`) | Darf alles, auch Einstellungen, Team und Lizenz verwalten |
| **Bearbeiter** (`SecurityAnalyst`) | Liest und bearbeitet Risiken, Kontrollen, Richtlinien und Nachweise |
| **Leser** (`Viewer`) | Sieht alles, ändert nichts |
| **Externer Prüfer** (`AuditorReadOnly`) | Nur lesen, für externe Prüfer, die das ISMS begutachten |
| **Interner Auditor** (`InternalAuditor`) | Schließt Audits ab und genehmigt Management-Reviews (Funktionstrennung) |

### Pro: Granulare Modul-Berechtigungen

Mit einer Pro-Lizenz können Benutzerrechte zusätzlich auf einzelne Module eingeschränkt werden. Jeder Benutzer erhält pro Modul (heute nur Vakt Comply) eine separate `can_read`- und `can_write`-Berechtigung.

**Verwaltung:** Einstellungen → Team → Shield-Icon neben dem jeweiligen Benutzer.

---

## OIDC / SAML Single Sign-On (optional)

SSO ist eine Pro-Funktion. Es gibt zwei Wege:

- **OIDC** läuft über [Casdoor](https://casdoor.org) als Vermittler; dafür sind die Variablen unten nötig. Über Casdoor lassen sich Azure AD, Okta, Keycloak und Google Workspace einbinden.
- **SAML 2.0** kann Vakt direkt mit dem Identitätsanbieter sprechen. Ein Admin richtet das je Organisation unter **Einstellungen → Zugriff & SSO** ein; dafür braucht es kein Casdoor und keine Env-Variable. Ohne diese Einrichtung gibt es kein SAML (der frühere Weg über Casdoor, `POST /api/v1/auth/saml/callback`, ist seit 2026-12-23 entfernt). Casdoor kann dabei selbst der SAML-IdP sein.

> Hinweis (2026-12-22): Seit diesem Release ist OIDC ein reiner Browserweg. Der Knopf auf der Login-Seite erscheint nur, wenn `GET /api/v1/auth/sso/methods` `oidc: true` meldet — also mit Pro-Lizenz, ohne Demo-Modus und mit allen drei Variablen. In Casdoor muss als Redirect-URI `<VAKT_FRONTEND_URL>/api/v1/auth/oidc/callback` stehen (früher `/auth/callback`, siehe `docs/UPGRADE.md`). Auf derselben Einstellungsseite lässt sich OIDC auch ohne diese Variablen einrichten.

> Hinweis (2026-12-23): Eine **aktive** OIDC-Konfiguration aus *Einstellungen → Zugriff & SSO* hat Vorrang vor allen vier `CASDOOR_*`-Variablen, auch vor `CASDOOR_JIT_PROVISIONING` (sie hat einen eigenen JIT-Schalter). Die Variablen gelten nur, wenn dort nichts aktiv ist. Ist das dort gespeicherte Secret unlesbar, ist OIDC aus, ohne Rückfall auf die Variablen. Details: [Enterprise SSO, Abschnitt 1b](enterprise-sso.md).

| Variable | Pflicht | Standard | Beschreibung |
|----------|---------|----------|--------------|
| `CASDOOR_URL` | — | — | URL des Casdoor-Servers. Bestimmt auch den Issuer, an den Vakt die SSO-Identität eines Kontos bindet: Ein Wechsel der URL verknüpft Konten beim nächsten Login nur über eine vom IdP bestätigte E-Mail neu. |
| `CASDOOR_CLIENT_ID` | — | — | OAuth2 / OIDC Client-ID der Vakt-Anwendung in Casdoor. |
| `CASDOOR_CLIENT_SECRET` | — | — | OAuth2 / OIDC Client-Secret. Nicht in Git committen. |
| `CASDOOR_JIT_PROVISIONING` | — | `false` | `true` legt unbekannte Nutzer beim ersten SSO-Login an: Mitglied der Instanz-Organisation mit Rolle Viewer. `false` lässt nur Konten herein, die in Vakt schon existieren oder eine gültige Einladung haben (Rolle der Einladung); alle anderen landen auf `/login?error=sso_user_not_provisioned`. |

Die drei ersten Variablen gelten nur zusammen. Fehlt eine, ist OIDC aus und der Start schreibt eine Warnung ins Log, welche Variable fehlt (ohne Werte).

**Beispiel:**

```env
CASDOOR_URL=https://auth.meine-firma.de
CASDOOR_CLIENT_ID=vakt-app
CASDOOR_CLIENT_SECRET=<dein-casdoor-client-secret>
```

---

## LDAP / Active Directory (optional)

Vakt kann Benutzerkonten aus einem LDAP/AD synchronisieren.

| Variable | Pflicht | Standard | Beschreibung |
|----------|---------|----------|--------------|
| `VAKT_LDAP_URL` | — | — | LDAP-Server-URL. Format: `ldap://host:389` oder `ldaps://host:636`. |
| `VAKT_LDAP_BIND_DN` | — | — | Distinguished Name des Service-Accounts für die Verbindung. |
| `VAKT_LDAP_BIND_PASS` | — | — | Passwort des Service-Accounts. |
| `VAKT_LDAP_BASE_DN` | — | — | Basis-DN für die Benutzersuche. |
| `VAKT_LDAP_USER_FILTER` | — | `(objectClass=person)` | LDAP-Filter für Benutzer. |
| `VAKT_LDAP_GROUP_FILTER` | — | `(objectClass=group)` | LDAP-Filter für Gruppen. |
| `VAKT_LDAP_TLS` | — | `false` | TLS für LDAP-Verbindung aktivieren (`true`/`false`). |

**Beispiel:**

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

## Lizenz (Vakt Pro)

Self-Hosted-Instanzen laufen standardmäßig als **Community Edition** (kostenlos, unbegrenzt). Für Pro-Features wird ein License Key benötigt, der nach dem Kauf automatisch per E-Mail zugestellt wird.

| Variable | Pflicht | Standard | Beschreibung |
|----------|---------|----------|--------------|
| `VAKT_LICENSE_KEY` | — | — | Pro License Key. Nach dem Kauf per E-Mail erhalten. Kann auch direkt unter **Einstellungen → Lizenz** eingetragen werden — dann ist kein Neustart nötig. |
| `VAKT_LICENSE_AUTORENEW` | — | `true` | Automatische Key-Erneuerung für Pro. Die Instanz fragt `api.norvikops.de` nur im letzten Viertel der Key-Laufzeit an (höchstens im letzten Monat) — bei einer Jahreslizenz etwa einmal pro Jahr. `false` = nie eine Verbindung zu uns, der Key kommt per Mail. Siehe unten. |
| `VAKT_LICENSE_TOKEN` | — | — | Nur für ältere Keys ohne eingebetteten Erneuerungs-Token: Renewal-Token aus der Kauf-E-Mail als Rückfall. Neue Keys tragen den Token selbst — dann leer lassen. |
| `VAKT_LICENSE_REFRESH_URL` | — | `https://api.norvikops.de` | Überschreibt den Renewal-Endpunkt (nur für Air-Gap-/Eigenbetrieb des Lizenzservers nötig — normalerweise leer lassen). |
| `VAKT_PORTAL_BASE_URL` | — | `https://lizenz.norvikops.de` | **Nur für den Norvik-eigenen Billing-Dienst.** Basis-URL des Lizenzportals, in dem ein Kunde (typisch ein MSP) seine gekauften Plätze sieht und Schlüssel für Endkunden ausstellt. Gehört **nicht** in eine Kunden-Konfiguration. |
| `VAKT_BILLING_METRICS_PORT` | — | `9099` | **Nur für den Norvik-eigenen Billing-Dienst.** Port des Prometheus-Endpunkts (`/metrics`). Wird per Compose nur auf `127.0.0.1` des Hosts gemappt, aus dem Internet ist er nicht erreichbar. Gehört **nicht** in eine Kunden-Konfiguration. |

> ### Wie die Pro-Lizenz sich erneuert — und was dabei übertragen wird
>
> **Dein Schlüssel ist genau so lange gültig, wie du bezahlt hast — plus Kulanz** (30 Tage im
> Jahrestarif, 5 im Monatstarif). Nie kürzer, nie länger.
>
> „Nie kürzer" ist die wichtige Hälfte: **Du hängst nicht von uns ab.** Wenn unser Billing-Dienst
> oder unser Mailversand monatelang ausfällt, läuft deine Instanz trotzdem weiter — du hast bezahlt,
> also funktioniert es. Ein Ausfall auf unserer Seite darf dich nicht mitten in einem Audit
> abschalten.
>
> Zwei Wege, deinen nächsten Schlüssel zu bekommen — beide funktionieren:
>
> **Weg 1 — automatisch (Standard).** Du musst nichts konfigurieren: Der Erneuerungs-Token steckt im
> signierten Schlüssel selbst. Deine Instanz holt sich den nächsten Schlüssel, **wenn der aktuelle
> zur Neige geht** — im letzten Viertel seiner Laufzeit, höchstens im letzten Monat.
>
> Bei einer **Jahreslizenz ist das etwa ein Aufruf pro Jahr.** Bei einer Monatslizenz eine Handvoll
> pro Verlängerung. **Dazwischen: gar nichts.** Deine Instanz schweigt monatelang.
>
> Das ist eine **Erneuerung, kein Heartbeat** — und der Unterschied ist keine Wortklauberei, sondern
> ein Aufruf im Jahr statt 365. Übertragen wird **ausschließlich der Lizenz-Token**: keine
> Organisationsdaten, keine Nutzerzahlen, keine Compliance-Inhalte, kein Instanz-Fingerprint. Auf
> unserer Seite wird das **Datum der letzten Anfrage** gespeichert, damit du (und bei
> Mehrfach-Lizenzen dein MSP) siehst, welche Lizenzen laufen. Mehr nicht — keine Nutzungsstatistik,
> kein Profil. Diese Grenze steht als Architekturentscheidung fest (ADR-0071) und darf ohne neues ADR
> nicht erweitert werden.
>
> **Weg 2 — gar nichts.** Setz `VAKT_LICENSE_AUTORENEW=false`. Dann spricht deine Instanz **nie** mit
> uns — kein einziger ausgehender Aufruf in Richtung Norvik. Wir mailen dir den nächsten Schlüssel,
> sobald deine Verlängerung bezahlt ist. Einfügen, fertig. Air-Gap-Betrieb ist ein legitimer
> Anwendungsfall, kein Sonderweg.
>
> **Die Community Edition telefoniert in keinem Fall nach Hause.** Sie braucht keinen Schlüssel.
>
> Die vollständige Liste **aller** ausgehenden Verbindungen (auch derer, die nicht zu uns gehen) steht
> in `SECURITY.md` — und du kannst sie im Quellcode nachprüfen. Dazu gehört der Download des
> KI-Modells von `registry.ollama.ai` durch `ollama-init` (standardmäßig an, keine Kundendaten;
> ohne Download starten: `docker compose up -d --scale ollama=0 --scale ollama-init=0`) und alle
> Ziele, die du selbst einrichtest (SMTP, Webhooks, SIEM/Syslog, Evidence-Collectors, eigener
> KI-Endpunkt).


**Beispiel:**

```env
VAKT_LICENSE_KEY=eyJ0aWVyIjoicHJvIn0.signatur...
# VAKT_LICENSE_TOKEN wird nur für ältere Keys ohne eingebetteten Token gebraucht
```

**Manuelle Aktivierung:** Key unter **Einstellungen → Lizenz → License Key eingeben → Aktivieren** eintragen. Nur Admin-Benutzer haben Zugriff.

**Kauf und vorläufiger Schlüssel:** Pro wird über das Bestellformular auf [vakt.norvikops.de/angebot](https://vakt.norvikops.de/angebot) auf Rechnung gekauft (Zahlung per Überweisung). Eine kostenlose Testphase gibt es nicht. Nach Prüfung der Bestellung kommen Rechnung und ein **vorläufiger Schlüssel** per Mail, in der Regel innerhalb eines Werktags. Der vorläufige Schlüssel gilt 45 Tage (Jahreslizenz) bzw. 14 Tage (Monatslizenz) und überbrückt das Zahlungsziel. Sobald die Zahlung eingegangen ist, kommt automatisch der Schlüssel für die volle gebuchte Laufzeit per Mail.

**Laufzeit & Auto-Renewal:** Pro-Keys haben ein Ablaufdatum (35 Tage bei Monatsabo, 395 Tage bei Jahresabo). **Standard:** Die Instanz holt den nächsten Key selbst von `api.norvikops.de`, nur im letzten Viertel der Laufzeit (höchstens im letzten Monat) — eine ausgehende Verbindung, siehe Datenschutz-Hinweis unten. **Mit `VAKT_LICENSE_AUTORENEW=false`:** Nach jeder Verlängerung kommt der Key per Mail — unter **Einstellungen → Lizenz** eintragen, keine ausgehende Verbindung nötig.

**Datenschutz-Hinweis zur Auto-Erneuerung:** Die Instanz stellt nur im Erneuerungsfenster (letztes Viertel der Key-Laufzeit, höchstens der letzte Monat) eine ausgehende HTTPS-Verbindung zu `api.norvikops.de` her. Dabei wird ausschließlich der Lizenz-Token übertragen — keine Geschäftsdaten, keine Nutzungsdaten. Wer ausgehende Verbindungen in der Firewall kontrolliert (typisch für ISO 27001 / NIS2 Umgebungen), muss `api.norvikops.de:443` in der Egress-Whitelist eintragen oder `VAKT_LICENSE_AUTORENEW=false` setzen und den Key per Mail nutzen.

**Hinweis zu `VAKT_BSI_FEED_ENABLED`, `VAKT_EOL_CHECK_ENABLED` und `VAKT_EPSS_ENABLED`:** Alle drei
gehörten zu Vakt Scan (BSI-CERT-Bund-Feed, `endoflife.date` bei SBOM-Scans, EPSS-Anreicherung von
Findings). Mit der Archivierung von Scan am 2026-10-18 ruft Vakt keinen dieser Dienste mehr ab; Vakt liest
die Variablen nicht mehr (seit dem Release nach v0.45.0), eine gesetzte Variable bleibt wirkungslos.

> **Hinweis:** Die Variablen `VAKT_LICENSE_PRIVATE_KEY` / `VAKT_LICENSE_PRIVATE_KEY_FILE`, `VAKT_LEXWARE_API_KEY`, `VAKT_BILLING_BASE_URL`, `VAKT_BILLING_NOTIFY_EMAIL`, `VAKT_BILLING_CORS_ORIGINS`, `VAKT_BILLING_SMALL_BUSINESS`, `VAKT_BILLING_VAT_ID`, `VAKT_PORTAL_BASE_URL` sowie `VAKT_BILLING_ADMIN_MODE` / `VAKT_BILLING_ADMIN_PORT` / `VAKT_BILLING_ADMIN_CF_TEAM` / `VAKT_BILLING_ADMIN_CF_AUD` sind ausschließlich für den Norvik-eigenen Billing-Dienst — sie gehören **nicht** in die Kunden-Konfiguration.


---

## Vollständige .env-Vorlage

Für den Docker-Compose-Stack. Die Werte in spitzen Klammern ersetzt du durch eigene;
`scripts/install.sh` erzeugt die drei Geheimnisse selbst, wenn du von `.env.example` ausgehst.
`VAKT_DB_URL` und `VAKT_REDIS_URL` fehlen hier mit Absicht: Compose setzt beide Verbindungen
selbst (siehe [Datenbank](#datenbank) und [Redis](#redis)).

```env
# ── Pflichtfelder (Docker Compose bricht ohne sie ab) ─────────────────────────
VAKT_SECRET_KEY=<ausgabe-von-openssl-rand-hex-32>
POSTGRES_PASSWORD=<dein-db-passwort>
REDIS_PASSWORD=<dein-redis-passwort>

# ── Adresse ───────────────────────────────────────────────────────────────────
VAKT_DOMAIN=vakt.meine-firma.de
VAKT_FRONTEND_URL=https://vakt.meine-firma.de
VAKT_CORS_ORIGINS=https://vakt.meine-firma.de
VAKT_FORCE_SECURE_COOKIES=true

# ── Anwendung ──────────────────────────────────────────────────────────────────
VAKT_MODULES_ENABLED=vaktcomply
# VAKT_UPDATE_CHECK=false   # opt-in: täglicher Check auf neue Versionen via GitHub API

# ── SMTP ────────────────────────────────────────────────────────────────────────
VAKT_SMTP_HOST=smtp.meine-firma.de
VAKT_SMTP_PORT=587
VAKT_SMTP_USER=vakt@meine-firma.de
VAKT_SMTP_PASS=<smtp-passwort>
VAKT_SMTP_FROM=vakt@meine-firma.de

# ── KI-Berater (Ollama lokal, keine GPU nötig) ─────────────────────────────────
VAKT_AI_PROVIDER=ollama
VAKT_AI_BASE_URL=http://ollama:11434/v1
VAKT_AI_API_KEY=
VAKT_AI_MODEL=qwen2.5:7b

# ── OIDC / SSO (optional) ──────────────────────────────────────────────────────
CASDOOR_URL=
CASDOOR_CLIENT_ID=
CASDOOR_CLIENT_SECRET=

# ── LDAP / Active Directory (optional) ────────────────────────────────────────
VAKT_LDAP_URL=
VAKT_LDAP_BIND_DN=
VAKT_LDAP_BIND_PASS=
VAKT_LDAP_BASE_DN=
VAKT_LDAP_USER_FILTER=(objectClass=person)
VAKT_LDAP_GROUP_FILTER=(objectClass=group)
VAKT_LDAP_TLS=false

# ── Lizenz (Vakt Pro, optional) ───────────────────────────────────────────────
# VAKT_LICENSE_KEY=      # Pro License Key — nach Kauf per E-Mail erhalten
# VAKT_LICENSE_AUTORENEW=true  # Auto-Erneuerung (Standard an); false = Key kommt per Mail
# VAKT_LICENSE_TOKEN=    # nur für ältere Keys ohne eingebetteten Token (Kauf-E-Mail)
```

---

## Pro-Integrationen (keine Env-Vars)

Die folgenden Integrationen werden **pro Organisation** in der Vakt-Oberfläche konfiguriert (Admin → Einstellungen) und benötigen keine eigenen Umgebungsvariablen:

| Integration | Edition | Setup |
|-------------|---------|-------|
| **SAML 2.0 Direct SP** | Pro | Einstellungen → Zugriff & SSO → SAML → IdP-Metadaten eintragen |
| **OIDC via Casdoor** | Pro | `CASDOOR_*`-Vars (siehe oben) |
| **SCIM 2.0 Provisioning** | Pro | Noch ohne Oberfläche: Token per API anlegen (`POST /api/v1/admin/scim/tokens`, Admin-Rolle) |
| **SIEM-Forwarder** (Splunk, Elastic, Webhook) | Pro | Einstellungen → Integrationen → SIEM → Adapter + Endpoint konfigurieren |
| **IP-Allowlist für Admin-Endpunkte** | Community | Noch ohne Oberfläche: `PUT /api/v1/admin/org/ip-allowlist` (Admin-Rolle) oder instanzweit `VAKT_ADMIN_ALLOWED_IPS` |
| **MFA für sensible Aktionen** | Community | Einstellungen → Organisation → „Sensible Aktionen mit 2FA bestätigen" (Admin-Rolle) |

> Hinweis (2026-12-06): IP-Allowlist und MFA für sensible Aktionen sind seit diesem Stand
> Community. Vorher verlangten die zwei Schalter eine Pro-Lizenz; die Durchsetzung hing nie an
> einer Lizenz. Die Überschrift „Pro-Integrationen" gilt für die übrigen Zeilen.

> **IP-Allowlist — Aussperr-Recovery:** Die org-weite Admin-IP-Allowlist
> (DB-Spalte `admin_ip_allowlist`) wird auf allen `/admin`-Routen durchgesetzt. Das Speichern
> lehnt eine Allowlist ab, die die **aktuelle** IP des Admins ausschließt (`ADMIN_ALLOWLIST_SELF_LOCKOUT`).
> Sperrt sich ein Admin trotzdem aus (z. B. weil sich die IP später ändert), gibt es **keinen
> In-Product-Weg zurück** — Recovery nur direkt in der DB. **Vorher ein Backup ziehen**
> (`scripts/backup.sh`); der Befehl löscht nur die Allowlist dieser einen Organisation:
> `UPDATE organizations SET admin_ip_allowlist = NULL WHERE id = '<org-uuid>';`.
> Voraussetzung, dass die Allowlist real greift: korrekt gesetzte `VAKT_TRUSTED_PROXIES` (sonst
> sieht die API hinter dem Proxy nur die Proxy-IP).
>
> **Zwei Mechanismen, dieselbe Reichweite — und diese Reichweite ist `/admin`, nicht „alles, was
> Admin-Rechte braucht":** Die org-weite Allowlist (hier) und die instanzweite
> `VAKT_ADMIN_ALLOWED_IPS` sind unabhängig voneinander und decken beide **alle** `/admin`-Routen —
> aber **keine** Admin-Route außerhalb dieses Pfad-Präfixes, etwa unter `/integrations`,
> `/trust-center` oder `/auditor`. Wer eine Allowlist setzt, schützt damit die
> Admin-**Oberfläche**, nicht jede Funktion, die Admin-Rechte verlangt. Unterschied bleibt nur in
> der Bedienung: die Env-Variable gilt instanzweit und braucht einen Neustart, die org-weite Liste
> wirkt sofort und nur für ihre Organisation.

Ausführliche Setup-Anleitungen: `docs/wiki/enterprise-sso.md`

---

## Automatische Backups

Vakt liefert signierte, verschlüsselte Backups (`scripts/backup.sh`) plus einen
Automations-Wrapper (`scripts/backup-cron.sh`): **erstellen → verifizieren →
optional off-site pushen → nach Retention rotieren**, mit Benachrichtigung bei
Fehlschlag.

| Variable | Standard | Beschreibung |
|----------|----------|--------------|
| `VAKT_BACKUP_PASSPHRASE` | — | Passphrase, die den Master-Key im Archiv umschließt. **Pflicht für automatische (nicht-interaktive) Backups.** Alternativ `VAKT_BACKUP_PASSPHRASE_FILE`. |
| `VAKT_BACKUP_DIR` | `./data/backups` | Host-Verzeichnis für die Archive. |
| `VAKT_BACKUP_SCHEDULE` | `0 2 * * *` | Cron-Ausdruck des Scheduler-Service (täglich 02:00). |
| `VAKT_BACKUP_RETENTION_DAYS` | `30` | Archive älter als N Tage werden rotiert (gelöscht). |
| `VAKT_BACKUP_OFFSITE_CMD` | — | **Opt-in** Off-Site-Push. Läuft mit `$ARCHIVE` + `$SIG`. **Kunden-konfiguriertes Ziel — niemals ein Norvik-Endpoint** (Datenschutz-Grundsatz). Beispiel: `aws s3 cp "$ARCHIVE" s3://my-bucket/ && aws s3 cp "$SIG" s3://my-bucket/`. |
| `BACKUP_DEST_TYPE`, `BACKUP_DEST_HOST`, `BACKUP_DEST_PORT`, `BACKUP_DEST_USER`, `BACKUP_DEST_REMOTE_PATH` | — | Geführtes Off-Site-Ziel (`nextcloud`, `s3`, `sftp`, `custom`). Normalerweise unter **Einstellungen → System → Backup-Ziel** gepflegt (verschlüsselt in der Datenbank); als Variable nur für Host-Cron ohne API. Eine gesetzte Variable geht der Einstellung vor. |
| `BACKUP_DEST_HOST_KEY` | — | **Pflicht für `sftp`.** Öffentlicher Host-Schlüssel des SFTP-Servers, nackt (`ssh-ed25519 AAAA…`) oder als ganze `ssh-keyscan`-Zeile. Ohne passenden Schlüssel lädt Vakt nichts hoch. Ein SHA256-Fingerprint reicht nicht. |
| `VAKT_BACKUP_NOTIFY_WEBHOOK` | — | Eigener Webhook, der bei Fehlschlag `{"text":…}` per POST erhält. |
| `VAKT_BACKUP_NOTIFY_CMD` | — | Generischer Fehler-Hook; läuft mit `$MESSAGE`. Beispiel: `logger -t vakt-backup "$MESSAGE"`. |

**Variante A — Compose-Service (empfohlen):**

```bash
docker compose -f docker-compose.yml -f docker-compose.backup.yml --profile backup up -d
```

Der opt-in `backup`-Service läuft `backup-cron.sh` auf `VAKT_BACKUP_SCHEDULE`.

> **Dieser Service braucht einen Internet-Ausgang — und zwar bei jedem Start.**
> Das verwendete `postgres:16-alpine`-Image enthält kein `gpg` und kein `openssl`;
> beide sind für ein verschlüsseltes, signiertes Backup zwingend. Dazu kommt
> `rclone` (gepinnt auf 1.75.x) für die Off-Site-Ziele `s3` und `sftp`. Der Service
> holt alles beim Start per `apk add` von `dl-cdn.alpinelinux.org` nach und hängt dafür am
> Netzwerk `egress`. Es werden dabei **keine** Daten Ihrer Instanz nach außen
> gegeben — nur Pakete geladen. (Die Datenspeicher `postgres`, `pgbouncer` und
> `redis` bleiben ohne Ausgang.)
>
> **In einer Air-Gap-Installation (kein Internet-Ausgang) startet dieser Service
> nicht.** Er beendet sich mit einer Meldung, die genau das erklärt, und wird von
> `restart: unless-stopped` neu gestartet — es entsteht also eine Neustart-Schleife
> und **keine** Backups. Nutzen Sie in diesem Fall **Variante B (Host-Cron)**: dort
> laufen die Werkzeuge auf dem Host, der Container wird nicht gebraucht.
> Ein eigenes Image mit vorinstallierten Paketen ist geplant.
>
> Dasselbe gilt bei einem CDN-Ausfall. Prüfen Sie nach dem Start einmalig
> `docker compose logs backup` — dort steht `scheduler started: <Zeitplan>`, wenn
> alles bereit ist.
>
> **Evidence-Dateien:** Der Container hat bewusst **keinen** Docker-Zugriff (ein
> Docker-Socket entspricht Root-Rechten). Er kann das Uploads-Volume deshalb nicht
> sehen und schreibt ein **reines Datenbank-Archiv** — im Manifest als
> `"uploads": "unchecked"` vermerkt. Wenn Sie die Evidence-Dateien mit im Archiv
> brauchen, fahren Sie `scripts/backup.sh` vom Host (Variante B).

**Variante B — Host-Cron:**

```cron
# /etc/cron.d/vakt-backup  (täglich 02:00)
0 2 * * * deploy cd /opt/vakt && VAKT_BACKUP_DIR=/backups/vakt bash scripts/backup-cron.sh run >> /var/log/vakt-backup.log 2>&1
```

> **Off-Site & Datenschutz:** Der Off-Site-Push ist optional und zielt immer auf
> ein **vom Kunden konfiguriertes** Ziel (S3-kompatibel, rsync, SFTP …). Vakt
> sendet niemals Backups an Norvik. Off-Site-Ziel wie das Backup selbst behandeln
> (verschlüsselt, Zugriff begrenzt).
>
> **Archiv und Signatur gehören zusammen.** Die geführten Ziele (`nextcloud`, `s3`,
> `sftp`) laden je Lauf zwei Dateien hoch: `vakt-backup-….tar.gz` und
> `vakt-backup-….tar.gz.sig`. Scheitert eine davon, meldet der Lauf den Off-Site-Push
> als fehlgeschlagen. Bei `custom` und `VAKT_BACKUP_OFFSITE_CMD` ist Ihr Befehl selbst
> dafür zuständig: `$ARCHIVE` **und** `$SIG` hochladen. Für einen Restore aus dem
> Off-Site-Ziel holen Sie **beide** Dateien in dasselbe Verzeichnis, sonst lehnt
> `restore.sh` ab („Signature file not found“).
>
> **SFTP nur mit Host-Schlüssel.** Beim Ziel `sftp` prüft Vakt, dass der Server
> den eingetragenen Host-Schlüssel vorzeigt. Ohne diese Prüfung könnte sich jemand
> zwischen Instanz und Backup-Server schalten und das SFTP-Passwort abgreifen.
> Fehlt der Schlüssel oder passt er nicht, lädt Vakt **nichts** hoch und meldet den
> Grund über die Fehler-Benachrichtigung. So ermitteln Sie ihn:
>
> ```bash
> ssh-keyscan -t ed25519 backup.example.com          # Port 22
> ssh-keyscan -t ed25519 -p 2222 backup.example.com  # anderer Port
> ```
>
> Gleichen Sie die Ausgabe mit der Angabe Ihres Anbieters ab (Kundenportal,
> Doku oder `ssh-keygen -lf` gegen den veröffentlichten Fingerprint). Erst dann die
> Zeile in **Einstellungen → System → Backup-Ziel → Host-Schlüssel** einfügen.
> Ein `ssh-keyscan` über ein fremdes Netz beweist allein nichts.
> Wechselt der Anbieter den Schlüssel, schlägt der Upload fehl, bis der neue
> eingetragen ist. Für Host-Cron mit eigenem `rclone`: Version ≥ 1.75 wie im
> Container. Ältere Versionen können einen Server mit mehreren Host-Schlüsseln
> trotz richtigem Eintrag ablehnen — sicher, aber ohne Upload.
>
> Hinweis (2026-12-07): Bis zu diesem Stand prüfte das Ziel `sftp` den
> Host-Schlüssel nicht. Bestehende `sftp`-Ziele laden erst wieder hoch, wenn der
> Schlüssel eingetragen ist; der Lauf meldet das mit dem `ssh-keyscan`-Weg.
>
> Hinweis (2026-12-06): Bis zu diesem Stand luden die geführten Ziele nur das Archiv
> hoch, und dem Scheduler-Container fehlte `rclone` (Ziele `s3`/`sftp` scheiterten
> mit „rclone: command not found“). Ältere Off-Site-Kopien haben deshalb keine `.sig`
> daneben. Die `.sig` liegt aber im lokalen Backup-Verzeichnis
> (`VAKT_BACKUP_DIR`), solange die Aufbewahrungsfrist nicht abgelaufen ist.

> **Restore testen:** Ein automatisiertes Backup ist nur so viel wert wie sein
> getesteter Restore — siehe [Disaster-Recovery-Runbook](../runbooks/disaster-recovery.md).

## Hinweise

### AUTO_MIGRATE nur kontrolliert einsetzen

Im Docker-Compose-Stack spielt `AUTO_MIGRATE` keine Rolle: Der `migrate`-Container führt bei
jedem `docker compose up -d` ausstehende Migrationen aus, bevor `api` und `worker` starten.
Deshalb vor jedem Update ein Backup anlegen — `scripts/update.sh` erledigt das selbst (siehe
[UPGRADE.md](../UPGRADE.md)).

`AUTO_MIGRATE=true` betrifft nur Installationen ohne diesen Container (eigener Betrieb des
API-Binarys). Dort empfiehlt sich bei kritischen Daten:

1. Backup anlegen
2. Migration manuell prüfen und ausführen
3. Ergebnis verifizieren
4. Erst dann neuen Anwendungscode starten

### Archivierte Module

Vakt ist ein ISMS: ausgeliefert wird Vakt Comply, inklusive Asset-Inventar (`/vaktcomply/assets`).
Die früheren Zusatzmodule Scan, Vault, Aware, Privacy und HR sind seit 2026-10-18 archiviert und
nicht mehr Teil des Produkts.

- **`VAKT_MODULES_ENABLED`** wird weiter gelesen, schaltet aber nichts mehr zu. Nennt die Variable
  ein archiviertes Modul (`vaktscan`, `vaktvault`, `vaktaware`, `vaktprivacy`, `vakthr`), schreiben
  API und Worker beim Start genau eine Warnung ins Log und starten normal.
- **Daten bleiben:** Die Tabellen der archivierten Module werden nicht gelöscht. Es gibt aber keine
  Oberfläche und keine API mehr für sie.
- **Liegengebliebene Aufgaben:** Hintergrund-Jobs der archivierten Module, die vor dem Update noch
  in der Warteschlange lagen, verwirft der Worker mit einer Logzeile.
- **Alte Asset-Pfade:** `/vaktscan/assets` funktioniert als Alias des Asset-Inventars weiter; alte
  Lesezeichen in der Oberfläche leiten auf `/vaktcomply/assets` um.
- **Verschlüsselte Altdaten:** Die Daten des früheren Vault bleiben mit dem `VAKT_SECRET_KEY`
  verschlüsselt. Ein Werkzeug zum Wechsel des Master-Keys enthält das öffentliche Repository
  nicht; der Key bleibt deshalb dauerhaft derselbe.

---

## Verschlüsselung im Betrieb (Encryption at Rest)

Diese Übersicht beantwortet die Frage, die ISO-27001-Auditoren der eigenen Kunden stellen:
„Was ist in der Datenbank verschlüsselt, was nicht — und was muss der Betreiber selbst sichern?"

### Was AES-256-GCM-verschlüsselt ist

Vakt verschlüsselt sensible Zugangsdaten auf Anwendungsebene mit dem `VAKT_SECRET_KEY`:

| Datenkategorie | Speicherort | Verschlüsselung |
|---|---|---|
| TOTP-Seeds (2FA) | `totp_secrets.secret` | AES-256-GCM |
| SMTP-, LDAP- und Backup-Zugangsdaten je Organisation | `organizations.smtp_pass_enc`, `ldap_bind_pass_enc`, `backup_passphrase_enc`, `backup_dest_config_enc`, `backup_notify_webhook_enc` | AES-256-GCM |
| Zugangsdaten von Integrationen | `cloud_integrations.config` (geheime Felder), `integrations_github.access_token` | AES-256-GCM |
| Webhook-Signing-Secrets | `webhooks.secret` | AES-256-GCM |
| Benachrichtigungskanäle (Slack/Teams) | `notification_channels.url_encrypted`, `hmac_secret_encrypted` | AES-256-GCM |
| OIDC-Client-Secret, privater SAML-Schlüssel | `org_oidc_configs.client_secret_enc`, `org_saml_configs.key_pem` | AES-256-GCM |
| Altdaten des archivierten Vakt Vault | `so_secrets.encrypted_value` | AES-256-GCM |

API-Keys werden nicht verschlüsselt, sondern nur als SHA-256-Hash gespeichert; Passwörter als Bcrypt-Hash.

### Was bewusst im Klartext gespeichert ist

ISMS-Inhaltsdaten liegen unverschlüsselt in der Datenbank:

| Datenkategorie | Begründung |
|---|---|
| Controls, Risiken, Incidents, Maßnahmen (CAPAs) | Kein Zugangsdaten-Charakter; Klartext ermöglicht Volltextsuche und Reporting |
| Policies und Evidence-Metadaten | ISO-Auditoren müssen Inhalte einsehen; kein Vorteil durch Feldverschlüsselung |
| Personenbezogene Daten (z. B. Altdaten des archivierten DSGVO-Moduls) | Werden durch organisatorische Maßnahmen + Zugriffsschutz geschützt (s.u.) |

**Vertretbare Entscheidung:** Vakt ist ein Self-Hosted-Produkt. Die Verantwortung für
Disk-Encryption liegt beim Betreiber — nicht bei der Anwendung. ISO 27001 A.8.24 fordert
kryptographische Maßnahmen nur dort, wo das Risiko es rechtfertigt.

### Was der Betreiber sicherstellen muss

Um den ISMS-Daten dasselbe Schutzniveau wie den verschlüsselten Secrets zu geben,
muss der Betreiber auf Infrastrukturebene absichern:

| Maßnahme | Umsetzung |
|---|---|
| **Disk-Encryption** für den PostgreSQL-Volume-Pfad | LUKS (Linux), BitLocker (Windows), verschlüsselte EBS-Volumes (AWS), Persistent-Disk-Encryption (GCP/Azure) |
| **Backup-Aufbewahrung** | `backup.sh` verschlüsselt jedes Archiv selbst mit GPG (Passphrase) und signiert es. Passphrase und Archiv getrennt aufbewahren; Archive zusätzlich außerhalb des Servers lagern |
| **Netzwerk-Isolation** | PostgreSQL-Port nur im internen Docker-Netzwerk; nie nach außen exponieren |
| **Zugriffsprotokoll PostgreSQL** | `log_connections = on`, `log_disconnections = on` in PostgreSQL-Config |

### Lizenzerneuerung (Pro, abschaltbar)

Einzige ausgehende Verbindung von Vakt zu uns: Eine Pro-Instanz kontaktiert `api.norvikops.de`
zur Lizenzerneuerung — nur im letzten Viertel der Key-Laufzeit (höchstens im letzten Monat), bei
einer Jahreslizenz etwa einmal pro Jahr. Übertragen wird ausschließlich der Lizenz-Token, keine
Geschäfts- oder Personendaten. `VAKT_LICENSE_AUTORENEW=false` schaltet das ab; die Community
Edition ruft nie an.

