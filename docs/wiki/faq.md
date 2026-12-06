# FAQ — Häufige Fragen

---

## Allgemein

### Kostet Vakt etwas?

Vakt gibt es in zwei frei bestellbaren Editionen — Community und Pro:

**Community Edition (CE)** — kostenlos, ohne Ablaufdatum. Das ISMS in der Basis: Assets, Risiken, Vorfälle, Richtlinien und interne Audits mit Freigaben, Versionen und ZIP-Export aller Belege; NIS2 & ISO 27001 mit Statement of Applicability (auch als PDF); KI-Berater lokal via Ollama ohne Mengengrenze; IP-Allowlist und 2FA für sensible Aktionen. Die früheren Zusatzmodule (Scan, Vault, Aware, Privacy, HR) sind seit 2026-10-18 archiviert. Kein Ablaufdatum, keine Kreditkarte, keine Registrierung. Einzige Voraussetzung: eigener Server.

**Pro** — 299 €/Monat oder 2.990 €/Jahr, jeweils netto\*. Schaltet spezialisierte Frameworks und erweiterte Workflows frei: BSI IT-Grundschutz (Modellierung, Grundschutz-Check, 200-3-Risiken, Cockpit, Berichte), EU AI Act, CRA, DSGVO-TOM, CIS Controls v8, KRITIS-DachG, BSI C5, ISO 27017/27018, Prüfberichte als PDF (Framework-, Audit- und BSI-Referenzberichte, Executive Summary) und SoA als Word/Excel, NIS2-Meldungsassistent, Lieferantenportal, SSO (OIDC/SAML), SCIM-Provisionierung, SIEM-Export, granulare Berechtigungen und API-Zugang. Nach dem Kauf erhältst du automatisch einen Lizenzschlüssel per E-Mail.


Nicht erlaubt: Vakt als gehosteten oder verwalteten Service an Dritte verkaufen — außer IT-Dienstleistern mit einer eigenen Instanz je Kunde nach der [Zusatzerlaubnis für IT-Dienstleister](../../LICENSE-ZUSATZ-IT-DIENSTLEISTER.md) (mehr dazu unter [Was ist ELv2?](#was-ist-elv2)).

\* Alle Preise sind Nettopreise für Unternehmen; die steuerliche Behandlung richtet sich nach deinem Sitzland und wird bei der Bestellung ausgewiesen. Für Kunden aus Deutschland kommen 19 % Umsatzsteuer hinzu; bei Unternehmen aus dem EU-Ausland mit geprüfter USt-IdNr. greift Reverse Charge, bei Kunden außerhalb der EU fällt keine deutsche Umsatzsteuer an.

---

### Muss ich den Lizenzschlüssel jeden Monat neu eingeben?

Nein. Bei Pro erneuert sich der Key **standardmäßig automatisch** — du konfigurierst nichts, der Erneuerungs-Token steckt im signierten Key selbst. Die Instanz holt sich den nächsten Key von `api.norvikops.de` nur im letzten Viertel der Laufzeit (höchstens im letzten Monat) und aktiviert ihn im Hintergrund. Bei einer Jahreslizenz ist das etwa ein Aufruf pro Jahr. In Einstellungen → Lizenz erscheint das Badge „Auto-Renewal aktiv". Kein Neustart, kein Admin-Eingriff bei Verlängerungen.

**Ohne ausgehende Verbindung** (`VAKT_LICENSE_AUTORENEW=false`): Die Instanz ruft nie bei uns an. Bei jeder Verlängerung kommt der neue Key per Mail. Einzutragen unter Einstellungen → Lizenz → Aktivieren.

**Datenschutz:** Die Erneuerungsanfrage an `api.norvikops.de` überträgt ausschließlich den Lizenz-Token — keine Nutzungsdaten, keine Geschäftsdaten. Wer ausgehende Verbindungen strikt kontrolliert, setzt `VAKT_LICENSE_AUTORENEW=false` und nutzt den Weg per Mail.

---

### Was ist ELv2?

ELv2 steht für die [Elastic License 2.0](https://www.elastic.co/licensing/elastic-license). Das ist eine Source-Available-Lizenz — der Quellcode ist öffentlich lesbar und auditierbar, aber mit einer Einschränkung:

**Was erlaubt ist:**
- Selbst hosten für die eigene Organisation
- Quellcode lesen, prüfen, forken
- Eigene Anpassungen für den internen Einsatz

**Was nicht erlaubt ist (auch nicht mit Zusatzerlaubnis):**
- Vakt allgemein zugänglich anbieten — mit Self-Service-Bestellung, automatischer Bereitstellung oder als Produkt in einem Katalog oder Marktplatz (SaaS); der Betrieb ist Teil einer IT-, Sicherheits- oder Beratungsleistung für den jeweiligen Kunden; Vakt wird nicht als eigenständiges Produkt beworben oder verkauft.
- Eine gemeinsame Vakt-Instanz für mehrere Kunden betreiben

Kurz: Wenn du Vakt für dein Unternehmen einsetzt, ist das erlaubt. IT-Dienstleister dürfen Vakt zusätzlich für einzelne Kunden betreiben — eine eigene Instanz je Kunde, geregelt in der [Zusatzerlaubnis für IT-Dienstleister](../../LICENSE-ZUSATZ-IT-DIENSTLEISTER.md).

---

### Welche Daten verlassen meinen Server?

Standardmäßig keine Nutzungs- oder Geschäftsdaten. Vakt arbeitet lokal:

- Keine Telemetrie, kein Usage-Tracking, keine Nutzungsdaten.
  Einzige ausgehende Verbindung zu uns: die Pro-Lizenz-Erneuerung: Läuft der Schlüssel ab, holt sich die Instanz einen neuen von `api.norvikops.de` (bei Jahreslizenz **etwa einmal pro Jahr**, dazwischen kein Aufruf). Übertragen wird **ausschließlich der Lizenz-Token** — keine Nutzungsdaten, keine Compliance-Inhalte. Abschaltbar mit `VAKT_LICENSE_AUTORENEW=false`; der Schlüssel kommt dann per Mail. **Die Community Edition ruft nie an.**
- Keine Daten werden an Dritte übermittelt
- Der KI-Berater läuft standardmäßig über Ollama auf dem eigenen Server

Standardmäßig baut Vakt **keine** externe Verbindung auf. Optional aktivierst du mit `VAKT_UPDATE_CHECK=true` eine tägliche, rein lesende Prüfung auf neue Releases gegen die öffentliche GitHub-API — sie sendet keine Daten (kein Instanz-Identifier). Ohne diese Variable bleibt die Instanz vollständig offline.

Der KI-Berater ist standardmäßig aktiv und läuft lokal auf deinem Server — im Standard verlassen keine Daten die Instanz. **Das ändert sich, wenn du einen externen KI-Anbieter einträgst** (`VAKT_AI_PROVIDER=openai` mit `VAKT_AI_BASE_URL` auf z. B. Mistral oder OpenAI): Dann gehen die Inhalte jeder KI-Anfrage — Kontrollen, Risiken, Vorfälle, deine Fragen — an diesen Anbieter. Dafür brauchst du einen AVV mit ihm (DSGVO Art. 28). Vakt warnt in der Oberfläche heute nicht davor. Wer keine KI möchte, setzt `VAKT_AI_PROVIDER=disabled`.

---

### Unterschied zu Vanta, Drata oder ähnlichen Tools?

Die wichtigsten Unterschiede:

| | Vakt | Vanta / Drata |
|---|---|---|
| **Hosting** | Selbst gehostet, eigene Infrastruktur | Cloud, Daten beim Anbieter |
| **Preis** | CE kostenlos · Pro ab 299 €/Monat netto, zzgl. USt. nach Sitzland | keine öffentliche Preisliste (Contact Sales) — Median laut Vertragsdaten* ~20.000 $/Jahr (Vanta), ~24.900 $/Jahr (Drata) |
| **Datenhoheit** | Vollständig bei dir | Beim Cloud-Anbieter |
| **DSGVO** | Keine Drittübermittlung durch Vakt | Auftragsverarbeitung durch den Anbieter |
| **Anpassbarkeit** | Quellcode zugänglich | Closed Source |
| **Multi-Tenancy** | Nein (eine Instanz = eine Org) | Ja |

\* Vanta und Drata veröffentlichen keine Preise — Angebote gibt es ausschließlich nach einem Sales-Gespräch. Die genannten Zahlen stammen daher nicht von den Anbietern, sondern aus aggregierten Ist-Vertragsdaten von [Vendr](https://www.vendr.com/marketplace/vanta) (Stand Juli 2026). Individuelle Angebote können deutlich abweichen.

Vanta und Drata sind ausgereifte Tools mit großen Teams. Vakt ist für Unternehmen, die keine Compliance-Daten in eine US-Cloud geben wollen oder können, und die keinen fünfstelligen Jahresbeitrag zahlen möchten.

---

### Kann ich Vakt für meine Kunden betreiben?

Ja, mit einer eigenen Instanz je Kunde. Die ELv2 allein untersagt, die Software Dritten als gehosteten oder verwalteten Dienst bereitzustellen; die [Zusatzerlaubnis für IT-Dienstleister](../../LICENSE-ZUSATZ-IT-DIENSTLEISTER.md) erlaubt IT-Dienstleistern den Betrieb für einen bestimmten Kunden trotzdem — auf eigener oder angemieteter Infrastruktur.
- Jeder Kunde bekommt eine eigene Instanz mit eigener Datenbank, beim Kunden oder bei dir. Eine gemeinsame Instanz für mehrere Kunden ist nicht erlaubt.
- Kein offenes SaaS-Angebot für beliebige Dritte: jede Instanz für einen bestimmten Kunden mit eigenem Vertrag. Der Betrieb ist Teil einer IT-, Sicherheits- oder Beratungsleistung für den jeweiligen Kunden; Vakt wird nicht als eigenständiges Produkt beworben oder verkauft.
- Pro-Lizenz je Kunden-Instanz, gekauft vom Kunden oder von dir, auf den Kunden ausgestellt.

Details: [Leitfaden für IT-Dienstleister](msp-onboarding.md) und [vakt.norvikops.de/it-dienstleister](https://vakt.norvikops.de/it-dienstleister).

---

## Betrieb

### Wie erfahre ich, wenn eine neue Version verfügbar ist?

Setze `VAKT_UPDATE_CHECK=true` in deiner `.env`. Vakt prüft dann einmal täglich ob eine neue Version auf GitHub verfügbar ist und zeigt Administratoren ein Banner in der Benutzeroberfläche. Alternativ kannst du [Watchtower](https://containrrr.dev/watchtower/) für automatische Updates verwenden oder das [GitHub-Repository](https://github.com/norvik-ops/vakt) beobachten (Watch → Releases only). **Watchtower aktualisiert ausschließlich Images** — `docker-compose.yml`, `Caddyfile` und `scripts/` bleiben dabei auf dem alten Stand; ein vollständiges Update läuft über `./scripts/update.sh`.

---

### Wie update ich Vakt?

> **Kanonische Update-Anleitung: [`docs/UPGRADE.md`](https://github.com/norvik-ops/vakt/blob/main/docs/UPGRADE.md)**
> — dort auch, was ein `VAKT_TAG`-Pin in der `.env` bewirkt und was nach einem abgebrochenen
> `docker compose pull` zu tun ist (nicht `up -d`, sondern den Pull wiederholen).

```bash
./scripts/update.sh    # Backup, Auslieferungs-Dateien, Images, Migration, Neustart
```

Datenbankmigrationen führt im Produktions-Setup der dedizierte `migrate`-Container aus (`docker compose run --rm migrate up`) — `AUTO_MIGRATE` bleibt dort auf dem Default `false`. `AUTO_MIGRATE=true` (API migriert selbst beim Start) ist nur für lokale Entwicklungsumgebungen ohne `migrate`-Container gedacht. Details: [Installation → Migrationen](installation.md). Bei kritischen Produktionssystemen vorher ein Backup erstellen.

Vakt prüft automatisch, ob eine neue Version verfügbar ist, und zeigt es im Dashboard an (via GitHub Releases API, keine Daten werden übermittelt).

---

### Kann ich Benutzerrechte auf bestimmte Module einschränken?

In der **Community Edition** haben Benutzer feste Rollen (Admin, Analyst, Viewer, Auditor), die für alle Module gelten.

Mit **Vakt Pro** lassen sich Berechtigungen granular pro Modul vergeben: Jeder Benutzer erhält separat `can_read` und `can_write` je Modul (heute nur Vakt Comply). Damit kann z. B. ein Analyst Lesezugriff auf Vakt Comply erhalten, ohne Schreibrechte zu bekommen.

Verwaltung: **Einstellungen → Benutzerverwaltung → Shield-Icon** neben dem jeweiligen Benutzer.

---

### Gibt es noch Vakt Scan, Vault, Aware, Privacy oder HR?

Nein. Vakt ist seit 2026-10-18 ein reines ISMS: Vakt Comply mit Asset-Inventar. Die früheren
Zusatzmodule sind archiviert. Ihre Daten bleiben in der Datenbank, es gibt aber keine Oberfläche
mehr dafür. Details: [Archivierte Module](configuration.md#archivierte-module).

---

### Was passiert, wenn ich den VAKT_SECRET_KEY ändere?

Alle verschlüsselten Daten in der Datenbank werden unlesbar. Das betrifft:

- TOTP-Seeds (2FA)
- Gespeicherte SMTP-Passwörter, Integrations- und Webhook-Secrets und API-Keys

Den Key vor dem ersten Start generieren (`openssl rand -hex 32`), sicher aufbewahren und danach nie mehr ändern. Wenn der Key verloren geht oder versehentlich geändert wurde, gibt es keinen Weg, die verschlüsselten Daten wiederherzustellen.

---

### Wie sichere ich meine Vakt-Instanz?

Vakt speichert alle Daten in PostgreSQL. Backup-Strategie:

```bash
# Datenbankdump
docker compose exec postgres pg_dump -U vakt vakt > backup-$(date +%Y%m%d).sql

# Evidence-Anhänge (Docker-Volume uploads_data exportieren)
docker run --rm -v uploads_data:/data:ro -v "$(pwd)":/backup \
  alpine:latest tar czf /backup/uploads-$(date +%Y%m%d).tar.gz -C /data .
```

Beide Backups sicher aufbewahren — idealerweise verschlüsselt und auf einem separaten System.

---

### Wie viele Benutzer kann ich anlegen?

Es gibt kein Limit. Vakt hat keine Benutzer-basierte Lizenzierung.

---

### Unterstützt Vakt Single Sign-On?

Ja, über [Casdoor](https://casdoor.org) als OIDC/SAML-Proxy. Damit lassen sich Azure AD, Okta, Keycloak und Google Workspace einbinden. Casdoor muss separat deployt werden. Außerdem unterstützt Vakt LDAP/Active Directory-Synchronisierung.

**SSO ist ein Pro-Feature** und erfordert einen aktiven Pro-Lizenzschlüssel.

Ohne SSO funktioniert Vakt mit lokalen Benutzerkonten und optionaler 2-Faktor-Authentifizierung via TOTP.

---

### Kann Vakt ohne Internetverbindung betrieben werden?

Ja, vollständig. Alle Funktionen arbeiten lokal. Die einzigen optionalen Verbindungen nach außen:

- Version-Check via GitHub API (nur lesend, nur mit `VAKT_UPDATE_CHECK=true`)
- Pro-Lizenz-Erneuerung bei `api.norvikops.de` (nur der Lizenz-Token; ohne Verbindung mit `VAKT_LICENSE_AUTORENEW=false`, der Schlüssel kommt dann per Mail)
- KI-Provider, wenn ein Cloud-Dienst konfiguriert ist — mit Ollama lokal kein Problem

---

## Compliance

### Für welche Frameworks ist Vakt geeignet?

Vakt Comply unterstützt: NIS2, ISO 27001:2022, BSI IT-Grundschutz, EU AI Act, DSGVO Art. 32 TOM, CRA (Cyber Resilience Act).

Mehrere Frameworks können gleichzeitig aktiv sein.

---

### Reicht Vakt für eine ISO 27001-Zertifizierung?

Vakt ist ein Dokumentationstool, kein Zertifizierungspartner. Es hilft dir, alle erforderlichen Controls zu tracken, Nachweise zu verwalten und Audit-Pakete zu exportieren — aber die eigentliche Zertifizierung macht ein akkreditierter Auditor.

Was Vakt liefert: strukturierte Dokumentation und exportierbare Nachweise, die du dem Auditor vorlegen kannst. Ob die Umsetzung reicht, bewertet die Zertifizierungsstelle. Was Vakt nicht ersetzt: den Auditor selbst.

---

### Ist Vakt DSGVO-konform?

Da Vakt selbst gehostet wird und keine Daten an Dritte übermittelt, ist die Datenschutz-Situation einfach: Du bist der alleinige Verantwortliche für die Daten in deiner Instanz. Es gibt keinen Auftragsverarbeiter.

---

### Warum gibt es keine Jira-Integration?

Vakt ist self-hosted und sendet keine Daten an externe Dienste. Jira-Cloud würde Finding-Daten an Atlassian übertragen. Nutze stattdessen Outgoing Webhooks mit deiner eigenen Automatisierung (z.B. n8n, Make, Zapier self-hosted).

---

### Wie richte ich Webhooks ein?

Einstellungen → Webhooks → "Webhook hinzufügen". Gib URL und optionales Secret ein, wähle Events. Webhooks werden HMAC-SHA256-signiert (Header: `X-Vakt-Signature`).

---

### Kann ich Berichte automatisch versenden?

Ja: Einstellungen → Geplante Berichte. Wähle Typ, Zeitplan und Empfänger. Voraussetzung: SMTP konfiguriert (`VAKT_SMTP_HOST`).
