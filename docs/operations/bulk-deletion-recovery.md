# Runbook: Bulk-Deletion Recovery

Dieses Runbook beschreibt, wie nach einer versehentlichen Massen-Löschung von Datensätzen
vorgegangen wird. Typische Szenarien: falsches SQL direkt in der Datenbank, eine
fehlerhafte Migration, ein versehentlich gelöschter Bestand in der Oberfläche.

Alle SQL-Befehle unten laufen im Datenbank-Container:

```bash
docker compose exec postgres psql -U vakt -d vakt
```

---

## Erkennung

### Welche Tabellen sind typischerweise betroffen?

| Bereich | Tabelle | Inhalt |
|-------|---------|-----|
| Vakt Comply | `ck_controls` | Compliance-Controls |
| Vakt Comply | `ck_evidence` | Audit-Evidenz-Einträge |
| Vakt Comply | `ck_risks` | Risikoregister |
| Vakt Comply | `ck_incidents` | Incident-Register |
| Asset-Inventar | `vb_assets` | Assets |

Die Comply-Tabellen löschen **hart**: Es gibt keine `deleted_at`-Spalte, gelöschte
Zeilen sind nur aus einem Backup zurückzuholen. Viele abhängige Zeilen (zum Beispiel
Evidenz zu einem Control) werden per Fremdschlüssel mitgelöscht.

### Zeilenanzahl prüfen

```sql
SELECT COUNT(*) FROM ck_controls;
SELECT COUNT(*) FROM ck_evidence;
SELECT COUNT(*) FROM ck_risks;
SELECT COUNT(*) FROM ck_incidents;
```

Baseline-Werte kennen Sie aus dem letzten Restore-Test oder einem früheren Stand.

### Audit-Log auf Löschungen prüfen

```sql
SELECT id, action, resource_type, resource_id, resource_name,
       user_email, org_id, created_at
FROM audit_log
WHERE action = 'delete'
  AND created_at > NOW() - INTERVAL '24 hours'
ORDER BY created_at DESC
LIMIT 50;
```

Das Audit-Log erfasst Löschungen über die Anwendung. Löschungen per SQL direkt in der
Datenbank erscheinen dort nicht. Ist `VAKT_AUDIT_SYSLOG_ADDR` gesetzt, gehen die
Audit-Einträge zusätzlich an Ihren Syslog-Server.

---

## Recovery-Strategie

> **Vor jeder Aktion:** aktuelles Backup erstellen
> (`./scripts/backup.sh /backups/vakt`). Es hält den Zustand fest, auch wenn er schon
> beschädigt ist — falls die Recovery selbst etwas falsch macht.

### Option A: Vollständiger Restore aus Backup

Bei großflächiger Löschung die sicherste Option. **Alle Änderungen seit dem Backup
gehen dabei verloren**, auch die richtigen.

```bash
docker compose stop api worker
./scripts/restore.sh /backups/vakt/vakt-backup-<DATUM>.tar.gz   # Details: backup-restore.md
docker compose up -d
```

### Option B: Partieller Recovery (bei isolierter Löschung)

Ziel: Nur die gelöschten Zeilen einer Tabelle zurückholen, ohne die ganze Datenbank
zurückzurollen. Voraussetzung: Das Backup stammt von derselben Vakt-Version wie die
laufende Instanz (sonst passen die Spalten nicht zusammen).

**Schritt 1 — Backup in eine Wiederherstellungs-Datenbank einspielen:**

```bash
mkdir -p /tmp/vakt-recovery && chmod 700 /tmp/vakt-recovery
tar -xzf /backups/vakt/vakt-backup-<DATUM>.tar.gz -C /tmp/vakt-recovery ./db.pgdump.gpg
gpg --output /tmp/vakt-recovery/db.pgdump --decrypt /tmp/vakt-recovery/db.pgdump.gpg   # Backup-Passphrase

docker compose exec postgres createdb -U vakt vakt_recovery
docker compose exec -T postgres pg_restore -U vakt -d vakt_recovery --no-owner \
  < /tmp/vakt-recovery/db.pgdump
```

**Schritt 2 — Spaltenliste ermitteln:**

Einige Tabellen haben berechnete Spalten (`ck_controls` zum Beispiel), in die man nicht
schreiben darf. Deshalb mit einer ausdrücklichen Spaltenliste arbeiten:

```bash
docker compose exec postgres psql -U vakt -d vakt -tA -c \
  "SELECT string_agg(quote_ident(column_name), ', ' ORDER BY ordinal_position)
   FROM information_schema.columns
   WHERE table_schema = 'public' AND table_name = 'ck_controls' AND is_generated = 'NEVER';"
```

Die Ausgabe ist `<spaltenliste>` in den beiden nächsten Schritten.

**Schritt 3 — Betroffene Zeilen aus der Wiederherstellungs-Datenbank exportieren:**

PostgreSQL kann nicht in einer Abfrage zwei Datenbanken verbinden. Die Zeilen gehen
deshalb über eine CSV-Datei im Container:

```bash
docker compose exec postgres psql -U vakt -d vakt_recovery -c \
  "COPY (SELECT <spaltenliste> FROM ck_controls WHERE org_id = '<betroffene_org_id>') TO '/tmp/rec_controls.csv' CSV"
```

**Schritt 4 — Fehlende Zeilen in die laufende Datenbank zurückkopieren:**

```bash
docker compose exec postgres psql -U vakt -d vakt -c "
BEGIN;
CREATE TEMP TABLE rec_controls (LIKE ck_controls);
COPY rec_controls (<spaltenliste>) FROM '/tmp/rec_controls.csv' CSV;
INSERT INTO ck_controls (<spaltenliste>)
  SELECT <spaltenliste> FROM rec_controls r
  WHERE NOT EXISTS (SELECT 1 FROM ck_controls p WHERE p.id = r.id);
COMMIT;"
```

Wurden abhängige Zeilen mitgelöscht (Evidenz, Verknüpfungen), Schritt 2 bis 4 für diese
Tabellen wiederholen — erst die übergeordnete Tabelle, dann die abhängigen.

**Schritt 5 — Aufräumen:**

```bash
# Entfernt NUR die Wiederherstellungs-Datenbank und die Hilfsdateien,
# nicht die Datenbank "vakt".
docker compose exec postgres dropdb -U vakt vakt_recovery
docker compose exec postgres rm -f /tmp/rec_controls.csv
shred -u /tmp/vakt-recovery/db.pgdump && rm -rf /tmp/vakt-recovery
```

---

## Verifizierungs-Queries nach Recovery

```sql
-- Zeilenanzahl nach Recovery (sollte der Baseline entsprechen)
SELECT COUNT(*) FROM ck_controls WHERE org_id = '<betroffene_org_id>';
SELECT COUNT(*) FROM ck_evidence WHERE org_id = '<betroffene_org_id>';

-- Zuletzt angelegte Einträge sichtbar?
SELECT id, created_at FROM ck_controls
WHERE org_id = '<betroffene_org_id>'
ORDER BY created_at DESC
LIMIT 10;
```

Danach in der Oberfläche prüfen, ob die Einträge wieder erscheinen.

---

## Mehrere Organisationen in einer Instanz

Jede Organisation hat ihre eigene `org_id`. Laufen mehrere Organisationen in einer
Instanz, **darf Recovery-SQL niemals ohne `org_id`-Filter ausgeführt werden**.

**Betroffene Org-ID identifizieren:**

```sql
SELECT id, name, slug FROM organizations WHERE slug = '<org-slug>';
```

**Alle Recovery-Queries immer mit org_id-Filter:**

```sql
-- KORREKT
SELECT * FROM ck_controls WHERE org_id = '<org_id>';

-- FALSCH — betrifft alle Organisationen
SELECT * FROM ck_controls;
```

---

## Prävention

1. **Regelmäßige automatische Backups** mit `scripts/backup-cron.sh` und Off-Site-Kopie
   (siehe [`backup-restore.md`](backup-restore.md)). Je häufiger, desto weniger geht bei
   Option A verloren.
2. **Audit-Einträge extern sichern:** `VAKT_AUDIT_SYSLOG_ADDR=<syslog-host>:514` schickt
   jeden Audit-Eintrag zusätzlich an Ihren Syslog-Server.
3. **Direkten Datenbank-Zugriff beschränken:** Massen-Löschungen passieren am häufigsten
   per SQL. Wer `psql` im Container benutzt, arbeitet immer mit `org_id`-Filter und in
   einer Transaktion (`BEGIN; … ROLLBACK;` zum Ausprobieren).
