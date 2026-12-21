# Troubleshooting

Häufige Probleme und ihre Lösung. Für operative Runbooks (Backup-Restore, Migrations-Rollback, Redis-Ausfall) siehe [`docs/operations/`](../operations/README.md).

---

## IP-Lockout: Anmeldung für alle gesperrt

**Symptom:** Alle Nutzer aus einem Netzwerk erhalten `429 {"code":"IP_LOCKED"}` beim Login.

**Ursache:** Ein Nutzer hat zu viele Anmeldeversuche mit falschen Credentials gemacht. Ab 50 Fehlversuchen von einer IP (konfigurierbar via `VAKT_RATELIMIT_IP_MAX`) wird die gesamte IP für 15 Minuten gesperrt.

Redis ist vom Host aus nicht erreichbar; die Befehle laufen im Redis-Container. Die
einfachen Anführungszeichen sind Absicht: `$REDIS_PASSWORD` wird im Container
eingesetzt, nicht in Ihrer Shell.

**Diagnose:**
```bash
# Welche IPs haben Fehlversuche? (--scan statt KEYS: blockiert Redis nicht)
docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning --scan --pattern "login_fail_ip:*"'

# Konkreter Zähler einer IP
docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning GET "login_fail_ip:203.0.113.5"'

# (IP, E-Mail)-Paar-Sperren (primäre Sperre — NAT-sicher)
docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning --scan --pattern "login_fail_ip_email:*"'
```

**Sofort-Lösung (manuelle Entsperrung):**
```bash
# Einzelne IP entsperren (löscht nur den Fehlversuchs-Zähler dieser IP)
docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning DEL "login_fail_ip:203.0.113.5"'

# Alle Fehlversuchs-Zähler löschen (nur in akuten Notfällen)
docker compose exec redis sh -c 'redis-cli -a "$REDIS_PASSWORD" --no-auth-warning --scan --pattern "login_fail_ip*" | xargs -r redis-cli -a "$REDIS_PASSWORD" --no-auth-warning DEL'
```

**Dauerlösung:** `VAKT_RATELIMIT_IP_MAX` erhöhen für Corporate-NAT-Umgebungen. 15 Minuten abwarten ist die harmloseste Option.

---

## Rate-Limit 429 — Demo-Start oder Login

**Demo-Anmeldung (`POST /api/v1/demo/login`, auch das ältere `/demo/start`):**
- Limit: 10 Anfragen pro 5-Minuten-Fenster pro IP (Fixed-Window), gilt für beide Pfade gemeinsam.
- Ursache: Mehr als 10 Klicks auf eine Demo-Rolle in 5 Minuten.
- Lösung: 5 Minuten warten.

**Login (`POST /api/v1/auth/login`):**
- Anfrage-Limit: 5 Anmeldungen pro Minute je (IP, E-Mail)-Paar und 30 pro Minute je IP über alle E-Mails. Antwort `429 {"code":"AUTH_RATE_LIMIT"}`. Ein Büro hinter einer NAT-IP sperrt sich damit nicht mehr ab der 6. Anmeldung gegenseitig. Redis-Schlüssel: `auth_rl:login_ip:<ip>` und `auth_rl:login:<ip>:<sha256(email)>` (die E-Mail steht nur als Hash im Schlüssel). Lösung: eine Minute warten.
- Registrierung und Passwort-Reset: 5 Anfragen pro Minute je IP (`auth_rl:<ip>`).
- Primär: 10 Fehlversuche pro (IP, Email)-Paar → 15 Minuten gesperrt (nur das Konto, nicht die IP).
- Sekundär: 50 Fehlversuche von einer IP insgesamt → 15 Minuten gesperrt (alle Konten dieser IP).
- Lösung: Warten oder Redis-Key löschen (siehe IP-Lockout oben).

**Load-Tests / CI:** Load-Tests gegen Demo-Endpoints brauchen Sleep zwischen Requests. Produktive Last-Tests auf einer privaten Staging-Instanz mit höheren Limits durchführen.

---

## Demo-Flow kaputt: Login funktioniert nicht

Im Demo-Modus zeigt die Login-Seite Schaltflächen für die Rollen Admin und Analyst. Ein
Klick ruft `POST /api/v1/demo/login`: Die API legt eine eigene Demo-Organisation an und
meldet den Besucher serverseitig an. Ein Passwort erreicht den Browser nie.

**Symptom:** Die Rollen-Schaltflächen fehlen, oder ein Klick darauf endet mit einer Fehlermeldung.

**Diagnose (in der Reihenfolge abarbeiten):**

1. **API-Container läuft?**
   ```bash
   docker compose ps api
   docker compose logs api --tail=50
   ```
   Restart-Loop (Status `Restarting`) deutet auf fehlende Env-Vars oder DB-Connection-Fehler.

2. **Demo-Modus aktiviert?**
   ```bash
   curl -skL http://localhost/health | jq .demo   # muss true sein
   ```
   Wenn nicht: `VAKT_DEMO=true` in die `.env` (oder beim Start in die Shell), dann
   `docker compose up -d`.

3. **Fehlermeldung beim Klick im API-Log:**
   ```bash
   docker compose logs api --tail=50 | grep -i demo
   ```
   - Fehler beim Anlegen der Demo-Organisation (Antwort `DEMO_SEED_ERROR`) →
     Migrations nicht durchgelaufen oder DB-Fehler.
   - Kapazitätsmeldung → Höchstzahl gleichzeitiger Demo-Organisationen erreicht
     (`VAKT_DEMO_MAX_ORGS`, Standard 50); abgelaufene werden nach 4 Stunden entfernt.

4. **Migrations-Status:**
   ```bash
   docker compose logs migrate --tail=20
   # Migrationen erneut anstoßen:
   docker compose run --rm migrate
   ```

**Häufigste Ursachen:**
- Der `migrate`-Dienst ist fehlgeschlagen → DB-Schema fehlt (`docker compose logs migrate`).
  `AUTO_MIGRATE` spielt im Standard-Stack keine Rolle: Dort fährt der `migrate`-Dienst
  die Migrationen vor jedem Start von api und worker.
- `VAKT_SECRET_KEY` fehlt oder ungültig → API startet nicht.
- `POSTGRES_PASSWORD` in der `.env` passt nicht zur bestehenden Datenbank.

---

## Migrations-Fehler

**Symptom:** `docker compose logs migrate` zeigt Fehler, oder die API startet mit DB-Fehlern.

**Fehlercodes:**

| Code | Ursache | Lösung |
|------|---------|--------|
| `SQLSTATE 42P17` | `NOW()`/volatile Funktion in Partial-Index-WHERE | Index ohne volatile Funktion neu schreiben |
| `SQLSTATE 25001` | `CREATE INDEX CONCURRENTLY` in Transaktion | `CONCURRENTLY` entfernen oder `-- migrate: no transaction` setzen |
| `Dirty database version <X>` | Migration X mit Fehler abgebrochen | Dirty-Flag zurücksetzen (s.u.) |
| `no change` | Migration bereits angewendet | Kein Handlungsbedarf |

**Dirty-Flag zurücksetzen:**
```bash
# Nur wenn sichergestellt ist, dass die fehlgeschlagene Migration X nichts hinterlassen hat.
# Den Stand auf die VORHERIGE Migration setzen, damit X beim nächsten Lauf neu angewendet wird:
docker compose exec postgres psql -U vakt -d vakt \
  -c "UPDATE schema_migrations SET version = <X minus 1>, dirty = false;"
```

Vollständiges Rollback-Verfahren: [`docs/operations/migrations-rollback.md`](../operations/migrations-rollback.md).

---

## Backup & Restore (Kurzreferenz)

| Szenario | Runbook |
|----------|---------|
| Manuelle Backup-Erstellung | [`backup-restore.md`](../operations/backup-restore.md) |
| Redis-Ausfall | [`redis-failure.md`](../operations/redis-failure.md) |
| Versehentliche Massen-Löschung | [`bulk-deletion-recovery.md`](../operations/bulk-deletion-recovery.md) |
| Vollverlust (Datacenter) | [`restore-from-offsite.md`](../operations/restore-from-offsite.md) |
| Migrations-Rollback | [`migrations-rollback.md`](../operations/migrations-rollback.md) |

---

## `audit-verify` meldet eine gebrochene Kette

`audit-verify` prüft das manipulationssichere Audit-Protokoll (Hash-Kette pro
Organisation). Es ist ein internes Werkzeug des Herstellers;
es ist **nicht** im Container-Image und nicht im öffentlichen Repository enthalten.
Drei Ergebnisse sind möglich:

| Meldung | Bedeutung | Aktion |
|---------|-----------|--------|
| `chain OK` | Alle Einträge geprüft, alle unverändert. | Keine. |
| `chain NOT fully verifiable` | Einträge ohne Prüfsumme gefunden — vor Einführung der Kette geschrieben und deshalb **nicht prüfbar**. Das ist weder „in Ordnung" noch „manipuliert". | Keine. Der Bestand wächst nicht mehr; er wird bewusst **nicht** nachträglich mit Prüfsummen versehen (das würde nichts belegen). |
| `chain broken / row tampered` | Ein Eintrag passt nicht zur Kette. | Sofort: DB-Snapshot ziehen, Sitzungen invalidieren, Master-Key rotieren, Incident-Response. |

**Erst prüfen, bevor eskaliert wird — ein Zeitsprung erzeugt denselben Fehlalarm.**
Die Reihenfolge der Kette richtet sich nach `created_at`, und dieser Wert kommt aus der **Uhr der Anwendung**, nicht aus der Datenbank. Zwei Konstellationen erzeugen ein `broken`, obwohl niemand etwas manipuliert hat:

- **Mehrere API-Instanzen hinter einem Load-Balancer mit auseinanderlaufenden Uhren.** Läuft die Uhr von Container A vor, kann ein *später* geschriebener Eintrag von Container B einen *früheren* Zeitstempel tragen. Container benutzen die Uhr ihres Hosts. Prüfen: `date -u` bzw. `timedatectl` auf jedem Host, auf dem ein API-Container läuft; die Werte müssen bis auf Sekunden übereinstimmen. Abhilfe: NTP/chrony auf allen Hosts aktivieren.
- **Ein rückwärts gerichteter Zeitsprung** (NTP-Korrektur, VM-Snapshot-Restore, manuelles Stellen der Uhr) — das trifft auch eine **einzelne** Instanz.

Fällt der Fehler zeitlich mit einem Uhrensprung oder dem Hochskalieren der API zusammen, ist ein Fehlalarm wahrscheinlicher als ein Angriff. Der Verdacht entlastet aber nicht: **den Snapshot trotzdem ziehen**, bevor weiter untersucht wird.

Für Kubernetes steht derselbe Hinweis an `api.replicaCount` in `helm/vakt/values.yaml`.

---

## Container startet nicht

**Log-Analyse:**
```bash
docker compose logs api --tail=100
docker compose logs worker --tail=100
```

**Häufige Ursachen:**

| Symptom im Log | Ursache | Lösung |
|---------------|---------|--------|
| `VAKT_SECRET_KEY is required but not set` / `is not valid hex` / `must be at least 32 bytes` / `is cryptographically weak` / `has insufficient entropy` | Key fehlt, ist kein Hex, zu kurz oder nicht zufällig | **Nur bei einer neuen, leeren Installation** neu generieren: `openssl rand -hex 32`. Bei einer bestehenden Installation den bisherigen Key wiederherstellen — ein neuer Key macht alle verschlüsselten Secrets unlesbar |
| `failed to connect to database` (worker) bzw. `DB unavailable` (api) | DB noch nicht bereit oder `POSTGRES_PASSWORD` falsch | `docker compose logs postgres` prüfen; DB zuerst starten |
| `permission denied` unter `/data/uploads` | Upload-Volume gehört nicht dem App-Nutzer (UID 65532) | Besitzer korrigieren, **ohne** das Volume zu löschen (darin liegen alle Evidence-Dateien): `docker run --rm -v vakt_uploads_data:/data alpine chown -R 65532:65532 /data` (Volume-Name prüfen: `docker volume ls \| grep uploads_data`) |
| `Bind for 0.0.0.0:80 failed: port is already allocated` (bzw. `:443`) | Ein anderer Dienst auf dem Host belegt Port 80/443 (z. B. ein Webserver) | Den anderen Dienst stoppen oder Vakt hinter einen vorhandenen Proxy stellen ([Reverse-Proxy](reverse-proxy.md)) |

**Health-Check** (mit eigener Domain: `https://<domain>/health`):
```bash
curl -skL http://localhost/health | jq .
# Erwartet u. a.: "status": "ok", "version", "demo": false, "sso_enabled", "components"
```

**Container crasht sofort (Restart-Loop):**
```bash
docker inspect $(docker compose ps -q api) | jq '.[0].State'
# ExitCode != 0 → Fehler beim Start
docker compose logs api 2>&1 | grep -E "FATAL|ERROR|panic"
```

---

## Mehr Hilfe

- **Community:** [GitHub Discussions](https://github.com/norvik-ops/vakt/discussions)
- **Bugs:** [GitHub Issues](https://github.com/norvik-ops/vakt/issues)
- **Operative Runbooks:** [`docs/operations/README.md`](../operations/README.md)
- **Konfigurationsreferenz:** [`docs/wiki/configuration.md`](configuration.md)
