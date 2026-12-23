-- Rückweg zu 280_oidc_jit_version.up.sql. Die Zeilen bleiben, nur JIT-Schalter und
-- Version gehen verloren (danach gilt wieder JIT aus, wie vor Teil B).
--
-- Nicht zurückgeholt wird der alte Wert von `enabled`: Der Hinweg hat alle Zeilen
-- ausgeschaltet und sich den vorigen Zustand nicht gemerkt. Nach dem Rückweg bleiben
-- sie aus, bis jemand sie wieder einschaltet. Vor Teil B hat eine aktive Zeile ohnehin
-- keinen Login getragen, es geht also kein Login-Verhalten verloren.
ALTER TABLE totp_secrets DROP COLUMN IF EXISTS enrolled_at;

ALTER TABLE org_oidc_configs
    DROP CONSTRAINT IF EXISTS org_oidc_configs_config_version_positive,
    DROP COLUMN IF EXISTS config_version,
    DROP COLUMN IF EXISTS jit_provisioning;
