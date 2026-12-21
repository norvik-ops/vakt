# Vakt für IT-Dienstleister — Leitfaden „Eine Instanz je Kunde"

Dieser Leitfaden richtet sich an IT-Dienstleister, Berater und externe ISBs, die Vakt **für
ihre Kunden einrichten, betreiben oder betreuen**. Er beschreibt das Modell und die wichtigsten
Betriebsaspekte.

> **Hinweis (2026-12-06, zweite Fassung):** Am Vormittag hieß es hier noch, Betrieb auf
> Infrastruktur des Dienstleisters sei nach der ELv2 nicht erlaubt. Seit der
> [Zusatzerlaubnis für IT-Dienstleister](../../LICENSE-ZUSATZ-IT-DIENSTLEISTER.md) ist er erlaubt —
> mit einer eigenen Instanz je Kunde und ohne offenes SaaS-Angebot. Ein Reseller-Programm gibt es
> weiterhin nicht.

---

## 1. Das Modell: eine Instanz je Kunde

**Jeder Kunde bekommt eine eigene Instanz mit eigener Datenbank.** Wo sie läuft, entscheidest
du mit dem Kunden:

- **Beim Kunden:** auf seinem eigenen Server — im eigenen Haus oder gemietet bei einem Hoster
  seiner Wahl. Du richtest ein und betreust per Fernzugriff.
- **Bei dir:** in deinem Rechenzentrum oder in deinem Cloud-Account, getrennt je Kunde. Das
  erlaubt die [Zusatzerlaubnis für IT-Dienstleister](../../LICENSE-ZUSATZ-IT-DIENSTLEISTER.md)
  neben der ELv2. Du verarbeitest dann Daten im Auftrag des Kunden; den Vertrag zur
  Auftragsverarbeitung (Art. 28 DSGVO) schließt ihr miteinander.
- In beiden Fällen: Installation, Updates, Backups, Monitoring, Einführung, ISB-Leistung —
  das verrechnest du direkt mit deinem Kunden.
- Braucht ein Kunde Pro, bestellt die Lizenz der Kunde oder du über
  [vakt.norvikops.de/angebot](https://vakt.norvikops.de/angebot) — eine Lizenz je
  Kunden-Instanz, auf den Kunden als Organisation ausgestellt. Bestellst du für einen Kunden, nenne
  im Feld „Anmerkung“ die Organisation, auf die die Lizenz lauten soll.

```
Kunde A (Server beim Kunden)   →  vakt.kunde-a.example.com  (eigener Stack, Lizenz Kunde A)
Kunde B (bei dir, getrennt)    →  vakt.kunde-b.example.com  (eigener Stack, Lizenz Kunde B)
Kunde C (bei dir, getrennt)    →  vakt.kunde-c.example.com  (eigener Stack, Lizenz Kunde C)
         ▲
         └── du: Einrichtung, Betrieb bzw. Betreuung
```

**Was nicht geht:** mehrere Kunden in einer gemeinsamen Instanz; Vakt allgemein zugänglich
anbieten — mit Self-Service-Bestellung, automatischer Bereitstellung oder als Produkt in einem
Katalog oder Marktplatz (SaaS) — der Betrieb ist Teil einer IT-, Sicherheits- oder Beratungsleistung für den jeweiligen Kunden; Vakt wird nicht als eigenständiges Produkt beworben oder verkauft. Ein Reseller- oder
Partnerprogramm mit eigenen Konditionen gibt es nicht. Fragen zu deinem konkreten Fall:
[hello@norvikops.de](mailto:hello@norvikops.de).

**Übersicht über mehrere Kunden — in Planung:** Ein eigenes MSP-Board ist geplant, aber noch
nicht verfügbar und hat keinen Termin. Geplant ist: Du betreibst das Board selbst; es zeigt nur
lesend eine Übersicht über die Kunden-Instanzen (Score, Zustand, offene Punkte); eine
Kunden-Instanz schickt nur dann Daten, wenn der Kunde das ausdrücklich einschaltet; das Board
schreibt nie in eine Kunden-Instanz. Interesse: [vakt.norvikops.de/it-dienstleister](https://vakt.norvikops.de/it-dienstleister).
Bis dahin überwachst du jede Instanz einzeln (Abschnitt 8).

**Warum keine geteilte Instanz?**
Vakt enthält hochsensible Compliance-Daten (Risiken, Schwachstellen, Audit-Nachweise,
Vorfallregister). Vakt ist bewusst nicht mandantenfähig. Eine Instanz pro Kunde hält die Daten
jedes Kunden getrennt von denen anderer Kunden.

---

## 2. Schnellstart pro Kunde

### Voraussetzungen

- Docker + Docker Compose v2 (oder Kubernetes + Helm 3)
- Mindestens 2 CPU-Cores, 20 GB Disk pro Instanz; RAM 8 GB mit dem lokalen KI-Berater (Standard), 2–4 GB ohne KI
- Domain der Instanz, die per DNS auf den Server zeigt; Ports 80 und 443 erreichbar (Caddy holt das Let's-Encrypt-Zertifikat selbst)
- Pro-Lizenzschlüssel des Kunden, falls Pro gebraucht wird (siehe Abschnitt 4)

### `.env`-Vorlage

Kopiere `.env.example` aus dem Repository und befülle die Pflichtfelder. Die
Verbindungs-URLs für Datenbank und Redis baut der Compose-Stack selbst aus den
Passwörtern; `VAKT_DB_URL` und `VAKT_REDIS_URL` trägst du nicht ein.

```env
# Pflicht — je Instanz eigene Zufallswerte (Befehle unter „Starten“):
POSTGRES_PASSWORD=<zufallswert>
REDIS_PASSWORD=<zufallswert>
VAKT_SECRET_KEY=<64 Hex-Zeichen aus openssl rand -hex 32>

# Domain dieser Instanz — Caddy antwortet nur auf diesen Namen
VAKT_DOMAIN=vakt.kunde-a.example.com
# Öffentliche URL (ohne Slash am Ende) — für Links in Einladungs-Mails
VAKT_FRONTEND_URL=https://vakt.kunde-a.example.com

# Lizenz
VAKT_LICENSE_KEY=<pro-license-key-kunde-a>

# Optionale AI-Features (Ollama lokal oder externer Anbieter)
VAKT_AI_PROVIDER=disabled

# SMTP für Benachrichtigungen
VAKT_SMTP_HOST=
VAKT_SMTP_PORT=587
VAKT_SMTP_FROM=vakt@kunde-a.example.com
```

### Starten

```bash
# Repository klonen (oder als Zip-Archiv herunterladen)
git clone https://github.com/norvik-ops/vakt.git vakt-kunde-a
cd vakt-kunde-a

# .env befüllen (aus Vorlage)
cp .env.example .env

# Die drei Geheimnisse erzeugen. In der Vorlage stehen sie auf dem Platzhalter
# ERSETZEN_SIE_DIESEN_WERT — der ist im öffentlichen Repository abgedruckt. Pro
# Mandant eigene Werte, niemals dieselben über mehrere Kunden hinweg.
sed -i "s/^VAKT_SECRET_KEY=.*/VAKT_SECRET_KEY=$(openssl rand -hex 32)/" .env
sed -i "s/^POSTGRES_PASSWORD=.*/POSTGRES_PASSWORD=$(openssl rand -hex 24)/" .env
sed -i "s/^REDIS_PASSWORD=.*/REDIS_PASSWORD=$(openssl rand -hex 24)/" .env
# vim .env  ← VAKT_DOMAIN, VAKT_FRONTEND_URL und SMTP setzen (siehe Vorlage oben)

# Starten
docker compose up -d

# Status prüfen
docker compose ps
curl -skL http://localhost/health | jq .
```

Migrations laufen beim ersten Start automatisch. Die Plattform ist danach unter
`https://vakt.kunde-a.example.com` erreichbar.

**Erster Login:** Beim ersten Aufruf leitet Vakt auf `/setup` weiter. Dort legst du die
Organisation und den ersten Admin-Account an; danach ist der Einrichtungsassistent
deaktiviert. Lege den Admin auf eine Person des Kunden an oder übergib das Konto geordnet.

---

## 3. Kunden-Isolation sicherstellen

Jede Kunden-Instanz benötigt vollständig getrennte Infrastruktur:

| Komponente | Empfehlung |
|------------|------------|
| PostgreSQL | Separate Datenbank-Instanz (nicht nur separater Schema-Name) |
| Redis | Separate Redis-Instanz (kein DB-Index-Sharing) |
| `VAKT_SECRET_KEY` | Individuell pro Instanz — niemals wiederverwenden |
| Netzwerk | Jeder Stack in eigenem Docker-Netzwerk oder Kubernetes-Namespace |
| Backups | Separate Backup-Jobs und Backup-Destinations pro Kunde |

**Secret-Key-Generierung:**
```bash
# Einen neuen Key für jeden Kunden erzeugen
openssl rand -hex 32
```

Der `VAKT_SECRET_KEY` verschlüsselt alle in der Datenbank gespeicherten Secrets (TOTP-Seeds,
Integrations-Zugangsdaten, Webhooks) mit AES-256-GCM. Ein verlorener Key macht die verschlüsselten Daten
dauerhaft unlesbar. Key sicher aufbewahren — außerhalb der Vakt-Instanz (z.B. in einem
Passwort-Manager oder einem KMS).

---

## 4. Lizenzschlüssel pro Kunde

Der Kunde ist Lizenznehmer. Jede Kunden-Organisation braucht für Pro ihren eigenen
Lizenzschlüssel; ein Schlüssel wird nicht zwischen Kunden geteilt.

- **Community-Edition:** Kein License-Key erforderlich. Funktionsumfang eingeschränkt
  (kein SCIM/SIEM, kein SSO über OIDC/OAuth2 oder SAML, kein Audit-PDF-Export,
  kein BSI-IT-Grundschutz-Workflow, kein Lieferantenportal).
- **Pro-Edition:** Der Kunde bestellt Pro über [vakt.norvikops.de/angebot](https://vakt.norvikops.de/angebot)
  und bekommt den Schlüssel per E-Mail. Eingetragen wird er unter **Einstellungen → Lizenz**
  oder in `VAKT_LICENSE_KEY`; geprüft wird er lokal über die Signatur.

License-Keys werden pro Instanz ausgestellt.

> **Hinweis (2026-08-08):** Hier stand bis heute zusätzlich, Keys seien „an die Domain der
> Instanz gebunden" und bei Domain-Änderungen müsse ein neuer Key beantragt werden. **Das
> trifft technisch nicht zu.** Die signierte Nutzlast eines Keys enthält Stufe, Merkmale,
> Organisationsname, Ausstell- und Ablaufdatum sowie das Renewal-Token — kein Domain-Feld
> (`payload` in `backend/internal/license/license.go`). Ein Domain-Wechsel macht einen Key
> also nicht ungültig; MSPs haben auf diese Aussage hin unnötig Keys nachbestellt. Dass ein
> Key nur für eine Instanz gedacht ist, bleibt eine **vertragliche** Zusage, keine technisch
> erzwungene — eine Bindung durchzusetzen wäre eine Produktentscheidung.

---

## 5. Branding

### Organisations-Logo

Im Admin-Bereich unter **Einstellungen → Organisation → Erscheinungsbild** kann eine
Logo-URL hinterlegt werden (`organizations.logo_url`). Verwendet wird sie im **Trust Center**,
der öffentlich teilbaren Compliance-Seite der Organisation.

Format: PNG oder SVG, empfohlen 200×60 px, transparent.

> **Hinweis (2026-08-08):** Hier stand bis heute ein Abschnitt, der einen gebrandeten
> PDF-Export als Pro-Merkmal auswies: PDF-Reports ließen sich angeblich mit Kunden-Logo und eigenem Fußzeilentext versehen —
> konfigurierbar unter „Einstellungen → Berichte". **Diese Funktion gibt es nicht.** Kein
> PDF-Renderer im Backend liest `logo_url`, es existiert weder ein Branding-Feld im PDF-Layout
> noch die genannte Einstellungsseite. Ein MSP kann sich darauf also nicht verlassen; PDF-Exporte
> tragen in jeder Edition das Vakt-Layout. Ob White-Labeling gebaut wird, ist eine offene
> Produktentscheidung — bis dahin darf es in keinem Angebot zugesagt werden.

---

## 6. Updates

> **Kanonische Update-Anleitung: [`docs/UPGRADE.md`](https://github.com/norvik-ops/vakt/blob/main/docs/UPGRADE.md)**
> — dort auch, was ein `VAKT_TAG`-Pin in der `.env` bewirkt und was nach einem abgebrochenen
> `docker compose pull` zu tun ist (nicht `up -d`, sondern den Pull wiederholen).

### Docker Compose

```bash
# Aktuelles Verzeichnis: vakt-kunde-a/
# Schritt 1 holt docker-compose.yml, Caddyfile und scripts/ — sie gehören zur
# Instanz, nicht zu den Images (siehe docs/UPGRADE.md). ./scripts/update.sh
# macht alle drei Schritte in einem.
# Auslieferungs-Dateien holen: Handweg aus docs/UPGRADE.md, Schritt 2
# (nicht `git pull` — schlägt auf einer Installation mit Versions-Pin fehl)
docker compose pull
docker compose up -d

# Migrations werden automatisch beim Start ausgeführt
# Status nach Update prüfen:
docker compose ps
curl -skL http://localhost/health | jq .version
```

### Helm (Kubernetes)

Das Chart liegt im Repository unter `helm/vakt/`; ein veröffentlichtes
Chart-Repository gibt es nicht. Also: neuen Stand ziehen, dann aus dem
Arbeitsverzeichnis upgraden.

```bash
git pull
helm dependency update ./helm/vakt
helm upgrade vakt ./helm/vakt \
  --namespace vakt-kunde-a \
  --values values-kunde-a.yaml
```

### Vor jedem Update

Backup anlegen (siehe Abschnitt 7; `./scripts/update.sh` legt vorher selbst eines an). Bei Major-Versions-Sprüngen (z.B. v0.x → v1.x)
`UPGRADE.md` im Repository lesen — dort sind Breaking Changes und manuelle Migrations-Schritte
dokumentiert.

---

## 7. Backup & Restore

### Backup erstellen

```bash
make backup
# fragt nach einer Backup-Passphrase (mind. 12 Zeichen; für Cron:
# VAKT_BACKUP_PASSPHRASE_FILE, siehe docs/backup-restore.md)
# Legt backups/vakt-backup-YYYY-MM-DD_HH-MM-SS.tar.gz und eine .sig-Datei ab
```

Das Archiv enthält:
- PostgreSQL-Dump, mit der Passphrase verschlüsselt (GPG)
- das Volume mit den Evidence-Dateien (`<projekt>_uploads_data`)
- den `VAKT_SECRET_KEY`, mit der Passphrase verschlüsselt
- ein Manifest

Nicht enthalten: Redis (nur Warteschlange und Sitzungen; nach einem Restore melden sich
die Benutzer neu an) und die `.env` mit `POSTGRES_PASSWORD` und `REDIS_PASSWORD`.

**Die `.env` und die Backup-Passphrase je Kunde getrennt vom Archiv sichern** (z. B. im
Passwort-Manager). Ohne Passphrase ist das Archiv wertlos. Der Restore prüft die
Signatur mit dem `VAKT_SECRET_KEY` aus der `.env` — fehlt der Key, siehe
[Key aus dem Archiv zurückholen](../backup-restore.md#key-aus-dem-archiv-zurückholen).

### Backup wiederherstellen

> **Achtung:** Der Restore **ersetzt** die Datenbank und die Evidence-Dateien der Instanz
> durch den Stand des Archivs. Alles, was danach entstanden ist, ist weg. Vorher ein
> aktuelles Backup anlegen, falls der jetzige Stand noch gebraucht wird.

```bash
bash scripts/restore.sh backups/vakt-backup-2026-05-23_02-00-00.tar.gz --dry-run   # nur prüfen
docker compose stop api worker
make restore BACKUP=backups/vakt-backup-2026-05-23_02-00-00.tar.gz
docker compose up -d
```

Der Restore prüft die Signatur, entschlüsselt den Dump, löscht und befüllt die
Datenbank neu (`pg_restore --clean`, mit Rückfrage) und stellt das Uploads-Volume
wieder her. Er stoppt keine Container und spielt keinen Redis-Stand ein. Der `postgres`-Dienst
muss laufen. Vollständiger Ablauf: [Backup & Restore](../backup-restore.md).

### Backup-Empfehlung

| Kunde | Backup-Frequenz | Aufbewahrung |
|-------|-----------------|--------------|
| Aktive Nutzung | Täglich | 30 Tage lokal, 90 Tage offsite |
| Compliance-kritisch | Täglich + nach jeder Änderung | 1 Jahr offsite |

Backups offsite ablegen — nicht auf derselben VM wie die Vakt-Instanz.

---

## 8. Monitoring

### Health-Endpoint

```bash
curl -s https://vakt.kunde-a.example.com/health | jq .
# {
#   "status": "ok",
#   "version": "v0.46.22",
#   "demo": false,
#   "sso_enabled": false,
#   "components": { "db": "ok", "redis": "ok", "ai": "..." }
# }
```

Wenn `status` nicht `"ok"` ist oder der Endpoint nicht antwortet, ist die Instanz
nicht betriebsbereit. Bei einem Fehler von Datenbank oder Redis antwortet er mit 503
(`degraded` bzw. `down`); welche Komponente betroffen ist, steht unter `components`.

### Empfohlene Monitoring-Checks

| Check | Intervall | Alert wenn |
|-------|-----------|------------|
| `GET /health` → `status: ok` | 1 min | Antwort fehlt oder `status != "ok"` |
| Container-Status (`docker compose ps`) | 5 min | Container `Restarting` oder `Exited` |
| Disk-Usage PostgreSQL-Volume | 15 min | > 80% |
| Redis-Memory | 15 min | > 80% `maxmemory` |

### Watchtower (nur zum Benachrichtigen)

Watchtower startet einzelne Container mit einem neuen Image neu. Den `migrate`-Dienst
führt es dabei **nicht** aus: Eine neue API-Version liefe dann gegen das alte
Datenbankschema. Für Vakt deshalb Watchtower nur im Modus `--monitor-only` nutzen,
der über neue Images benachrichtigt, und das Update selbst mit `./scripts/update.sh`
fahren (es legt vorher ein Backup an und führt die Migrationen aus).

```yaml
# docker-compose.override.yml
services:
  watchtower:
    image: containrrr/watchtower
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
    # Containernamen: docker compose ps --format '{{.Name}}' (z. B. vakt-kunde-a-api-1)
    command: --interval 86400 --monitor-only vakt-kunde-a-api-1 vakt-kunde-a-worker-1 vakt-kunde-a-frontend-1
    # Benachrichtigungsziel per WATCHTOWER_NOTIFICATION_URL setzen (siehe Watchtower-Doku)
```

> **Watchtower aktualisiert ausschließlich Images.** `docker-compose.yml`,
> `Caddyfile` und `scripts/` der Kundeninstanz bleiben dabei auf dem Stand der
> Erstinstallation — Härtungsänderungen aus neuen Versionen greifen dort nicht.
> Plane für diese Dateien einen eigenen Weg ein (`./scripts/update.sh` bzw.
> je Instanz der Handweg aus [`docs/UPGRADE.md`](../UPGRADE.md), Schritt 2).

Watchtower prüft dann täglich auf neue Images und meldet sie nur. Vor jedem Update
ein Backup anlegen; `./scripts/update.sh` tut das selbst.

---

## 9. Support-Abgrenzung

| Bereich | Verantwortung |
|---------|---------------|
| VM/Cloud-Infrastruktur (beim Kunden oder bei dir), Netzwerk, TLS, Firewalls | Kunde bzw. du im Auftrag des Kunden |
| Docker/Kubernetes-Betrieb, Backup-Jobs, Monitoring | Kunde bzw. du im Auftrag des Kunden |
| Betriebssystem-Updates, Host-Security | Kunde bzw. du im Auftrag des Kunden |
| Vakt-Produkt-Bugs, Feature-Anfragen | Vakt-Support |
| Vakt-Migrations-Fehler nach Update | Vakt-Support |
| Kunden-Konfiguration in Vakt (Org-Settings, User-Management) | du (1st Level) |

**Vakt-Support kontaktieren:**
- GitHub Issues: [github.com/norvik-ops/vakt/issues](https://github.com/norvik-ops/vakt/issues)
- Für Sicherheitslücken: `security@norvikops.de` (nicht öffentlich melden, siehe [SECURITY.md](https://github.com/norvik-ops/vakt/blob/main/SECURITY.md))
- Pro-Kunden: Support nach [SLA](https://vakt.norvikops.de/sla)

Bei einem Support-Ticket bitte immer folgende Informationen beifügen — am
einfachsten als **Diagnose-Bundle** (`make support-bundle` erzeugt ein Archiv
mit Version, Health und Logs aller Services; siehe [Support & Diagnose](support.md)):
- Vakt-Version (`curl -s https://<domain>/health | jq .version`)
- Deployment-Art (Docker Compose / Helm / Kubernetes-Version)
- Relevante Logs (`docker compose logs api --tail=100` oder `make support-bundle`)
- Fehlermeldung im Browser-Konsole (falls Frontend-Problem)

---

## Checkliste: Neue Kunden-Instanz

- [ ] Server beim Kunden bereit, Domain zeigt per DNS darauf, Ports 80/443 offen
- [ ] `.env` aus Vorlage befüllt (alle Pflichtfelder)
- [ ] `VAKT_SECRET_KEY` individuell generiert und sicher gespeichert
- [ ] PostgreSQL und Redis je Kunde getrennt (der Compose-Stack bringt beide pro Instanz mit)
- [ ] `docker compose up -d` ausgeführt, Health-Endpoint antwortet
- [ ] Ersten Admin unter `/setup` angelegt und an den Kunden übergeben
- [ ] Pro-Lizenzschlüssel des Kunden eingetragen (falls Pro gebraucht wird)
- [ ] Logo-URL des Kunden hinterlegt (es gibt nur ein URL-Feld, keinen Upload)
- [ ] Backup-Job konfiguriert, Passphrase und `.env` getrennt vom Archiv gesichert
- [ ] Monitoring-Check auf `/health` eingerichtet
- [ ] Kunden erhalten Zugangsdaten und Kurzeinführung
