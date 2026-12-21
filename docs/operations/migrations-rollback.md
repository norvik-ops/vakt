# Runbook: Datenbank-Migration Rollback

Dieses Runbook beschreibt, wie eine fehlerhafte PostgreSQL-Migration behandelt wird.
Vakt verwendet `golang-migrate` mit SQL-Dateien unter `backend/db/migrations/`. Im
Container-Image liegen sie unter `/app/db/migrations`; ausgeführt werden sie vom
Programm `/migrate` im Dienst `migrate`.

> **Vorsicht:** Eine `.down.sql` mit `DROP COLUMN` oder `DROP TABLE` löscht Daten
> endgültig. Der sichere Rückweg nach einem fehlgeschlagenen Upgrade ist der
> Backup-Restore ([`upgrade.md` → Rollback](upgrade.md#rollback)). Dieses Runbook ist
> für den Fall, dass das nicht geht.

---

## Was `/migrate` kann

Das Programm kennt genau zwei Befehle:

| Aufruf | Wirkung |
|---|---|
| `docker compose run --rm migrate` oder `… migrate up` | wendet alle ausstehenden Migrationen an |
| `docker compose run --rm migrate down <n>` | rollt die letzten `n` Migrationen zurück (`n` ≥ 1, Pflicht) |

Alles andere (`version`, `goto`, `force`, `-database`, `-path`) bricht mit
„unbekanntes Kommando“ ab. Den Stand liest man direkt in der Datenbank ab (unten).

---

## Wann ist ein Rollback nötig?

- Eine Migration lief durch, verursacht aber App-Fehler (z.B. falscher Spaltentyp,
  zu restriktives NOT NULL).
- Die App hängt nach einem Upgrade in einem Restart-Loop.
- Eine Migration ist fehlgeschlagen und die Datenbank steht auf „dirty“ (unten).

---

## Vorbedingung: Backup erstellen

**Immer zuerst sichern — vor jeder Rollback-Aktion:**

```bash
VAKT_BACKUP_PASSPHRASE_FILE=/etc/vakt/backup.key ./scripts/backup.sh /backups/vakt
```

Für Produktionsinstanzen: Archiv und `.sig` zusätzlich auf externen Storage kopieren,
bevor es weitergeht.

---

## Aktuellen Migrations-Stand feststellen

```bash
docker compose exec postgres psql -U vakt -d vakt \
  -c "SELECT version, dirty FROM schema_migrations;"
```

`version` ist die Nummer der zuletzt angewendeten Migration (z.B. `276`). Die Tabelle hat
genau eine Zeile. Steht `dirty = true`, ist eine Migration fehlgeschlagen — siehe
„Dirty-Flag bereinigen“.

---

## Rollback um n Schritte

```bash
# 1. App-Dienste anhalten
docker compose stop api worker

# 2. Zurückrollen (normalerweise 1 Schritt)
docker compose run --rm migrate down 1
```

`down` führt die passenden `.down.sql`-Dateien aus und setzt `version` zurück. Das
Image, mit dem `down` läuft, muss die zurückzurollenden Migrationen kennen — also das
**neuere** Image, nicht das ältere.

Danach nicht einfach `docker compose up -d`: Der `migrate`-Dienst läuft dabei zuerst
und wendet die eben zurückgerollten Migrationen sofort wieder an. Entweder vorher in
der `.env` `VAKT_TAG` auf die ältere Version setzen und `docker compose pull`
ausführen ([`upgrade.md` → Rollback](upgrade.md#rollback)), oder erst die Ursache
beheben (neue Version mit korrigierter Migration).

---

## Dirty-Flag bereinigen

Bricht Migration `X` ab, bleibt `schema_migrations` auf `version = X, dirty = true`
stehen, und `/migrate` verweigert jeden weiteren Lauf.

PostgreSQL führt eine Migrationsdatei als eine Transaktion aus; eine fehlgeschlagene
Datei hinterlässt deshalb in der Regel **keine** Teiländerungen. Ausnahme: Dateien mit
`CREATE INDEX CONCURRENTLY` oder eigener Transaktionssteuerung. Prüfen Sie die Datei
`backend/db/migrations/X_*.up.sql` im Repository, bevor Sie das Flag setzen.

1. Ursache aus dem Log lesen: `docker compose logs migrate`
2. Wenn Migration `X` nichts hinterlassen hat, den Stand auf die vorherige Migration
   setzen:
   ```bash
   docker compose exec postgres psql -U vakt -d vakt \
     -c "UPDATE schema_migrations SET version = <X minus 1>, dirty = false;"
   ```
   Nicht `version = X` stehen lassen und nur `dirty = false` setzen: Dann gilt `X`
   als angewendet, obwohl sie es nicht ist, und wird nie nachgeholt.
3. Hat Migration `X` Teile hinterlassen, diese zuerst von Hand entfernen (oder das
   Backup einspielen), dann Schritt 2.
4. Ursache beheben und erneut migrieren: `docker compose up -d`

---

## Backup-Restore als Fallback

Wenn `down` scheitert oder die Daten zu komplex für eine manuelle Reparatur sind:

1. App stoppen: `docker compose stop api worker`
2. Vollständiger Restore: siehe [`backup-restore.md`](backup-restore.md)
3. Passende Version in der `.env` (`VAKT_TAG`) setzen, dann `docker compose up -d`

---

## Nach dem Rollback prüfen

```bash
docker compose exec postgres psql -U vakt -d vakt \
  -c "SELECT version, dirty FROM schema_migrations;"
docker compose logs migrate | tail -5
curl -skL http://localhost/health | jq '.status, .version'
```

Erwartung: `dirty = f`, das `migrate`-Log endet mit `all migrations applied successfully`,
`/health` meldet `ok`.

---

## Was golang-migrate intern trackt

- Tabelle: `schema_migrations` (wird bei der ersten Migration angelegt)
- Spalten: `version BIGINT, dirty BOOLEAN`
- `down 1` setzt `version` auf die vorherige Migration (z.B. 276 → 275)
