#!/usr/bin/env bash
set -euo pipefail

# S89-4: Backup automation wrapper. Runs backup.sh, verifies the result, pushes
# off-site (opt-in, customer-configured), prunes old archives by retention, and
# notifies on any failure. Intended to be invoked by a scheduler (host cron or
# the optional docker-compose.backup.yml service).
#
# Configuration (env):
#   VAKT_BACKUP_DIR              target dir for archives          (default /backups/vakt)
#   VAKT_BACKUP_RETENTION_DAYS   delete archives older than N days (default 30)
#   VAKT_BACKUP_OFFSITE_CMD      opt-in off-site push command; runs with $ARCHIVE
#                                and $SIG set. Customer-configured, NO Norvik target.
#                                e.g. 'aws s3 cp "$ARCHIVE" s3://my-bucket/ && aws s3 cp "$SIG" s3://my-bucket/'
#   VAKT_BACKUP_NOTIFY_WEBHOOK   POST a JSON {text} here on failure (your own endpoint)
#   BACKUP_DEST_*                guided off-site destination (nextcloud/s3/sftp/custom),
#                                usually loaded from the API (settings); sftp needs
#                                BACKUP_DEST_HOST_KEY (server public key) — see _run_offsite
#   VAKT_BACKUP_NOTIFY_CMD       generic failure hook; runs with $MESSAGE set
#   VAKT_INTERNAL_API_URL        URL of the API's internal port      (default http://api:8081)
#                                "api" is the service name in docker-compose.yml.
#                                Override when backup-cron runs outside the Docker network.
#
# Subcommands:
#   (default)  run the full cycle: backup → verify → off-site → prune
#   prune      run retention only (used by tests)

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BACKUP_DIR="${VAKT_BACKUP_DIR:-/backups/vakt}"
RETENTION_DAYS="${VAKT_BACKUP_RETENTION_DAYS:-30}"

# Load config overrides from the Vakt API (if available). Env vars take
# precedence only when explicitly set; API values fill unset slots.
# ponytail: best-effort curl, never blocks the backup cycle — but a failed
# fetch is logged loudly: until 2026-12 the default host (vakt-api) did not
# exist in the compose stack, the fetch failed silently and every setting made
# in the UI (retention, passphrase, off-site target) was ignored without a trace.
_load_api_config() {
	local api_url="${VAKT_INTERNAL_API_URL:-http://api:8081}"
	local secret="${VAKT_SECRET_KEY:-}"
	if [ -z "$secret" ]; then
		echo "→ [backup-cron] WARNUNG: VAKT_SECRET_KEY fehlt — Backup-Einstellungen aus der Oberfläche werden nicht geladen, es gelten nur die Werte aus der Umgebung (.env)" >&2
		return 0
	fi
	local resp
	if ! resp=$(curl -fsS -m 5 \
		-H "Authorization: Bearer ${secret}" \
		"${api_url}/api/v1/internal/backup-config" 2>/dev/null); then
		echo "→ [backup-cron] WARNUNG: Backup-Einstellungen unter ${api_url} nicht abrufbar — Aufbewahrung, Passphrase und Off-Site-Ziel aus der Oberfläche greifen NICHT, es gelten nur die Werte aus der Umgebung (.env). VAKT_INTERNAL_API_URL prüfen." >&2
		return 0
	fi

	_api_val() { printf '%s' "$resp" | grep -o "\"$1\":\"[^\"]*\"" | cut -d'"' -f4; }
	_api_int() { printf '%s' "$resp" | grep -o "\"$1\":[0-9]*" | cut -d':' -f2; }

	local v
	v=$(_api_val "schedule");        [ -n "$v" ] && export VAKT_BACKUP_SCHEDULE="${VAKT_BACKUP_SCHEDULE:-$v}"
	v=$(_api_int "retention_days");  [ -n "$v" ] && [ "$v" -gt 0 ] && RETENTION_DAYS="${v}"
	v=$(_api_val "passphrase");      [ -n "$v" ] && export VAKT_BACKUP_PASSPHRASE="${VAKT_BACKUP_PASSPHRASE:-$v}"
	v=$(_api_val "notify_webhook");  [ -n "$v" ] && export VAKT_BACKUP_NOTIFY_WEBHOOK="${VAKT_BACKUP_NOTIFY_WEBHOOK:-$v}"
	v=$(_api_val "offsite_cmd");     [ -n "$v" ] && export VAKT_BACKUP_OFFSITE_CMD="${VAKT_BACKUP_OFFSITE_CMD:-$v}"
	v=$(_api_val "notify_cmd");      [ -n "$v" ] && export VAKT_BACKUP_NOTIFY_CMD="${VAKT_BACKUP_NOTIFY_CMD:-$v}"
	# Guided backup destination (migration 232)
	v=$(_api_val "backup_dest_type");         [ -n "$v" ] && export BACKUP_DEST_TYPE="${BACKUP_DEST_TYPE:-$v}"
	v=$(_api_val "backup_dest_url");          [ -n "$v" ] && export BACKUP_DEST_URL="${BACKUP_DEST_URL:-$v}"
	v=$(_api_val "backup_dest_user");         [ -n "$v" ] && export BACKUP_DEST_USER="${BACKUP_DEST_USER:-$v}"
	v=$(_api_val "backup_dest_pass");         [ -n "$v" ] && export BACKUP_DEST_PASS="${BACKUP_DEST_PASS:-$v}"
	v=$(_api_val "backup_dest_remote_path");  [ -n "$v" ] && export BACKUP_DEST_REMOTE_PATH="${BACKUP_DEST_REMOTE_PATH:-$v}"
	v=$(_api_val "backup_dest_endpoint");     [ -n "$v" ] && export BACKUP_DEST_ENDPOINT="${BACKUP_DEST_ENDPOINT:-$v}"
	v=$(_api_val "backup_dest_bucket");       [ -n "$v" ] && export BACKUP_DEST_BUCKET="${BACKUP_DEST_BUCKET:-$v}"
	v=$(_api_val "backup_dest_prefix");       [ -n "$v" ] && export BACKUP_DEST_PREFIX="${BACKUP_DEST_PREFIX:-$v}"
	v=$(_api_val "backup_dest_access_key");   [ -n "$v" ] && export BACKUP_DEST_ACCESS_KEY="${BACKUP_DEST_ACCESS_KEY:-$v}"
	v=$(_api_val "backup_dest_secret_key");   [ -n "$v" ] && export BACKUP_DEST_SECRET_KEY="${BACKUP_DEST_SECRET_KEY:-$v}"
	v=$(_api_val "backup_dest_host");         [ -n "$v" ] && export BACKUP_DEST_HOST="${BACKUP_DEST_HOST:-$v}"
	v=$(_api_int "backup_dest_port");         [ -n "$v" ] && [ "$v" -gt 0 ] && export BACKUP_DEST_PORT="${BACKUP_DEST_PORT:-$v}"
	v=$(_api_val "backup_dest_host_key");     [ -n "$v" ] && export BACKUP_DEST_HOST_KEY="${BACKUP_DEST_HOST_KEY:-$v}"
	v=$(_api_val "backup_dest_cmd");          [ -n "$v" ] && export BACKUP_DEST_CMD="${BACKUP_DEST_CMD:-$v}"
	echo "→ [backup-cron] config loaded from API"
}
_load_api_config

# _sftp_known_hosts_line: build the known_hosts line rclone verifies the SFTP
# server against. Input: BACKUP_DEST_HOST_KEY — a bare public key
# ("ssh-ed25519 AAAA…") or an ssh-keyscan/known_hosts line ("host ssh-ed25519
# AAAA…"); empty and "#" lines are ignored, exactly one key must remain. The
# host pattern is always rebuilt from BACKUP_DEST_HOST/PORT so a pasted line for
# another name cannot widen the pin. Prints the line, or returns 1.
_sftp_known_hosts_line() {
	local key host port
	key=$(printf '%s\n' "${BACKUP_DEST_HOST_KEY:-}" | awk '
		/^[[:space:]]*(#|$)/ { next }
		{ for (i = 1; i < NF; i++) if ($i ~ /^(ssh-|ecdsa-sha2-|sk-)/) { k = $i " " $(i+1); n++; break } }
		END { if (n != 1) exit 1; print k }') || return 1
	[ -n "$key" ] || return 1
	host="${BACKUP_DEST_HOST:-}"
	port="${BACKUP_DEST_PORT:-22}"
	[ -n "$host" ] || return 1
	if [ "$port" = "22" ]; then
		printf '%s %s\n' "$host" "$key"
	else
		printf '[%s]:%s %s\n' "$host" "$port" "$key"
	fi
}

# OFFSITE_ERROR: reason for the last _run_offsite failure, appended to the
# failure notification so the admin reads the cause, not just "failed".
OFFSITE_ERROR=""
SFTP_HOST_KEY_HELP="Host-Schlüssel ermitteln: ssh-keyscan -t ed25519 -p <port> <host>, die Zeile mit der Angabe des Anbieters abgleichen und in den Einstellungen (Backup-Ziel → Host-Schlüssel) bzw. als BACKUP_DEST_HOST_KEY eintragen"

# _run_offsite: push $1 (archive path) AND its signature ${1}.sig to the
# configured destination. restore.sh refuses an archive without the .sig next
# to it, so an off-site copy without the signature cannot be restored — the
# guided types used to upload only the archive (Kernweg 4, live belegt
# 2026-12-06). Each file must arrive; the first failure fails the push.
# Guided types (nextcloud/s3/sftp) call curl/rclone directly — no eval.
# "custom" and legacy VAKT_BACKUP_OFFSITE_CMD use bash -c (admin choice) and
# get both paths as $ARCHIVE and $SIG.
_run_offsite() {
	local archive="$1"
	local dtype="${BACKUP_DEST_TYPE:-none}"
	local f

	case "$dtype" in
	nextcloud)
		local base="${BACKUP_DEST_URL:-}"
		base="${base%/}"
		local rdir="${BACKUP_DEST_REMOTE_PATH:-}"
		rdir="${rdir%/}"
		local BACKUP_DEST_USER="${BACKUP_DEST_USER:-}" BACKUP_DEST_PASS="${BACKUP_DEST_PASS:-}"
		for f in "$archive" "${archive}.sig"; do
			curl -fsS -m 300 --upload-file "$f" \
				-u "${BACKUP_DEST_USER}:${BACKUP_DEST_PASS}" \
				"${base}${rdir}/$(basename "$f")" || return 1
		done
		;;
	s3)
		for f in "$archive" "${archive}.sig"; do
			RCLONE_S3_PROVIDER="${RCLONE_S3_PROVIDER:-Other}" \
			RCLONE_S3_ACCESS_KEY_ID="${BACKUP_DEST_ACCESS_KEY:-}" \
			RCLONE_S3_SECRET_ACCESS_KEY="${BACKUP_DEST_SECRET_KEY:-}" \
			RCLONE_S3_ENDPOINT="${BACKUP_DEST_ENDPOINT:-}" \
			rclone copy "$f" ":s3:${BACKUP_DEST_BUCKET:-}/${BACKUP_DEST_PREFIX:-}" || return 1
		done
		;;
	sftp)
		# Host-Key-Pinning ist Pflicht: ohne known_hosts prüft rclone den
		# Server nicht ("No host key validation is being performed"), und ein
		# Man-in-the-Middle bekommt das Passwort. Kein Schlüssel = kein Upload,
		# kein Rückfall auf ungeprüft.
		if [ -z "${BACKUP_DEST_HOST_KEY:-}" ]; then
			OFFSITE_ERROR="sftp: Host-Schlüssel des Servers fehlt — ohne ihn lädt Vakt nichts hoch (Server wäre ungeprüft). ${SFTP_HOST_KEY_HELP}"
			echo "ERROR: $OFFSITE_ERROR" >&2
			return 1
		fi
		local khline khfile obscured out
		if ! khline=$(_sftp_known_hosts_line); then
			OFFSITE_ERROR="sftp: Host-Schlüssel ist kein gültiger öffentlicher SSH-Schlüssel (ein SHA256-Fingerprint reicht nicht, rclone braucht den Schlüssel selbst). ${SFTP_HOST_KEY_HELP}"
			echo "ERROR: $OFFSITE_ERROR" >&2
			return 1
		fi
		# Nur den Algorithmus des festgelegten Schlüssels aushandeln. Sonst
		# bietet ein Server mit mehreren Host-Schlüsseln (ed25519 + rsa) evtl.
		# den anderen an, und rclone lehnt trotz richtigem Schlüssel mit
		# "knownhosts: key mismatch" ab (gemessen mit atmoz/sftp, rclone 1.75).
		local ktype algos
		ktype=$(printf '%s' "$khline" | awk '{print $2}')
		case "$ktype" in
		ssh-rsa) algos="rsa-sha2-512 rsa-sha2-256 ssh-rsa" ;;
		*) algos="$ktype" ;;
		esac
		khfile=$(mktemp) || return 1
		printf '%s\n' "$khline" >"$khfile"
		obscured=$(rclone obscure "${BACKUP_DEST_PASS:-}") || { rm -f "$khfile"; return 1; }
		for f in "$archive" "${archive}.sig"; do
			if ! out=$(RCLONE_SFTP_HOST="${BACKUP_DEST_HOST:-}" \
				RCLONE_SFTP_PORT="${BACKUP_DEST_PORT:-22}" \
				RCLONE_SFTP_USER="${BACKUP_DEST_USER:-}" \
				RCLONE_SFTP_PASS="$obscured" \
				RCLONE_SFTP_KNOWN_HOSTS_FILE="$khfile" \
				RCLONE_SFTP_HOST_KEY_ALGORITHMS="$algos" \
				rclone copy "$f" ":sftp:${BACKUP_DEST_REMOTE_PATH:-}" 2>&1); then
				printf '%s\n' "$out" >&2
				if printf '%s' "$out" | grep -qi 'knownhosts\|host key'; then
					OFFSITE_ERROR="sftp: Host-Schlüssel des Servers passt nicht zum eingetragenen — Verbindung abgelehnt, nichts hochgeladen. Hat der Anbieter den Schlüssel gewechselt, neu eintragen; sonst kann ein Angriff dazwischen liegen. ${SFTP_HOST_KEY_HELP}"
				else
					OFFSITE_ERROR="sftp: Upload fehlgeschlagen (Details im Log)"
				fi
				rm -f "$khfile"
				return 1
			fi
			[ -n "$out" ] && printf '%s\n' "$out"
		done
		rm -f "$khfile"
		;;
	custom)
		ARCHIVE="$archive" SIG="${archive}.sig" bash -c "${BACKUP_DEST_CMD:-}"
		;;
	none|*)
		# Legacy fallback
		if [ -n "${VAKT_BACKUP_OFFSITE_CMD:-}" ]; then
			ARCHIVE="$archive" SIG="${archive}.sig" bash -c "$VAKT_BACKUP_OFFSITE_CMD"
		fi
		;;
	esac
}

notify_failure() {
	local message="$1"
	echo "ERROR: $message" >&2
	if [ -n "${VAKT_BACKUP_NOTIFY_WEBHOOK:-}" ]; then
		# Best-effort; never let a failing notification mask the original failure.
		curl -fsS -m 10 -X POST -H 'Content-Type: application/json' \
			-d "{\"text\":\"Vakt backup failure: ${message}\"}" \
			"$VAKT_BACKUP_NOTIFY_WEBHOOK" >/dev/null 2>&1 || true
	fi
	if [ -n "${VAKT_BACKUP_NOTIFY_CMD:-}" ]; then
		MESSAGE="$message" bash -c "$VAKT_BACKUP_NOTIFY_CMD" || true
	fi
}

prune_old_backups() {
	[ -d "$BACKUP_DIR" ] || return 0
	# Delete archives (and their .sig) older than the retention window.
	find "$BACKUP_DIR" -maxdepth 1 -type f \
		\( -name 'vakt-backup-*.tar.gz' -o -name 'vakt-backup-*.tar.gz.sig' \) \
		-mtime +"$RETENTION_DAYS" -print -delete
}

run_cycle() {
	mkdir -p "$BACKUP_DIR"

	echo "→ [backup-cron] creating backup in $BACKUP_DIR"
	if ! bash "$SCRIPT_DIR/backup.sh" "$BACKUP_DIR"; then
		notify_failure "backup.sh failed"
		exit 1
	fi

	# Newest archive just created.
	local archive
	archive="$(find "$BACKUP_DIR" -maxdepth 1 -name 'vakt-backup-*.tar.gz' -type f -printf '%T@ %p\n' \
		| sort -nr | head -1 | cut -d' ' -f2-)"
	if [ -z "$archive" ]; then
		notify_failure "no archive found after backup"
		exit 1
	fi

	# S121-E4 (O1 class): assert the archive is non-trivial before verifying,
	# replicating off-site, or pruning older backups. A pg_dump that silently
	# produced nothing yields a tiny tarball; without this guard an empty backup
	# would be verified/replicated and then the prior good copies pruned away —
	# exactly the server-side failure mode that left the ISMS DB with no
	# recoverable backup for a week.
	local archive_size
	archive_size="$(stat -c%s "$archive" 2>/dev/null || echo 0)"
	if [ "$archive_size" -lt 1024 ]; then
		notify_failure "backup archive $archive is only ${archive_size} bytes (< 1 KB) — pg_dump likely failed; refusing to replicate/prune"
		exit 1
	fi

	echo "→ [backup-cron] verifying $archive"
	if ! bash "$SCRIPT_DIR/backup-verify.sh" "$archive"; then
		notify_failure "backup-verify.sh failed for $archive"
		exit 1
	fi

	# Off-site push (opt-in; guided or legacy VAKT_BACKUP_OFFSITE_CMD).
	local has_guided="${BACKUP_DEST_TYPE:-none}"
	if [ "$has_guided" != "none" ] && [ -n "$has_guided" ] || [ -n "${VAKT_BACKUP_OFFSITE_CMD:-}" ]; then
		echo "→ [backup-cron] off-site push (type=${has_guided})"
		if ! _run_offsite "$archive"; then
			notify_failure "off-site push failed for $archive${OFFSITE_ERROR:+ — $OFFSITE_ERROR}"
			# Off-site failure is reported but does not abort retention.
		fi
	fi

	echo "→ [backup-cron] pruning archives older than ${RETENTION_DAYS}d"
	prune_old_backups

	echo "✓ [backup-cron] cycle complete"
}

case "${1:-run}" in
prune) prune_old_backups ;;
run) run_cycle ;;
*)
	echo "Usage: $0 [run|prune]" >&2
	exit 1
	;;
esac
