-- Rückweg zu Migration 276. Verliert den Mailstatus: Ausstehende Mails werden danach
-- nicht mehr nachgeholt. Vorher prüfen:
--   SELECT status, count(*) FROM billing_mail_outbox GROUP BY status;
DROP TABLE IF EXISTS billing_alerts;
DROP TABLE IF EXISTS billing_mail_outbox;
