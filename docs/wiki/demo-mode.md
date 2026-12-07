# Demo-Modus

Vakt kommt mit einem **Demo-Modus**, der eine vollständige Instanz mit realistischen Beispieldaten startet — ideal für Evaluierungen, interne Vorführungen oder eine öffentliche „Try it"-Variante.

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

Vakt startet auf `http://localhost`. Beim Aufruf wird ein **ephemeres Demo-Konto** angelegt:

- E-Mail: angezeigt im Startup-Log (z.B. `admin-demo-7b3e@vakt.local`)
- Passwort: angezeigt im Startup-Log (zufällig generiert)
- Organisation: Beispiel-Firma mit ~50 Findings, 20 Risks, 3 Frameworks (NIS2, ISO 27001, BSI), 12 VVT-Einträgen

Die Login-Daten werden **nicht** persistent gespeichert — beim nächsten Container-Restart werden sie neu generiert.

---

## Was enthält der Demo-Datensatz?

| Modul | Beispieldaten |
|-------|---------------|
| Vakt Comply | NIS2/ISO/BSI-Frameworks, 60 Controls in verschiedenen Status, gemischte Evidenzen |

Alle Daten sind **fiktiv** — keine echten Personen, Unternehmen oder Sicherheitsereignisse.

---

## Öffentliche Demo-Instanz hosten

Wenn du eine öffentlich zugängliche Demo betreiben willst (z.B. `demo.deine-firma.de`), beachte:

### Sicherheits-Vorkehrungen

1. **Reverse-Proxy mit Rate-Limiting** — Demo-Instanzen werden gerne als Probier-Sandbox missbraucht. Caddy- oder nginx-Layer mit 60 req/min pro IP davor.
2. **Daten täglich zurücksetzen** — Cron-Job, der den DB-Container neu erstellt:
   ```bash
   # /etc/cron.daily/vakt-demo-reset
   docker compose -f /opt/vakt/docker-compose.yml down -v
   docker compose -f /opt/vakt/docker-compose.yml up -d
   ```
3. **Kein SMTP-Versand** — Demo-Instanz auf `VAKT_SMTP_HOST=mailpit` lassen (intern), damit Benachrichtigungs-Mails nicht versehentlich an reale Adressen rausgehen.
4. **Pro-Features deaktivieren** — `VAKT_LICENSE_KEY=` leer lassen, damit Demo-User Pro-Features nicht ausprobieren und sich wundern, dass sie sie selbst hosten nicht haben.

### Sandbox-Hinweis

Setze `VAKT_DEMO_BANNER_TEXT` in der `.env`:

```env
VAKT_DEMO=true
VAKT_DEMO_BANNER_TEXT=Demo-Modus — Daten werden täglich zurückgesetzt
```

Der Text wird oben in jeder Seite als Banner angezeigt.

---

## Pro Visitor — Ephemere Demo (Default-Verhalten)

Im Demo-Modus (`VAKT_DEMO=true`) wird **bei jedem Aufruf der Login-Seite automatisch eine eigene Demo-Organisation** für den Besucher erzeugt. Mehrere Personen können parallel testen, ohne sich gegenseitig zu sehen.

**Flow:**
1. Frontend macht `POST /api/v1/demo/start` beim Mount der Login-Page.
2. Backend legt eine Org mit Random-Slug (`demo-a3f2b1c9`) an, mit:
   - Admin-User: `admin@demo-a3f2b1c9.demo`, **Random 16-hex-char Passwort**
   - Analyst-User: `analyst@demo-a3f2b1c9.demo`, **Random 16-hex-char Passwort**
3. Response: `{admin_email, admin_password, analyst_email, analyst_password, expires_in: 14400}`. Klartext-Passwörter kommen genau einmal über die Leitung — in der DB existieren nur Bcrypt-Hashes (Cost 12).
4. Frontend befüllt die Login-Form damit, Visitor klickt sich rein.
5. Das Aufräumen löscht die Org **nach 4 Stunden** (`internal/shared/demo/cleanup.go`) — samt Benutzerkonten und hochgeladenen Dateien.

**Was Demo-Credentials NICHT sind:** irgendein fester, im Code oder in der Doku stehender Login.
Ältere Releases legten zusätzlich eine geteilte Org `demo` mit festem Login an. Das passiert seit
2026-12 nicht mehr; ist sie aus einer alten Datenbank noch da, sperrt der Start im Demo-Modus
ihren Login. Alle Konten dieser Org verlieren das bekannte Passwort (zufälliger Hash, pw_version erhöht, Refresh-Sitzungen gelöscht); Konten ohne weitere Mitgliedschaft werden zusätzlich deaktiviert. Erkannt wird die Org an Slug `demo` UND dem Namen aus dem alten Seed; danach wird sie umbenannt, damit das nur einmal passiert.

Die Credentials erscheinen **immer dynamisch** in der UI / im API-Response von `/demo/start`. Wer in Doku oder Tutorials feste Demo-Credentials nennt, dokumentiert einen Bug. Hintergrund + Design-Entscheidung: ADR-0015 (Entwicklungs-Repo).

**Schutzmechanismen:**
- `POST /api/v1/demo/start` ist rate-limited auf 10 Requests pro 5-Minuten-Fenster pro IP (Fixed-Window), um DB-Flooding zu verhindern.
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

Im Demo-Modus werden zusätzliche Warn-Logs ausgegeben („**Demo mode is enabled** — do not use this instance with real data"), die in Production stören würden.

---

## Daten-Reset manuell

```bash
# Komplette DB löschen und Demo-Daten neu seeden
docker compose down -v
docker compose up -d
```

Achtung: `-v` löscht auch das `redis_data`-Volume — alle Sessions sind danach ungültig, alle aktiven Logins müssen neu erfolgen.

---

## API

```bash
# Eine eigene ephemere Demo-Org starten:
curl -X POST https://demo.deine-firma.de/api/v1/demo/start

# Antwort:
{
  "admin_email":      "admin@demo-a3f2b1c9.demo",
  "admin_password":   "<16 hex chars, einmalig>",
  "analyst_email":    "analyst@demo-a3f2b1c9.demo",
  "analyst_password": "<16 hex chars, einmalig>",
  "expires_in":       14400
}
```

Anschließend `POST /api/v1/auth/login` mit den zurückgegebenen Credentials.
