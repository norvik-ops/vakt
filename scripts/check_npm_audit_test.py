#!/usr/bin/env python3
"""Selbsttest für check_npm_audit.py — die drei Abnahmen aus PROCESS.md P9:

  1. GRÜN auf dem echten Audit-Bild vom 2026-12-05 (scripts/testdata/npm_audit_2026-12-05.json).
  2. ROT bei einer echten Regression: eine fremde high-Lücke, eine critical-Lücke, eine
     ausgenommene ID an einem anderen Paket, ein Stichtag nach dem Ablaufdatum, eine
     ungeklärte high-Kette, ein npm-Fehler statt eines Berichts.
  3. Eine Verbesserung, die nicht festgehalten wird (react-router aktualisiert, Ausnahmen
     noch in der Liste), meldet eine sichtbare WARNUNG mit exit 0 — bewusst nicht rot, wie
     beim govulncheck-Gate (ADR-0093); das Ablaufdatum macht den Lauf spätestens dann rot.

Zusätzlich: eine fremde moderate-Lücke bleibt GRÜN (Strenge wie bisher, nicht strenger).
Kein Netz, kein npm — der Test füttert das Gate über --input.

Lauf: python3 scripts/check_npm_audit_test.py   (Exit 0 = alle bestanden)
"""
from __future__ import annotations

import copy
import json
import subprocess
import sys
import tempfile
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
GATE = REPO / "scripts" / "check_npm_audit.py"
FIXTURE = REPO / "scripts" / "testdata" / "npm_audit_2026-12-05.json"
STICHTAG = "2026-12-05"

results: list[tuple[str, bool, str]] = []


def run(data: dict | str, today: str = STICHTAG) -> tuple[int, str]:
    with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False, encoding="utf-8") as fh:
        fh.write(data if isinstance(data, str) else json.dumps(data))
        path = fh.name
    proc = subprocess.run([sys.executable, str(GATE), "--input", path, "--today", today],
                          capture_output=True, text=True)
    Path(path).unlink()
    return proc.returncode, proc.stdout + proc.stderr


def check(name: str, ok: bool, out: str) -> None:
    results.append((name, ok, out))


def fremd(severity: str, name: str = "evil-pkg", gid: str = "GHSA-aaaa-bbbb-cccc") -> dict:
    return {"name": name, "severity": severity, "isDirect": True, "effects": [], "range": "*",
            "nodes": [f"node_modules/{name}"], "fixAvailable": True,
            "via": [{"source": 9999999, "name": name, "dependency": name, "title": "Testlücke",
                     "url": f"https://github.com/advisories/{gid}", "severity": severity,
                     "range": "*"}]}


base = json.loads(FIXTURE.read_text(encoding="utf-8"))

# 1. Baseline grün, Nenner sichtbar; gezogen wird nur das eine high-Advisory (x8j4)
rc, out = run(base)
check("Baseline 2026-12-05 grün", rc == 0 and "ausgenommen: 1 (Liste: 4 IDs" in out and "GHSA-x8j4-g9rr-8j87" in out
      and "Ablauf: 2027-03-01" in out and "geprüft: 126 Prod-Pakete" in out, out)

# Letzter gültiger Tag ist noch grün
rc, out = run(base, "2027-03-01")
check("am Ablauftag noch grün", rc == 0, out)

# 2a. Fremde high-Lücke → rot
d = copy.deepcopy(base); d["vulnerabilities"]["evil-pkg"] = fremd("high")
rc, out = run(d)
check("fremde high-Lücke rot", rc == 1 and "GHSA-aaaa-bbbb-cccc" in out, out)

# 2b. Fremde critical-Lücke → rot
d = copy.deepcopy(base); d["vulnerabilities"]["evil-pkg"] = fremd("critical")
rc, out = run(d)
check("fremde critical-Lücke rot", rc == 1, out)

# 2c. Neue high-Lücke an react-router selbst (andere ID) → rot
d = copy.deepcopy(base)
d["vulnerabilities"]["react-router"]["via"].append(
    fremd("high", "react-router", "GHSA-zzzz-yyyy-xxxx")["via"][0])
rc, out = run(d)
check("neue react-router-ID rot", rc == 1 and "GHSA-zzzz-yyyy-xxxx" in out, out)

# 2d. Ausgenommene ID an fremdem Paket → rot
d = copy.deepcopy(base); d["vulnerabilities"]["evil-pkg"] = fremd("high", gid="GHSA-x8j4-g9rr-8j87")
rc, out = run(d)
check("ausgenommene ID an anderem Paket rot", rc == 1, out)

# 2e. Nach Ablauf → rot
rc, out = run(base, "2027-03-02")
check("Stichtag nach Ablauf rot", rc == 1 and "abgelaufen" in out, out)

# 2f. high-Eintrag ohne auflösbare high-Kette → rot (ungeklärt)
d = copy.deepcopy(base)
d["vulnerabilities"]["ghost"] = {"name": "ghost", "severity": "high", "via": ["nirgendwo"],
                                 "effects": [], "range": "*", "nodes": [], "fixAvailable": False}
rc, out = run(d)
check("ungeklärte high-Kette rot", rc == 1 and "ungeklärt" in out, out)

# 2g. Transitiv: fremdes high-Advisory hinter einem String-via → rot, mit Advisory-ID
d = copy.deepcopy(base)
d["vulnerabilities"]["evil-dep"] = fremd("high", "evil-dep", "GHSA-dddd-eeee-ffff")
d["vulnerabilities"]["wrapper"] = {"name": "wrapper", "severity": "high", "via": ["evil-dep"],
                                   "effects": [], "range": "*", "nodes": [], "fixAvailable": True}
rc, out = run(d)
check("transitive fremde Lücke rot", rc == 1 and "GHSA-dddd-eeee-ffff" in out, out)

# 2h. npm-Fehler / kaputtes JSON → exit 2 (fail-closed)
rc, out = run({"error": {"code": "ENOTFOUND", "summary": "registry unreachable"}})
check("npm-Fehler fail-closed (exit 2)", rc == 2, out)
rc, out = run("kein json")
check("kaputtes JSON fail-closed (exit 2)", rc == 2, out)

# 3. Verbesserung nicht festgehalten: react-router aktualisiert, Ausnahmen noch da → Warnung
d = copy.deepcopy(base)
del d["vulnerabilities"]["react-router"]
d["vulnerabilities"]["react-router-dom"]["via"] = [
    v for v in d["vulnerabilities"]["react-router-dom"]["via"] if not isinstance(v, str)]
rc, out = run(d)
check("veraltete Ausnahme sichtbare Warnung", rc == 0 and out.count("WARNUNG") == 4
      and "ausgenommen: 0" in out, out)
rc, out = run(d, "2027-03-02")
check("veraltete Ausnahme nach Ablauf rot", rc == 1, out)

# Gegenprobe Strenge: fremde moderate-Lücke bleibt grün
d = copy.deepcopy(base); d["vulnerabilities"]["evil-pkg"] = fremd("moderate")
rc, out = run(d)
check("fremde moderate-Lücke grün (wie bisher)", rc == 0, out)

fails = [r for r in results if not r[1]]
for name, ok, out in results:
    print(f"{'ok  ' if ok else 'FAIL'} {name}")
    if not ok:
        print("      " + out.replace("\n", "\n      "))
print(f"check_npm_audit_test: {len(results) - len(fails)}/{len(results)} bestanden")
sys.exit(1 if fails else 0)
