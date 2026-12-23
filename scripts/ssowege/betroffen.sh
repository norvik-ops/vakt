#!/usr/bin/env bash
# Betrifft ein Diff den SSO-Weg? Entscheidet fuer den CI-Job "SSO-Wege", ob er auf
# einem PR laeuft (Story sso-lauffaehig 5.11, X-3). Einzige Stelle der Pfadliste.
#
# Aufruf:  scripts/ssowege/betroffen.sh <base-sha> <head-sha>
# Ausgabe: die betroffenen Dateien (eine je Zeile), Exit 0 = betroffen,
#          Exit 1 = nicht betroffen, Exit 2 = Fehler (git diff scheiterte).
#
# Fail closed: Scheitert git diff, ist das KEIN "nicht betroffen" — der Job bricht
# dann rot ab, statt still zu ueberspringen.
#
# Was es NICHT prueft: Aenderungen ausserhalb dieser Liste, die den SSO-Weg trotzdem
# brechen (z. B. cmd/api/routes.go, Layout.tsx, docker-compose.yml). Die faengt der
# Lauf auf main (push), der immer laeuft.
set -uo pipefail

[[ $# -eq 2 ]] || { echo "Aufruf: $0 <base-sha> <head-sha>" >&2; exit 2; }

# Pfade aus Story 5.11, dazu die eigene Playwright-Konfiguration und alles, wovon
# der Lauf abhaengt: die gelesenen Kernwege-Dateien (Overlay, api-testkey), das
# Kunden-docker-compose.yml und die Locale-Dateien (Login-/SSO-Texte, die die Spec
# woertlich prueft — der Pfad erfasst die ganze Datei, nicht nur auth.sso*).
PATTERN='^(backend/internal/auth/|backend/internal/shared/usermgmt/|backend/internal/admin/handler_sso[^/]*\.go$|backend/internal/admin/(oidc_config|service|repository|routes|secretcrypto)\.go$|backend/db/migrations/280_oidc_jit_version\.|frontend/src/modules/settings/pages/Settings\.tsx$|backend/internal/shared/features/|frontend/src/pages/Login\.tsx$|frontend/src/pages/SSOComplete\.tsx$|frontend/ssowege/|frontend/playwright\.ssowege\.config\.ts$|scripts/ssowege/|scripts/kernwege/compose\.kernwege\.yml$|scripts/kernwege/api-testkey\.Dockerfile$|docker-compose\.yml$|frontend/src/i18n/locales/)'

# Drei Punkte: Vergleich gegen die Merge-Base, also nur die Aenderungen des PR —
# nicht, was main seit dem Abzweig geaendert hat.
files=$(git diff --name-only "$1...$2") || { echo "git diff $1...$2 schlug fehl" >&2; exit 2; }
hits=$(printf '%s\n' "$files" | grep -E "$PATTERN" || true)
if [[ -n $hits ]]; then
  printf '%s\n' "$hits"
  exit 0
fi
exit 1
