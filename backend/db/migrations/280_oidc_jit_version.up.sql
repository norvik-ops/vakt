-- OIDC per Oberfläche (Story sso-lauffaehig, Schritt 6 / Teil B, B-7 und B-13).
--
-- jit_provisioning: unbekannte Nutzer bei einem Login über diese Konfiguration
--   automatisch als Viewer anlegen. Standard aus (Entscheid F2). Bestehende Zeilen
--   bekommen ebenfalls „aus“ — OIDC aus der Oberfläche hat vor Teil B nie einen
--   Login getragen, es geht also kein Verhalten verloren.
-- config_version: steigt bei jeder gespeicherten Änderung um genau 1, in derselben
--   Transaktion wie die Änderung (admin.Service.SaveOIDCConfig). Der Login speichert
--   sie mit dem state und vergleicht sie vor dem Code-Tausch (B-4). Eine Version
--   wird nie wiederverwendet: Es gibt keinen Weg, der sie senkt oder die Zeile
--   löscht (DELETE /admin/org/oidc-config ist mit Teil B entfallen).
ALTER TABLE org_oidc_configs
    ADD COLUMN jit_provisioning BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN config_version   BIGINT  NOT NULL DEFAULT 1;

ALTER TABLE org_oidc_configs
    ADD CONSTRAINT org_oidc_configs_config_version_positive CHECK (config_version >= 1);

-- Bestehende Zeilen werden ausgeschaltet. Sie wurden vor Teil B gespeichert, also ohne
-- Re-Authentifizierung, ohne Audit-Eintrag und ohne Mail an die Admins — und sie haben
-- nie einen Login getragen. Ab Teil B würde eine aktive Zeile den Login sofort
-- übernehmen (Vorrang vor CASDOOR_*). Wer sie weiter will, schaltet sie bewusst in der
-- Oberfläche wieder ein; dieser Schritt geht dann durch Re-Authentifizierung, Audit und
-- Mail. URL, Client-ID und Secret bleiben erhalten.
UPDATE org_oidc_configs SET enabled = FALSE;

-- totp_secrets.enrolled_at: wann das TOTP bestätigt wurde (POST /auth/2fa/confirm).
-- Die erneute Bestätigung (B-10) und die MFA-Stufe sensibler Aktionen lassen ein TOTP nur
-- gelten, wenn es vor dem Sitzungsbeginn bzw. vor dem API-Schlüssel eingerichtet wurde.
-- updated_at taugt dafür nicht: Es ändert sich auch bei einem verbrauchten Backup-Code und
-- bei rotate-key. NULL = noch nicht bestätigt (Einrichtung läuft).
-- Backfill für schon bestätigte TOTPs: updated_at, also der jüngste bekannte Zeitpunkt. Das
-- ist die vorsichtige Richtung: Ein Zeitpunkt zu früh ließe ein in derselben Sitzung
-- eingerichtetes TOTP gelten, einer zu spät verlangt höchstens einmal eine neue Anmeldung
-- bzw. einen neuen API-Schlüssel (docs/UPGRADE.md).
ALTER TABLE totp_secrets ADD COLUMN enrolled_at TIMESTAMPTZ;
UPDATE totp_secrets SET enrolled_at = updated_at WHERE enabled = TRUE;
