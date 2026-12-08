-- Rueckweg zu Migration 273.
--
-- Verliert die Notizen je Kunde und die Kundenklammer selbst. Die Abos bleiben
-- vollstaendig erhalten: Ihre Kontaktdaten standen nie nur in billing_customers,
-- sondern weiter am Abo (die Migration war additiv).
DROP FUNCTION IF EXISTS billing_assign_customer(UUID);
DROP FUNCTION IF EXISTS billing_derive_stage(UUID);

DROP INDEX IF EXISTS idx_billing_quote_requests_customer;
ALTER TABLE billing_quote_requests DROP COLUMN IF EXISTS customer_id;

DROP TABLE IF EXISTS billing_customer_notes;
DROP TABLE IF EXISTS billing_customers;
