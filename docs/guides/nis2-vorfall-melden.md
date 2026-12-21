# NIS2-Vorfall melden

**Ziel:** Einen meldepflichtigen Sicherheitsvorfall nach NIS2 (§ 32 NIS2UmsuCG / Art. 23
NIS2-Richtlinie) fristgerecht erfassen und die gestaffelten Meldepflichten gegenüber der
zuständigen Behörde dokumentieren.

**Zielnutzer:** Informationssicherheitsbeauftragte:r (ISB), Incident-Verantwortliche:r
**Dauer:** Erstmeldung in < 30 Minuten (die 24h-Frist ist knapp — Vorbereitung zählt)
**Modul:** Vakt Comply → Vorfälle (Incident Register)
**Edition:** Das Vorfallregister und die CAPAs gibt es in der Community Edition. Die
NIS2-Meldefunktionen (Meldepflicht-Bewertung, Fristen-Countdown, Meldestufen), das
Behördenverzeichnis und das Incident-PDF sind **Pro-Funktionen**. Ohne Pro dokumentieren Sie
Fristen und Meldungen als Freitext am Vorfall.

> ⚖️ **Hinweis:** Vakt unterstützt die *Dokumentation* der Meldepflicht. Die rechtliche
> Beurteilung, ob ein Vorfall meldepflichtig ist, und die tatsächliche Behördenmeldung
> liegen beim Betreiber. Vakt ersetzt keine Rechtsberatung.

---

## Die NIS2-Meldefristen im Überblick

| Frist | Was | Inhalt |
|-------|-----|--------|
| **T + 24 h** | Frühwarnung | Erstmeldung: Verdacht auf erhebliche Auswirkung, mögliche grenzüberschreitende Folgen |
| **T + 72 h** | Vorfallmeldung | Bewertung von Schwere, Auswirkung, ggf. Kompromittierungsindikatoren |
| **T + 1 Monat** | Abschlussmeldung | Ursachenanalyse, ergriffene Maßnahmen, Auswirkungen |

`T` = Zeitpunkt der Kenntnisnahme des Vorfalls.

## Schritt 1 — Vorfall erfassen

1. Öffnen Sie **Vakt Comply → Vorfälle** (`/vaktcomply/incidents`) und legen Sie einen
   neuen Vorfall an.
2. Erfassen Sie Zeitpunkt der Kenntnisnahme, betroffene Systeme/Prozesse und eine
   Erstbeschreibung. Der **Kenntnis-Zeitstempel** startet die Fristberechnung.

## Schritt 2 — Meldepflicht beurteilen

1. Nutzen Sie den **NIS2-Registrierungsassistenten** (`/vaktcomply/nis2-assistant`), um zu
   prüfen, ob Ihr Unternehmen nach Sektor und Größe überhaupt unter NIS2 fällt. Ob der einzelne
   Vorfall erheblich und damit meldepflichtig ist, bewertet der Assistent nicht — das
   entscheiden Sie.
2. **(Pro)** Ist der Vorfall meldepflichtig, zeigt das Vorfall-Detail die drei Fristen
   (T+24h / T+72h / T+30d) mit Countdown.

## Schritt 3 — Behörde wählen und Meldungen dokumentieren

1. **(Pro)** Hinterlegen Sie unter **Behörden** (`/vaktcomply/authorities`) die zuständige Stelle
   (in DE i. d. R. das BSI über die Meldeplattform).
2. **(Pro)** Dokumentieren Sie je Stufe (Frühwarnung / Vorfallmeldung / Abschlussmeldung) den
   gemeldeten Inhalt und das Meldedatum am Vorfall.
3. Verknüpfen Sie ergriffene **Maßnahmen/CAPAs** mit dem Vorfall.
4. **(Pro)** Je Meldestufe (24 h, 72 h, 30 Tage) erzeugt Vakt einen Entwurf des Meldeformulars
   aus den erfassten Vorfalldaten. Prüfen und ergänzen Sie ihn, bevor Sie ihn einreichen.

## Schritt 4 — Verknüpfung zum Datenschutz (falls PII betroffen)

War der Vorfall auch eine Verletzung des Schutzes personenbezogener Daten (Art. 33/34 DSGVO),
läuft die DSGVO-72h-Frist parallel und ist separat zu erfüllen — den Bezug im Incident-Eintrag
festhalten.

## Ergebnis

- Ein dokumentierter Vorfall mit Zeitstempeln und Maßnahmen; mit Pro zusätzlich der
  Fristnachweis für alle drei NIS2-Meldestufen.
- **(Pro)** Nachweis (Zeitstempel, Behörde, Meldeinhalte, Maßnahmen) als Incident-PDF.

## Nächste Schritte

- [Internes Audit vorbereiten](internes-audit-vorbereiten.md) — Lessons Learned in CAPAs überführen.
