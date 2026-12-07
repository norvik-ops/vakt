#!/usr/bin/env bash
set -euo pipefail

# Live-Test: Off-Site-Ziel sftp lädt nur hoch, wenn der Host-Schlüssel des
# Servers stimmt. Läuft gegen einen echten SFTP-Server (atmoz/sftp) und das
# rclone, das auch der Scheduler-Container installiert (1.75.x aus Alpine
# v3.24, siehe docker-compose.backup.yml).
#
#   1. richtiger Schlüssel (ssh-keyscan-Form)  → Archiv und .sig liegen auf dem Server
#   2. falscher Schlüssel                     → Verbindung abgelehnt, nichts hochgeladen,
#                                               Meldung „passt nicht"
#   3. kein Schlüssel                         → kein Verbindungsversuch, Meldung mit ssh-keyscan
#
# Ohne den Fix lädt Fall 2 und 3 trotzdem hoch (rclone: „No host key validation
# is being performed") — genau die Lücke, die ein Man-in-the-Middle nutzt.
#
# Braucht Docker und Netz (Image-Pull, apk add). Fehlt Docker, endet der Test
# mit exit 2 und „SKIP" — ausdrücklich KEIN Erfolg.
# Was er NICHT prüft: das Speichern des Schlüssels über die Einstellungen (das
# prüfen backend/internal/admin/backup_dest_test.go und
# frontend/src/modules/settings/pages/Settings.backupDest.test.tsx).

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CRON_SH="${SCRIPT_DIR}/backup-cron.sh"

fail() { echo "FAIL: $1" >&2; exit 1; }
pass() { echo "PASS: $1"; }

if ! command -v docker >/dev/null 2>&1 || ! docker info >/dev/null 2>&1; then
	echo "SKIP: Docker nicht verfügbar — Live-Test nicht gelaufen (kein Erfolg)" >&2
	exit 2
fi

ID="vakt-sftp-hk-$$"
NET="$ID-net"
WORK="$(mktemp -d)"
cleanup() {
	docker rm -f "$ID-sftp" "$ID-run" >/dev/null 2>&1 || true
	docker network rm "$NET" >/dev/null 2>&1 || true
	# Dateien im Arbeitsverzeichnis gehören evtl. root (Container) — im Container löschen.
	docker run --rm -v "$WORK:/w" alpine:3.20 sh -c 'rm -rf /w/* /w/.[!.]*' >/dev/null 2>&1 || true
	rm -rf "$WORK"
}
trap cleanup EXIT

SFTP_PASS="test-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"

docker network create "$NET" >/dev/null
docker run -d --name "$ID-sftp" --network "$NET" --network-alias sftp-target \
	atmoz/sftp:alpine "backup:${SFTP_PASS}:::upload" >/dev/null

# Runner: bash + rclone wie im Scheduler-Container.
docker run -d --name "$ID-run" --network "$NET" -v "$WORK:/work" alpine:3.20 sleep 600 >/dev/null
docker exec "$ID-run" apk add --no-cache --quiet \
	--repository https://dl-cdn.alpinelinux.org/alpine/v3.24/community \
	bash findutils coreutils openssh-keygen 'rclone~1.75' >/dev/null \
	|| fail "apk add im Runner fehlgeschlagen (Netz?)"

# Warten, bis der SFTP-Server seinen Host-Schlüssel hat und lauscht.
for _ in $(seq 1 30); do
	docker exec "$ID-sftp" test -s /etc/ssh/ssh_host_ed25519_key.pub 2>/dev/null && break
	sleep 1
done
REAL_KEY="$(docker exec "$ID-sftp" cut -d' ' -f1,2 /etc/ssh/ssh_host_ed25519_key.pub)"
[ -n "$REAL_KEY" ] || fail "SFTP-Container hat keinen ed25519-Host-Schlüssel"
# Ein anderer, gültiger Schlüssel — wie ihn ein Angreifer dazwischen präsentieren würde.
docker exec "$ID-run" ssh-keygen -q -t ed25519 -N '' -f /tmp/other >/dev/null
WRONG_KEY="$(docker exec "$ID-run" cut -d' ' -f1,2 /tmp/other.pub)"

mkdir -p "$WORK/stubs"
cp "$CRON_SH" "$WORK/stubs/backup-cron.sh"
cat >"$WORK/stubs/backup.sh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
a="$1/vakt-backup-2026-01-01_00-00-00.tar.gz"
head -c 4096 /dev/urandom >"$a"
echo deadbeef >"$a.sig"
STUB
printf '#!/usr/bin/env bash\nexit 0\n' >"$WORK/stubs/backup-verify.sh"

remote_files() {
	docker exec "$ID-sftp" sh -c 'ls /home/backup/upload 2>/dev/null' || true
}
clear_remote() {
	docker exec "$ID-sftp" sh -c 'rm -f /home/backup/upload/*' || true
}
run_cycle() { # $1 = Name, $2 = Host-Schlüssel
	docker exec \
		-e VAKT_BACKUP_DIR="/work/out-$1" -e VAKT_SECRET_KEY= -e VAKT_BACKUP_OFFSITE_CMD= \
		-e VAKT_BACKUP_NOTIFY_CMD="echo \"\$MESSAGE\" > /work/notify-$1.txt" \
		-e BACKUP_DEST_TYPE=sftp -e BACKUP_DEST_HOST=sftp-target -e BACKUP_DEST_PORT=22 \
		-e BACKUP_DEST_USER=backup -e BACKUP_DEST_PASS="$SFTP_PASS" \
		-e BACKUP_DEST_REMOTE_PATH=upload -e BACKUP_DEST_HOST_KEY="$2" \
		"$ID-run" bash -c "cd /work && bash /work/stubs/backup-cron.sh run" >"$WORK/cycle-$1.out" 2>&1 || true
}

# Server muss Verbindungen annehmen, bevor Fall 1 aussagekräftig ist.
for _ in $(seq 1 30); do
	docker exec "$ID-run" sh -c 'nc -z sftp-target 22' >/dev/null 2>&1 && break
	sleep 1
done

# ── 1: richtiger Schlüssel ────────────────────────────────────────────────
clear_remote
run_cycle richtig "sftp-target $REAL_KEY"
FILES="$(remote_files)"
echo "$FILES" | grep -qx 'vakt-backup-2026-01-01_00-00-00.tar.gz' \
	|| fail "richtiger Schlüssel: Archiv fehlt auf dem Server ($(cat "$WORK/cycle-richtig.out"))"
echo "$FILES" | grep -qx 'vakt-backup-2026-01-01_00-00-00.tar.gz.sig' \
	|| fail "richtiger Schlüssel: .sig fehlt auf dem Server"
[ -f "$WORK/notify-richtig.txt" ] && fail "richtiger Schlüssel: Fehlermeldung $(cat "$WORK/notify-richtig.txt")"
pass "richtiger Host-Schlüssel: Archiv und .sig hochgeladen"

# ── 2: falscher Schlüssel ─────────────────────────────────────────────────
clear_remote
run_cycle falsch "$WRONG_KEY"
[ -z "$(remote_files)" ] || fail "falscher Schlüssel: trotzdem hochgeladen ($(remote_files))"
[ -f "$WORK/notify-falsch.txt" ] || fail "falscher Schlüssel: keine Fehlermeldung ($(cat "$WORK/cycle-falsch.out"))"
grep -q "passt nicht" "$WORK/notify-falsch.txt" \
	|| fail "falscher Schlüssel: Meldung nennt den Grund nicht ($(cat "$WORK/notify-falsch.txt"); Log: $(cat "$WORK/cycle-falsch.out"))"
pass "falscher Host-Schlüssel: Upload verweigert, Meldung: passt nicht"

# ── 3: kein Schlüssel ─────────────────────────────────────────────────────
clear_remote
run_cycle fehlt ""
[ -z "$(remote_files)" ] || fail "kein Schlüssel: trotzdem hochgeladen"
grep -q "ssh-keyscan" "$WORK/notify-fehlt.txt" 2>/dev/null \
	|| fail "kein Schlüssel: Meldung nennt ssh-keyscan nicht ($(cat "$WORK/cycle-fehlt.out"))"
pass "kein Host-Schlüssel: Upload verweigert, Meldung erklärt ssh-keyscan"

echo "ALL TESTS PASSED"
