# `vakt-admin` — Operator-CLI

> **Hinweis (2026-12-20): Das Werkzeug wird nicht ausgeliefert.** Das Docker-Image enthält nur
> `api`, `worker`, `migrate` und `healthcheck` (siehe `backend/Dockerfile`), und der Quellcode
> von `cmd/admin` ist nicht im öffentlichen Repository enthalten. In einer Self-Hosted-Installation
> gibt es `vakt-admin` also nicht. Was Sie stattdessen tun, steht im nächsten Abschnitt.

## Was Sie stattdessen tun

| Aufgabe | Weg in einer Self-Hosted-Installation |
|---|---|
| Benutzer anlegen, Rolle ändern, entfernen | Web-Oberfläche **Einstellungen → Team** (`/settings/team`), Admin-Rolle |
| Passwort vergessen | Link „Passwort vergessen“ auf der Login-Seite. Braucht eine funktionierende SMTP-Konfiguration, weil der Link per Mail kommt |
| Passwort-Reset für ein Teammitglied auslösen | API `POST /api/v1/admin/users/{email}/password-reset-token` (Admin). Der Link geht per Mail an das Mitglied; ohne SMTP antwortet die API mit `"sent": false, "reason": "smtp_not_configured"` und es passiert nichts |
| MFA eines Mitglieds zurücksetzen (Gerät verloren) | API `POST /api/v1/admin/users/{id}/reset-mfa` (Admin), siehe [`operations.md`](../operations.md). Eine Schaltfläche dafür gibt es noch nicht |
| Gesperrte Anmeldung nach zu vielen Fehlversuchen | 15 Minuten warten oder den Zähler in Redis löschen, siehe [Troubleshooting](troubleshooting.md#ip-lockout-anmeldung-für-alle-gesperrt) |
| Datenbank erreichbar? | `curl -skL http://localhost/health \| jq .components` |

> **Lücke:** Hat sich der **einzige** Admin ausgesperrt und ist kein SMTP konfiguriert, gibt es
> heute keinen ausgelieferten Weg, das Passwort zurückzusetzen. Richten Sie deshalb SMTP ein und
> legen Sie mindestens zwei Admin-Konten an.

## Das interne Werkzeug (zur Einordnung)

Für Entwickler im Quellcode-Repository: `vakt-admin` liest `VAKT_DB_URL` und arbeitet direkt
auf der Datenbank. Befehle laut `backend/cmd/admin/main.go`:

- `health-check` — prüft die Datenbankverbindung.
- `list-orgs` — listet Organisationen (ID, Name, Slug, Anlagedatum).
- `list-users [org-slug]` — listet Benutzer, optional für eine Organisation.
- `reset-password <email> <neues-passwort>` — setzt das Passwort (bcrypt, cost 12). Das Passwort
  muss die normale Passwortregel erfüllen (mindestens 10 Zeichen, ein Großbuchstabe, eine Ziffer,
  ein Sonderzeichen). Es steht danach in der Shell-History.
- `license-issue` — signiert einen Pro-Lizenzschlüssel; nur für den Hersteller.

Das Werkzeug schreibt **keinen** Eintrag ins Audit-Log und kennt kein `--db-url`-Flag.

## Referenzen

- `docs/operations.md` — Betrieb (Backup, Restore, Monitoring, Schlüssel-Rotation)
- `docs/concepts/rbac-model.md` — wer darf was über das Web-UI
