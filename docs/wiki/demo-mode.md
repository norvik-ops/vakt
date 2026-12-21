# Demo-Modus

Vakt kommt mit einem **Demo-Modus** für Evaluierungen, interne Vorführungen oder eine öffentliche „Try it"-Variante. Jeder Besucher bekommt per Klick eine eigene, vorübergehende Organisation mit Beispieldaten.

> **Nie mit echten Daten.** Eine Instanz im Demo-Modus ist für jeden, der die Login-Seite erreicht, ohne Passwort benutzbar.

---

## Quickstart

```bash
git clone https://github.com/norvik-ops/vakt.git
cd vakt
cp .env.example .env

# Demo-Modus aktivieren
echo "VAKT_DEMO=true" >> .env

./scripts/install.sh
```

`install.sh` erzeugt die drei Geheimnisse in der `.env` (falls dort noch der Platzhalter steht), startet den Stack und wartet, bis er bereit ist. Läuft das Skript als root, legt es außerdem eine 4-GB-Swap-Datei an, falls noch kein Swap existiert.

Vakt ist danach unter `http://localhost` erreichbar. Die Login-Seite zeigt zwei Buttons, **Admin** und **Analyst**:

- Ein Klick legt eine **eigene Demo-Organisation** an und meldet dich mit der gewählten Rolle an. Ein Passwort wird weder angezeigt noch gebraucht.
- Die Organisation heißt „Demo-Umgebung" und enthält Assets, Risiken, Vorfälle, Richtlinien, Audits, Notfallmanagement-Daten und drei Frameworks (NIS2, ISO 27001, BSI IT-Grundschutz).
- Nach **4 Stunden** wird sie samt Benutzerkonten und hochgeladenen Dateien gelöscht.

---

## Was enthält der Demo-Datensatz?

| Modul | Beispieldaten |
|-------|---------------|
| Vakt Comply | NIS2, ISO/IEC 27001:2022 und BSI IT-Grundschutz mit zusammen 34 Kontrollen, teils mit Umsetzungsstand; Assets, Risiken, Vorfälle, Richtlinien, Audits, Nachweise, BIA-Prozesse, Wiederanlaufpläne und Notfallkontakte |

Alle Daten sind **fiktiv** — keine echten Personen, Unternehmen oder Sicherheitsereignisse.

---

## Öffentliche Demo-Instanz hosten

Wenn du eine öffentlich zugängliche Demo betreiben willst (z. B. `demo.deine-firma.de`), beachte:

### Sicherheits-Vorkehrungen

1. **Eigene Instanz nur für die Demo.** Nie auf einem Server mit echten Compliance-Daten, auch nicht in einer zweiten Organisation.
2. **Zusätzliches Rate-Limiting am Reverse-Proxy** — Vakt begrenzt das Anlegen von Demo-Organisationen selbst (siehe unten). Ein Limit von z. B. 60 Anfragen pro Minute und IP am vorgelagerten Proxy schützt zusätzlich den Rest der Anwendung.
3. **Kein Zurücksetzen nötig.** Jede Demo-Organisation löscht sich nach 4 Stunden selbst; ein täglicher Neuaufbau der Datenbank ist nicht nötig.
4. **Kein echter Mailserver.** `VAKT_SMTP_HOST` nicht auf einen produktiven Mailserver setzen. Einladungen und SMTP-Einstellungen sind im Demo-Modus ohnehin gesperrt (siehe Allowlist unten).

Pro-Funktionen lassen sich im Demo-Modus nicht abschalten: Eine Demo-Instanz läuft immer mit einer Voll-Lizenz, unabhängig von `VAKT_LICENSE_KEY`. Besucher sehen also auch Pro-Funktionen.

### Sandbox-Hinweis

Einen konfigurierbaren Banner-Text gibt es nicht. Wenn Besucher wissen sollen, dass die Daten
gelöscht werden, schreib das auf die Seite, die zur Demo verlinkt.

---

## So funktioniert die Demo im Detail

Im Demo-Modus (`VAKT_DEMO=true`) bekommt **jeder Klick auf einen Rollen-Button eine eigene Demo-Organisation**. Mehrere Personen können parallel testen, ohne sich gegenseitig zu sehen.

**Ablauf:**
1. Der Besucher klickt auf der Login-Seite auf **Admin** oder **Analyst**. Das Frontend ruft `POST /api/v1/demo/login` mit `{"role": "admin"}` bzw. `{"role": "analyst"}` auf.
2. Das Backend legt eine Organisation mit zufälligem Slug an (z. B. `demo-a3f2b1c9`), mit:
   - Admin-Konto: `admin@demo-a3f2b1c9.demo`
   - Analyst-Konto: `analyst@demo-a3f2b1c9.demo`
   - je einem zufälligen Passwort, das nur als Bcrypt-Hash gespeichert wird.
3. Das Backend meldet den Besucher serverseitig mit der gewählten Rolle an und setzt das Sitzungs-Cookie. Das Passwort verlässt den Server dabei nicht.
4. Das Aufräumen löscht die Organisation **nach 4 Stunden** — samt Benutzerkonten und hochgeladenen Dateien.

**Was Demo-Zugänge NICHT sind:** irgendein fester, im Code oder in der Doku stehender Login.
Ältere Releases legten zusätzlich eine geteilte Org `demo` mit festem Login an. Das passiert seit
2026-12 nicht mehr; ist sie aus einer alten Datenbank noch da, sperrt der Start im Demo-Modus
ihren Login. Alle Konten dieser Org verlieren das bekannte Passwort (zufälliger Hash, pw_version erhöht, Refresh-Sitzungen gelöscht); Konten ohne weitere Mitgliedschaft werden zusätzlich deaktiviert. Erkannt wird die Org an Slug `demo` UND dem Namen aus dem alten Seed; danach wird sie umbenannt, damit das nur einmal passiert.

Wer in Doku oder Tutorials feste Demo-Zugangsdaten nennt, dokumentiert einen Bug.

**Schutzmechanismen:**
- `POST /api/v1/demo/login` (und der ältere Endpunkt `/demo/start`, siehe unten) sind auf 10 Anfragen pro 5-Minuten-Fenster und IP begrenzt (festes Zeitfenster, Antwort 429). Ist Redis nicht erreichbar, greift dieses Limit nicht.
- Das Aufräumen läuft im API-Prozess alle 10 Minuten (nur dort ist das Upload-Volume eingehängt). Es löscht Demo-Orgs (Slug genau `demo-` + 8 Hex-Zeichen), die älter als `VAKT_DEMO_SESSION_HOURS` sind (Standard 4, höchstens 4 — die UI verspricht 4 h), dazu ihre Benutzerkonten und ihre Upload-Ordner (`<VAKT_UPLOAD_DIR>/evidence/<org-id>`). Effektive Lebensdauer: 4 h bis 4 h 10 min.
- **Obergrenze:** Höchstens `VAKT_DEMO_MAX_ORGS` Demo-Orgs gleichzeitig (Standard 50). Darüber antwortet `/demo/login` mit 503 `DEMO_CAPACITY_REACHED`, die Login-Seite zeigt „Die Demo ist gerade ausgelastet". Die Grenze ist hart: Zählen und Anlegen laufen unter einer Advisory-Sperre in derselben Transaktion.
- **Allowlist für Schreibzugriffe:** Im Demo-Modus sind nur die Schreib-Routen in `demo.AllowedWrites` (`internal/shared/demo/middleware.go`) erlaubt — im Kern die ISMS-Arbeit in der eigenen Org. Alles andere antwortet 403 `DEMO_RESTRICTED`, darunter KI-/SMTP-/Backup-Einstellungen, Integrationen, Webhooks, API-Keys, SCIM, SSO, Lizenz, Einladungen, Setup und alles, was ausgehende Verbindungen zu einer vom Besucher gewählten Adresse auslöst. Neue Schreib-Routen sind in der Demo automatisch gesperrt, bis sie bewusst aufgenommen werden.
- Ohne `VAKT_DEMO=true` greift nichts davon — die Trennung passiert ausschließlich über `cfg.DemoSeed`. Niemals `VAKT_DEMO=true` auf Produktiv-Instanzen mit echten Compliance-Daten.

---

## Demo-Modus deaktivieren

In Production immer:

```env
VAKT_DEMO=false
# oder Variable einfach weglassen
```

Im Demo-Modus schreibt die API beim Start die Warnung `demo mode active — ephemeral sessions are open to the public, do NOT use in production` ins Log.

**Achtung beim Wechsel von der Demo zur echten Instanz:** Demo-Organisationen werden nur aufgeräumt, solange der Demo-Modus an ist. Schaltest du ihn ab, bleiben noch vorhandene Demo-Orgs in der Datenbank — und der Einrichtungsassistent `/setup` läuft nur, solange es **gar keine** Organisation gibt. Richte die echte Instanz deshalb auf einer leeren Datenbank ein:

- Hat diese Installation **nur** die Demo getragen, entfernt `docker compose down -v` sie samt **allen** Volumes: Datenbank, Uploads, Zertifikate und das heruntergeladene KI-Modell. Danach `VAKT_DEMO` aus der `.env` nehmen und neu starten.
- **Nie** `down -v` auf einer Instanz mit echten Daten ausführen.

---

## Älterer Endpunkt `/demo/start`

```bash
curl -X POST https://demo.deine-firma.de/api/v1/demo/start

# Antwort:
{
  "admin_email":      "admin@demo-a3f2b1c9.demo",
  "admin_password":   "<16 Hex-Zeichen, einmalig>",
  "analyst_email":    "analyst@demo-a3f2b1c9.demo",
  "analyst_password": "<16 Hex-Zeichen, einmalig>",
  "expires_in":       14400
}
```

`POST /api/v1/demo/start` legt ebenfalls eine eigene Demo-Org an, gibt aber die Zugangsdaten im Klartext zurück. Er bleibt nur für ältere Clients erhalten; die Login-Seite nutzt ihn nicht mehr. Für eigene Integrationen `POST /api/v1/demo/login` verwenden. Mit den Daten aus `/demo/start` meldet man sich anschließend über `POST /api/v1/auth/login` an.
