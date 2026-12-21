# Vakt — Konfigurationsreferenz

> **Diese Datei wurde konsolidiert.** Die vollständige, gepflegte
> Konfigurationsreferenz — alle Umgebungsvariablen, komplette `.env`-Vorlage,
> LDAP/Active Directory, OIDC/SAML SSO, Lizenz, Encryption-at-Rest und
> Verzeichnis-/SIEM-Integrationen — liegt jetzt an **einer** Stelle:
>
> ### ➡ [`docs/wiki/configuration.md`](wiki/configuration.md)

Die früheren Inhalte dieser Datei sind dort vollständig enthalten. Sie wurde auf
einen Verweis reduziert, um Doppelpflege und Drift zwischen zwei
Konfigurationsreferenzen zu vermeiden.

## Updates und Watchtower

`docker-compose.yml` verweist im Watchtower-Kommentar auf diese Datei. Die Update-Strategie
steht in [`UPGRADE.md`](UPGRADE.md). Kurz: **Watchtower aktualisiert ausschließlich Images** laufender Container. Der
`migrate`-Container läuft dabei nicht, neue Datenbankmigrationen fehlen dann. Empfohlen ist
deshalb `scripts/update.sh` (legt vorher ein Backup an und führt die Migrationen aus), bei Bedarf
per Cron.
