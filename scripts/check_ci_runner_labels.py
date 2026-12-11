#!/usr/bin/env python3
"""G-RUNNER — PR-Code und vertrauenswuerdige Workflows teilen sich keinen Runner.

Warum (ADR-0099, 2026-12-10): Auf dem Produktionsserver laufen zwei Sorten
self-hosted Runner. Die root-Runner bedienen nur vertrauenswuerdige Workflows
(Release, Deploy, Promote, DB-Ops, Sync) auf main und Tags. Die PR-Runner laufen
als unprivilegierter Nutzer mit eigenem rootless Docker und tragen zusaetzlich
das Label `vakt-pr`; die root-Runner tragen `vakt-trusted`. Ein Job mit nur
`runs-on: self-hosted` darf auf JEDEM der vier landen. Beide Richtungen sind gefaehrlich:
  * PR-Job auf root-Runner → PR-Code liest /root und steuert den System-Docker.
  * Release/Deploy auf PR-Runner → laeuft mit Secrets in einer Umgebung, die ein
    frueherer PR-Lauf praeparieren konnte (Toolcache, Hintergrundprozess).
Runner-Gruppen, die das serverseitig trennen, gibt es fuer Repos eines
persoenlichen Kontos nicht — deshalb Labels plus dieses Gate.

Was geprueft wird, fuer jedes `runs-on` mit `self-hosted` unter .github/workflows/:
  * Workflow mit `pull_request`/`pull_request_target` im `on:` → verlangt `vakt-pr`
    und NICHT `vakt-trusted`.
  * jeder andere Workflow → verlangt `vakt-trusted` und NICHT `vakt-pr`.
Ein `runs-on` mit Ausdruck (`${{ … }}`) ist nicht statisch pruefbar und gilt als
Fehler (fail closed), egal in welchem Workflow.

Was es NICHT prueft:
  * Es ist keine Sicherheitsgrenze. Ein PR kann dieses Gate oder seinen Aufruf in
    ci.yml im selben Diff entschaerfen — die Workflows laufen in der Fassung des
    PRs. Das Gate macht den Fehler sichtbar; die Grenze ist das Review.
  * Ob ein vertrauenswuerdiger Workflow nur von main/Tags ausgeloest wird; ein
    `workflow_dispatch` auf einem PR-Branch faehrt dessen Fassung auf `vakt-trusted`.
    Das begrenzt nur, wer Schreibrechte am Repo hat.
  * Wiederverwendbare Workflows (`uses: ./.github/workflows/x.yml`), die ein
    PR-Workflow aufruft: deren `runs-on` liest es nur, wenn die Datei selbst einen
    pull_request-Trigger hat. Heute ruft kein PR-Workflow einen solchen auf.
  * Ob die Runner mit dem Label tatsaechlich unprivilegiert laufen — das ist
    Serverkonfiguration (internes Betriebshandbuch, ADR-0099).

Ausgabe: Nenner (Workflows / PR-Workflows / runs-on geprueft / Fehler),
exit 0 gruen, 1 rot.
"""
from __future__ import annotations

import pathlib
import re
import sys

WORKFLOW_DIR = ".github/workflows"
PR_LABEL = "vakt-pr"
TRUSTED_LABEL = "vakt-trusted"

_TOP_KEY = re.compile(r"^[^\s#][^:]*:")
_ON_KEY = re.compile(r"^['\"]?on['\"]?\s*:\s*(.*)$")
_PR_TRIGGER = re.compile(r"\bpull_request(?:_target)?\b")
_RUNS_ON = re.compile(r"^(\s*)runs-on:\s*(.*?)\s*$")


def _strip_comment(v: str) -> str:
    return v.split(" #", 1)[0].strip()


def on_block(text: str) -> str:
    """Text des Top-Level-`on:` (Inline-Wert plus eingerueckte Folgezeilen)."""
    lines = text.splitlines()
    for i, line in enumerate(lines):
        m = _ON_KEY.match(line)
        if not m:
            continue
        parts = [_strip_comment(m.group(1))]
        for nxt in lines[i + 1:]:
            if _TOP_KEY.match(nxt):
                break
            parts.append(_strip_comment(nxt))
        return "\n".join(parts)
    return ""


def has_pr_trigger(text: str) -> bool:
    return bool(_PR_TRIGGER.search(on_block(text)))


def runs_on_values(text: str):
    """(zeile, wert) je `runs-on`; Block-Listen/-Mappings werden zusammengezogen."""
    lines = text.splitlines()
    out = []
    for i, line in enumerate(lines):
        m = _RUNS_ON.match(line)
        if not m:
            continue
        indent = len(m.group(1))
        value = _strip_comment(m.group(2))
        if not value:
            block = []
            for nxt in lines[i + 1:]:
                if not nxt.strip() or nxt.lstrip().startswith("#"):
                    continue
                if len(nxt) - len(nxt.lstrip()) <= indent:
                    break
                block.append(_strip_comment(nxt))
            value = " ".join(block)
        out.append((i + 1, value))
    return out


def check_text(text: str, name: str) -> tuple[int, list[str]]:
    """(anzahl gepruefter runs-on, fehler) fuer eine Workflow-Datei."""
    pr = has_pr_trigger(text)
    need, forbid = (PR_LABEL, TRUSTED_LABEL) if pr else (TRUSTED_LABEL, PR_LABEL)
    why = ("PR-Job koennte auf einem root-Runner landen" if pr
           else "vertrauenswuerdiger Job koennte mit Secrets auf einem PR-Runner landen")
    errors = []
    values = runs_on_values(text)
    for line, value in values:
        if "${{" in value:
            errors.append(f"{name}:{line}: runs-on mit Ausdruck ({value!r}) ist nicht pruefbar — "
                          f"feste Labels nutzen")
            continue
        labels = set(re.findall(r"[\w.-]+", value))
        if "self-hosted" not in labels:
            continue
        if need not in labels:
            errors.append(f"{name}:{line}: runs-on {value!r} ohne Label `{need}` — {why} (ADR-0099)")
        if forbid in labels:
            errors.append(f"{name}:{line}: runs-on {value!r} verlangt `{forbid}` — "
                          f"{'PR-Workflow' if pr else 'Workflow ohne PR-Trigger'} gehoert nicht dorthin (ADR-0099)")
    return len(values), errors


def run(root: pathlib.Path) -> int:
    files = sorted(list((root / WORKFLOW_DIR).glob("*.yml")) + list((root / WORKFLOW_DIR).glob("*.yaml")))
    pr_files = checked = 0
    errors: list[str] = []
    for f in files:
        text = f.read_text(encoding="utf-8")
        if has_pr_trigger(text):
            pr_files += 1
        n, errs = check_text(text, str(f.relative_to(root)))
        checked += n
        errors.extend(errs)
    for e in errors:
        print(f"::error::{e}")
    print(f"G-RUNNER: Workflows {len(files)} · mit pull_request-Trigger {pr_files} · "
          f"runs-on geprueft {checked} · Fehler {len(errors)}")
    if not files:
        print("::error::G-RUNNER: keine Workflow-Datei gefunden — falsches Arbeitsverzeichnis?")
        return 1
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(run(pathlib.Path(sys.argv[1]) if len(sys.argv) > 1 else pathlib.Path(__file__).resolve().parent.parent))
