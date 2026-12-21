# Upgrade-Prozedur

Vakt verwendet semantische Versionierung (SemVer). Datenbankmigrationen laufen automatisch beim Start des `migrate`-Containers.

> **Kanonische Update-Anleitung: [`docs/UPGRADE.md`](../UPGRADE.md)** — dort auch, was ein
> `VAKT_TAG`-Pin in der `.env` bewirkt und was nach einem abgebrochenen `docker compose pull`
> zu tun ist (nicht `up -d`, sondern den Pull wiederholen).

---

## Standard-Upgrade (Docker Compose)

```bash
cd /opt/vakt
./scripts/update.sh
```

Einzeln gefahren sind es diese Schritte:

```bash
# 1. Backup erstellen — ZUERST, vor jeder Änderung an der Installation.
#    Scheitert es später (Platte voll, DB weg), steht sonst ein gemischter
#    Stand da: neue Compose-Datei, alte Container, keine Sicherung.
cd /opt/vakt
./scripts/backup.sh /backups/vakt

# 2. Auslieferungs-Dateien holen (docker-compose.yml, Caddyfile, scripts/).
#    Sie gehören zur Installation, nicht zu den Images, und `docker compose pull`
#    fasst sie nicht an. Zwischen zwei Versionen stecken hier regelmäßig
#    Härtungsänderungen. Handweg (auch mit Versions-Pin) + Weg ohne
#    git-Checkout: docs/UPGRADE.md, Schritt 2 — nicht `git pull`.

# 3. Neue Images ziehen
docker compose pull

# 4. Migrationen ausführen (separater Schritt — Pflicht für Prod)
docker compose run --rm migrate up

# 5. Neu starten — ohne Dienstliste, damit die in Schritt 2 geänderten
#    Konfigurationen von caddy/postgres/redis/pgbouncer auch greifen
docker compose up -d

# 6. Verify (mit eigener Domain: https://<domain>/health)
docker compose ps
curl -skL http://localhost/health | jq '.status, .version'
```

Der `migrate`-Service führt alle ausstehenden Migrationen aus, bevor API und Worker starten.
Das Entkoppeln von Migration und Container-Start ist bewusst: So bleibt Rollback sauber
(kein Image-Swap der gleichzeitig eine Migration auslöst) und ein fehlgeschlagenes `migrate up`
bricht den Deploy sofort ab statt einer API-Restart-Loop. Die CI blockiert zwei bekannte
SQL-Fehlerklassen in Migrationen (NOW() in einem Partial-Index, CONCURRENTLY ohne
no-transaction-Direktive).

> **`AUTO_MIGRATE=true` — nur für Dev und lokalen Quickstart.**  
> Diese Einstellung startet die Migration automatisch im API-Container-Start und ist in
> `docker-compose.dev.yml` aktiv. Für Produktion nicht verwenden: ein fehlgeschlagenes
> `migrate up` führt zu einer API-Restart-Loop statt zu einem sauberen Deploy-Fehler.
> Im `docker-compose.yml` (Prod-Stack) ist `AUTO_MIGRATE` **nicht gesetzt**.

---

## Kubernetes / Helm-Upgrade

Das Chart liegt im Repository unter `helm/vakt/`; ein veröffentlichtes
Chart-Repository gibt es nicht. Also: neuen Stand ziehen, dann aus dem
Arbeitsverzeichnis upgraden.

```bash
git pull
helm dependency update ./helm/vakt
helm upgrade vakt ./helm/vakt \
  --namespace vakt \
  --values values.yaml \
  --wait
```

Helm führt den `migrate`-Job als Hook-Job (`pre-install`/`pre-upgrade`) vor dem API-Rollout aus.

---

## Rollback

Falls ein Upgrade schief geht. Grundregel: Ein älteres Image startet nicht gegen ein
neueres Schema, denn sein `migrate`-Schritt kennt die neueren Migrationen nicht. Erst
die Datenbank zurück, dann das alte Image.

### Empfohlen — Backup-Restore in eine leere Datenbank

Das Backup von vor dem Upgrade einspielen. Das **ersetzt alle Daten seit dem Backup**.
Nicht einfach `restore.sh` über die bestehende Datenbank laufen lassen: Es entfernt nur
Objekte aus dem Dump. Was die neuen Migrationen angelegt haben, bliebe liegen, und das
nächste Upgrade scheiterte an „already exists“.

Der sichere Ablauf (jetzigen Stand sichern, Datenbank umbenennen, leer neu anlegen,
restaurieren, `VAKT_TAG` auf die alte Version, starten) steht in
[Restore auf einen Stand vor einem Upgrade](../backup-restore.md#restore-auf-einen-stand-vor-einem-upgrade).

### Nur für Fachleute — Migrationen zurückrollen

`/migrate down <n>` rollt die letzten `n` Migrationen zurück. Das kann Spalten und
Tabellen mitsamt Daten löschen und ist nicht umkehrbar. Vorher ein Backup erstellen.

```bash
# 1. App-Dienste anhalten
docker compose stop api worker

# 2. Aktuellen Schema-Stand ansehen
docker compose exec postgres psql -U vakt -d vakt -c "SELECT version, dirty FROM schema_migrations;"

# 3. Mit dem NEUEN Image zurückrollen (nur es kennt die .down.sql der neuen Migrationen).
#    n = Anzahl der Migrationen, die das Upgrade hinzugefügt hat.
docker compose run --rm migrate down <n>

# 4. ERST JETZT VAKT_TAG in der .env auf die alte Version setzen, dann:
docker compose pull
docker compose up -d
```

Wer Schritt 4 vor Schritt 3 macht oder `VAKT_TAG` nicht ändert, startet mit
`docker compose up -d` wieder das neue Image — dessen `migrate`-Dienst migriert sofort
wieder hoch. Mehr zu `down`, dem dirty-Flag und Grenzen:
[`migrations-rollback.md`](migrations-rollback.md).

---

## Breaking-Changes-Checkliste für Major-Upgrades

Bei Upgrades über eine Major-Version hinweg (z.B. v0.x → v1.0) vor dem Upgrade prüfen:

- [ ] **CHANGELOG.md lesen** — alle Versionen zwischen aktuellem Stand und Zielversion durchlesen
- [ ] **UPGRADE.md lesen** — versionsspezifische Hinweise und manuelle Schritte
- [ ] **ENV-Variablen prüfen** — neue Pflicht-Variablen? Umbenannte Variablen? (z.B. `AUTO_MIGRATE` war in v0.6.0 neu)
- [ ] **Eigenen Reverse-Proxy prüfen** (falls vor dem mitgelieferten Caddy einer steht) — neue Pfade erfordern u.U. neue Regeln (z.B. SSE-Streams: Pufferung aus, siehe [`docs/wiki/reverse-proxy.md`](../wiki/reverse-proxy.md))
- [ ] **Helm-Values prüfen** — geänderte Default-Werte (z.B. `redis.auth.enabled` auf `true` seit v0.7.0)
- [ ] **Prometheus-Metriken** — bei Prefix-Änderungen Grafana-Dashboards anpassen (v0.6.0: `sechealth_` → `vakt_`)
- [ ] **Backup erstellt** — immer, auch wenn keine Breaking Changes dokumentiert sind

---

## Migrationsicherheit

- Migrationen laufen beim Upgrade automatisch vorwärts (`migrate up`).
- Zu jeder Migration gibt es eine `.down.sql`; `migrate down <n>` existiert für Notfälle,
  ist in Produktion aber der zweite Weg nach dem Backup-Restore (siehe „Rollback“).
- Breaking Changes und manuelle Schritte stehen in [`docs/UPGRADE.md`](../UPGRADE.md).

### Bekannte SQL-Fehlerquellen in Migrationen

Zwei Klassen von SQL-Fehlern haben in der Vergangenheit Outages verursacht und sind durch CI-Lint geblockt:

1. **`NOW()` in Partial-Index WHERE** — SQLSTATE 42P17 (volatile function nicht IMMUTABLE)
2. **`CREATE INDEX CONCURRENTLY` ohne `-- migrate: no transaction`** — SQLSTATE 25001 (CONCURRENTLY in Transaktion verboten)

Falls eine Migration fehlschlägt: `docker compose logs migrate` lesen und SQLSTATE
identifizieren. Die Datenbank steht dann meist auf „dirty“ — Vorgehen in
[`migrations-rollback.md`](migrations-rollback.md). Die `.down.sql` nicht von Hand
ausführen.

---

## Support und weiterführende Ressourcen

- Versionsspezifische Upgrade-Hinweise: [`docs/UPGRADE.md`](../UPGRADE.md)
- Backup vor dem Upgrade: [`docs/operations/backup-restore.md`](backup-restore.md)
- Runbook für Produktionsprobleme: [`docs/operations/runbook.md`](runbook.md)
- GitHub Issues: https://github.com/norvik-ops/vakt/issues
