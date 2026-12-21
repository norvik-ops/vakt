# DB-User-Migration: sechealth → vakt

Sehr alte Self-Hosted-Installationen (aus der Zeit vor der Umbenennung SecHealth → Vakt)
haben in PostgreSQL noch die Rolle `sechealth` statt `vakt`. Die heutige
`docker-compose.yml` verbindet `migrate`, `api`, `worker` und den Healthcheck als
Rolle `vakt` (`POSTGRES_USER: vakt`). Eine Datenbank, die nur `sechealth` kennt, startet
mit ihr nicht mehr — die Rolle muss vorher von Hand umbenannt werden.

## Betrifft dich das?

```bash
docker compose exec postgres psql -U sechealth -d vakt -c "\du"
```

Schlägt der Befehl mit „role "sechealth" does not exist“ fehl, ist nichts zu tun.
Listet er `sechealth` und keine Rolle `vakt`, gilt die Anleitung unten.

## Warum Migration 141 das nicht erledigt

Migration 141 benennt `sechealth` in `vakt` um, falls die Rolle existiert. Das gelingt
nur, wenn sich `migrate` dabei als **andere** Rolle verbindet: PostgreSQL verweigert das
Umbenennen der Rolle, mit der man gerade angemeldet ist. Mit der heutigen Compose-Datei
meldet sich `migrate` als `vakt` an — die es in einer solchen Datenbank noch nicht gibt.
Der Weg ist deshalb immer der manuelle.

## Manueller Weg

### Schritt 1 — Backup erstellen

```bash
docker compose exec postgres pg_dump -U sechealth -d vakt --format=custom \
  -f /tmp/vor-umbenennung.dump
docker compose cp postgres:/tmp/vor-umbenennung.dump ./vor-umbenennung.dump
```

### Schritt 2 — Vakt stoppen

```bash
docker compose stop api worker
```

### Schritt 3 — Rolle umbenennen

Im Container erlaubt PostgreSQL Verbindungen über den lokalen Socket ohne Passwort. Eine
vorübergehende zweite Superuser-Rolle übernimmt das Umbenennen und wird danach wieder
entfernt:

```bash
docker compose exec postgres psql -U sechealth -d vakt -c "CREATE ROLE vakt_umbenennung SUPERUSER LOGIN;"
docker compose exec postgres psql -U vakt_umbenennung -d vakt -c "ALTER ROLE sechealth RENAME TO vakt;"
docker compose exec postgres psql -U vakt -d vakt -c "DROP ROLE vakt_umbenennung;"
```

War das Passwort der Rolle als MD5 gespeichert, setzt PostgreSQL es beim Umbenennen
zurück. Deshalb das Passwort aus `POSTGRES_PASSWORD` (`.env`) neu setzen —
interaktiv, damit es in keiner Shell-History landet:

```bash
docker compose exec postgres psql -U vakt -d vakt -c "\password vakt"
```

### Schritt 4 — `.env` anpassen

Steht in `VAKT_DB_URL` noch `sechealth` als Nutzername, auf `vakt` ändern. Das Passwort
bleibt dasselbe. (Die Container nutzen `VAKT_DB_URL` im Compose-Stack nicht, die
Backup-Skripte setzen aber voraus, dass sie gesetzt ist.)

### Schritt 5 — Vakt starten

```bash
docker compose up -d
```

## Rollback

Mit derselben Hilfsrolle zurück umbenennen (`ALTER ROLE vakt RENAME TO sechealth;`),
danach `VAKT_DB_URL` zurücksetzen. Oder das Backup aus Schritt 1 einspielen.

## Helm / Kubernetes

1. `values.yaml` prüfen: `postgresql.auth.username` sollte `vakt` sein.
2. Bestehende Rolle umbenennen wie oben, mit `kubectl exec` in den Postgres-Pod.
3. Helm-Release updaten: `helm upgrade vakt ./helm/vakt`.

## Hintergrund

Die Rolle `sechealth` stammt aus der Zeit vor dem Produkt-Rebrand (SecHealth → Vakt).
`docker-compose.yml` und `docker-compose.dev.yml` verwenden seit v0.6.x `vakt`.
