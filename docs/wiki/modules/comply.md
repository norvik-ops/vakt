# Vakt Comply

Vakt Comply ist das zentrale Modul der Plattform. Es führt durch die Implementierung von Compliance-Frameworks, verfolgt den Status einzelner Controls, verwaltet Nachweise mit Reviewer-Workflow und produziert auditreife Dokumentation. Asset-Inventar, Risiken, Vorfälle, Richtlinien und interne Audits sind Teil von Vakt Comply, es gibt kein weiteres Modul.

![Vakt Comply – Kontrollen eines Frameworks](https://raw.githubusercontent.com/norvik-ops/vakt/main/docs/wiki/assets/screenshots/vakt-03-kontrollen.webp)

---

## Aktivierung

Vakt Comply ist das einzige Modul von Vakt und immer aktiv. Es braucht keine Konfiguration.
Mehr dazu: [Konfiguration → Archivierte Module](../configuration.md#archivierte-module).

---

## Unterstützte Frameworks

| Framework | Controls | Abdeckung | Lizenz |
|-----------|---------:|-----------|---------|
| **NIS2** (RL (EU) 2022/2555) | 88 | Alle Maßnahmen Art. 21 Abs. 2 (a–j); die Controls nennen Artikel der Richtlinie, Paragraf im BSIG n. F. (NIS2-Umsetzungsgesetz, in Kraft seit 06.12.2025; § 30 Abs. 2 Nr. 1–10) und, wo vorhanden, den Abschnitt im Anhang der DVO (EU) 2024/2690 | Community |
| **ISO 27001:2022** | 93 | Alle 93 Annex-A-Controls | Community |
| **BSI IT-Grundschutz** | 245 | 111 Bausteine des IT-Grundschutz-Kompendiums (Edition 2023) mit 245 ausgewählten Anforderungen in eigener Kurzbeschreibung | Pro |
| **EU AI Act** (VO (EU) 2024/1689) | 33 | Risikomanagement, Daten, technische Dokumentation (Art. 11 / Annex IV), Aufsicht, QMS (Art. 17), Betreiberpflichten (Art. 26/27), GPAI (Art. 51–55) und Transparenzpflichten nach Art. 50 (Abs. 1, 2, 4); dazu KI-System-Inventar und Risiko-Klassifizierung | Pro |
| **DSGVO Art. 32 TOM** | 13 | 13 TOMs mit ISO-27001-Deckungsanalyse | Pro |
| **CRA** (Cyber Resilience Act) | 23 | Controls für Hersteller von Produkten mit digitalen Elementen | Pro |
| **CIS Controls v8.1** | 61 | 61 IG1-Safeguards in 18 Kontrollgruppen mit CIS ↔ ISO 27001 Mapping | Pro |
| **KRITIS-DachG** | 25 | Controls für Betreiber kritischer Anlagen nach dem KRITIS-Dachgesetz | Pro |
| **BSI C5:2026** | 174 | Cloud-Computing-Kriterienkatalog des BSI | Pro |
| **ISO 27017:2015** | 31 | Cloud-Security-Controls für CSP & CSC inkl. CLD-Erweiterungen; Mapping ↔ ISO 27001/C5/BSI | Pro |
| **ISO 27018:2019** | 16 | PII-Schutz in Public Clouds (Art.-28-DSGVO-Auftragsverarbeiter); Mapping ↔ DSGVO-TOM/C5/ISO 27001 | Pro |

Die Anzahl ist der Stand der Controls beim Aktivieren eines Frameworks (v0.46.22). Die harmonisierte
Norm **EN 18286:2026** zum EU AI Act steht im Katalog nur als Hinweis: Vakt bildet sie noch nicht
ab, sie lässt sich nicht aktivieren.

> **Lizenz-Hinweis:** In der Community Edition enthalten sind **NIS2** und **ISO 27001**.
>
> **Pro** schaltet frei: DSGVO-TOM, CIS Controls v8.1, KRITIS-DachG, BSI C5:2026, ISO 27017 und
> ISO 27018 (gemeinsam über `multi_framework`), den BSI-IT-Grundschutz-Workflow
> (Modellierung, Grundschutz-Check, Cockpit, Referenzberichte), EU AI Act (mit Behörden-Verzeichnis)
> und CRA, den NIS2-Meldungsassistenten (`nis2_reporting`), die PDF-Exporte und das Audit-Paket
> (`audit_pdf`), außerdem das Lieferanten-Register mit Lieferanten-Portal (`supplier_portal`).
> Das NIS2-Framework selbst mit allen Controls ist Community.
>
> Quelle der Wahrheit ist `frameworkFeatureGate` in
> `backend/internal/modules/vaktcomply/handler.go` zusammen mit `ProTier` in
> `backend/internal/shared/platform/features/tiers.go`.

Mehrere Frameworks können gleichzeitig aktiv sein. Vakt zeigt pro Framework einen Readiness-Score und eine Gap-Analyse.

---

## Controls tracken

Jedes Framework besteht aus Controls — einzelnen Anforderungen, die umgesetzt werden müssen. Jedes Control hat einen Status. Ein manuell gesetzter Status geht dem berechneten vor:

| Status | Bedeutung |
|--------|-----------|
| `not_applicable` | Nicht relevant für diese Organisation (manuell, mit Begründung) |
| `implemented` | Manuell als umgesetzt markiert |
| `in_progress` | Manuell als „Umsetzung läuft“ markiert |
| `covered` | Berechnet: zwei oder mehr Nachweise |
| `partial` | Berechnet: ein Nachweis |
| `missing` | Berechnet: kein Nachweis |

Für die Berechnung zählen genehmigte und noch nicht geprüfte Nachweise, abgelehnte nicht. Im Readiness-Score zählt `covered`/`implemented` voll, `partial`/`in_progress` halb; nicht anwendbare Controls fallen heraus.

Pro Control können beliebig viele Implementierungsaufgaben angelegt und abgehakt werden.

### Control Approvals

Optional kann das Vier-Augen-Prinzip für Control-Statusänderungen aktiviert werden (Org-Setting unter Einstellungen). Statusänderungen müssen dann von einem zweiten Benutzer genehmigt werden, bevor sie wirksam werden.

---

## Nachweise (Evidence)

Compliance-Evidenz kann auf drei Wegen in Vakt Comply gelangen:

1. **Manuell** — Text-Nachweis direkt eingeben (z. B. Link zu einem Dokument, Beschreibung einer Maßnahme).
2. **Datei-Upload** — PDF, Screenshot oder Exportdatei hochladen.
3. **Automatisch via Collector** — eine Datenquelle verbinden, z. B. GitHub, GitLab, AWS, Azure/Entra ID, Hetzner, IONOS, LDAP/Active Directory, SonarQube oder Wazuh; Vakt sammelt Evidence selbst ein.

Jede Evidence hat ein optionales Ablaufdatum. 30 Tage vor Ablauf verschickt Vakt eine Benachrichtigung.

### Reviewer-Workflow

Evidence kann einem Reviewer zugewiesen werden. Der Reviewer genehmigt oder lehnt ab (mit Begründung). Abgelehnte Evidence zählt nicht für den Control-Status und den Readiness-Score; genehmigte und noch ungeprüfte schon.

---

## Gap-Analyse

Die Gap-Analyse zeigt, welche Controls noch nicht abgedeckt sind und warum:

- `no_evidence` — Kein Nachweis vorhanden
- `evidence_expiring` — Nachweis läuft in den nächsten 30 Tagen ab

Nicht anwendbare Controls erscheinen nicht als Lücke. Controls lassen sich nach Status filtern und sortieren. Exporte: siehe [Audit-Paket Export](#audit-paket-export).

---

## Risikobewertung

Das Risikoregister verwaltet Risiken mit:

- **Eintrittswahrscheinlichkeit** (1–5) × **Schadensausmaß** (1–5) = Risiko-Score
- **Behandlungsstrategie**: avoid / mitigate / transfer / accept
- **Verknüpfung mit Controls** — Risiken können mit den Controls verbunden werden, die sie adressieren

Der Risk-Score hilft dabei zu priorisieren, welche Controls zuerst umgesetzt werden sollten.

---

## Vorfallsmanagement

Das Vorfallsregister dokumentiert Sicherheitsvorfälle mit Schweregrad (low / medium / high / critical), Status und betroffenen Systemen.

### NIS2-Meldungsassistent (Pro)

> **Pro-Funktion** (`nis2_reporting`): Meldepflicht-Prüfung, Fristen und Meldeformulare brauchen
> eine Pro-Lizenz; ohne Pro antworten die Endpunkte mit HTTP 402. Das Vorfallsregister selbst ist
> Community.

Zu einem Vorfall führt ein Kurzfragebogen durch die Meldepflicht-Klassifizierung nach NIS2 Art. 23. Wenn Meldepflicht besteht, berechnet Vakt automatisch die Fristen:

- **T+24h** — Frühwarnung an die Behörde
- **T+72h** — Vollständige Meldung
- **T+30d** — Abschlussbericht

Der Frist-Status wird als Ampel dargestellt. Eine Prüfung läuft alle 4 Stunden; sobald eine Frist in höchstens 12 Stunden abläuft, geht einmalig eine E-Mail an die Administratoren raus. Ist eine Frist überschritten, folgen bei jedem Lauf eine Benachrichtigung in der App und eine E-Mail, bis die Meldung als erledigt markiert ist.

### Behörden-Verzeichnis (Pro)

Vakt zeigt die zuständigen Behörden je nach Sektor der Organisation an (BSI, BaFin, BNetzA, Luftfahrt-Bundesamt); das BSI ist in jedem Sektor dabei. Das Verzeichnis gehört zum Pro-Baustein EU AI Act.

---

## Richtlinien-Management

Vakt kommt mit 12 deutschen Richtlinien-Vorlagen:

- Informationssicherheitsrichtlinie (ISMS)
- Passwort-Richtlinie
- Richtlinie zur akzeptablen Nutzung
- Homeoffice- und Fernarbeitsrichtlinie
- Datenklassifizierungsrichtlinie
- Incident-Response-Richtlinie
- Änderungsmanagement-Richtlinie
- Zugangs- und Zugriffskontrollrichtlinie
- Datensicherungsrichtlinie
- Lieferanten- und Dienstleistersicherheit
- Kryptographierichtlinie
- Informationsklassifizierungsrichtlinie

Daneben gibt es eine Vorlagenbibliothek mit weiteren Richtlinien-Texten, zwei DSFA-Vorlagen und einem AVV-Muster nach Art. 28 DSGVO.

Richtlinien durchlaufen einen Status-Zyklus: Draft → Active → Archived. Jede Änderung erzeugt eine neue Version. Policy-Akzeptanz durch Mitarbeiter kann per E-Mail-Link eingeholt werden.

---

## Interne Audits

Interne Audit-Records dokumentieren:

- Scope und Auditor
- Befunde mit Schweregrad
- Empfehlungen und Maßnahmen

---

## Zertifizierungs-Timeline

Countdown-Karten und Kalender-Ansicht für Audit-Meilensteine (z. B. geplantes Zertifizierungsaudit, Überwachungsaudit). Fälligkeitsdaten werden im Dashboard hervorgehoben.

---

## Score-Verlauf

Der Compliance-Score wird über Zeit aufgezeichnet und als Recharts-Diagramm im Dashboard dargestellt. So ist der Fortschritt von Woche zu Woche nachvollziehbar.

---

## Auditor-Portal

Externe Prüfer können ohne eigenen Vakt-Account auf einen zeitlich begrenzten, schreibgeschützten Framework-Report zugreifen. Der Zugangslink wird in Vakt erzeugt, gilt für einen konfigurierten Zeitraum und kann jederzeit widerrufen werden.

---

## Audit-Paket Export

Für die Übergabe an externe Prüfer oder zur Archivierung:

- **Je Control:** ZIP mit `control.json` und `evidence.json` (`GET /api/v1/vaktcomply/controls/:id/export`).
- **Je Framework (Pro):** Audit-Paket als ZIP mit `INDEX.pdf`, `summary.json` und den Nachweisdateien je Control (`GET /api/v1/vaktcomply/frameworks/:id/audit-package.zip`).

---

## Lieferanten-Portal (Supply Chain Compliance)

> **Pro-Funktion** (`supplier_portal`): Lieferanten-Register, Fragebögen und Portal sind nur mit
> einer Pro-Lizenz verfügbar; ohne Pro antworten die Endpunkte mit HTTP 402.

Vakt Comply verwaltet Lieferanten mit Kritikalitätsstufe (kritisch / wesentlich / standard) und NIS2-Relevanz-Markierung. Lieferanten können per tokenbasiertem Portal (ohne Vakt-Account) Fragebögen beantworten und Zertifikate hochladen.

Der Fragebogen-Builder unterstützt: Ja/Nein, Multiple Choice, Freitext, Datei-Upload. Vorgefertigte Vorlagen für NIS2 und ISO 27001 sind enthalten.

---

## EU AI Act — KI-System-Compliance (Pro)

- **KI-System-Inventar** — Name, Anbieter, Einsatzbereich, Entscheidungsautonomie, Status
- **Risiko-Klassifizierungs-Wizard** — Entscheidungsbaum nach Annex III (Verbote → Hochrisiko → Transparenzpflicht)
- **Technische Dokumentation** — Template nach Art. 11 / Annex IV mit PDF-Export und Versionierung

---

## KI-Berater

Der integrierte KI-Berater analysiert die aktuellen Compliance-Lücken der Organisation und beantwortet Fragen wie "Was sollten wir diese Woche priorisieren?" — bezogen auf die eigenen Daten, lokal auf dem eigenen Server.

Standard: Ollama mit `qwen2.5:7b` (CPU-only, kein GPU nötig, braucht 8 GB RAM; auf kleinen VMs `qwen2.5:3b`). Alternativ: jeder OpenAI-kompatible Endpunkt, lokal (z. B. LM Studio) oder bei einem externen Anbieter — dann verlassen die Inhalte der KI-Anfragen die Instanz (siehe [KI-Funktionen](../ai-features.md)).

KI komplett deaktivieren: `VAKT_AI_PROVIDER=disabled`

---

## Hintergrund-Jobs

| Job | Zeitplan | Beschreibung |
|-----|----------|--------------|
| `vaktcomply:evidence_expiry_alert` | Täglich | Warnung 30 Tage vor Ablauf von Evidence |
| `vaktcomply:incident_deadline_check` | Alle 4 Stunden | Prüft die Meldefristen von Vorfällen; E-Mail, sobald eine Frist in höchstens 12 h abläuft |
| `vaktcomply:cert_expiry_check` | Täglich | Warnung bei Lieferanten-Zertifikaten, die in 30 Tagen ablaufen |
