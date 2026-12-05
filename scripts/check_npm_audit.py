#!/usr/bin/env python3
"""Gate: npm audit (nur Produktions-Abhängigkeiten) mit befristeter Ausnahmeliste.

WARUM DIESES GATE EXISTIERT (2026-12-05)
Der CI-Schritt „Dependency audit (npm)“ lief als `npm audit --audit-level=high --omit=dev`.
react-router 6.30.x ist von vier Advisories betroffen (eines davon high). Einen Fix gibt es
erst in react-router 7.18.3 — ein Major-Upgrade. Die Erreichbarkeitsanalyse zeigt: In Vakt
nicht ausnutzbar (keine redirect-/next-/returnTo-Parameter, alle dynamischen Navigationsziele
mit festem Pfad-Präfix, kein redirect()/Loader, kein SSR). Der Betreiber hat entschieden,
GENAU diese vier Advisories befristet bis 2027-03-01 auszunehmen; alles andere bleibt so
streng wie vorher. `npm audit` selbst kennt keine Ausnahmen, deshalb dieses Skript.

WAS GEPRÜFT WIRD
  * `npm audit --omit=dev --json` (Format v2) im Frontend-Verzeichnis.
  * ROT (exit 1), wenn ein Advisory mit Schweregrad high oder critical NICHT in AUSNAHMEN
    steht. Transitive Einträge (`via` als String, z. B. react-router-dom → react-router)
    werden auf die Advisories des genannten Pakets zurückgeführt; ein high/critical-Eintrag,
    dessen Kette auf kein high/critical-Advisory führt, gilt als ungeklärt und ist ROT.
  * ROT, wenn das Ablaufdatum überschritten ist — dann wirkt keine Ausnahme mehr.
  * WARNUNG (exit bleibt 0), wenn eine Ausnahme im Audit nicht mehr vorkommt (Upgrade
    erledigt): Sie gehört dann aus der Liste. Bewusst nicht rot — wie beim govulncheck-Gate
    (ADR-0093): Eine Änderung in der externen Advisory-Datenbank (zurückgezogen, neu
    eingestuft) soll keine fremden PRs blockieren; das Ablaufdatum räumt die Liste ohnehin.
  * ROT (exit 2), wenn npm keine auswertbare Antwort liefert (Netz, Registry, Format) —
    fail-closed, nie „keine Befunde“.

WAS ES NICHT PRÜFT
  * moderate/low/info — wie bisher mit `--audit-level=high`. Sie erscheinen nur im Nenner.
  * devDependencies (`--omit=dev`): Build-Werkzeuge landen nicht im ausgelieferten Bundle.
  * Ob die Ausnahme fachlich noch stimmt (Erreichbarkeit) — das ist die Begründung in
    AUSNAHMEN und im Defekt-Ledger, keine maschinelle Prüfung.

Aufruf:
  python3 scripts/check_npm_audit.py                      # führt npm audit in frontend/ aus
  python3 scripts/check_npm_audit.py --input audit.json   # liest einen gespeicherten Bericht
  --today YYYY-MM-DD                                      # nur für den Selbsttest
Selbsttest: scripts/check_npm_audit_test.py
"""
from __future__ import annotations

import argparse
import datetime as dt
import json
import os
import subprocess
import sys
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent

# Ausnahmen gelten bis einschließlich ABLAUF. Danach ist der Lauf rot, bis das Upgrade
# erledigt oder eine neue Entscheidung getroffen und hier eingetragen ist.
ABLAUF = dt.date(2027, 3, 1)
BEGRUENDUNG = ("react-router 6.x: kein Fix vor 7.18.3 (Major); in Vakt nicht ausnutzbar "
               "(kein Redirect-Parameter, feste Pfad-Präfixe, kein SSR/Loader). "
               "Follow-up: Upgrade auf react-router v7. Entscheid Betreiber 2026-12-05.")
# GHSA-ID -> Paket, für das die Ausnahme gilt. Dieselbe ID an einem anderen Paket ist NICHT
# ausgenommen.
AUSNAHMEN: dict[str, str] = {
    "GHSA-wrjc-x8rr-h8h6": "react-router",
    "GHSA-7m2v-44vx-v55w": "react-router",
    "GHSA-337j-9hxr-rhxg": "react-router",
    "GHSA-x8j4-g9rr-8j87": "react-router",
}
STRENG = {"high", "critical"}


def ghsa(advisory: dict) -> str:
    url = str(advisory.get("url", ""))
    return url.rstrip("/").rsplit("/", 1)[-1] if "GHSA-" in url else f"npm-{advisory.get('source')}"


def lade_bericht(args: argparse.Namespace) -> dict:
    if args.input:
        text = Path(args.input).read_text(encoding="utf-8")
    else:
        env = dict(os.environ)
        env.pop("NODE_ENV", None)  # NODE_ENV=production würde npm-Verhalten verändern
        proc = subprocess.run(["npm", "audit", "--omit=dev", "--json"], cwd=args.dir,
                              capture_output=True, text=True, env=env)
        # npm audit endet mit 1, sobald es irgendeinen Befund gibt — der Exit-Code sagt hier
        # nichts. Ausgewertet wird allein das JSON; fehlt es, ist der Lauf rot (unten).
        text = proc.stdout
        if not text.strip():
            raise ValueError(f"npm audit lieferte keine Ausgabe (rc={proc.returncode}): "
                             f"{proc.stderr.strip()[:500]}")
    data = json.loads(text)
    if "error" in data:
        raise ValueError(f"npm audit meldet einen Fehler: {json.dumps(data['error'])[:500]}")
    if data.get("auditReportVersion") != 2 or not isinstance(data.get("vulnerabilities"), dict):
        raise ValueError("unbekanntes Berichtsformat (erwartet auditReportVersion 2 mit 'vulnerabilities')")
    return data


def strenge_advisories(vulns: dict, paket: str, gesehen: set[str]) -> list[dict]:
    """Alle high/critical-Advisories, die hinter `paket` stehen — direkt oder transitiv."""
    if paket in gesehen or paket not in vulns:
        return []
    gesehen.add(paket)
    out: list[dict] = []
    for via in vulns[paket].get("via", []):
        if isinstance(via, str):
            out += strenge_advisories(vulns, via, gesehen)
        elif isinstance(via, dict) and via.get("severity") in STRENG:
            out.append(via)
    return out


def pruefe(data: dict, heute: dt.date) -> tuple[int, list[str]]:
    vulns: dict = data["vulnerabilities"]
    zeilen: list[str] = []
    fehler: list[str] = []

    alle_ids: set[str] = set()
    for v in vulns.values():
        for via in v.get("via", []):
            if isinstance(via, dict):
                alle_ids.add(ghsa(via))

    ausgenommen: set[str] = set()
    streng_pakete = [n for n, v in sorted(vulns.items()) if v.get("severity") in STRENG]
    for name in streng_pakete:
        advs = strenge_advisories(vulns, name, set())
        if not advs:
            fehler.append(f"{name}: Schweregrad {vulns[name].get('severity')}, aber kein "
                          f"high/critical-Advisory in der via-Kette — ungeklärt")
        for a in advs:
            gid = ghsa(a)
            if AUSNAHMEN.get(gid) == a.get("name") and heute <= ABLAUF:
                ausgenommen.add(gid)
            elif AUSNAHMEN.get(gid) == a.get("name"):
                fehler.append(f"{a.get('name')}: {gid} ({a.get('severity')}) — Ausnahme "
                              f"abgelaufen am {ABLAUF.isoformat()}")
            else:
                fehler.append(f"{a.get('name')}: {gid} ({a.get('severity')}) — {a.get('title', '')}")

    if heute > ABLAUF:
        fehler.append(f"Ausnahmeliste abgelaufen am {ABLAUF.isoformat()} (heute {heute.isoformat()}): "
                      f"react-router-Upgrade erledigen oder neu entscheiden")

    warnungen = [f"Ausnahme {gid} ({AUSNAHMEN[gid]}) kommt im Audit nicht mehr vor — "
                 f"aus AUSNAHMEN in scripts/check_npm_audit.py entfernen"
                 for gid in sorted(set(AUSNAHMEN) - alle_ids)]

    deps = data.get("metadata", {}).get("dependencies", {})
    zaehl = data.get("metadata", {}).get("vulnerabilities", {})
    zeilen.append(f"geprüft: {deps.get('prod', '?')} Prod-Pakete, {len(vulns)} mit Befund "
                  f"(high/critical: {len(streng_pakete)}, moderate: {zaehl.get('moderate', 0)}, "
                  f"low: {zaehl.get('low', 0)} — moderate/low nicht blockierend) · "
                  f"ausgenommen: {len(ausgenommen)} (Liste: {len(AUSNAHMEN)} IDs, moderate darin blockieren ohnehin nicht) · Ablauf: {ABLAUF.isoformat()}")
    if ausgenommen:
        zeilen.append(f"  ausgenommen: {', '.join(sorted(ausgenommen))} — {BEGRUENDUNG}")
    for w in warnungen:
        zeilen.append(f"  WARNUNG: {w}")
    for f in fehler:
        zeilen.append(f"  FEHLER: {f}")
    zeilen.append("npm-audit-Gate: ROT" if fehler else "npm-audit-Gate: OK")
    return (1 if fehler else 0), zeilen


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--input", help="gespeicherter `npm audit --omit=dev --json`-Bericht")
    ap.add_argument("--dir", default=str(REPO / "frontend"), help="Verzeichnis für npm audit")
    ap.add_argument("--today", help="Stichtag YYYY-MM-DD (Selbsttest)")
    args = ap.parse_args()
    heute = dt.date.fromisoformat(args.today) if args.today else dt.date.today()
    try:
        data = lade_bericht(args)
    except (ValueError, OSError) as e:  # json.JSONDecodeError ist ein ValueError
        print(f"npm-audit-Gate: NICHT AUSWERTBAR — {e}", file=sys.stderr)
        return 2
    rc, zeilen = pruefe(data, heute)
    print("\n".join(zeilen))
    return rc


if __name__ == "__main__":
    sys.exit(main())
