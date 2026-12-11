#!/usr/bin/env python3
"""Selbsttest fuer check_ci_port_bindings.py (PROCESS.md P9: kein Gate ohne Selbsttest).

Drei Abnahmen: gruen auf der echten Baseline, rot bei jeder eingebauten Regression
(je Pruefteil A/B/C mindestens eine), rot bei einer nicht lesbaren Form (fail closed).
"""
from __future__ import annotations

import pathlib
import shutil
import sys
import tempfile

HERE = pathlib.Path(__file__).resolve().parent
ROOT = HERE.parent
sys.path.insert(0, str(HERE))
import check_ci_port_bindings as gate  # noqa: E402

FILES = list(gate.WORKFLOWS) + [gate.OVERLAY, gate.CUSTOMER_COMPOSE]
GO_SAMPLE = "backend/internal/integration_test/middleware_chain_real_test.go"


def fresh() -> pathlib.Path:
    tmp = pathlib.Path(tempfile.mkdtemp(prefix="gport-"))
    for f in FILES + [GO_SAMPLE]:
        dst = tmp / f
        dst.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy(ROOT / f, dst)
    return tmp


def mutate(root: pathlib.Path, rel: str, old: str, new: str) -> None:
    p = root / rel
    text = p.read_text(encoding="utf-8")
    assert old in text, f"Fixture-Anker fehlt in {rel}: {old!r} — Selbsttest an die Datei anpassen"
    p.write_text(text.replace(old, new, 1), encoding="utf-8")


CASES = [
    # (Beschreibung, Datei, alt, neu, erwartet rot?)
    ("A: Service-Port ohne 127.0.0.1", ".github/workflows/ci.yml",
     "- 127.0.0.1::5432", "- 15432:5432", True),
    ("A: Flow-Liste unter ports", ".github/workflows/ci.yml",
     "ports:\n          - 127.0.0.1::6379", "ports: ['16379:6379']", True),
    ("A: docker run -p ohne 127.0.0.1", ".github/workflows/kernweg-guard.yml",
     "run: python3 scripts/check_kernweg_guard_test.py",
     "run: docker run -d -p 8080:80 nginx", True),
    ("B: Overlay-Port ohne 127.0.0.1", gate.OVERLAY,
     '"127.0.0.1:${KW_MAIL_PORT:?}:8025"', '"${KW_MAIL_PORT:?}:8025"', True),
    ("B: caddy im Overlay nicht ueberschrieben", gate.OVERLAY,
     "ports: !override", "ports:", True),
    ("C: postgres.Run ohne tclocal.Loopback()", GO_SAMPLE,
     "tclocal.Loopback(),", "", True),
    ("C: GenericContainer ohne tclocal.Request", GO_SAMPLE,
     "tclocal.Request(testcontainers.GenericContainerRequest{",
     "(testcontainers.GenericContainerRequest{", True),
    ("Kontrolle: Kommentar aendern bleibt gruen", gate.OVERLAY,
     "# Kernwege-Overlay", "# Kernwege-Overlay (geaendert)", False),
]


def main() -> int:
    bad = 0
    base = fresh()
    errs, checked, _ = gate.check(base)
    ok = not errs and checked > 0
    bad += not ok
    print(f"{'ok ' if ok else 'BAD'} Baseline gruen ({checked} geprueft){'' if ok else ': ' + '; '.join(errs)}")
    shutil.rmtree(base)

    for desc, rel, old, new, want_red in CASES:
        root = fresh()
        try:
            mutate(root, rel, old, new)
            errs, _, _ = gate.check(root)
        finally:
            shutil.rmtree(root)
        ok = bool(errs) == want_red
        bad += not ok
        print(f"{'ok ' if ok else 'BAD'} {desc}: {'rot' if errs else 'gruen'} (erwartet {'rot' if want_red else 'gruen'})")

    # Fehlende Datei ist nicht gruen.
    root = fresh()
    (root / gate.OVERLAY).unlink()
    errs, _, _ = gate.check(root)
    shutil.rmtree(root)
    ok = bool(errs)
    bad += not ok
    print(f"{'ok ' if ok else 'BAD'} fehlendes Overlay -> rot")

    print("ALL TESTS PASSED" if not bad else f"{bad} FAILED")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
