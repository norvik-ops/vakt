#!/usr/bin/env bash
set -euo pipefail

# S89-4 test: verifies backup-cron.sh retention + failure-notification logic
# without a database.
#   1. prune deletes archives older than the retention window and keeps recent ones.
#   2. a failed backup run triggers the notification hook.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CRON_SH="${SCRIPT_DIR}/backup-cron.sh"

fail() { echo "FAIL: $1" >&2; exit 1; }
pass() { echo "PASS: $1"; }

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# ── 1: retention ──────────────────────────────────────────────────────────
BDIR="$WORK/backups"
mkdir -p "$BDIR"

# Old archive + sig (40 days) — should be pruned with a 30-day window.
touch -d '40 days ago' "$BDIR/vakt-backup-old.tar.gz" "$BDIR/vakt-backup-old.tar.gz.sig"
# Recent archive + sig (2 days) — should be kept.
touch -d '2 days ago' "$BDIR/vakt-backup-new.tar.gz" "$BDIR/vakt-backup-new.tar.gz.sig"
# Unrelated file — must never be touched.
touch -d '40 days ago' "$BDIR/keep-me.txt"

VAKT_BACKUP_DIR="$BDIR" VAKT_BACKUP_RETENTION_DAYS=30 bash "$CRON_SH" prune >/dev/null

[ ! -f "$BDIR/vakt-backup-old.tar.gz" ]     || fail "old archive not pruned"
[ ! -f "$BDIR/vakt-backup-old.tar.gz.sig" ] || fail "old sig not pruned"
[ -f "$BDIR/vakt-backup-new.tar.gz" ]       || fail "recent archive wrongly pruned"
[ -f "$BDIR/vakt-backup-new.tar.gz.sig" ]   || fail "recent sig wrongly pruned"
[ -f "$BDIR/keep-me.txt" ]                  || fail "unrelated file wrongly deleted"
pass "retention prunes old archives, keeps recent + unrelated files"

# ── 2: failure notification ───────────────────────────────────────────────
# Run the full cycle with NO database configured so backup.sh fails; assert the
# notification hook fires. Run in a clean CWD so no real .env is sourced.
MARKER="$WORK/notified.txt"
set +e
(
	cd "$WORK"
	VAKT_BACKUP_DIR="$WORK/out" \
	VAKT_BACKUP_NOTIFY_CMD="echo \"\$MESSAGE\" > '$MARKER'" \
	VAKT_DB_URL="" VAKT_SECRET_KEY="" \
	bash "$CRON_SH" run >/dev/null 2>&1
)
RC=$?
set -e
[ "$RC" -ne 0 ] || fail "cycle should fail when backup.sh cannot run"
[ -f "$MARKER" ] || fail "failure did not trigger the notification hook"
grep -q "backup.sh failed" "$MARKER" || fail "notification message missing"
pass "failed backup triggers notification hook"

# ── 3: Off-Site-Push lädt Archiv UND Signatur hoch (Kernweg 4) ───────────
# restore.sh verweigert ein Archiv ohne daneben liegende .sig. Ein geführtes
# Off-Site-Ziel, das nur das Archiv hochlädt, erzeugt also eine Kopie, die sich
# nicht wiederherstellen lässt (live belegt 2026-12-06: sftp-Ziel enthielt nur
# vakt-backup-*.tar.gz, restore.sh brach mit "Signature file not found" ab).
# Der Test fährt den echten Zyklus aus backup-cron.sh — backup.sh und
# backup-verify.sh sind Stubs, curl und rclone sind Attrappen, die ihre
# Argumente protokollieren. Kein Netz, keine Datenbank.
STUBS="$WORK/stubs"
FAKEBIN="$WORK/fakebin"
mkdir -p "$STUBS" "$FAKEBIN"
cp "$CRON_SH" "$STUBS/backup-cron.sh"
cat >"$STUBS/backup.sh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
a="$1/vakt-backup-2026-01-01_00-00-00.tar.gz"
head -c 4096 /dev/urandom >"$a"
echo deadbeef >"$a.sig"
STUB
printf '#!/usr/bin/env bash\nexit 0\n' >"$STUBS/backup-verify.sh"
cat >"$FAKEBIN/curl" <<'STUB'
#!/usr/bin/env bash
echo "curl $*" >>"$OFFSITE_LOG"
STUB
cat >"$FAKEBIN/rclone" <<'STUB'
#!/usr/bin/env bash
if [ "$1" = "obscure" ]; then echo obscured; exit 0; fi
echo "rclone $*" >>"$OFFSITE_LOG"
# Für sftp: den Inhalt der known_hosts-Datei mitschreiben, die rclone bekäme.
if [ -n "${RCLONE_SFTP_KNOWN_HOSTS_FILE:-}" ]; then
	echo "known_hosts: $(cat "$RCLONE_SFTP_KNOWN_HOSTS_FILE")" >>"$OFFSITE_LOG"
fi
STUB
chmod +x "$FAKEBIN/curl" "$FAKEBIN/rclone"

# Ein gültig aussehender ed25519-Schlüssel (nur Format, kein Server dahinter).
TEST_HOST_KEY="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
for dtype in nextcloud s3 sftp; do
	OUT="$WORK/out-$dtype"
	LOG="$WORK/offsite-$dtype.log"
	: >"$LOG"
	(
		cd "$WORK"
		PATH="$FAKEBIN:$PATH" OFFSITE_LOG="$LOG" \
		VAKT_BACKUP_DIR="$OUT" VAKT_SECRET_KEY="" VAKT_BACKUP_OFFSITE_CMD="" \
		BACKUP_DEST_TYPE="$dtype" BACKUP_DEST_URL="https://cloud.invalid/remote.php/dav/files/u" \
		BACKUP_DEST_USER=u BACKUP_DEST_PASS=p BACKUP_DEST_REMOTE_PATH=/vakt \
		BACKUP_DEST_BUCKET=b BACKUP_DEST_PREFIX=vakt BACKUP_DEST_HOST=sftp.invalid \
		BACKUP_DEST_HOST_KEY="$TEST_HOST_KEY" \
		bash "$STUBS/backup-cron.sh" run >"$WORK/cycle-$dtype.out" 2>&1
	) || fail "$dtype: Zyklus endete mit Fehler: $(cat "$WORK/cycle-$dtype.out")"
	grep -q "ERROR" "$WORK/cycle-$dtype.out" && fail "$dtype: Zyklus meldete einen Fehler: $(cat "$WORK/cycle-$dtype.out")"
	ARCH="$OUT/vakt-backup-2026-01-01_00-00-00.tar.gz"
	tr ' ' '\n' <"$LOG" | grep -qxF -- "$ARCH" || fail "$dtype: Archiv wurde nicht hochgeladen ($(cat "$LOG"))"
	tr ' ' '\n' <"$LOG" | grep -qxF -- "$ARCH.sig" || fail "$dtype: Signatur (.sig) wurde nicht hochgeladen — Off-Site-Kopie wäre nicht wiederherstellbar ($(cat "$LOG"))"
	pass "$dtype: Off-Site-Push lädt Archiv und .sig hoch"
done

# ── 4: Scheduler-Container bringt rclone mit (Kernweg 4) ─────────────────
# Die geführten Ziele s3 und sftp rufen rclone. Das Image postgres:16-alpine hat
# es nicht; fehlt es im apk-add des Entrypoints, scheitert jeder Push mit
# "rclone: command not found" (live belegt 2026-12-06). Geprüft wird auch, dass
# der Start-Check rclone verlangt — sonst fällt das Fehlen erst um 02:00 auf.
COMPOSE_BACKUP="${SCRIPT_DIR}/../docker-compose.backup.yml"
# Fortsetzungszeilen (Backslash am Zeilenende) zu einer logischen Zeile verbinden.
APK_LINE="$(awk '/\\$/ { sub(/\\$/, ""); printf "%s", $0; next } { print }' "$COMPOSE_BACKUP" \
	| grep -E 'apk add' | grep -vE '^[[:space:]]*#' | head -1)"
[ -n "$APK_LINE" ] || fail "docker-compose.backup.yml: keine apk-add-Zeile gefunden"
echo "$APK_LINE" | grep -qE "(^|[[:space:]'\"])rclone([~=<>'\"]|[[:space:]]|;|$)" \
	|| fail "docker-compose.backup.yml: apk add installiert kein rclone ($APK_LINE)"
echo "$APK_LINE" | grep -qE 'rclone[~=][0-9]' \
	|| fail "docker-compose.backup.yml: rclone ohne Versions-Pin ($APK_LINE)"
grep -E 'for t in ' "$COMPOSE_BACKUP" | grep -qw rclone \
	|| fail "docker-compose.backup.yml: Start-Check prüft rclone nicht"
pass "Scheduler-Container installiert rclone (gepinnt) und prüft es beim Start"

# ── 5: SFTP nur mit festgelegtem Host-Schlüssel ─────────────────────────
# Ohne Host-Schlüssel prüft rclone den SFTP-Server nicht ("No host key
# validation is being performed") — wer sich dazwischenschaltet, bekommt das
# Passwort. backup-cron.sh lädt deshalb ohne Schlüssel NICHTS hoch und meldet,
# wie man ihn ermittelt. Mit Schlüssel bekommt rclone eine known_hosts-Datei,
# deren Zeile Host, Port und Schlüssel festlegt. Ob rclone einen falschen
# Schlüssel tatsächlich ablehnt, prüft scripts/backup_sftp_hostkey_test.sh
# gegen einen echten SFTP-Container.
run_sftp() { # $1 = Name, weitere Argumente = zusätzliche Umgebung
	local name="$1"; shift
	OUT="$WORK/out-sftp-$name"; LOG="$WORK/offsite-sftp-$name.log"; MARK="$WORK/notify-sftp-$name.txt"
	: >"$LOG"; rm -f "$MARK"
	(
		cd "$WORK"
		env PATH="$FAKEBIN:$PATH" OFFSITE_LOG="$LOG" \
		VAKT_BACKUP_DIR="$OUT" VAKT_SECRET_KEY="" VAKT_BACKUP_OFFSITE_CMD="" \
		VAKT_BACKUP_NOTIFY_CMD="echo \"\$MESSAGE\" > '$MARK'" \
		BACKUP_DEST_TYPE=sftp BACKUP_DEST_HOST=sftp.invalid BACKUP_DEST_USER=u BACKUP_DEST_PASS=p \
		BACKUP_DEST_REMOTE_PATH=/vakt "$@" \
		bash "$STUBS/backup-cron.sh" run >"$WORK/cycle-sftp-$name.out" 2>&1
	) || true
}

run_sftp ohne-schluessel BACKUP_DEST_HOST_KEY=
grep -q "^rclone copy" "$LOG" && fail "sftp ohne Host-Schlüssel: Upload lief trotzdem ($(cat "$LOG"))"
[ -f "$MARK" ] || fail "sftp ohne Host-Schlüssel: keine Fehlermeldung an den Benachrichtigungs-Hook"
grep -q "Host-Schlüssel" "$MARK" || fail "sftp ohne Host-Schlüssel: Meldung nennt den Grund nicht ($(cat "$MARK"))"
grep -q "ssh-keyscan" "$MARK" || fail "sftp ohne Host-Schlüssel: Meldung nennt den Weg (ssh-keyscan) nicht ($(cat "$MARK"))"
pass "sftp ohne Host-Schlüssel: kein Upload, Meldung erklärt ssh-keyscan"

run_sftp unsinn "BACKUP_DEST_HOST_KEY=SHA256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU"
grep -q "^rclone copy" "$LOG" && fail "sftp mit Fingerprint statt Schlüssel: Upload lief trotzdem"
grep -q "Host-Schlüssel" "$MARK" || fail "sftp mit Fingerprint: Meldung nennt den Grund nicht"
pass "sftp mit Fingerprint statt Schlüssel: kein Upload"

run_sftp port22 "BACKUP_DEST_HOST_KEY=sftp.invalid $TEST_HOST_KEY"
grep -q "^rclone copy" "$LOG" || fail "sftp mit Host-Schlüssel: kein Upload ($(cat "$WORK/cycle-sftp-port22.out"))"
grep -qxF "known_hosts: sftp.invalid $TEST_HOST_KEY" "$LOG" \
	|| fail "sftp: known_hosts-Zeile falsch ($(grep known_hosts "$LOG" | head -1))"
[ -f "$MARK" ] && fail "sftp mit Host-Schlüssel meldete einen Fehler: $(cat "$MARK")"
pass "sftp mit Host-Schlüssel: rclone bekommt known_hosts mit Host und Schlüssel"

run_sftp port2222 BACKUP_DEST_PORT=2222 "BACKUP_DEST_HOST_KEY=$TEST_HOST_KEY"
grep -qxF "known_hosts: [sftp.invalid]:2222 $TEST_HOST_KEY" "$LOG" \
	|| fail "sftp Port 2222: known_hosts-Zeile falsch ($(grep known_hosts "$LOG" | head -1))"
pass "sftp mit anderem Port: known_hosts-Zeile [host]:port"

# ── 6: Einstellungen aus der Oberfläche — richtiger Host, laute Warnung ──
# Der Default-Host war vakt-api; den Dienst gibt es in docker-compose.yml nicht
# (er heißt api, kein Alias). curl scheiterte still, die in der Oberfläche
# gesetzte Aufbewahrung, Passphrase und das Off-Site-Ziel griffen nie.
# a) statisch: der Host im Default ist ein Dienst aus docker-compose.yml.
COMPOSE_MAIN="${SCRIPT_DIR}/../docker-compose.yml"
DEFAULT_HOST="$(sed -n 's|.*VAKT_INTERNAL_API_URL:-http://\([^:/}]*\).*|\1|p' "$CRON_SH" | head -1)"
[ -n "$DEFAULT_HOST" ] || fail "backup-cron.sh: Default von VAKT_INTERNAL_API_URL nicht gefunden"
grep -qxE "  ${DEFAULT_HOST}:" "$COMPOSE_MAIN" \
	|| fail "backup-cron.sh: Default-Host '$DEFAULT_HOST' ist kein Dienst in docker-compose.yml"
pass "Default-Host '$DEFAULT_HOST' ist ein Dienst in docker-compose.yml"

# b) Laufzeit: ohne gesetzte URL fragt das Skript http://api:8081 an, und ein
# gescheiterter Abruf landet als WARNUNG im Log — der Lauf selbst geht weiter.
APIBIN="$WORK/apibin"
mkdir -p "$APIBIN"
cat >"$APIBIN/curl" <<'STUB'
#!/usr/bin/env bash
echo "$*" >>"$API_LOG"
exit 6
STUB
chmod +x "$APIBIN/curl"
API_LOG="$WORK/api.log"
: >"$API_LOG"
(
	cd "$WORK"
	env -u VAKT_INTERNAL_API_URL PATH="$APIBIN:$PATH" API_LOG="$API_LOG" \
	VAKT_SECRET_KEY=test-key VAKT_BACKUP_DIR="$WORK/out-api" \
	bash "$CRON_SH" prune >"$WORK/api.out" 2>&1
) || fail "gescheiterter Einstellungs-Abruf darf den Lauf nicht abbrechen: $(cat "$WORK/api.out")"
grep -q "http://api:8081/api/v1/internal/backup-config" "$API_LOG" \
	|| fail "Einstellungen nicht unter http://api:8081 angefragt ($(cat "$API_LOG"))"
grep -q "WARNUNG: Backup-Einstellungen unter http://api:8081 nicht abrufbar" "$WORK/api.out" \
	|| fail "gescheiterter Einstellungs-Abruf bleibt still ($(cat "$WORK/api.out"))"
pass "Einstellungen werden unter http://api:8081 angefragt; Fehlschlag wird als WARNUNG geloggt"

echo "ALL TESTS PASSED"
