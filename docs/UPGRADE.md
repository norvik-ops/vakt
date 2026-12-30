# Vakt — Upgrade-Anleitung

## Upgrade-Strategie

> **Diese Datei ist die kanonische Update-Anleitung** für Docker-Compose-Installationen.
> Alle anderen Stellen (Wiki, Setup, Betriebshandbuch) verweisen hierher.

Vakt verwendet semantische Versionierung (SemVer). Datenbankmigrationen laufen **nicht**
beim Start des API-Containers (`AUTO_MIGRATE=false` ist der Default), sondern im eigenen
`migrate`-Container. `update.sh` startet ihn in Schritt 4 ausdrücklich; ein
`docker compose up -d` startet ihn ebenfalls, bevor `api` und `worker` hochkommen.

## Vor dem Update: welche Version? (`VAKT_TAG`)

Die Images kommen in der Version, die `VAKT_TAG` nennt. Steht in deiner `.env` keine
`VAKT_TAG`-Zeile, ist das `latest`. Steht dort eine feste Version (ein „Pin“, z. B.
`VAKT_TAG=v0.45.1`), **bleibt jedes Update auf genau dieser Version** — auch
`docker compose pull` holt dann nichts Neues.

```bash
grep '^VAKT_TAG' .env        # keine Ausgabe = latest
```

* **Pin anheben:** in der `.env` `VAKT_TAG=<neue Version>` eintragen, dann
  `./scripts/update.sh`. Das Skript zieht genau diese Version und sagt das am Anfang an.
* **Pin entfernen:** die Zeile löschen — ab dann gilt `latest`.
* `./scripts/update.sh --tag <version>` geht nur, wenn die `.env` **genau diesen** Wert
  trägt (ohne Zeile: nur `--tag latest`). Sonst bricht das Skript vor jeder Änderung ab:
  jedes spätere `docker compose up -d` liest die `.env` und würde die alte Version wieder
  starten — gegen eine Datenbank, die schon auf die neue migriert ist. Der Weg zu einer
  bestimmten Version ist deshalb immer: Version in die `.env`, dann `./scripts/update.sh`.

## Standard-Upgrade (Docker Compose)

```bash
cd /opt/vakt          # das Verzeichnis, in dem docker-compose.yml liegt
./scripts/update.sh
```

Das Skript führt die sechs Schritte unten in dieser Reihenfolge aus und bricht
ab, sobald einer davon nicht durchgeht — es meldet nie einen Erfolg, den es
nicht hat. Wer die Schritte einzeln fahren will, findet sie hier:

1. **Backup erstellen** (zwingend vor jedem Upgrade, und zwingend als **erster**
   Schritt):
   ```bash
   ./scripts/backup.sh ./backups
   ```
   Das Archiv enthält den PostgreSQL-Dump, die Evidence-Dateien aus dem
   Uploads-Volume und den verschlüsselten `VAKT_SECRET_KEY`.
   `update.sh` prüft danach, dass das Archiv wirklich existiert, groß genug ist,
   den Dump enthält und signiert ist — ein Exit-Code allein nimmt kein Backup ab.
   > **Warum zuerst:** bis 2026-08-02 stand dieser Schritt an zweiter Stelle,
   > hinter der Umstellung der Auslieferungs-Dateien. Scheiterte das Backup —
   > Datenbank nicht erreichbar, Platte voll, `gpg` fehlt —, stand die
   > Installation danach gemischt da: neue `docker-compose.yml`, alte Container,
   > keine Sicherung. Ein halb umgestellter Stand, der sich für heil hält, ist
   > auf Backup-Terrain der teuerste Fehler. Deshalb wird jetzt zuerst gesichert
   > und erst danach umgestellt.

2. **Auslieferungs-Dateien aktualisieren.** `docker-compose.yml`, `Caddyfile`,
   `scripts/` und `Makefile` sind Teil der Installation, nicht der Images. Ein
   `docker compose pull` fasst sie nicht an.
   `update.sh` erledigt das über `./scripts/update-artifacts.sh`. Von Hand geht
   es genauso:
   ```bash
   git fetch --tags origin
   ZIEL=$(sed -n 's/^VAKT_TAG=//p' .env | tr -d "\"'")   # leer = latest
   case "$ZIEL" in ""|latest) ZIEL=origin/main ;; esac
   git merge --ff-only "$ZIEL"
   ```
   > **Nicht `git pull --ff-only`.** Wer eine feste Version installiert hat (Pin,
   > siehe „Vor dem Update“), steht auf einem Tag ohne Branch („detached HEAD“).
   > Dort schlägt `git pull` fehl, weil kein Branch einen Remote-Branch verfolgt.
   > `fetch` plus `merge --ff-only` auf das Ziel geht auf einem Tag-Checkout
   > genauso wie auf `main`: mit Pin auf genau diese Version, ohne Pin auf den
   > neuesten Stand von `main`.
   > **Warum das kein Nebenschritt ist:** zwischen zwei Versionen liegen in
   > diesen Dateien regelmäßig sicherheitsrelevante Änderungen — zwischen
   > v0.42.48 und v0.42.49 zum Beispiel 112 Zeilen in `docker-compose.yml`
   > (Umstellung auf Docker-Secrets, `cap_drop`, `no-new-privileges`) und 33 in
   > der `Caddyfile`. Wer nur neue Images zieht, betreibt neue Binaries in der
   > alten Umgebung: die Passwörter stehen dann weiter im Klartext in
   > `docker inspect`, und der Frontdoor läuft ohne abgelegte Capabilities.
   > Deine `.env` wird dabei **nie** verändert (sie steht in der mitgelieferten
   > `.gitignore`, ebenso `backups/` und `docker-compose.override.yml`) — neue
   > Pflichtvariablen aus `.env.example` meldet `update.sh` namentlich.
   > Bricht das Upgrade nach diesem Schritt ab, sagt `update.sh` ausdrücklich,
   > dass der Stand jetzt gemischt ist, und nennt den Rückweg.

3. **Neue Images ziehen:**
   ```bash
   docker compose pull api worker frontend
   ```
   > **Bricht `docker compose pull` ab** (Netz, Registry, unbekannter Tag): **nicht**
   > `docker compose up -d` ausführen, sondern den Pull wiederholen. `up -d` startet
   > sonst die alten lokalen Images mit der neuen Compose-Datei; der `migrate`-Container
   > scheitert dann an der unbekannten Datenbank-Version („no migration found for
   > version …“), und die API startet nicht. `update.sh` bricht an dieser Stelle selbst
   > ab und hat dann weder migriert noch etwas neu gestartet.

4. **Migrationen ausführen:**
   ```bash
   docker compose run --rm migrate
   ```

5. **Dienste neu starten:**
   ```bash
   docker compose up -d
   ```
   **Nicht** mit `--remove-orphans`: Läuft der Backup-Dienst über
   `-f docker-compose.backup.yml` im selben Projekt, hält Compose ihn sonst für
   verwaist und löscht ihn. Einen entfallenen Dienst entfernst du gezielt (siehe
   `vakt-scanners` unten).
   Ohne Dienstliste und ohne `--no-deps`: Compose erzeugt genau die Container
   neu, deren Konfiguration sich geändert hat. Eine Beschränkung auf
   `api worker frontend` würde die Änderungen an `caddy`, `postgres`, `redis`
   und `pgbouncer` genau dort liegen lassen, wo die Härtung steht.

6. **Prüfen, dass die neue Version wirklich läuft:**
   ```bash
   docker compose ps
   curl -skL http://localhost/health | jq -r .version    # muss die Zielversion sein
   ```
   Steht dort noch die alte Version, ist fast immer ein Pin in der `.env` der Grund
   (siehe „Vor dem Update“ oben).

### Installation ohne git-Checkout

`update.sh` holt die Auslieferungs-Dateien per `git merge --ff-only` aus dem
Repository — das setzt voraus, dass das Installationsverzeichnis ein
`git clone` ist (so beschreibt es der Schnellstart in `docs/setup.md`). Ist es
kopiert oder entpackt worden, bricht der Schritt ab und verändert nichts. Dann
gibt es zwei Wege:

* **Empfohlen — einmalig zu einem Checkout machen:** das Verzeichnis sichern,
  daneben `git clone https://github.com/norvik-ops/vakt` auf die installierte
  Version auschecken, `.env` und eigene Anpassungen übernehmen, dann weiter wie
  oben. Ab da trägt jedes Update die Dateien selbst mit.
* **Übergehen:** `./scripts/update.sh --skip-artifacts` zieht nur Images. Die
  Compose-/Caddy-/Skript-Dateien bleiben dann auf dem alten Stand, und das
  Skript sagt das am Ende ausdrücklich. Sicherheitsänderungen in diesen Dateien
  greifen so **nicht**.

Dasselbe gilt, wenn du mitgelieferte Dateien lokal geändert hast: `update.sh`
listet sie auf und bricht ab, statt sie zu überschreiben. Übernimm sie mit
`git commit -am '…'` (dann spult der Merge darüber) oder verwirf sie gezielt.

### Einmalige Nachholung für bestehende Installationen

Ob deine Installation den Schritt schon kennt, sagt dir:

```bash
grep -c update-artifacts scripts/update.sh    # 0 = kennt ihn noch nicht
```

Ist die Antwort `0`, bringt das nächste Update die neuen Auslieferungs-Dateien
noch nicht mit — dieses eine Mal von Hand:

```bash
cd /opt/vakt
git status                # lokale Änderungen? -> erst committen oder sichern
git fetch --tags origin
ZIEL=$(sed -n 's/^VAKT_TAG=//p' .env | tr -d "\"'")   # leer = latest
case "$ZIEL" in ""|latest) ZIEL=origin/main ;; esac
git merge --ff-only "$ZIEL"
./scripts/update.sh       # ab hier trägt das Skript den Schritt selbst
```

Das ist derselbe Handweg wie in Schritt 2 oben. `git pull --ff-only` schlägt auf
einer Installation mit Versions-Pin (Tag-Checkout) fehl.

## Wichtige Verhaltensänderungen

### Zusatzmodule archiviert (nächstes Release nach v0.44)

Vakt liefert nur noch das ISMS aus (Vakt Comply mit Asset-Inventar). Scan, Vault, Aware, Privacy und HR
sind archiviert (siehe [Archivierte Module](wiki/configuration.md#archivierte-module)).

> Hinweis (2026-10-18): Das ist ein bewusster Bruch der Regel unten („Breaking-Changes werden in
> Major-Versionen angekündigt“) und der früheren Zusage, ein Update verändere keine Installation mit
> eingeschalteten Modulen. Entschieden, weil es keine Kunden mit diesen Modulen gibt; auf der eigenen
> ISMS-Instanz enthielten ihre Tabellen keine personenbezogenen Daten.

Was beim Update passiert:
- Seiten, API und Hintergrund-Jobs der fünf Module sind weg. `VAKT_MODULES_ENABLED` mit einem dieser
  Namen löst beim Start eine Warnung aus, sonst nichts.
- Die Tabellen bleiben unverändert in der Datenbank, keine Migration löscht Daten.
- Liegengebliebene Aufgaben dieser Module in Redis verwirft der Worker.
- Das Asset-Inventar liegt unter `/vaktcomply/assets`; `/vaktscan/assets` funktioniert als Alias weiter.

Der Code der Module ist nicht Teil des öffentlichen Repositorys. Wer eines davon braucht, meldet
sich über die GitHub-Issues.

### Dienst `vakt-scanners` entfällt (ab v0.46.20)

Der Dienst `vakt-scanners` hat die Scanner-Programme (Trivy, Nuclei, Syft) für das archivierte Vakt Scan
in ein Volume kopiert. Kein Teil von Vakt nutzt sie noch. Mit diesem Release fehlen in
`docker-compose.yml` der Dienst, das Volume `scanner_bins` und die Wartebedingung von API und Worker.
Beim Start wird damit ein Image weniger geladen.

Was du tun musst:
- Mit `./scripts/update.sh`: nichts weiter. Das Skript entfernt den alten, beendeten Container
  `vakt-scanners` gezielt (über die Compose-Labels für Projekt und Dienst) und lässt alle anderen stehen.
  Kommst du von v0.46.19 oder älter, kann der **erste** Lauf in Schritt 3 mit
  „No such service: vakt-scanners“ abbrechen. Das alte Skript läuft dann noch gegen die schon
  aktualisierte Compose-Datei. Es wurde dabei nichts migriert und nichts neu gestartet.
  Starte `./scripts/update.sh` einfach erneut, der zweite Lauf geht durch.
- Von Hand: `docker compose pull api worker frontend`, dann `docker compose up -d`. Den alten
  Container entfernst du gezielt; `<projekt>` ist der Compose-Projektname (meist der Ordnername):
  ```bash
  docker ps -aq --filter label=com.docker.compose.project=<projekt> \
    --filter label=com.docker.compose.service=vakt-scanners | xargs -r docker rm -f
  ```
  Nicht `docker compose up -d --remove-orphans` verwenden: Das löscht auch einen Backup-Dienst aus
  `docker-compose.backup.yml`, wenn diese Datei beim Aufruf nicht mit angegeben ist.
- Optional das nicht mehr genutzte Volume löschen. Es enthält nur Programmdateien, keine Daten:
  ```bash
  docker volume ls | grep scanner_bins      # Name lautet <projekt>_scanner_bins
  docker volume rm <projekt>_scanner_bins
  ```

### `VAKT_DEMO` wirkt auch aus der Shell (ab v0.46.21)

`docker-compose.yml` reicht `VAKT_DEMO` jetzt an `api` und `worker` durch (`${VAKT_DEMO:-false}`).
Bisher wirkte nur ein Eintrag in der `.env`, eine Shell-Variable kam im Container nie an.

Was du tun musst: nichts, solange du den Demo-Modus nicht nutzt. Prüfe auf einer Instanz mit echten
Daten nur, dass weder die `.env` noch die Shell, aus der du `docker compose` oder `./scripts/update.sh`
startest, `VAKT_DEMO=true` setzt (`env | grep VAKT_DEMO`). Ohne die Variable bleibt der Demo-Modus aus.

### Framework-Kataloge und Vorlagenbibliothek (ab v0.46.22)

Zwei Migrationen laufen beim Update automatisch im `migrate`-Container (bei Helm im Migrations-Job):

- **Migration 278** löscht tote Framework-Querverweise (BSI-Verweise auf ganze Bausteine statt auf
  Anforderungen, zwei nicht existierende ISO-IDs) und benennt den Framework-Namen `AIACT` in `EUAIACT`
  um. Sie betrifft nur globale Referenzdaten, keine Daten deiner Organisationen.
- **Migration 279** hebt bereits aktivierte C5- und KRITIS-Frameworks von Version „1.0“ auf „2026“ und
  führt sie als eingebaut. Status, Verantwortliche und Nachweise bleiben.

Beide Rückwege (`down`) sind dokumentierte No-ops.

Beim ersten Start danach schreibt die API die Framework-Querverweise vollständig (fehlende Paare
werden ergänzt, unabhängig davon, welche Frameworks aktiv sind) und gleicht die Kontrolltexte von C5
und KRITIS mit dem eingebauten Katalog ab. Eigene Angaben an den Kontrollen bleiben unberührt.

Was du tun musst:
- In der Oberfläche: nichts.
- **Nur wenn du externe Skripte gegen die API betreibst:** Die IDs aus
  `GET /api/v1/vaktcomply/templates` (Vorlagenbibliothek) ändern sich mit diesem Update **einmal**.
  Hat ein Skript eine Vorlagen-ID gespeichert, wähle die Vorlage neu aus. Danach sind die IDs auf jeder
  Instanz und in jedem Release gleich (ADR-0102).
- Richtlinien, die du früher aus einer Vorlage übernommen hast, sind Kopien und ändern sich nicht. Die
  aktualisierten Vorlagen (z. B. Passwort-Richtlinie) übernimmst du bei der nächsten Überprüfung selbst.

### Rechte für Export und Audit-Log, CSV-Formelschutz (ab v0.46.23)

Keine Migration. Das Update ändert, wer zwei Funktionen nutzen darf:

- **Gesamt-Export** (`GET /api/v1/export` und `/export/full`, Karte „Daten exportieren“ in den
  Einstellungen): nur noch Admins. Alle anderen Rollen bekommen `403` (`AUTH_INSUFFICIENT_ROLE`), die
  Karte erscheint für sie nicht mehr.
- **Audit-Log** (`GET /api/v1/audit-log`): nur noch Admin, AuditorReadOnly und InternalAuditor. Viewer
  und SecurityAnalyst bekommen `403`. Die beiden Auditor-Rollen finden das Audit-Log jetzt als eigenen
  Eintrag in der Seitenleiste. Neu ist eine Obergrenze beim Blättern: `offset` über 50 000 wird mit
  `400` (`AUDIT_LOG_OFFSET_TOO_LARGE`) abgelehnt, `limit` bleibt bei höchstens 500.

Neu in allen CSV-Exporten: Eine Zelle, die mit `=`, `+`, `-` oder `@` beginnt (auch nach Leerzeichen
oder nach einem eingebetteten Komma, Semikolon, Tab oder Zeilenumbruch), bekommt einen
vorangestellten Apostroph `'`. So führt eine Tabellenkalkulation den Inhalt nicht als Formel aus.
Werte, die nur aus einer Zahl bestehen (`-5`), bleiben unverändert. Werte mit Semikolon werden jetzt
in Anführungszeichen gesetzt.

Was du tun musst:
- In der Oberfläche: nichts. Wer bisher ohne Admin-Rolle exportiert oder das Audit-Log gelesen hat,
  braucht künftig die passende Rolle.
- **Nur wenn du externe Skripte gegen die API betreibst:** Ein Skript, das `/export` oder `/audit-log`
  mit dem Token eines Kontos ohne diese Rolle abruft, bekommt jetzt `403`. Gib dem Konto die Rolle
  oder nutze ein anderes Konto. Ein Skript, das CSV-Exporte weiterverarbeitet, muss den
  vorangestellten Apostroph bei solchen Zellen entfernen, wenn es den Originalwert braucht.

### SSO: OIDC als Browserweg, SAML-Schlüssel verschlüsselt (ab v0.46.24)

Keine Migration. Betrifft nur Instanzen mit SSO: OIDC über Casdoor (`CASDOOR_*`) oder SAML, das über
die Oberfläche eingerichtet wurde. Wer kein SSO nutzt, muss nichts tun.

Noch nicht enthalten: SSO-Login per SAML im Browser, Einladung per SSO und eine OIDC-Konfiguration
über die Oberfläche. OIDC wird weiter über die Umgebungsvariablen eingerichtet; die
OIDC-Einstellungen in der Oberfläche weisen darauf hin.

> Hinweis (2026-12-23): Alle drei kommen mit v0.46.25, Abschnitt „Von v0.46.24 auf v0.46.25: SSO
> und MFA“ unten. Ab dann wirkt eine in der Oberfläche aktivierte OIDC-Konfiguration auch beim
> Login.

**Was sich ändert.** Der OIDC-Login läuft jetzt ganz über den Server: Casdoor schickt den Browser an
das Backend zurück, das die Sitzung setzt und auf `/auth/sso-complete` weiterleitet. Der State ist an
den Browser gebunden (Cookie `oidc_state`). Das schließt einen Login-CSRF, bei dem ein fremder Link
das Opfer in das Konto des Angreifers einloggen konnte. Der private Schlüssel des SAML-SP-Zertifikats
wird mit `VAKT_SECRET_KEY` verschlüsselt gespeichert; bisher lag er bei über die Oberfläche
eingerichtetem SAML im Klartext in der Datenbank und damit in jedem Backup aus dieser Zeit.

Was du tun musst:
1. **OIDC: Redirect-URI in Casdoor umstellen.** Alt: `<VAKT_FRONTEND_URL>/auth/callback`. Neu:
   `<VAKT_FRONTEND_URL>/api/v1/auth/oidc/callback`. Ohne diese Änderung lehnt Casdoor den
   Rücksprung ab oder er endet auf einer Seite, die es nicht gibt.
2. **OIDC: Alle drei Variablen setzen.** `CASDOOR_URL`, `CASDOOR_CLIENT_ID` und
   `CASDOOR_CLIENT_SECRET` gelten nur zusammen. Fehlt eine, ist der SSO-Knopf aus und das Log nennt
   beim Start die fehlende Variable.
3. **OIDC: JIT bewusst einschalten, falls gewünscht.** Bisher legte jeder SSO-Login ein unbekanntes
   Konto an. Jetzt ist das aus (`CASDOOR_JIT_PROVISIONING`, Standard `false`): Unbekannte Nutzer
   landen auf `/login?error=sso_user_not_provisioned`. Wer das alte Verhalten will, setzt
   `CASDOOR_JIT_PROVISIONING=true`; neue Konten werden Viewer der Organisation dieser Instanz.
4. **SAML, nur wenn über die Oberfläche eingerichtet:** In den SAML-Einstellungen das
   SP-Zertifikat neu erzeugen und das neue Zertifikat bzw. die neuen SP-Metadaten beim IdP
   hinterlegen. Der alte Schlüssel gilt als offengelegt, weil er in DB-Dumps und Backups lesbar
   ist. Ein vorhandener Klartext-Schlüssel wird beim nächsten SAML-Aufruf oder beim nächsten
   Speichern der SAML-Einstellungen verschlüsselt; ältere Backups ändert das nicht.
5. **Eigene Skripte gegen die API prüfen.** `POST /api/v1/auth/oidc/callback` gibt es nicht mehr
   (Antwort `405`). `GET /api/v1/auth/oidc/initiate` antwortet mit `302` statt mit JSON
   `{state, redirect_url}`. Ohne Lizenz antworten `oidc/initiate`, `oidc/callback`,
   `saml/initiate` und `saml/acs` mit `302` auf `/login?error=sso_unavailable` statt mit `402`.

Was sich sonst ändert:
- Der SSO-Knopf erscheint nur noch, wenn `GET /api/v1/auth/sso/methods` `oidc: true` meldet,
  also mit gültiger Pro-Lizenz und ohne Demo-Modus. `/health` meldet `sso_enabled` nach
  derselben Regel. Eine in der Oberfläche gespeicherte OIDC-Konfiguration blendet den Knopf
  nicht mehr ein, weil der Login sie nicht liest.
- SSO-Identitäten sind an den IdP gebunden (`casdoor:<CASDOOR_URL>`). Bestehende Konten mit
  älteren Werten (etwa `google`) werden beim nächsten Login über eine vom IdP bestätigte E-Mail
  neu verknüpft; das steht als `sso_identity_relinked` im Audit-Log. Ist die E-Mail beim IdP
  nicht bestätigt, schlägt der Login mit `sso_email_not_verified` fehl.
- Deaktivierte Konten (`is_active = FALSE`, etwa per SCIM) und Konten ohne Mitgliedschaft in der
  Organisation bekommen per SSO keine Sitzung mehr (`sso_account_inactive`).
- Die 2FA-Pflicht gilt unverändert auch für SSO-Nutzer: Verlangt die Organisation TOTP, müssen sie
  TOTP in Vakt einrichten, sonst bekommen sie `MFA_REQUIRED`. Mit eingerichtetem TOTP gilt der
  SSO-Login als zweiter Faktor, Vakt fragt kein TOTP zusätzlich ab.

### Von v0.46.24 auf v0.46.25: SSO und MFA

Eine Migration: **280** (läuft beim Update mit, `./scripts/update.sh` wie immer). Sie legt zwei
Spalten in `org_oidc_configs` an (`jit_provisioning`, `config_version`), eine in `totp_secrets`
(`enrolled_at`), und **schaltet jede schon in der Oberfläche gespeicherte OIDC-Konfiguration aus**.
Ein Rückweg (`migrate down`) schaltet diese Zeilen nicht wieder ein.

Wen was betrifft:

| Wer | Was zu tun ist | Abschnitt |
|---|---|---|
| alle | nach dem Update einmal ab- und wieder anmelden | Schritte 1–2 unten |
| „MFA für sensible Aktionen“ an, mit API-Schlüsseln | ältere Schlüssel prüfen, ggf. neu anlegen | Schritt 3 unten |
| eigene Skripte gegen die API | entfallene und geänderte Endpunkte prüfen | Schritt 4 unten |
| OIDC in der Oberfläche gespeichert | bewusst wieder einschalten | „OIDC per Oberfläche“ |
| Direkt-SAML | HTTPS, stabile NameID, eine Audience | „SAML als Browserweg“ |
| Konten aus dem Casdoor-SAML-Proxy oder aus `POST /admin/users/invite` | Altkonten prüfen | „Casdoor-SAML-Proxy entfernt“, „Einladung per SSO“ |

Wer weder SSO noch „MFA für sensible Aktionen“ noch eigene Skripte nutzt, muss nach Schritt 2
nichts weiter tun.

Was du tun musst:
1. **Update einspielen.** `./scripts/update.sh`; Migration 280 läuft im `migrate`-Container mit.
2. **Einmal ab- und wieder anmelden.** Sitzungen von vor dem Update kennen ihren
   Anmeldezeitpunkt nicht (`auth_time_ms`). Für sie zählt kein TOTP: Ändern der
   OIDC-Konfiguration ohne Passwort und Aktionen hinter „MFA für sensible Aktionen“ enden mit
   `403 reauth_relogin_required` bzw. `403 MFA_RELOGIN_REQUIRED`, bis sich die Person neu
   angemeldet hat. Ein TOTP, das in der laufenden Sitzung eingerichtet wurde, zählt ebenfalls
   nicht; der Tausch eines Wiederherstellungscodes setzt den Anmeldezeitpunkt nicht neu.
3. **API-Schlüssel für sensible Aktionen prüfen.** Ist „MFA für sensible Aktionen“ an, gilt ein
   API-Schlüssel dort nur, wenn das TOTP seines Erstellers vor dem Schlüssel (bzw. seiner letzten
   Rotation) eingerichtet wurde, sonst `403 MFA_TOTP_NEWER_THAN_KEY`. Migration 280 übernimmt als
   Einrichtungszeitpunkt bestehender TOTPs deren letzte Änderung (`updated_at`); wurde danach ein
   Backup-Code verbraucht oder `rotate-key` ausgeführt, liegt er später als die echte Einrichtung.
   Betroffene Schlüssel unter *Einstellungen → API-Schlüssel* neu anlegen. Das alte Secret eines
   rotierten Schlüssels zählt in der Gnadenfrist nicht (`403 MFA_ROTATED_KEY_NOT_ACCEPTED`).
   Prüfen, welche Schlüssel betroffen sind:
   ```sql
   SELECT k.name, k.created_at, t.enrolled_at FROM api_keys k
   JOIN totp_secrets t ON t.user_id = k.created_by
   WHERE k.revoked_at IS NULL AND COALESCE(k.rotated_at, k.created_at) <= t.enrolled_at;
   ```
4. **Eigene Skripte gegen die API prüfen.**
   - `DELETE /api/v1/admin/org/oidc-config` gibt es nicht mehr (`404`/`405`); Deaktivieren ist
     `PUT` mit `enabled: false`. `PUT` verlangt `current_password` oder `totp_code` (sonst
     `403 reauth_required`), `client_secret` ist beim Ändern optional (Pflicht, sobald sich
     `provider_url` ändert: sonst `422 oidc_secret_required`), und die Antwort ist die neue
     Ansicht (`OrgOIDCConfig`) statt einer leeren `200`.
   - `POST /api/v1/auth/saml/callback` gibt es nicht mehr (`404`/`405`).
   - `POST /api/v1/admin/users/invite` gibt es nicht mehr. Stattdessen
     `POST /api/v1/admin/invitations` mit `email` und `role`.
   - `GET /api/v1/auth/saml/initiate` antwortet mit `302` zum IdP statt mit JSON
     `{redirect_url}`. `POST /api/v1/auth/saml/acs` gibt keine Tokens mehr als JSON zurück,
     sondern setzt Cookies und leitet weiter; sie nimmt nur das Formular des IdP (`SAMLResponse`)
     an, keinen JSON-Body. Jeder Fehler ist eine Weiterleitung auf `/login?error=<code>`.
   - `GET /api/v1/auth/saml/metadata` antwortet ohne aktive Direkt-SAML-Konfiguration mit 404
     `AUTH_SAML_NOT_CONFIGURED` statt mit den Metadaten von Casdoor; ist die Konfiguration gerade
     nicht lesbar, 503 `AUTH_SAML_UNAVAILABLE`.
   - API-Schlüssel verwalten keine Faktoren mehr: `/auth/2fa/setup`, `/confirm`, `/disable`,
     `/recovery`, `/recovery-codes/regenerate` und `PUT /admin/org/oidc-config` lehnen sie ab
     (`403 AUTH_SESSION_REQUIRED`).
   - Der alte `POST /api/v1/auth/oidc/callback` entfiel schon mit v0.46.24 (Abschnitt oben).

#### OIDC per Oberfläche

**Was sich ändert.** Die OIDC-Einstellungen unter *Einstellungen → Zugriff & SSO* wirken jetzt
beim Login. Ist dort eine Konfiguration **aktiv**, hat sie Vorrang vor `CASDOOR_*`, samt eigenem
JIT-Schalter (Standard aus). Jede Änderung verlangt das Passwort (Konten ohne Passwort: TOTP-Code),
steht im Audit-Log (`oidc_config_updated`) und geht per Mail an alle Admins. Wer OIDC nur über
`CASDOOR_*` betreibt und in der Oberfläche nichts gespeichert hat, muss nichts tun.

Was du tun musst:
1. **Alte Oberflächen-Konfiguration bewusst wieder einschalten, falls gewollt.** Migration 280 hat
   sie ausgeschaltet, weil sie ohne Re-Authentifizierung, Audit und Mail entstand. URL, Client-ID
   und Secret bleiben erhalten. Nach dem Update gilt `CASDOOR_*` (oder kein OIDC). Soll die
   Oberflächen-Konfiguration gelten: unter *Einstellungen → Zugriff & SSO* URL und Client-ID
   prüfen, „Aktiviert“ setzen und mit Passwort bestätigen. Ab dann hat sie Vorrang vor `CASDOOR_*`.
2. **JIT:** Eine übernommene Oberflächen-Konfiguration hat JIT aus, auch wenn
   `CASDOOR_JIT_PROVISIONING=true` gesetzt ist. Bei Bedarf in der Oberfläche einschalten.
3. **Admin ohne Passwort (nur SSO):** Zum Ändern der OIDC-Einstellungen zuerst TOTP einrichten,
   dann **ab- und wieder anmelden** (Schritt 2 oben). Konten mit Passwort bestätigen immer mit dem
   Passwort.

**Unlesbares Secret.** Lässt sich das gespeicherte Client-Secret nicht entschlüsseln (etwa nach
einem Wechsel von `VAKT_SECRET_KEY` ohne `rotate-key`), ist OIDC aus und das Log nennt die
Organisation. Vakt fällt dann absichtlich nicht auf `CASDOOR_*` zurück. Secret neu eintragen oder
die Konfiguration deaktivieren.

#### SAML als Browserweg

Betrifft nur Instanzen mit Direkt-SAML (in der Oberfläche eingerichtet). Wer kein SAML nutzt, muss
nichts tun.

**Was sich ändert.** Die Anmeldeseite zeigt „Mit SAML anmelden“, sobald Direkt-SAML aktiv ist und
die Lizenz SAML enthält. Der Knopf leitet zum IdP, der IdP schickt den Browser an die ACS zurück,
und Vakt setzt die Sitzung wie beim Passwort-Login.

Was du tun musst:
1. **HTTPS für SAML.** Das Cookie `saml_req_id` trägt immer `Secure`. Über reines HTTP (außer
   `localhost`) verwirft der Browser es, und jeder SAML-Login endet mit `saml_assertion_invalid`.
2. **Persistente NameID beim IdP.** Vakt bindet ein Konto an die NameID. Ändert sie sich bei jedem
   Login (Format `transient`), lehnt Vakt ab dem zweiten Login ab (`saml_provision_failed`). Vakt
   fragt jetzt das Format `unspecified` an statt bisher `transient`; der IdP muss dafür eine
   stabile Kennung senden. **Empfohlen ist `persistent`.** E-Mail oder Benutzername als NameID nur,
   wenn Nutzer dieses Feld im IdP nicht selbst ändern können. Entra ID, Okta, Keycloak und Casdoor
   senden in der Standardeinstellung eine stabile Kennung; bei AD FS die Claim-Regel prüfen.
3. **Genau eine Audience.** Der IdP darf nur die SP Entity ID als Audience senden. In Casdoor
   heißt das: genau eine Redirect-URL in der SAML-Anwendung, die SP Entity ID.

Was sich sonst ändert:
- Ohne aktive Direkt-SAML-Konfiguration antwortet die ACS mit `sso_unavailable`, statt die Antwort
  an Casdoor weiterzureichen.
- Eine Antwort des IdP meldet genau einmal an; eine Wiederholung lehnt Vakt ab. Die ACS braucht
  dafür Redis — ist Redis weg, lehnt sie ab (`sso_unavailable`).
- Ein Konto, das an Direkt-SAML gebunden ist, übernimmt kein OIDC-Login per E-Mail. Ein Werkzeug,
  das diese Bindung löst, gibt es noch nicht.
- SAML-Altkonten (vor 2026-11-09 angelegt, Provider `saml` mit roher NameID) werden nur dann auf
  Direkt-SAML übernommen, wenn ihre E-Mail mit der E-Mail aus der Assertion übereinstimmt.

#### Casdoor-SAML-Proxy entfernt

Betrifft nur, wer eigene Skripte gegen `POST /api/v1/auth/saml/callback` gerichtet hat oder Konten
aus diesem Weg hat. Die Oberfläche hatte dafür keinen Knopf.

- **Was sich ändert:** Der Weg reichte die SAML-Antwort an Casdoor `POST /api/saml/login` weiter.
  Diesen Endpunkt hat Casdoor v4.38.0 nicht; der Proxy konnte damit nie anmelden. Ob ältere
  Casdoor-Versionen ihn hatten, ist nicht gemessen.
- **Was du tun musst:** SAML über Direkt-SAML einrichten (*Einstellungen → Zugriff & SSO →
  SAML*, `docs/wiki/enterprise-sso.md`). Casdoor kann dabei weiter der IdP sein (Abschnitt 1.5a
  dort).
- **Altkonten aus dem Proxy** tragen `oidc_provider = 'saml'`. Vakt ändert diese Zeilen beim
  Update nicht. Finden:
  `SELECT id, email, oidc_subject FROM users WHERE oidc_provider = 'saml';`
  Beim ersten Direkt-SAML-Login gilt:
  - Stimmen gespeichertes Subject und NameID des IdP **und** die E-Mail überein und ist das Konto
    Mitglied der Organisation, übernimmt Vakt das Konto für Direkt-SAML.
  - Weicht das Subject ab (etwa ein Casdoor-Subject oder die E-Mail als Subject), lehnt Vakt den
    Login ab (`saml_provision_failed`); kein Konto wird übernommen. Wer das Konto weiter nutzen
    will, löst die Bindung von Hand:
    `UPDATE users SET oidc_provider = NULL, oidc_subject = NULL WHERE id = '<id>';`
    Danach verknüpft der nächste Direkt-SAML-Login das Konto über die E-Mail der signierten
    Assertion.

#### Einladung per SSO, alter Einladungs-Endpunkt entfernt

Wer Nutzer über *Team → Einladen* einlädt, muss nichts tun.

**Was sich ändert.** Eine eingeladene Person ohne Konto kann sich direkt per SSO anmelden. Vakt
legt das Konto mit der Rolle aus der Einladung an, auch bei ausgeschalteter JIT-Anlage. Bei OIDC
muss der IdP die E-Mail als bestätigt melden.

**`POST /api/v1/admin/users/invite` gibt es nicht mehr.** Der Endpunkt legte ein Konto mit
`is_active = FALSE` an, ohne Mail und ohne Weg, es zu aktivieren. Die Oberfläche nutzte ihn nicht
mehr.

**Konten aus dem alten Endpunkt bleiben gesperrt.** Ein deaktiviertes Konto zählt nie als
Einladung, denn so sieht auch ein per SCIM deaktiviertes Konto aus. So findest du sie:

```sql
SELECT email, created_at FROM users
WHERE is_active = FALSE AND password_hash IS NULL AND oidc_subject IS NULL;
```

Prüfe jede Zeile: Ein Konto, das SCIM oder ein Admin bewusst deaktiviert hat, bleibt so. Für eine
Person, die nur eingeladen war:
1. Die Zeile in `users` löschen, etwa
   `DELETE FROM users WHERE email = '<E-Mail>' AND is_active = FALSE AND password_hash IS NULL;`.
   Das ist nötig, weil die E-Mail eindeutig ist und die neue Einladung sonst nicht greift.
   *Team → Entfernen* reicht nicht: Es nimmt nur die Mitgliedschaft weg, das Konto bleibt.
2. Unter *Team → Einladen* neu einladen und die Rolle wählen.
3. Die Person meldet sich per SSO an oder folgt dem Link aus der Einladungsmail.

#### Lizenzablauf ohne Neustart

Keine Handlung nötig. Eine abgelaufene Pro-Lizenz wirkt jetzt ab dem Ablaufzeitpunkt, nicht erst
nach dem nächsten Neustart: Pro-Daten bleiben lesbar, Schreiben antwortet `402`, SSO ist gesperrt.
Ein erneuerter Schlüssel hebt die Sperre auf.

### Von v0.46.25 auf v0.46.26

Keine Schritte nötig. Migration **281** läuft beim Update mit (`./scripts/update.sh` wie immer) und
legt nur die Tabelle `billing_mail_texts` für den Billing-Dienst von NorvikOps an; in einer
Vakt-Instanz bleibt sie leer. Alle Änderungen dieses Releases betreffen nur diesen Billing-Dienst.

### MFA wird zum echten zweiten Faktor (ab v0.42.35)

Bis v0.42.34 war MFA **enrollment-only**: ein korrektes Passwort stellte sofort
eine volle Session aus, und die Prüfung testete nur, *ob* TOTP eingerichtet ist —
nicht, ob die aktuelle Anmeldung den Code eingegeben hat.

Ab v0.42.35 gilt für Konten **mit** aktiviertem TOTP ein **zweistufiger Login**:

1. E-Mail + Passwort → die Antwort enthält **keine Session**, nur ein
   kurzlebiges `mfa_pending`-Token (5 Minuten).
2. Der Nutzer gibt den 6-stelligen Authenticator-Code (oder einen Backup-/
   Recovery-Code) ein → erst dann wird die echte Session ausgestellt.

**Für Operatoren:**
- Wer bereits TOTP eingerichtet hat, wird ab dem Upgrade nach dem Passwort nach
  dem Code gefragt. Das ist gewollt — kommuniziere es vor dem Upgrade, wenn in
  deiner Instanz TOTP-Nutzer existieren (`SELECT count(*) FROM totp_secrets
  WHERE enabled = true;`).
- Wer **kein** TOTP hat, merkt nichts: der Login bleibt einstufig, solange die
  Org nicht `require_mfa=true` erzwingt.
- **Recovery:** Verlorener Authenticator → der Backup-/Recovery-Code-Pfad
  (`/auth/2fa/login-verify` mit `backup_code`) stellt die Session aus. Recovery-
  Codes werden beim TOTP-Setup einmalig angezeigt — Nutzer müssen sie sichern.
- Bei `require_mfa=true` reicht Enrollment allein nicht mehr: die Session muss den
  Faktor bewiesen haben. Eine alte (Passwort-only-)Session wird auf geschützten
  Routen mit `MFA_REQUIRED` abgelehnt und muss sich neu anmelden.

## Kubernetes / Helm-Upgrade

Das Chart liegt im Repository unter `helm/vakt/`. Es gibt **kein veröffentlichtes
Chart-Repository** — `helm repo add`/`helm repo update` haben hier nichts zu holen.
Upgrade heißt deshalb: neuen Stand auschecken, dann aus dem Arbeitsverzeichnis
installieren.

```bash
git pull                              # neuen Chart-Stand holen
helm dependency update ./helm/vakt    # PostgreSQL/Redis-Subcharts auflösen
helm upgrade vakt ./helm/vakt --namespace vakt --values values.yaml
```

Helm führt den migrate-Job vor dem API-Rollout aus: `templates/migrate-job.yaml` ist ein `pre-install,pre-upgrade`-Hook.

## Migrationssicherheit

- Migrationen laufen nur vorwärts: Ein Update von v0.N auf v0.N+1 ist der getestete Weg.
- Zu jeder Migration gibt es eine `.down.sql`, und `docker compose run --rm migrate down N`
  existiert. Beides ist **kein** Rückweg für Produktion: Down-Migrationen über viele Versionen
  sind ungetestet und können Daten löschen. Der Rückweg ist das Backup von vor dem Update
  (`scripts/update.sh` legt es an, Restore siehe [backup-restore.md](backup-restore.md)).
- Vor v1.0 können auch Minor-Versionen Breaking Changes enthalten. Sie stehen im `CHANGELOG.md`
  als **Breaking:** und mit den nötigen Schritten in diesem Dokument.

## Versionsspezifische Hinweise

### v0.29.0 — HKDF-Schlüsseltrennung (Breaking: Sessions)

**Sessions werden invalidiert.** Der PASETO-Signing-Key wird jetzt via HKDF-SHA256 aus `VAKT_SECRET_KEY` abgeleitet statt den Raw-Key direkt zu verwenden. Alle aktiven Paseto-Tokens werden ungültig — Nutzer müssen sich nach dem Upgrade neu anmelden. Tokens sind stateless, kein Datenverlust.

**Re-encryption entfällt.** Vault-Secrets, TOTP-Secrets und Webhook-URLs werden ab v0.29.0 mit domain-separated Keys verschlüsselt. Wer eine Installation mit bestehendem Vault/TOTP-Bestand upgradet (vor v0.29.0 angelegt), müsste theoretisch re-encrypten. In der Praxis gibt es keine solche Installation — alle Instanzen sind entweder ephemer (Demo) oder werden neu aufgesetzt (Pentest). Frische Installs ab v0.29.0 schreiben alle Daten sofort mit den korrekten derived Keys.

- **Migration 147** (SCIM `expires_at`): automatisch, nullable Spalte — keine bestehenden Tokens betroffen.
- Kein Eingriff bei `VAKT_SECRET_KEY`: der Key bleibt unverändert, die Ableitung passiert im Code.
- SCIM-Token-Ablauf: `POST /api/v1/admin/scim/tokens` nimmt jetzt `expires_in_days` (0 = unbegrenzt). Bestehende Tokens ohne `expires_at` laufen weiterhin nie ab.

### v0.28.0 — Risk-Trend-Snapshots

- **Migration 145** (`idx_audit_log_org_time`): Non-concurrent Index-Erstellung, läuft in der Migrations-Transaktion. Bei sehr großen `audit_log`-Tabellen (> 5 Mio. Rows) kann die Migration etwas länger dauern — `ALTER TABLE LOCK` für die Laufzeit.
- **Migration 146** (`vb_risk_trend_snapshots`): neue Tabelle, kein Impact auf bestehende Daten. Dashboard zeigt beim ersten Tag nach dem Upgrade noch die Live-Berechnung; Snapshots füllen sich ab dem nächsten Cron-Lauf (02:30 UTC).
- Keine neuen Env-Vars.

### v0.27.0 — Command Palette

- Keine Migrations, keine Env-Vars.
- Die Command Palette (`Cmd+K`) setzt `cmdk`-Paket voraus — ist in der Frontend-Build automatisch dabei.

### v0.26.0 — Helm Migration-Job + Webhook-Verschlüsselung

**Webhook-Secrets:** neue Secrets werden ab v0.26.0 verschlüsselt gespeichert. Bestehende Plaintext-Secrets werden beim nächsten Lesen transparent entschlüsselt (lazy migration, kein aktiver Startup-Pass). Nach dem Upgrade sind Secrets nicht mehr in List/Get-Responses sichtbar. Applikationen, die das Secret via API ausgelesen haben, müssen die Credentials lokal speichern.

**Helm:** der neue `migrate-job.yaml`-Hook setzt `restartPolicy: OnFailure` und `backoffLimit: 3`. Bei Migration-Fehlern schlägt der Hook fehl und blockiert das Rollout — das ist gewollt, damit kein inkompatibles API-Image startet.

**Operator:** CRD-Group geändert von `secretops.sechealth.io` → `vakt.io/v1alpha1`. Bestehende Operator-CRD-Instanzen müssen neu erstellt werden (experimentelles Feature, kein Bestand erwartet).

**Neue Env-Var:** `VAKT_DB_MAX_CONNS` (int, Default `25`). Bestehende Deployments ohne diese Variable verwenden den Default — kein Handlungsbedarf.

### v0.25.0 — Registrierung gesperrt + Redis-Auth

**Offene Registrierung:** `POST /api/v1/auth/register` gibt 403, sobald eine Org in der DB ist. Self-hosted-Instanzen mit manuell erstellten Accounts sind nicht betroffen — die Accounts existieren bereits. Neue Self-hosted-Deployments auf einer leeren DB können sich normal registrieren.

**Migration 144** (`open_registration` auf `organizations`): nullable Boolean mit Default `false`, additiv.

**Redis-URL-Fix:** Worker-Deployments mit Redis-Passwort (`redis://:pw@...`) müssen nach dem Upgrade `docker compose up -d` ausführen — der Worker verbindet sich jetzt korrekt. Kein Config-Eingriff nötig, nur Restart.

### v0.22.0–v0.20.0

- **Migration 139** (Asset `environment`-Spalte, DEFAULT `'prod'`): bestehende Assets erhalten automatisch `environment = 'prod'`.
- Keine weiteren Breaking Changes.
- Supplier Portal (`/supplier/:token`) ist öffentlich ohne Auth — sicherstellen dass der Reverse Proxy den Pfad nicht blockiert.

### v0.19.0

- **Migration 140** (BSI Reporting — `ck_incidents.classification_result`, `ck_incidents.reporting_deadlines`): automatisch angewendet.
- Neue Org-Settings-Felder `sector` und `admin_ip_allowlist` sind optional.

### v0.18.0

- **Migrationen 136–138**: werden automatisch angewendet.
- Keine Breaking Changes in bestehenden APIs.

### v0.18.x (Auth & User Provisioning)

- **SAML 2.0 ist jetzt Pro-Feature**: War in v0.17.0 als CE eingeführt,
  seitdem hinter `FeatureSAMLAuth` (Pro). CE-Instanzen ohne Pro-Key sehen stattdessen
  einen Upgrade-Prompt in den Settings. → Upgrade-Pfad: Pro-Lizenz aktivieren oder
  auf passwortbasiertes Login wechseln.
- **Migration 227** (`org_oidc_configs`): Neue Tabelle für OIDC/Casdoor DB-Konfiguration.
  Env-Vars `CASDOOR_URL`/`CASDOOR_CLIENT_ID`/`CASDOOR_CLIENT_SECRET` funktionieren
  weiterhin als Fallback — kein Handlungsbedarf für bestehende Deployments.
- **Migration 228** (`org_saml_configs.jit_provisioning`): Neue Spalte mit Default `TRUE` —
  bestehende SAML-Konfigurationen bekommen JIT-Provisioning automatisch aktiviert.
- **Direktes User-Anlegen** (CE): `POST /api/v1/admin/users` — kein SMTP mehr erforderlich.

### v0.17.0

- **SAML (damals CE, jetzt Pro ab v0.18.x):** Konfiguration über Org-Settings → SSO.
- **SCIM/SIEM:** Nur für Pro-Lizenzen. Kein Handlungsbedarf ohne Pro-Lizenz.
- `docs/wiki/enterprise-sso.md` für Setup-Details.

### v0.16.0

- **Keine Breaking Changes.** Neue Worker-Queue-Namespaces sind rückwärtskompatibel (bestehende Jobs laufen in Default-Queue weiter).
- Update wie üblich mit `./scripts/update.sh` (oder von Hand die Standardschritte oben:
  Backup → Auslieferungs-Dateien holen → Images ziehen → migrieren → `docker compose up -d`).
  Auch ohne Breaking Change gilt Schritt „Auslieferungs-Dateien holen": ein reines
  `docker compose pull` lässt `docker-compose.yml`/`Caddyfile`/`scripts/` — und damit
  eventuelle Härtungsänderungen — auf dem alten Stand.

### v0.15.0 (NIS2 Pro-Layer)

- **Migration 127 automatisch:** Neue Tabelle `ck_nis2_assessment_runs` für Re-Assessment-History. Keine manuelle Aktion, keine Downtime.
- **NIS2 Pro-Features erfordern `FeatureNIS2Reporting`-License-Flag:** Embedded-Mode (iframe), Branded PDF-Export, Re-Assessment-History, Multi-Framework-Wizard sind hinter dem Pro-Gate. CE-Features (`/nis2-check`, Score-Engine, Sign-up-Migration) bleiben unverändert kostenlos.
- **Neue SPA-Route `/nis2-check/multi` (Pro, hinter Login):** Reverse-Proxy / WAF: Pfad-Prefix `allow-list` ergänzen, damit der Proxy den Pfad ans Frontend routet. Anders als `/nis2-check` (öffentlicher Single-Wizard) liegt der Multi-Framework-Wizard hinter dem AuthGuard (Pro-Feature, ADR-0021) — anonyme Besucher werden zu `/login` geleitet, die Assistent-Endpunkte selbst verlangen Auth. Standard-nginx-Config im Repo ist bereits korrekt.
- **Embedded-Mode CORS:** `Access-Control-Allow-Origin: *` wird ausschließlich auf öffentlichen NIS2-Wizard-Endpoints gesetzt. Kein Impact auf authenticated API-Endpoints. Wer einen strikten CORS-Filter vorgelagert hat, muss `/api/v1/public/nis2-assessment/*` und `/nis2-check*` in die Allow-List aufnehmen.
- **PDF-Generator Abhängigkeit:** `github.com/go-pdf/fpdf` ist seit v0.15.0 in `go.mod`. Self-hosted-Builds mit pinned Dependencies: Paket nachholen (`go mod download`).

### v0.14.3 (Interne Qualitätswelle)

Reine interne Verbesserungen. **Keine neuen Migrations, keine API-Breaking-Changes, kein manueller Eingriff nötig.**

- **sqlc-Migration vollständig:** SecPulse, SecVitals, SecReflex, Vakt HR und Vakt Vault sind jetzt vollständig auf sqlc-generierte Queries umgestellt. Kein Verhaltensunterschied für laufende Instanzen — betrifft nur Maintainer, die Raw-SQL in `repository.go` gepatcht haben. Drei dokumentierte Ausnahmen in Vakt Vault bleiben Embedded-SQL (Crypto-Bytes, ON CONFLICT-Muster).
- **IP-Lockout aktiv:** Nach 10 fehlgeschlagenen Logins von derselben IP wird die IP für 15 Minuten gesperrt. Counter liegt in Redis — bei Redis-Ausfall: kein Lockout (Fail-Open). Falls eine IP fälschlicherweise gesperrt ist: Redis-Key `login_lockout:<ip>` löschen.

  > Hinweis (2026-12-20): So war es in v0.14.3. Heute sperrt Vakt nach 10 Fehlversuchen je (IP, E-Mail) und nach `VAKT_RATELIMIT_IP_MAX` (Standard 50) Fehlversuchen je IP, jeweils 15 Minuten; die Redis-Keys heißen `login_fail_ip_email:<ip>:<email>` und `login_fail_ip:<ip>`. Bei Redis-Ausfall antwortet der Login mit 503 (fail-closed), außer `VAKT_AUTH_FAIL_OPEN_ON_REDIS_OUTAGE=true`. Siehe `SECURITY.md`.
- **Backup-HMAC:** Backup-Archive (`make backup`) werden ab v0.14.3 mit HMAC-SHA256 signiert. Bestehende Archive ohne Signatur können weiterhin restored werden — Prüfung ist optional und wird via `--verify-hmac`-Flag aktiviert (Default off, damit alte Backups weiter funktionieren).

  > Hinweis (2026-12-20): Das gilt nicht mehr. `scripts/restore.sh` verlangt heute die Signaturdatei (`.sig`) neben dem Archiv und bricht ohne sie ab.

### v0.14.2 (Build-Hotfix)

Funktional identisch zu v0.14.1. Reiner Build-Fix: `npm run build` war seit v0.14.0 rot wegen zweier in der OpenAPI fehlender Schemas (`HealthResponse`, `DemoStartResponse`) und eines unused-state Warnings in Setup.tsx. Wer v0.14.0 oder v0.14.1 in CI mit `npm run build` benutzt: hier upgraden — sonst nichts zu tun.

### v0.14.1 (Frontend-Komponenten + Cleanup-Job-Tests)

Schließt die in v0.14.0 zurückgestellten Items ab. Keine Migration. Vollständig additiv.

- **AI-Agent-Page (`/vaktcomply/ai/agent`) nutzbar:** Login → SecVitals → AI-Agent → Goal eingeben. Backend-Endpoint `POST /api/v1/vaktcomply/ai/agent/run` existierte schon seit v0.11.0, hatte aber keine UI. Jetzt mit Live-Visualisierung der Plan/Tool-Call/Result-Events.
- **ApiKeysPage hat Scope-Picker:** Bei "Key erstellen" jetzt Checkbox-Liste pro Modul. Personal-Keys (alte Default) bleiben das Verhalten wenn keine Box gesetzt — sind aber explizit als „Full Access" markiert (amber Badge). Bestehende Keys bleiben unverändert.
- **API-Key-Rotation per Klick:** Drehbutton pro Key öffnet Modal mit Grace-Period-Erklärung. Frontend zeigt nach Rotation den neuen Raw-Key einmalig.
- **`last_used_ip` wird ab v0.14.1 gepflegt** — Middleware schreibt sie nun bei jedem API-Key-Auth-Erfolg. Bestehende Keys haben den Wert leer bis zur nächsten Verwendung.
- **SessionsPage zeigt aktuelle Session:** Vom Backend zurückgegebenes `is_current`-Flag macht die laufende Session in der Tabelle erkennbar. Neuer „Panic"-Button beendet auch die eigene Session (2-Step-confirm, auto-redirect auf `/login`). Bestehende Sessions vor dem Upgrade bekommen kein `session_id` im Frontend → die „Diese hier"-Markierung wird ab dem ersten Re-Login angezeigt.
- **Login-Response enthält neu `session_id`:** Custom-Frontend-Forks die `LoginResponse` typisieren: das Feld ist `string | undefined`, additiv. Wer es nicht nutzt, ignoriert es.
- **Integration-Tests ergänzt:** `cleanup_jobs_real_test.go` testet die zwei Cleanup-Jobs mit echter Postgres via testcontainers. Run via `go test -tags=integration ./internal/integration_test/...`. CI: braucht Docker-Daemon.

### v0.14.0 (Fertigstellungs-Welle)

- **🔧 Bugfix Rotation:** Customer mit aktiven rotierten API-Keys: die Rotation in v0.13.0 hat den alten Key sofort tot gemacht statt nach 24h Grace. **In v0.14.0 funktioniert die Grace-Period wie versprochen.** Wer in v0.13.0 eine Rotation gemacht hat und der alte Key ist immer noch im `previous_key_hash`-Feld (Grace nicht abgelaufen): nach v0.14.0-Upgrade ist der alte Key wieder gültig bis zum dokumentierten Sunset-Datum. Bestehende kaputte CI-Pipelines können sich erholen.
- **Login-History erweitert:** v0.13.0 schrieb nur Password-Logins. v0.14.0 schreibt auch OIDC, SAML, Register-Setup. Historische Login-Versuche bleiben unverändert; ab v0.14.0 sind alle Pfade abgedeckt.
- **Neue Endpoints (additiv):**
  - `POST /api/v1/vaktcomply/nis2-assessment/migrate-from-anonymous` — Sign-up-Übernahme der NIS2-Wizard-Antworten.
  - `GET /api/v1/account/login-history` — Liste der letzten 50 Login-Versuche.
- **Frontend NIS2-Sign-up-Flow:** Setup-Page liest `?nis2_token=` aus URL ODER `vakt_nis2_token` aus localStorage und ruft nach Account-Erstellung den Migrate-Endpoint. Wer einen Custom-Sign-up-Fork hat: gleichen Pfad einbauen.
- **Asynq-Cleanup-Jobs aktiv:** Customer im Worker-Profile bekommt jetzt zwei neue Periodic-Tasks: `nis2:cleanup_anonymous_runs` (täglich) und `auth:cleanup_login_history` (wöchentlich). Beide via Asynq-Scheduler — kein manueller Eingriff nötig. Schließt die UPGRADE-Hinweise aus v0.12.0 + v0.13.0 (manueller `DELETE`).
- **`ScanProgressIndicator`-Komponente** verfügbar in `modules/vaktscan/components/`. Nicht automatisch auf der ScanDetailPage gemountet — Customer-Forks können sie selber an passender Stelle einbauen. Mounten in Standard-Vakt kommt in Folge-Welle.
- **`LoginHistorySection`** ist automatisch in der AccountSettingsPage sichtbar. User sehen ab dem ersten Login nach v0.14.0 ihre Login-Historie.

### v0.13.0 (Enterprise-Auth CE-Tier)

- **Migration 126:** Erweitert `api_keys` (rotation-fields) + neue Tabelle `login_history`. Automatisch beim Rollout.
- **Bestehende API-Keys:** behalten `["*"]`-Scope (Default vor v0.13.0). Migration ist no-op für Bestands-Keys — sie funktionieren weiterhin wie bisher.
- **Neue Endpoints (additiv):**
  - `POST /api/v1/api-keys/:id/rotate` — Rotation mit 24-h-Grace-Period.
- **Empfehlung:** Audit-Log nach v0.13.0-Rollout filtern auf `auth_method=api_key, scope_used="*"`. Pro identifizierten Key Min-Scope-Liste ableiten und neuen Key erstellen → alten revoken (Anleitung in `docs/concepts/api-key-scopes.md`).
- **Login-History:** ab sofort werden alle Login-Versuche (auch failed) in `login_history` persistiert. 90-Tage-Retention-Cleanup-Job kommt in Folge-Welle — bis dahin manuell `DELETE FROM login_history WHERE ts < NOW() - INTERVAL '90 days'`. Volumen-Schätzung: 5 Logins/User/Tag × 30 Tage = 150 Rows/User/Monat, vernachlässigbar für < 1000 User.
- **Skeleton-Status RequireScope-Middleware:** verdrahtet + einsetzbar, aber nur als manueller Mount auf einzelnen Routen. Vollständige 200-Routes-Annotation ist Sprint-21+-Hardening-Welle. Bis dahin: API-Keys mit `["*"]`-Scope haben effektiv keine Scope-Restriktion auf Endpoints (RequirePermission greift weiterhin).

### v0.12.0 (NIS2-Self-Assessment-Wizard CE)

- **Neue Migration 125:** `nis2_anonymous_runs` + `ck_nis2_assessments`. Automatisch beim Rollout.
- **Neue Public-Endpoints `/api/v1/public/nis2-assessment/*`** — kein Auth, Rate-Limit 5/min/IP. Customer-WAF/Reverse-Proxy: Pfad-Prefix allow-listen.
- **Neue Public-Route `/nis2-check`** im Frontend — kein Auth, kein Layout-Wrapper. Reverse-Proxy: explizit allow-listen.
- **Cleanup-Job pending:** abgelaufene anonyme Runs müssen manuell via `DELETE FROM nis2_anonymous_runs WHERE expires_at < NOW()` gelöscht werden, bis Asynq-Periodic-Task in Folge-Welle hinzukommt. Bei < 1000 Wizard-Starts/Monat unkritisch.
- **DSGVO:** Anonyme Runs speichern IP-Hash (sha256 + `VAKT_SECRET_KEY`-Salt), keinen Klartext. Kein VVT-Eintrag. Magic-Token in localStorage ist functional.

### v0.11.0 (Agentic-AI v2)

- **Keine API-Breaking-Changes.** Ein neuer SSE-Endpoint `POST /api/v1/vaktcomply/ai/agent/run` — additiv.
- **Keine DB-Migrations.** Audit-Trail-Erweiterung nutzt die bestehende `audit_log`-Tabelle mit `action='agent_run_start'`.
- **Permissions-Plumbing:** Der AgentRunner liest User-Permissions aus dem Echo-Context-Key `permissions []string`. Customer-Forks mit anderer Permission-Repräsentation müssen das hier ergänzen. Bei leeren Permissions kann der Agent keinen Default-Tool nutzen — alle drei haben Scope.
- **ADR-0020 als Pflicht-Pattern:** Custom-Tools müssen `RequireScope()` explizit deklarieren. Leere Implementation auf mutierenden Tools wird in einer Folge-Welle vom Linter geblockt.
- **AI-Quota:** Ein Agent-Run zählt wie eine AI-Anfrage in `VAKT_AI_RATE_LIMIT_RPM` und `VAKT_AI_DAILY_TOKEN_LIMIT_PER_ORG`. Bei intensiver Agent-Nutzung Quota anheben.
- **`X-Accel-Buffering: no` ist gesetzt** — die nginx-Config aus v0.10.0 deckt den Agent-Stream ohne Änderung ab (matcht `/api/v1/.+/stream$`).

### v0.10.0 (Realtime-Welle)

- **Keine API-Breaking-Changes.** Zwei neue SSE-Endpoints (`/dashboard/notifications/stream`, `/vaktscan/scans/:id/progress/stream`) — additive Erweiterungen.
- **nginx-Konfig anpassen:** Customer mit eigenem nginx-Reverse-Proxy MUSS einen `location ~ ^/api/v1/.+/stream$`-Block mit `proxy_buffering off` + `proxy_read_timeout 1h` setzen, sonst werden SSE-Frames gepuffert. Vollständiges Snippet in `docs/wiki/reverse-proxy.md`. Caddy/Traefik/HAProxy funktionieren ohne Anpassung. Cloudflare-Tunnel: SSE-Limit 100 s, Client-Reconnect ist im Hook bereits behandelt.
- **Polling-Pfad bleibt funktional:** `GET /dashboard/notifications` und `GET /vaktscan/scans/:id` bleiben verfügbar. Wer ohne SSE-fähigen Proxy fährt, kann die alten Polling-Endpoints nutzen — keine Pflicht-Migration.
- **NotificationBell-Polling entfernt:** `refetchInterval` aus `useNotifications` ist raus. Frontend hängt jetzt am Stream + React-Query-Cache. Wenn der Stream-Endpoint nicht erreichbar ist, sieht der User keine neuen Notifications mehr automatisch — das ist der Trade-off. Workaround: bei deaktiviertem Stream zurück auf `refetchInterval: 60_000` im Customer-Fork.

### v0.9.0 (Frontend-Polish + Doku)

- **Keine API-Änderungen, keine DB-Migrations.** Das Release ist eine reine Frontend- + Doku-Welle.
- **Severity-Farben als Design-Tokens:** Customer-Forks mit Custom-Tailwind-Komponenten, die `bg-[#ef4444]` u.a. nutzen, bekommen jetzt `bg-severity-critical` als saubere semantische Klasse. Alte bracket-Notations sind in `frontend/src/` 0× vorhanden — Forks sollten ihre Patches anpassen.
- **`React.lazy()` Code-Splitting:** Wer Custom-Pages in `src/pages/` ergänzt hat, sollte sie analog auf `lazy()` umstellen, sonst landen sie im Initial-Bundle.
- **`formatLocale()` statt `'de-DE'`:** Custom-Code, der Datums-Formatierung über `Intl.*`-APIs macht, sollte den Helper aus `frontend/src/shared/utils/locale.ts` nutzen statt hardcoded Strings. Andernfalls bleibt die Sprache des Customer-Codes auf Deutsch festgenagelt unabhängig von der User-Locale-Auswahl.
- **`openapi-typescript` als devDependency:** `npm install` läuft 1× im Build-Pfad. CI-Step `npm run api-types:check` enforced, dass `src/api/generated.ts` synchron zur OpenAPI-Spec ist — wer den OpenAPI-Spec ändert, muss `npm run api-types` nochmal laufen lassen und das Resultat committen.

### v0.8.0 (Stabilität + AI-Härtung + Observability)

- **Neue Migration 124:** `ai_usage`-Tabelle für Token-/Cost-Tracking pro Org. Läuft beim Rollout automatisch über `cmd/migrate`. Keine Customer-Aktion nötig.
- **Goroutine-Pattern via `safego.Run` (ADR-0018):** existierende Customer-Deployments brauchen nichts zu tun. Custom-Forks, die rohe `go func()` in `internal/` einsetzen, werden vom neuen `forbidigo`-Linter geblockt — Migration auf `safego.Run` empfohlen.
- **`cmd/worker/main.go` aufgeteilt** in main/handlers/scheduler/util. Wer das Worker-Image selbst baut, muss nichts ändern — der Build-Pfad bleibt `./cmd/worker`.
- **`internal/shared/` Konsolidierung:** vier Pakete sind nach `internal/services/` umgezogen (`ai`, `alerting`, `evidence_auto`, `crossevidence`). Customer-Forks mit Custom-Patches in diesen Pfaden müssen den Import-Pfad aktualisieren. Eine sed-Hilfe steht im Sprint-15-Commit-Body.
- **AI-Härtung default-on:** Rate-Limit 30 req/min pro Org, Response-Cache 1h. Beide opt-out über die jeweiligen Env-Vars (siehe CHANGELOG). Wer Cloud-LLMs nutzt und Kosten tracken will: `VAKT_AI_COST_PER_MTOKEN_IN/OUT_MICRO_EUR` setzen.
- **Prometheus `/metrics` default-on:** vorher opt-in via `VAKT_METRICS_ENABLED=true`. Jetzt immer aktiv, opt-out via `VAKT_METRICS_DISABLED=true`. Endpoint bleibt IP-allowlisted (Loopback + Docker-Netz) — Customer ohne Prometheus brauchen nichts zu ändern.
- **Observability-Stack erweitert:** wer das Profile `observability` nutzt, bekommt jetzt Prometheus (Port 9091) + AlertManager (Port 9093) zusätzlich zu Loki + Tempo + Grafana. Vier provisionierte Dashboards (API/Worker/AI/Demo) sind automatisch im Grafana-Folder „Vakt" verfügbar.

### v0.7.0 (Reife-Sanierung Welle 2)

- **Helm-Chart umbenannt:** `helm/sechealth/` → `helm/vakt/`. Eigene CI/CD-Pipelines, die per Pfad installieren, müssen angepasst werden:
  ```bash
  # Vorher
  helm install vakt ./helm/sechealth ...
  # Jetzt
  helm install vakt ./helm/vakt ...
  ```
  Das chart-interne Template-Namespace (`define "sechealth.xxx"`) wurde ebenfalls zu `vakt.xxx` migriert — externe Konsumenten sind davon nicht betroffen, weil das namespace nicht in den Rendered Manifests landet.
- **Helm-Defaults verschärft:** `postgresql.auth.password` darf nicht mehr den Default-Wert `"changeme"` haben und muss mindestens 16 Zeichen lang sein. Bei Upgrade einer bestehenden Installation entweder explizit setzen:
  ```bash
  helm upgrade vakt ./helm/vakt --set postgresql.auth.password=$(openssl rand -hex 32) ...
  ```
  oder über `postgresql.auth.existingSecret` referenzieren (Bitnami-Standardpattern).
- **Redis-Auth default-on:** `redis.auth.enabled` ist von `false` auf `true` gewechselt. Bitnami generiert das Passwort automatisch, wenn `redis.auth.password` leer bleibt. Cluster mit NetworkPolicy default-deny können `--set redis.auth.enabled=false` setzen und tragen damit die Verantwortung.
- **CLI-Binary `cmd/sechealth` entfernt:** war Legacy nach Rebrand. Wer den Vakt-CLI-Client braucht, baut ihn aus dem `pkg/sdk/`-Code oder wartet auf eine neue `cmd/vakt-cli/`-Iteration in einer späteren Welle.
- **Trivy CI-Gate verschärft:** `ignore-unfixed: false`. Builds können neue Vulnerabilities ohne verfügbaren Fix anschlagen; Akzeptanzen kommen in `.trivyignore` mit Begründung + Re-Check-Datum.
- **SSRF-Guard für `VAKT_AI_BASE_URL`:** beim Startup werden URLs auf IMDS (169.254.169.254), Loopback, link-local und `localhost` als Hostname abgelehnt, wenn `VAKT_AI_PROVIDER != "disabled"`. Allowliste: `ollama`, `ai-llm`, `llm-proxy`, `lm-studio` als Service-Discovery-Namen plus alle Public-DNS-Hostnames.
- **bcrypt cost-upgrade-on-login:** Legacy-User mit cost < 12 bekommen beim nächsten erfolgreichen Login transparent einen Re-Hash. Keine Aktion erforderlich.
- **Audit-Redaction erweitert:** `recovery_code`, `backup_code`, `otp`, `totp_code`, `mfa_token` werden jetzt in Audit-Bodies redacted. Bestehende Audit-Einträge bleiben unverändert.
- **LemonSqueezy Webhook-Replay-Schutz:** neue Migration `123_lemonsqueezy_webhook_events` deduped Events auf sha256(body). Beim Rollout läuft die Migration automatisch.

### v0.6.0
- **Neue Migrations:** 104 (Access Reviews), 105 (Control Exceptions), 106 (Control Owner)
- **Auth-Änderung:** Token-Storage wechselt von localStorage zu httpOnly-Cookie. Alle aktiven Sessions werden nach dem Upgrade automatisch neu authentifiziert.
- **Prometheus-Metriken:** Prefix geändert von `sechealth_` → `vakt_`. Bestehende Grafana-Dashboards müssen aktualisiert werden.
- **CSP verschärft:** `script-src` erlaubt kein `unsafe-inline` mehr. Custom Inline-Scripts brechen.

### v0.5.x → v0.6.0
Kein manueller Eingriff nötig. Alle Änderungen sind rückwärtskompatibel im DB-Schema.

## Rollback

Falls ein Upgrade schief geht:

1. Services stoppen: `docker compose down`
2. Backup wiederherstellen: `make restore BACKUP=<datei.tar.gz>`
3. Alte Images taggen und neu starten

## Support

- GitHub Issues: https://github.com/norvik-ops/vakt/issues
- Dokumentation: https://vakt.norvikops.de/docs
