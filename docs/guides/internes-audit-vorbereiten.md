# Internes Audit vorbereiten

**Ziel:** Ein internes ISMS-Audit nach ISO 27001 Klausel 9.2 planen, durchführen,
Feststellungen in Korrekturmaßnahmen (CAPA) überführen und Nachweise für den externen
Prüfer exportieren.

**Zielnutzer:** Informationssicherheitsbeauftragte:r (ISB), interne:r Auditor:in
**Dauer:** Programmplanung ~30 Minuten; Durchführung je nach Umfang
**Modul:** Vakt Comply → Audit-Programm

---

## Schritt 1 — Audit-Programm anlegen

1. Öffnen Sie **Vakt Comply → Audit-Programm** (`/vaktcomply/audit-program`).
2. Legen Sie das Jahres-Auditprogramm an (ISO 27001 Klausel 9.2 verlangt geplante,
   wiederkehrende interne Audits). Definieren Sie Umfang, Kriterien und Termine.

## Schritt 2 — Audit durchführen und Feststellungen erfassen

1. Öffnen Sie im Audit-Programm das geplante Audit und legen Sie den Geltungsbereich fest
   (z. B. „Zugriffskontrolle A.5.15–A.5.18").
2. Erfassen Sie jede Feststellung als **Finding** mit einer der vier Klassen:
   **Hauptabweichung**, **Nebenabweichung**, **Beobachtung** oder
   **Verbesserungsmöglichkeit**. Eine feste Checkliste je Control gibt Vakt nicht vor.

## Schritt 3 — Feststellungen → CAPA

1. Für **Haupt- und Nebenabweichungen** legt Vakt automatisch eine **Korrektur-/
   Vorbeugemaßnahme (CAPA)** an und verknüpft sie mit dem Finding.
2. Verfolgen Sie offene CAPAs unter **Vakt Comply → CAPAs** (`/vaktcomply/capas`):
   Verantwortlicher, Fälligkeit, Wirksamkeitsprüfung.
3. Abschließen darf das Audit nur, wer die Rolle **Interner Auditor** hat (Funktionstrennung).

> **Audit-Trail:** Anlegen, Ändern und Abschließen werden im Audit-Log festgehalten. Der
> externe Prüfer sieht so, dass Abweichungen nicht nur erkannt, sondern nachverfolgt wurden.

## Schritt 4 — Nachweise für den externen Prüfer exportieren

1. Laden Sie mit **Bericht** den **Audit-Bericht** als PDF herunter: Audit, Feststellungen
   und ihre Klassen.
2. Für den Gesamtnachweis gibt es zusätzlich das **Audit-Paket** (ZIP mit Controls, Nachweisen,
   Risiken, Vorfällen, Richtlinien und Gap-Analyse).
3. Optional: Laden Sie den externen Prüfer über das Auditor-Portal (Einstellungen → Zugriff &
   SSO → Auditoren) mit lesendem Zugriff ein.

## Ergebnis

- Ein dokumentiertes, wiederkehrendes internes Auditprogramm (ISO 27001 Klausel 9.2 erfüllt).
- Abweichungen sind in nachverfolgbare CAPAs überführt.
- Audit-Bericht (PDF) und Audit-Paket (ZIP) als Nachweis für die externe Zertifizierung.

## Nächste Schritte

- [Vom Risiko zur Maßnahme](risiko-zu-massnahme.md) — aus Feststellungen abgeleitete Risiken behandeln.
- Management-Review vorbereiten (ISO 27001 Klausel 9.3) — Audit-Ergebnisse als Input.
