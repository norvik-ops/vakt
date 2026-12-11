#!/usr/bin/env python3
"""Selbsttest fuer check_ci_runner_labels.py (PROCESS.md P9: kein Gate ohne Selbsttest).

Drei Abnahmen: gruen auf der echten Baseline, rot bei jeder eingebauten Regression
in BEIDE Richtungen (PR-Job ohne vakt-pr / mit vakt-trusted; vertrauenswuerdiger
Job ohne vakt-trusted / mit vakt-pr), rot bei einer nicht pruefbaren Form.
"""
from __future__ import annotations

import pathlib
import shutil
import sys
import tempfile

HERE = pathlib.Path(__file__).resolve().parent
ROOT = HERE.parent
sys.path.insert(0, str(HERE))
import check_ci_runner_labels as gate  # noqa: E402

WF = gate.WORKFLOW_DIR


def fresh() -> pathlib.Path:
    tmp = pathlib.Path(tempfile.mkdtemp(prefix="grunner-"))
    shutil.copytree(ROOT / WF, tmp / WF)
    return tmp


def mutate(root: pathlib.Path, rel: str, old: str, new: str) -> None:
    p = root / rel
    text = p.read_text(encoding="utf-8")
    assert old in text, f"Fixture-Anker fehlt in {rel}: {old!r} — Selbsttest an die Datei anpassen"
    p.write_text(text.replace(old, new, 1), encoding="utf-8")


def add(root: pathlib.Path, rel: str, text: str) -> None:
    (root / rel).write_text(text, encoding="utf-8")


PR_LABELED = "runs-on: [self-hosted, vakt-pr]"
TRUSTED = "runs-on: [self-hosted, vakt-trusted]"

CASES = [
    # (Beschreibung, Aenderung, erwartet rot?)
    ("ci.yml: Label vakt-pr entfernt",
     lambda r: mutate(r, f"{WF}/ci.yml", PR_LABELED, "runs-on: self-hosted"), True),
    ("docs.yml: andere Label statt vakt-pr",
     lambda r: mutate(r, f"{WF}/docs.yml", PR_LABELED, "runs-on: [self-hosted, Linux, X64]"), True),
    ("kernweg-guard.yml: Block-Liste ohne vakt-pr",
     lambda r: mutate(r, f"{WF}/kernweg-guard.yml", PR_LABELED,
                      "runs-on:\n      - self-hosted\n      - Linux"), True),
    ("ci.yml: runs-on per Ausdruck (fail closed)",
     lambda r: mutate(r, f"{WF}/ci.yml", PR_LABELED, "runs-on: ${{ matrix.runner }}"), True),
    ("neuer PR-Workflow mit nur self-hosted",
     lambda r: add(r, f"{WF}/neu.yml",
                   "name: neu\non:\n  pull_request:\njobs:\n  x:\n    runs-on: self-hosted\n"
                   "    steps:\n      - run: id\n"), True),
    ("PR-Trigger in Kurzform `on: [push, pull_request_target]`",
     lambda r: add(r, f"{WF}/neu.yml",
                   "name: neu\non: [push, pull_request_target]\njobs:\n  x:\n"
                   "    runs-on: [self-hosted]\n    steps:\n      - run: id\n"), True),
    ("release.yml bekommt pull_request-Trigger",
     lambda r: mutate(r, f"{WF}/release.yml", "on:\n", "on:\n  pull_request:\n"), True),
    ("ci.yml verlangt zusaetzlich vakt-trusted",
     lambda r: mutate(r, f"{WF}/ci.yml", PR_LABELED, "runs-on: [self-hosted, vakt-pr, vakt-trusted]"), True),
    # Gegenrichtung: vertrauenswuerdige Workflows.
    ("release.yml: nur self-hosted (koennte auf PR-Runner landen)",
     lambda r: mutate(r, f"{WF}/release.yml", TRUSTED, "runs-on: self-hosted"), True),
    ("deploy-sites.yml: vakt-trusted entfernt",
     lambda r: mutate(r, f"{WF}/deploy-sites.yml", "runs-on: [self-hosted, Linux, X64, vakt-trusted]",
                      "runs-on: [self-hosted, Linux, X64]"), True),
    ("promote.yml: vakt-pr statt vakt-trusted",
     lambda r: mutate(r, f"{WF}/promote.yml", TRUSTED, "runs-on: [self-hosted, vakt-pr]"), True),
    ("db-ops.yml: runs-on per Ausdruck (fail closed)",
     lambda r: mutate(r, f"{WF}/db-ops.yml", TRUSTED, "runs-on: ${{ inputs.runner }}"), True),
    # Gegenproben: muss gruen bleiben.
    ("Block-Liste mit vakt-pr",
     lambda r: mutate(r, f"{WF}/kernweg-guard.yml", PR_LABELED,
                      "runs-on:\n      - self-hosted\n      - vakt-pr"), False),
    ("Workflow ohne PR-Trigger mit vakt-trusted",
     lambda r: add(r, f"{WF}/neu.yml",
                   "name: neu\non:\n  push:\n    tags: ['v*']\njobs:\n  x:\n"
                   "    runs-on: [self-hosted, vakt-trusted]\n    steps:\n      - run: id\n"), False),
    ("Workflow ohne PR-Trigger mit nur self-hosted ist rot",
     lambda r: add(r, f"{WF}/neu.yml",
                   "name: neu\non:\n  push:\n    tags: ['v*']\njobs:\n  x:\n    runs-on: self-hosted\n"
                   "    steps:\n      - run: id\n"), True),
    ("PR-Workflow auf GitHub-gehostetem Runner",
     lambda r: add(r, f"{WF}/neu.yml",
                   "name: neu\non:\n  pull_request:\njobs:\n  x:\n    runs-on: ubuntu-latest\n"
                   "    steps:\n      - run: id\n"), False),
    ("Kommentarzeile mit runs-on: self-hosted zaehlt nicht",
     lambda r: mutate(r, f"{WF}/ci.yml", "jobs:\n", "jobs:\n  # runs-on: self-hosted\n"), False),
]


def main() -> int:
    failures = 0
    base = fresh()
    rc = gate.run(base)
    if rc != 0:
        print("FAIL Baseline ist rot")
        failures += 1
    shutil.rmtree(base)
    for desc, change, want_red in CASES:
        root = fresh()
        change(root)
        rc = gate.run(root)
        shutil.rmtree(root)
        ok = (rc != 0) == want_red
        print(f"{'ok  ' if ok else 'FAIL'} {desc} (erwartet {'rot' if want_red else 'gruen'}, exit {rc})")
        failures += 0 if ok else 1
    print(f"G-RUNNER Selbsttest: {len(CASES) + 1} Faelle, {failures} Fehler")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
