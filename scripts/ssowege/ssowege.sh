#!/usr/bin/env bash
# SSO-Wege — echter OIDC-Klickweg gegen einen echten Casdoor (Story sso-lauffaehig,
# 5.11, X-1 bis X-4). Zusatzweg neben den Kernwegen, KEIN Kernweg (F5).
#
# Startet eine FRISCHE Vakt-Instanz aus dem Arbeitsbaum (echte Images, echtes
# Postgres, Kunden-docker-compose.yml) plus Casdoor mit eigener Postgres, richtet
# Casdoor ueber dessen API ein (sso-idp-setup.py) und faehrt die Playwright-Tests in
# frontend/ssowege/ dagegen. Admin und Pro-Lizenz legt die Spec selbst an — keine
# Abhaengigkeit von einer Kernweg-Spec.
#
# Wiederverwendet aus scripts/kernwege/ (nur gelesen, nie geaendert):
#   compose.kernwege.yml    127.0.0.1-Port fuer caddy, api/worker ohne `egress`
#   api-testkey.Dockerfile  API-Binary mit Test-Lizenzschluessel
# Beide nur ueber ihre Parameter (KW_*), mit eigenen Werten fuer Projekt, Ports und
# Image-Tags. kernwege.sh selbst wird nicht aufgerufen.
#
# Aufruf:  make sso-wege             (alles: bauen, starten, testen, abraeumen)
#          scripts/ssowege/ssowege.sh [playwright-args…]
#          scripts/ssowege/ssowege.sh down
#
# Umgebung (alle optional):
#   SSO_PROJECT        Compose-Projektname                (vakt-sso)
#   SSO_HTTP_PORT      Port auf 127.0.0.1 fuer caddy      (18580)
#   SSO_CASDOOR_PORT   Port auf 127.0.0.1 fuer Casdoor    (18581)
#   SSO_KEEP=1         Stack nach dem Lauf NICHT abraeumen (Fehlersuche)
#   SSO_SKIP_BUILD=1   vorhandene Images wiederverwenden (nur lokal sinnvoll)
#
# Geheimnisse: Alle Passwoerter, Client-ID/-Secret und Schluessel entstehen je Lauf
# zufaellig (ADR-0015, PROCESS.md P10) und liegen nur im Laufverzeichnis
# (secrets.env und .env, 0600). Kein Wert wird ausgegeben; das Stack-Protokoll wird
# vor dem Ablegen geschwaerzt (redact).
#
# Den hostweiten Lock (derselbe wie beim Kernweg-Job) nimmt der CI-Job, nicht dieses
# Skript — wie bei make kernwege.
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
for p in "$HOME/.local/go/bin" /usr/local/go/bin; do
  [[ -d $p ]] && PATH="$p:$PATH"
done
export PATH

PROJECT=${SSO_PROJECT:-vakt-sso}
HTTP_PORT=${SSO_HTTP_PORT:-18580}
CASDOOR_PORT=${SSO_CASDOOR_PORT:-18581}
STATE_DIR=${SSO_STATE_DIR:-${TMPDIR:-/tmp}/vakt-ssowege-$PROJECT}
SSO_DIR=$STATE_DIR/run
ENV_FILE=$SSO_DIR/.env
SECRETS=$SSO_DIR/secrets.env
TAG=ssowege
API_IMAGE=vakt-sso-api:testkey
RESULTS=$ROOT/frontend/ssowege-results
ADMIN_EMAIL=admin@ssowege.test

log() { printf '\n\033[1m[sso-wege] %s\033[0m\n' "$*"; }
die() { printf '[sso-wege] FEHLER: %s\n' "$*" >&2; exit 1; }

compose() {
  docker compose -p "$PROJECT" \
    -f "$ROOT/docker-compose.yml" \
    -f "$ROOT/scripts/kernwege/compose.kernwege.yml" \
    -f "$ROOT/scripts/ssowege/compose.sso.yml" \
    --env-file "$ENV_FILE" --env-file "$SECRETS" "$@"
}

# set_env FILE KEY VALUE — ersetzt eine Zeile oder haengt sie an. Werte sind hex,
# Ports oder URLs ohne '|'.
set_env() {
  local f=$1 k=$2 v=$3
  if grep -q "^$k=" "$f"; then
    sed -i "s|^$k=.*|$k=$v|" "$f"
  else
    printf '%s=%s\n' "$k" "$v" >>"$f"
  fi
}

rand() { openssl rand -hex "${1:-16}"; }

down() {
  if [[ -f $ENV_FILE && -f $SECRETS ]]; then
    compose down -v --remove-orphans >/dev/null 2>&1 || true
  else
    # Abbruch vor dem Schreiben der .env: Compose findet das Projekt ueber seine
    # Labels. Nur der eigene Projektname — nie ein fremdes Projekt.
    docker compose -p "$PROJECT" down -v --remove-orphans >/dev/null 2>&1 || true
  fi
  rm -rf "$STATE_DIR"
  # Privater Test-Lizenzschluessel: liegt nur im Laufverzeichnis (oben geloescht).
  # Aeltere Staende kopierten ihn zusaetzlich hierher — Reste mit entfernen.
  rm -rf "${TMPDIR:-/tmp}/vakt-ssowege-keys-$PROJECT"
}

# ── 1. Konfiguration ─────────────────────────────────────────────────────────
# .env wie nach der README (cp .env.example + drei zufaellige Secrets), dazu die
# Abweichungen fuer den Testaufbau (je mit Grund) und die CASDOOR_*-Quelle.
install_env() {
  down
  mkdir -p "$SSO_DIR/licstub" "$RESULTS"
  chmod 755 "$STATE_DIR" "$SSO_DIR"
  (
    umask 077
    cp "$ROOT/.env.example" "$ENV_FILE"
    : >"$SECRETS"
  )
  set_env "$ENV_FILE" VAKT_SECRET_KEY "$(rand 32)"
  set_env "$ENV_FILE" POSTGRES_PASSWORD "$(rand 24)"
  set_env "$ENV_FILE" REDIS_PASSWORD "$(rand 24)"

  set_env "$ENV_FILE" VAKT_TAG "$TAG"                                # lokal gebaute Images, nie :latest/:kernwege ueberschreiben
  set_env "$ENV_FILE" VAKT_AI_PROVIDER disabled                      # kein Ollama-Download
  set_env "$ENV_FILE" VAKT_FRONTEND_URL "http://localhost:$HTTP_PORT" # Redirect-URI = <FRONTEND_URL>/api/v1/auth/oidc/callback
  set_env "$ENV_FILE" VAKT_UPDATE_CHECK false

  # OIDC per Umgebungsvariable (Story 3.2). JIT aus = Standard (F2); die Spec stellt
  # es fuer G-8 selbst um und startet die API neu.
  local client_id client_secret
  client_id=$(rand 10)
  client_secret=$(rand 20)
  set_env "$ENV_FILE" CASDOOR_URL "http://casdoor:$CASDOOR_PORT"
  set_env "$ENV_FILE" CASDOOR_CLIENT_ID "$client_id"
  set_env "$ENV_FILE" CASDOOR_CLIENT_SECRET "$client_secret"
  set_env "$ENV_FILE" CASDOOR_JIT_PROVISIONING false

  # Parameter des Kernwege-Overlays (nur gelesen): eigene Ports und eigenes Image.
  # mailpit und licstub werden nicht gestartet; ihre Pflichtwerte muessen trotzdem
  # gesetzt sein, sonst bricht die Interpolation ab.
  set_env "$ENV_FILE" KW_HTTP_PORT "$HTTP_PORT"
  set_env "$ENV_FILE" KW_MAIL_PORT "$((HTTP_PORT + 2))"
  set_env "$ENV_FILE" KW_DIR "$SSO_DIR"
  set_env "$ENV_FILE" KW_ENV_FILE "$ENV_FILE"
  set_env "$ENV_FILE" KW_API_IMAGE "$API_IMAGE"
  set_env "$ENV_FILE" KW_RENEWAL_TOKEN "unbenutzt-$(rand 8)"
  set_env "$ENV_FILE" SSO_DIR "$SSO_DIR"
  set_env "$ENV_FILE" SSO_CASDOOR_PORT "$CASDOOR_PORT"

  # Nur fuer Casdoor, die Einrichtung und die Spec — die API sieht diese Datei nicht.
  set_env "$SECRETS" SSO_CASDOOR_DB_PW "$(rand 24)"
  set_env "$SECRETS" SSO_CASDOOR_ADMIN_PW "$(rand 18)"
  set_env "$SECRETS" SSO_CLIENT_ID "$client_id"
  set_env "$SECRETS" SSO_CLIENT_SECRET "$client_secret"
  set_env "$SECRETS" SSO_ADMIN_EMAIL "$ADMIN_EMAIL"
  # Passwortregel von /setup: Grossbuchstabe, Ziffer und Sonderzeichen Pflicht.
  set_env "$SECRETS" SSO_ADMIN_PW "Sso-$(rand 18)-9"
  set_env "$SECRETS" SSO_USER_ADMIN_PW "$(rand 18)"
  set_env "$SECRETS" SSO_USER_NEU_PW "$(rand 18)"
  log "Konfiguration im Laufverzeichnis erzeugt (Secrets zufaellig, nicht ausgegeben)"
}

# ── 2. Test-Lizenzschluessel ─────────────────────────────────────────────────
# Wie bei den Kernwegen: frisches ECDSA-P-256-Paar je Lauf, Pro-Schluessel aus dem
# offiziellen Werkzeug internal/license/generator, oeffentlicher Teil per
# api-testkey.Dockerfile ins API-Binary. Ohne Generator (Public Mirror) gibt es
# kein Pro und damit kein SSO — dann bricht der Lauf ab, statt gruen zu tun.
make_license_keys() {
  [[ -d $ROOT/backend/internal/license/generator ]] \
    || die "internal/license/generator fehlt (Public Mirror?) — ohne Pro-Schluessel kein SSO-Test"
  # Kein Schluessel-Cache ausserhalb des Laufverzeichnisses: der private Schluessel
  # verschwindet mit `down`. Deshalb wird das API-Image mit dem oeffentlichen Teil
  # in jedem Lauf neu gebaut, auch mit SSO_SKIP_BUILD=1 (build_images).
  (umask 077; openssl ecparam -name prime256v1 -genkey -noout -out "$SSO_DIR/license-priv.pem" 2>/dev/null)
  openssl ec -in "$SSO_DIR/license-priv.pem" -pubout -out "$SSO_DIR/license-pub.pem" 2>/dev/null
  local features="sso,saml_auth,scim_provisioning,api_access,granular_permissions"
  local expires
  expires=$(date -u -d '+400 days' +%Y-%m-%d)
  (cd "$ROOT/backend" && go run ./internal/license/generator \
      --key "$SSO_DIR/license-priv.pem" --org "SSO-Wege GmbH" --tier pro \
      --features "$features" --expires "$expires") >"$SSO_DIR/license-pro.key"
  [[ -s $SSO_DIR/license-pro.key ]] || die "Lizenz-Generator hat keinen Schluessel geliefert"
  chmod 600 "$SSO_DIR/license-pro.key"
  log "Test-Lizenz erzeugt (Pro mit sso, bis $expires)"
}

# ── 3. Bauen ─────────────────────────────────────────────────────────────────
build_base_images() {
  local services=(migrate)
  if compose config --services | grep -x vakt-scanners >/dev/null; then services+=(vakt-scanners); fi
  log "Images aus dem Arbeitsbaum bauen (backend/Dockerfile, frontend/Dockerfile)"
  compose build "${services[@]}"
  # Frontend ohne node_modules/Testartefakte im Build-Kontext (wie kernwege.sh).
  tar -C "$ROOT/frontend" --exclude=./node_modules --exclude=./kernwege-results \
      --exclude=./ssowege-results --exclude=./test-results --exclude=./playwright-report -cf - . \
    | docker build -q -f Dockerfile -t "ghcr.io/norvik-ops/vakt-frontend:$TAG" - >/dev/null
}

build_images() {
  if [[ ${SSO_SKIP_BUILD:-0} == 1 ]] && docker image inspect "ghcr.io/norvik-ops/vakt-api:$TAG" >/dev/null 2>&1 \
     && docker image inspect "ghcr.io/norvik-ops/vakt-frontend:$TAG" >/dev/null 2>&1; then
    log "SSO_SKIP_BUILD=1 — Basis-Images werden wiederverwendet"
  else
    build_base_images
  fi
  log "API-Binary mit Test-Lizenzschluessel (scripts/kernwege/api-testkey.Dockerfile, nur gelesen)"
  docker build -q -f "$ROOT/scripts/kernwege/api-testkey.Dockerfile" \
    --build-arg BASE="ghcr.io/norvik-ops/vakt-api:$TAG" \
    --build-arg KW_PUBKEY="$(cat "$SSO_DIR/license-pub.pem")" \
    --build-arg APP_VERSION="ssowege" \
    -t "$API_IMAGE" "$ROOT/backend" >/dev/null
}

# Casdoor liest httpport nur aus /conf/app.conf. Die Datei kommt aus dem gepinnten
# Image selbst (keine Kopie im Repo, die beim Digest-Wechsel veraltet); ersetzt wird
# nur der Port. Sie enthaelt keine Secrets (die kommen per Umgebung).
casdoor_conf() {
  local image
  image=$(awk '$1 == "image:" && $2 ~ /^casbin\/casdoor:/ {print $2; exit}' "$ROOT/scripts/ssowege/compose.sso.yml")
  [[ -n $image ]] || die "Casdoor-Image in compose.sso.yml nicht gefunden"
  docker run --rm --entrypoint cat "$image" /conf/app.conf \
    | sed "s/^httpport = .*/httpport = $CASDOOR_PORT/" >"$SSO_DIR/casdoor-app.conf"
  grep -q "^httpport = $CASDOOR_PORT$" "$SSO_DIR/casdoor-app.conf" || die "casdoor app.conf: httpport nicht gesetzt"
  chmod 644 "$SSO_DIR/casdoor-app.conf"
}

# ── 4. Starten ───────────────────────────────────────────────────────────────
start_stack() {
  log "Stack starten (Projekt $PROJECT, Vakt http://localhost:$HTTP_PORT, Casdoor http://casdoor:$CASDOOR_PORT)"
  local t0=$SECONDS
  compose up -d --no-build caddy worker casdoor
  local vakt_ready=0 casdoor_ready=0
  for _ in $(seq 1 90); do
    if [[ $vakt_ready == 0 ]] && curl -fsS "http://localhost:$HTTP_PORT/health" >/dev/null 2>&1 \
       && curl -fsS "http://localhost:$HTTP_PORT/login" >/dev/null 2>&1; then
      vakt_ready=$((SECONDS - t0))
      log "Vakt bereit nach $vakt_ready s"
    fi
    if [[ $casdoor_ready == 0 ]] && curl -fsS "http://127.0.0.1:$CASDOOR_PORT/api/get-version-info" >/dev/null 2>&1; then
      casdoor_ready=$((SECONDS - t0))
      log "Casdoor bereit nach $casdoor_ready s"
    fi
    if [[ $vakt_ready != 0 && $casdoor_ready != 0 ]]; then
      printf 'vakt_ready_s=%s\ncasdoor_ready_s=%s\n' "$vakt_ready" "$casdoor_ready" >"$RESULTS/startzeiten.txt"
      return
    fi
    sleep 2
  done
  compose ps
  collect_logs
  die "Instanz wurde nicht bereit (180 s): Vakt=${vakt_ready}s Casdoor=${casdoor_ready}s (0 = nie) — Protokoll: frontend/ssowege-results/stack.log"
}

setup_idp() {
  log "Casdoor einrichten (Organisation, OIDC-Anwendung, Testnutzer — scripts/ssowege/sso-idp-setup.py)"
  SSO_SECRETS="$SECRETS" SSO_CASDOOR_LOCAL="http://127.0.0.1:$CASDOOR_PORT" \
  SSO_REDIRECT_URI="http://localhost:$HTTP_PORT/api/v1/auth/oidc/callback" \
    python3 "$ROOT/scripts/ssowege/sso-idp-setup.py"
}

run_playwright() {
  local rc=0
  (
    cd "$ROOT/frontend"
    SSO_BASE_URL="http://localhost:$HTTP_PORT" \
    SSO_CASDOOR_URL="http://casdoor:$CASDOOR_PORT" \
    SSO_DIR="$SSO_DIR" SSO_ENV_FILE="$ENV_FILE" SSO_SECRETS="$SECRETS" \
    SSO_COMPOSE="docker compose -p $PROJECT -f $ROOT/docker-compose.yml -f $ROOT/scripts/kernwege/compose.kernwege.yml -f $ROOT/scripts/ssowege/compose.sso.yml --env-file $ENV_FILE --env-file $SECRETS" \
      npx playwright test -c playwright.ssowege.config.ts "$@"
  ) || rc=$?
  return $rc
}

# Protokoll fuer die Fehlersuche — vorher jeden Wert aus secrets.env und die
# CASDOOR_*/Passwort-Werte aus der .env schwaerzen (Casdoor protokolliert POST-Bodies).
collect_logs() {
  [[ -f $ENV_FILE && -f $SECRETS ]] || return 0
  local raw=$SSO_DIR/stack.raw.log
  compose logs --no-color api worker migrate caddy casdoor >"$raw" 2>&1 || true
  python3 - "$raw" "$SECRETS" "$ENV_FILE" >"$RESULTS/stack.log" <<'PY' || true
import sys
raw, *files = sys.argv[1:]
vals = set()
for f in files:
    for line in open(f, encoding="utf-8"):
        k, _, v = line.strip().partition("=")
        if v and (f.endswith("secrets.env") or any(t in k for t in ("SECRET", "PASSWORD", "CLIENT_ID", "TOKEN"))):
            vals.add(v)
text = open(raw, encoding="utf-8", errors="replace").read()
for v in sorted(vals, key=len, reverse=True):
    if len(v) >= 6:
        text = text.replace(v, "<geschwaerzt>")
sys.stdout.write(text)
PY
  rm -f "$raw"
}

# Typpruefung der Specs VOR dem teuren Bau (Playwright transpiliert nur).
typecheck() {
  (cd "$ROOT/frontend" && npx tsc --noEmit --module esnext --target es2022 --moduleResolution bundler \
    --strict --skipLibCheck --noUnusedLocals --types node --allowImportingTsExtensions \
    ssowege/*.ts ssowege/lib/*.ts playwright.ssowege.config.ts) || die "Typfehler in frontend/ssowege/"
}

main() {
  local t0=$SECONDS
  typecheck
  install_env
  make_license_keys
  build_images
  casdoor_conf
  start_stack
  setup_idp
  local rc=0
  run_playwright "$@" || rc=$?
  log "Laufzeit gesamt: $((SECONDS - t0)) s — Protokoll: frontend/ssowege-results/"
  return $rc
}

case "${1:-}" in
  down) down; exit 0 ;;
esac

# Beim Beenden — auch nach einem Fehler in Einrichtung oder Start — erst das
# geschwaerzte Stack-Protokoll sichern, dann (ohne SSO_KEEP) abraeumen.
on_exit() {
  collect_logs
  if [[ ${SSO_KEEP:-0} != 1 ]]; then down; fi
}
trap on_exit EXIT
main "$@"
