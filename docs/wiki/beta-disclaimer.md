# Vakt — Status, Support & Erwartungsmanagement

Vakt ist live und wird verkauft; Vakt Pro läuft unter der veröffentlichten
[SLA](https://vakt.norvikops.de/sla). Dieses Dokument macht transparent, was das für
Support, Betrieb und Geschäftskontinuität bedeutet — damit es vorab klar ist, statt
im Fragebogen.

## Stabilität & Upgrades

- **Funktionsumfang:** Vakt Comply mit Asset-Inventar. Community enthält die
  Frameworks NIS2 und ISO 27001:2022; Pro ergänzt u. a. BSI IT-Grundschutz und
  DSGVO-TOM (vollständige Liste: [Vakt Comply](modules/comply.md)).
- **Stabilität:** Kern-Pfade (Auth, Krypto, Migrationen, Audit-Log) sind getestet
  und durch CI-Gates abgesichert. Vor Produktivnutzung **Backups** einrichten
  (siehe unten).
- **Änderungen:** werden im `CHANGELOG.md` dokumentiert; Migrationen laufen
  über `golang-migrate`. Vor Upgrades das Changelog lesen.

## Support

- **Vakt Pro:** Support nach der [SLA](https://vakt.norvikops.de/sla) (E-Mail, Ziel
  für die erste Antwort: 3 Werktage).
- **Community Edition:** Best-Effort über GitHub Issues, ohne zugesicherte
  Reaktionszeit.
- Sicherheitsrelevante Meldungen siehe `SECURITY.md` /
  `/.well-known/security.txt`.

## Datensicherung — Verantwortung des Betreibers

Vakt ist **self-hosted**: alle Daten liegen in deiner Infrastruktur. Die
Datensicherung liegt damit in **deiner** Verantwortung.

- Nutze die mitgelieferten Skripte `scripts/backup.sh` / `restore.sh` /
  `backup-verify.sh` (signiert + verschlüsselt) und richte geplante Backups ein.
- Teste den **Restore-Pfad** regelmäßig — ein ungetestetes Backup ist kein Backup.
- Runbook: [`docs/runbooks/disaster-recovery.md`](../runbooks/disaster-recovery.md)
  (inkl. letztem verifizierten Restore-Drill + gemessener RTO).

## Geschäftskontinuität (ehrlich, kein Vertrag)

Vakt wird aktuell maßgeblich von **einer Schlüsselperson** entwickelt und
betrieben (niedriger „Bus-Faktor"). Das ist transparent zu nennen:

- Der Quellcode ist **source-available** (Elastic License v2). Selbst im Fall, dass
  der Maintainer ausfällt, bleibt dein Self-Hosted-Betrieb lauffähig, und der Code
  ist auditierbar/forkbar — es gibt keine proprietäre Cloud-Abhängigkeit.
- Es gibt **keine Telemetrie** und **keine** zentrale Norvik-Infrastruktur, von der
  dein Betrieb abhängt. Die einzige Verbindung zu uns ist die Pro-Lizenz-Erneuerung
  (nur der Lizenz-Token, bei Jahreslizenz ~1×/Jahr, abschaltbar mit
  `VAKT_LICENSE_AUTORENEW=false`) — und selbst wenn wir morgen verschwinden, läuft
  dein Schlüssel bis zum Ende des Zeitraums, den du bezahlt hast. Die Community
  Edition ruft nie an.

## Kurzfassung für Procurement/Security-Fragebögen

> Vakt Pro hat einen vertraglichen Support nach SLA (vakt.norvikops.de/sla); die
> Community Edition wird best-effort unterstützt. Datensicherung und Restore liegen beim Betreiber
> (Skripte + Runbook mitgeliefert). Der Code ist source-available (ELv2), self-
> hosted, ohne Telemetrie — Geschäftskontinuität ist dadurch unabhängig vom
> Anbieter gegeben.
