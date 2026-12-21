# Contributing to Vakt

Danke fürs Interesse, zu Vakt beizutragen. Diese Datei beschreibt, wie Issues, Pull Requests und Sicherheitsmeldungen funktionieren.

## Vorab — Repository-Topologie

Dieses Repository (`norvik-ops/vakt`) ist ein **kuratierter Mirror**. Die Entwicklung findet stromaufwärts in einem Mono-Repo statt, von dem aus per CI hierher synchronisiert wird. **Direkte PRs auf diesen Mirror werden beim nächsten Sync überschrieben.**

So trägst du bei:

- **Bug oder Feature-Wunsch:** Öffne ein [Issue](https://github.com/norvik-ops/vakt/issues). Wir übernehmen es stromaufwärts und pflegen den Fix zurück in den Mirror.
- **Code-Vorschlag:** Öffne trotzdem gern einen PR als Referenz — wir übernehmen die Änderung stromaufwärts (mit Credit) statt sie direkt zu mergen.

## Commit-Style

Conventional Commits sind keine Pflicht, aber empfohlen. Beispiele aus der jüngeren Historie:

- `fix(auth): /auth/login Response enthält user-Objekt`
- `fix(api): /health gibt demo, sso_enabled, version zurück`
- `feat(ai): SSRF-Guard für VAKT_AI_BASE_URL`

Subject ≤ 72 Zeichen, optional ein Body mit dem **Warum**. Das **Was** steht im Diff — schreib in den Body, was ein zukünftiger Maintainer in 6 Monaten wissen muss, das aus dem Code allein nicht klar wird.

## Test-Erwartung

- **Service-Layer**: für jede neue Funktion mit Domain-Invariante einen Test — besonders bei Auth-, Krypto-, Compliance- und Migrationslogik. Geschäftslogik gehört in die Service-Schicht, nicht in den HTTP-Handler.
- **Handler**: ein Happy-Path + ein Validation-Fail.
- **Frontend**: kritische Flows pro Modul mit Playwright (siehe `frontend/e2e/`). Reine View-Komponenten brauchen keine Unit-Tests.
- **CI-Gate**: `make lint` + `go test ./...` + `npm run build` müssen grün sein, bevor du Review anforderst.

Eine 80-%-Coverage-Quote ist **nicht** unsere Regel. Risiko- und Schichten-basiertes Testing geht vor Quoten-Erfüllung.

## Pull Request als Referenz

1. Patch schreiben, Tests schreiben.
2. `make lint` und `make test` lokal grün.
3. Im PR beschreiben: was, warum, wie getestet.

Wir übernehmen die Änderung stromaufwärts (mit Credit) und schließen den PR mit einem Verweis auf den Commit, der sie in den Mirror bringt.

## Sicherheitslücken melden

Bitte **keine öffentlichen Issues** für Sicherheitslücken. Stattdessen:

- E-Mail an `security@norvikops.de` mit Beschreibung + Reproduktion + ggf. PoC.
- Wir bestätigen den Eingang in der Regel innerhalb von 3 Werktagen. Die Ziele für Bestätigung und Fix stehen in [SECURITY.md](SECURITY.md#response-targets).
- Verantwortliche Offenlegung: 90 Tage Frist nach Bestätigung, früher in Abstimmung.

## Verhaltenskodex

Sei höflich, sei genau, sei auf den Code fokussiert. Kein Whataboutism, keine Personenangriffe, keine Diskussion über Politik im Issue-Tracker. Maintainer behalten sich vor, Beiträge oder Kommentare ohne Begründung zu löschen.

## Was wir NICHT annehmen

- **MSP-Portal-Features** mit zentraler Multi-Tenancy — MSPs betreiben je Kunde eine eigene Instanz (siehe [MSP-Onboarding](docs/wiki/msp-onboarding.md)).
- **Phone-Home-Telemetrie** ohne explizites Opt-In — alle ausgehenden Verbindungen stehen abschließend in [SECURITY.md](SECURITY.md#security-architecture).
- **Cloud-SaaS-Integrationen, die Kundendaten an Dritte senden** (Jira Cloud, Atlassian, etc.) — die Jira-Integration wurde deshalb in v0.5.2 wieder entfernt (Auftragsverarbeitung nach Art. 28 DSGVO).
- **CDN-Abhängigkeiten** für Frontend-Assets — die Plattform muss vollständig self-hosted laufen.

Wenn du unsicher bist, ob deine Idee ins Produkt passt: öffne ein Issue mit dem Label `question`, bevor du Code schreibst.

## Lizenz

Beiträge stehen unter der [Elastic License v2](LICENSE). Kommerzielle Weiterverkäufe als Managed-Service sind nicht gestattet — Self-Hosted-Nutzung ist frei.

Danke!
