# Trust Center

Das Vakt **Trust Center** ist eine öffentliche Seite, auf der du potenziellen Kunden, Auditoren und der eigenen Geschäftsführung zeigen kannst, wie es um die Compliance deiner Organisation steht — ohne dass die Empfänger einen Account brauchen.

URL-Schema: `https://<dein-vakt-host>/trust/<slug>` — z.B. `https://vakt.acme.de/trust/acme`.

---

## Was wird angezeigt?

Konfigurierbar pro Organisation:

| Bereich | Inhalt | Toggle |
|---------|--------|--------|
| Organisations-Info | Name, Beschreibung, Kontakt-E-Mail, Logo (per URL) | — (immer sichtbar) |
| Framework-Status | je aktiviertem Framework ein Score in % (siehe unten) | `show_frameworks` |
| Zertifikate | eingetragene Zertifikate mit Name, Aussteller, Ausstellungs- und Ablaufdatum (kein Datei-Upload) | `show_certs` |
| Veröffentlichte Policies | Titel und Beschreibung der Richtlinien, die du explizit freigegeben hast | `show_policies` |
| Sub-Processor-Liste | Markdown-Liste deiner Auftragsverarbeiter | `subprocessors_md` |

**Wie der Score zählt:** Er ist der Anteil der Controls eines Frameworks, die einen freigegebenen
Nachweis haben. Controls, die nur manuell auf „umgesetzt“ stehen, zählen dabei derzeit nicht mit,
und nicht anwendbare Controls stehen im Nenner. Der Wert kann deshalb niedriger sein als der
Score im Dashboard.

Nicht angezeigt werden **niemals**:

- Konkrete Findings, Risiken, Incidents
- Mitarbeiterdaten
- Audit-Log
- DSR-Anträge
- API-Keys

---

## Aktivierung (Admin)

1. Einstellungen → **Trust Center**
2. „Trust Center aktivieren" anschalten
3. Beschreibung + Kontakt-E-Mail ausfüllen
4. Toggle-Switches für Frameworks/Policies/Zertifikate setzen
5. Sub-Processor-Liste in Markdown hinterlegen (siehe Vorlage unten)
6. Optional: Logo-URL eintragen (eine `http(s)`-Adresse; einen Datei-Upload gibt es nicht)
7. „Speichern"

Die Seite ist sofort unter `/trust/<slug>` erreichbar. `slug` ist der URL-Identifier deiner Organisation. Die fertige Adresse zeigt **Einstellungen → Organisation & Branding** (`/settings/branding`), sobald das Trust Center aktiviert ist.

---

## Sub-Processor-Liste — Vorlage

Diese Vorlage kann als Startpunkt dienen. Sie ist ein Beispiel, keine Rechtsprüfung — anpassen an deine konkreten Auftragsverarbeiter und rechtlich prüfen lassen:

```markdown
# Sub-Processor-Übersicht

Stand: <YYYY-MM-DD>

Im Rahmen unserer Geschäftstätigkeit setzen wir die folgenden Auftragsverarbeiter
ein. Alle aufgeführten Anbieter haben mit uns einen Auftragsverarbeitungsvertrag
gemäß DSGVO Art. 28 abgeschlossen.

| Anbieter | Zweck | Sitz | Datenschutz-Mechanismus |
|----------|-------|------|--------------------------|
| <Hosting-Anbieter> | Hosting (Server, DB) | <Land> | AVV |
| <E-Mail-Dienst> | Transaktions-E-Mail | <Land> | AVV |
| ... | ... | ... | ... |

## Drittland-Übermittlungen

Aktuell verarbeiten wir keine personenbezogenen Daten außerhalb der EU/des EWR.

## Bei Änderungen

Diese Liste wird bei jeder Änderung des Sub-Processor-Sets aktualisiert.
Materielle Änderungen (neue Anbieter, neue Datenkategorien) werden den
Kunden mit 30 Tagen Vorlauf per E-Mail an die hinterlegte
Datenschutz-Kontaktadresse angekündigt.
```

---

## Customer-Use-Cases

**Vertrieb / RFI-Antwort.** Ein Interessent fragt im RFI „Wie sieht es bei euch mit Compliance aus?". Du verlinkst die Trust-Center-URL — fertig.

**Auditor-Vorprüfung.** Bevor ein ISO-27001-Auditor zum Termin kommt, schickst du den Link. Er sieht den groben Score und die hochgeladenen Zertifikate und kann das Auditgespräch fokussieren.

**Vorstand / Aufsichtsrat-Update.** Quartalsweise zeigt die Geschäftsführung das Trust Center im Quartals-Update — Compliance-Status auf einen Blick.

---

## Was ist es ausdrücklich **nicht**?

- **Kein Marketing-Funnel.** Es enthält keine Tracker, keine Lead-Capture-Formulare, keine Re-Targeting-Pixel.
- **Kein Compliance-Beweis.** Es ist eine Selbst-Auskunft, kein Zertifikat. Wer auditiert werden will, braucht eine echte Zertifizierung (ISO 27001 etc.).
- **Kein externer Service.** Die Seite läuft auf deinem self-hosted Vakt — keine Daten verlassen deine Infrastruktur.

---

## Zugriff einschränken

Wenn du das Trust Center nicht öffentlich, sondern nur für bestimmte IPs sichtbar machen willst:

- Im Reverse Proxy **beide** Pfade mit IP-Allowlist oder HTTP-Basic-Auth schützen: die Seite
  `/trust/` **und** die Daten-API `/api/v1/trust/`. Wer nur `/trust/` sperrt, schützt nur die
  HTML-Hülle; die Daten bleiben unter `/api/v1/trust/<slug>` öffentlich abrufbar.
- Vakt selbst kennt keine Geo-/IP-Restriktionen auf öffentliche Endpoints

---

## API

Für SDK-/Automatisierungs-Zugriff:

```bash
# Public read (no auth) — JSON:
curl https://vakt.acme.de/api/v1/trust/acme
# (https://vakt.acme.de/trust/acme is the HTML page for people, not the data API)

# Settings (auth required; changes via PATCH, Admin only):
curl -H "Authorization: Bearer $TOKEN" \
     https://vakt.acme.de/api/v1/trust-center/settings
```

Vollständige Endpoint-Doku: `GET /api/docs` → Tags `Trust Center` und `Trust Center Admin`.
