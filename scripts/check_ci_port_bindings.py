#!/usr/bin/env python3
"""G-PORT — CI veroeffentlicht auf dem Produktionsserver keinen Port nach aussen.

Warum (ADR-0099, 2026-12-10): Die PR-CI laeuft auf self-hosted Runnern auf dem
Produktionsserver. Docker veroeffentlicht Ports an ufw vorbei. Ein Service-Container,
ein testcontainers-Postgres oder ein Kernwege-Caddy ohne 127.0.0.1 waere fuer die
Laufzeit des Jobs aus dem Internet erreichbar — Test-Datenbanken mit bekanntem
Passwort, und Ryuk, der auf Zuruf Container per Label loescht.

Was geprueft wird:
  A. Workflows (ci.yml, docs.yml, kernweg-guard.yml): jeder Eintrag unter einem
     `ports:` (Service-Container) beginnt mit `127.0.0.1:`; jedes `docker run`
     mit `-p`/`--publish` in einem `run:` traegt 127.0.0.1.
  B. Kernwege-Overlay (scripts/kernwege/compose.kernwege.yml): jeder Port-Eintrag
     beginnt mit `127.0.0.1:`, und jeder Dienst, der im Kunden-docker-compose.yml
     Ports veroeffentlicht, wird im Overlay mit `ports: !override` ueberschrieben.
  C. Go-Tests unter backend/: jede Datei mit `postgres.Run(` oder
     `testcontainers.GenericContainer(` nutzt je Aufruf `tclocal.Loopback()` bzw.
     `tclocal.Request(` (backend/internal/shared/tclocal).

Was es NICHT prueft:
  * Ob ein GenericContainer-Request seine Ports explizit nennt. Ohne ExposedPorts
    exponiert testcontainers die Image-Ports NACH dem Modifier, also auf 0.0.0.0.
    Alle heutigen Aufrufe nennen sie (geprueft 2026-12-10).
  * Andere testcontainers-Module als postgres (es gibt heute keine weiteren).
  * Ports, die ein Skript zur Laufzeit zusammensetzt (`docker run -p "$X"`).
  * Den Ryuk-Reaper: der wird in den Workflows per TESTCONTAINERS_RYUK_DISABLED
    abgeschaltet, nicht hier geprueft.
  * Flow-Listen (`ports: [ … ]`) liest es nicht — es meldet sie als Fehler
    (fail closed), statt sie zu ueberspringen.

Ausgabe: Nenner (geprueft / Fehler), exit 0 gruen, 1 rot.
"""
from __future__ import annotations

import pathlib
import re
import sys

WORKFLOWS = (".github/workflows/ci.yml", ".github/workflows/docs.yml",
             ".github/workflows/kernweg-guard.yml")
OVERLAY = "scripts/kernwege/compose.kernwege.yml"
CUSTOMER_COMPOSE = "docker-compose.yml"
GO_ROOT = "backend"
HELPER_DIR = "backend/internal/shared/tclocal/"

_PORTS_KEY = re.compile(r"^(\s*)ports:\s*(\S.*)?$")
_ITEM = re.compile(r"^\s*-\s*(.+?)\s*$")
_DOCKER_RUN_PUBLISH = re.compile(r"docker\s+(?:container\s+)?(?:run|create)\b[^\n]*?(?:\s-p\s*|\s--publish[\s=])(\S+)")
_GO_CREATE = re.compile(r"\bpostgres\.Run\(|\btestcontainers\.GenericContainer\(")
_GO_HELPER = re.compile(r"\btclocal\.(?:Loopback\(\)|Request\()")


def _strip(v: str) -> str:
    v = v.split(" #", 1)[0].strip()
    return v.strip("'\"")


def port_blocks(text: str):
    """(zeile, service, wert_des_ports_keys, [eintraege]) fuer jedes `ports:`."""
    lines = text.splitlines()
    out = []
    service = None
    in_services = False
    for i, line in enumerate(lines):
        if re.match(r"^services:\s*$", line):
            in_services = True
            continue
        if re.match(r"^\S", line):
            in_services = line.startswith("services:")
        m_svc = re.match(r"^  ([\w.-]+):\s*$", line)
        if in_services and m_svc:
            service = m_svc.group(1)
        m = _PORTS_KEY.match(line)
        if not m:
            continue
        indent = len(m.group(1))
        tail = (m.group(2) or "").strip()
        items = []
        for nxt in lines[i + 1:]:
            if not nxt.strip() or nxt.strip().startswith("#"):
                continue
            if len(nxt) - len(nxt.lstrip()) <= indent:
                break
            im = _ITEM.match(nxt)
            if im:
                items.append(_strip(im.group(1)))
        out.append((i + 1, service, tail, items))
    return out


def check(root: pathlib.Path):
    errors, checked = [], 0

    # A — Workflows
    for wf in WORKFLOWS:
        p = root / wf
        if not p.exists():
            errors.append(f"{wf}: fehlt — nicht pruefbar")
            continue
        text = p.read_text(encoding="utf-8")
        for ln, _svc, tail, items in port_blocks(text):
            if tail and not tail.startswith("#"):
                errors.append(f"{wf}:{ln}: `ports: {tail}` (Flow-Form) wird nicht gelesen — als Blockliste schreiben")
            for it in items:
                checked += 1
                if not it.startswith("127.0.0.1:"):
                    errors.append(f"{wf}:{ln}: Port `{it}` ohne 127.0.0.1 — auf dem Produktionsserver weltweit offen")
        for m in _DOCKER_RUN_PUBLISH.finditer(text):
            checked += 1
            if not _strip(m.group(1)).startswith("127.0.0.1:"):
                errors.append(f"{wf}: `docker run -p {m.group(1)}` ohne 127.0.0.1")

    # B — Kernwege-Overlay gegen das Kunden-Compose
    ov, cc = root / OVERLAY, root / CUSTOMER_COMPOSE
    if not ov.exists() or not cc.exists():
        errors.append(f"{OVERLAY} oder {CUSTOMER_COMPOSE} fehlt — nicht pruefbar")
    else:
        overridden = set()
        for ln, svc, tail, items in port_blocks(ov.read_text(encoding="utf-8")):
            if tail.startswith("!override"):
                overridden.add(svc)
            elif tail and not tail.startswith("#"):
                errors.append(f"{OVERLAY}:{ln}: `ports: {tail}` wird nicht gelesen")
            for it in items:
                checked += 1
                if not it.startswith("127.0.0.1:"):
                    errors.append(f"{OVERLAY}:{ln}: Port `{it}` ({svc}) ohne 127.0.0.1")
        for ln, svc, _tail, items in port_blocks(cc.read_text(encoding="utf-8")):
            if not items:
                continue
            checked += 1
            if svc not in overridden:
                errors.append(
                    f"{CUSTOMER_COMPOSE}:{ln}: Dienst `{svc}` veroeffentlicht {items}, "
                    f"aber {OVERLAY} ueberschreibt ihn nicht mit `ports: !override`")

    # C — testcontainers in Go-Tests
    go_files = 0
    for p in sorted((root / GO_ROOT).rglob("*.go")):
        rel = p.relative_to(root).as_posix()
        if rel.startswith(HELPER_DIR) or "/spike/" in rel:
            continue
        text = p.read_text(encoding="utf-8", errors="replace")
        code = "\n".join(ln for ln in text.splitlines() if not ln.lstrip().startswith("//"))
        n_create = len(_GO_CREATE.findall(code))
        if not n_create:
            continue
        go_files += 1
        checked += n_create
        n_helper = len(_GO_HELPER.findall(code))
        if n_helper < n_create:
            errors.append(
                f"{rel}: {n_create} Container-Aufbau(ten), aber nur {n_helper}× "
                "tclocal.Loopback()/tclocal.Request( — Ports landen auf 0.0.0.0")

    return errors, checked, go_files


def main(argv: list[str]) -> int:
    root = pathlib.Path(argv[1]) if len(argv) > 1 else pathlib.Path(__file__).resolve().parent.parent
    errors, checked, go_files = check(root)
    print(f"G-PORT — Port-Bindungen der CI auf dem Produktionsserver (ADR-0099)")
    print(f"  geprueft : {checked} Port-Eintraege/Container-Aufbauten "
          f"({len(WORKFLOWS)} Workflows, Kernwege-Overlay, {go_files} Go-Datei(en))")
    print(f"  fehler   : {len(errors)}")
    for e in errors:
        print(f"  · {e}")
    if errors:
        return 1
    print("OK — alles bindet an 127.0.0.1.")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
