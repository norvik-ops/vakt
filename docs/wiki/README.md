# Vakt — Wiki

Willkommen im Vakt-Wiki. Hier findest du alles, was du für Installation, Konfiguration und Betrieb der Plattform brauchst.

Vakt ist eine selbst gehostete Security- & Compliance-Plattform für KMU im DACH-Raum. Lizenz: [Elastic License 2.0 (ELv2)](https://github.com/norvik-ops/vakt/blob/main/LICENSE). Quellcode offen lesbar, kostenlos für den Eigenbetrieb.

---

## Inhalt

### Einstieg

| Seite | Beschreibung |
|-------|--------------|
| [Installation](installation.md) | Systemanforderungen, Docker-Compose-Quickstart, HTTPS, erste Schritte |
| [Konfigurationsreferenz](configuration.md) | Alle Umgebungsvariablen vollständig dokumentiert |
| [API-Referenz](api-reference.md) | REST API — Endpoints, Authentifizierung, Beispiele; OpenAPI 3.0 Spec |
| [Troubleshooting](troubleshooting.md) | IP-Lockout, Rate-Limit 429, Demo-Flow kaputt, Migrations-Fehler, Container startet nicht |
| [Support & Diagnose](support.md) | Logs einsammeln, Health prüfen, Diagnose-Bundle für Support-Fälle erstellen |
| [FAQ](faq.md) | Häufige Fragen zu Lizenz, Datenschutz, Updates und Unterschieden zu kommerziellen Tools |

### ISMS-Workflow-Guides (ISB-Alltag)

Aufgabenorientierte Schritt-für-Schritt-Anleitungen für die tägliche ISMS-Arbeit:

| Guide | Aufgabe |
|-------|---------|
| [Schutzbedarfsfeststellung](https://github.com/norvik-ops/vakt/blob/main/docs/guides/schutzbedarfsfeststellung.md) | CIA-Schutzbedarf je Zielobjekt bestimmen (BSI-Maximumprinzip) |
| [Vom Risiko zur Maßnahme](https://github.com/norvik-ops/vakt/blob/main/docs/guides/risiko-zu-massnahme.md) | Risiko bewerten → Behandlungsstrategie → Control verknüpfen → Restrisiko |
| [Internes Audit vorbereiten](https://github.com/norvik-ops/vakt/blob/main/docs/guides/internes-audit-vorbereiten.md) | Audit-Programm → Findings → CAPA → Audit-Paket-Export (ISO 9.2) |
| [NIS2-Vorfall melden](https://github.com/norvik-ops/vakt/blob/main/docs/guides/nis2-vorfall-melden.md) | Vorfall erfassen → Meldepflicht prüfen → T+24h/72h/30d dokumentieren |

### Module

| Modul | Beschreibung |
|-------|--------------|
| [Vakt Comply](modules/comply.md) | Compliance-Hub: NIS2, ISO 27001, BSI-Grundschutz, Risikomanagement, Vorfallsregister, Audits |

---

## Kurzübersicht

```bash
cp .env.example .env
sed -i "s/^VAKT_SECRET_KEY=.*/VAKT_SECRET_KEY=$(openssl rand -hex 32)/" .env
sed -i "s/^POSTGRES_PASSWORD=.*/POSTGRES_PASSWORD=$(openssl rand -hex 24)/" .env
sed -i "s/^REDIS_PASSWORD=.*/REDIS_PASSWORD=$(openssl rand -hex 24)/" .env
# auf einem Server zusätzlich VAKT_DOMAIN und VAKT_FRONTEND_URL setzen
docker compose up -d
```

Die einzelnen Schritte stehen in der [Installation](installation.md). Die Container laufen nach **wenigen Minuten** (je nach Bandbreite und Hardware) — lokal unter `http://localhost`, auf dem Server unter deiner Domain; beim ersten Aufruf legst du unter `/setup` den ersten Admin an. Die mitgelieferte lokale KI braucht beim **ersten** Start zusätzlich Zeit, um das Default-Modell (`qwen2.5:7b`, ~4.5 GB, braucht 8 GB RAM; auf kleinen VMs `qwen2.5:3b`) zu laden — je nach Internet-Verbindung **3–30 Minuten extra**, bis die KI-Funktionen nutzbar sind. Die Plattform selbst funktioniert sofort, du musst nicht auf das Modell warten.

Datenbankmigrationen laufen automatisch beim Start.

---

## Features (Auswahl)

- **Compliance-Frameworks** — NIS2 und ISO 27001 (Community); BSI IT-Grundschutz, DSGVO TOM, CIS Controls v8.1, KRITIS-DachG, BSI C5:2026, EU AI Act, CRA, ISO 27017, ISO 27018 (Pro). Details: [Vakt Comply](modules/comply.md)
- **Scheduled Reports** — Compliance-, Risiko- und Management-Berichte automatisch per E-Mail planen (wöchentlich/monatlich/vierteljährlich, als PDF oder CSV)
- **Excel-Export** — Controls, Risiken und Richtlinien als `.xlsx` exportieren
- **CSV-Import** — Assets per CSV-Datei importieren, Lieferanten (Pro) ebenso; dazu ein Import aus verinice
- **Webhooks** — Ausgehende Webhooks für `incident.created`, `incident.status_changed` und `control.status_changed`; HMAC-SHA256-signiert

---

## Grundprinzipien

- **Lokal first** — Keine Daten verlassen deinen Server. Keine Telemetrie, kein Usage-Tracking.
  Die einzige Verbindung zu uns ist die Pro-Lizenz-Erneuerung: Gegen Ende der Laufzeit des Schlüssels (im letzten Viertel der Laufzeit, höchstens aber im letzten Monat) fragt die Instanz täglich bei `api.norvikops.de` nach dem nächsten Schlüssel, bis er da ist — bei Jahreslizenz also **etwa einmal pro Jahr**, dazwischen kein Aufruf. Übertragen wird **ausschließlich der Lizenz-Token** — keine Nutzungsdaten, keine Compliance-Inhalte. Abschaltbar mit `VAKT_LICENSE_AUTORENEW=false`; der Schlüssel kommt dann per Mail. **Die Community Edition ruft nie an.**
- **Documentation-first** — Ziel ist auditreife Compliance-Evidenz, kein aktiver Sicherheitsbetrieb.
- **Ein Modul** — Vakt Comply ist das einzige Modul und immer aktiv. Die früheren Module Scan, Vault, Aware, Privacy und HR sind archiviert.
- **Selbstgehostet** — `docker compose up -d` reicht. Kein Kubernetes erforderlich.

---

## Technischer Stack

| Schicht | Technologie |
|---------|-------------|
| Backend | Go 1.26+, Echo v4 |
| Datenbank | PostgreSQL 16 |
| Queue / Cache | Redis 7 |
| Frontend | React 18 + TypeScript (Vite) |
| UI | shadcn/ui + Tailwind CSS |
| Auth | Paseto-Token; SAML 2.0 direkt, OIDC über Casdoor (beide Pro, siehe [SSO](enterprise-sso.md)) |
| Deployment | Docker Compose, Helm (Kubernetes) |

---

## Beitragen

Issues und Pull Requests sind willkommen. Vor einem PR `make lint` ausführen und Tests schreiben. Keine Secrets committen — `.env.example` als Vorlage verwenden.
