-- Rückweg zu Migration 274.
--
-- Verliert die Wiedervorlagen. Kunden, Notizen und Abos bleiben; die Zuordnung neuer
-- Abos läuft danach wieder nur beim Öffnen der Kundenliste (Slice 1).
DROP FUNCTION IF EXISTS billing_customer_after_approval(UUID);
DROP FUNCTION IF EXISTS billing_assign_customer_locked(UUID);

DROP TABLE IF EXISTS billing_followups;
