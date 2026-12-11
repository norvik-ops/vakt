-- Rückweg zu Migration 275.
--
-- Anfragen auf 'approving' oder 'approval_unclear' gehen auf 'requested' zurück — sonst
-- ließe sich der alte CHECK nicht anlegen. ACHTUNG: Steht eine dort, weil die Rechnung
-- womöglich schon in Lexware ist, erlaubt das eine zweite Freigabe. Vor dem Rückweg prüfen:
--   SELECT id, status, lexware_claim FROM billing_quote_requests
--    WHERE status IN ('approving', 'approval_unclear') OR lexware_claim IS NOT NULL;
UPDATE billing_quote_requests SET status = 'requested' WHERE status IN ('approving', 'approval_unclear');

ALTER TABLE billing_quote_requests
    DROP CONSTRAINT IF EXISTS billing_quote_requests_lexware_claim_check;
ALTER TABLE billing_quote_requests
    DROP COLUMN IF EXISTS lexware_claim,
    DROP COLUMN IF EXISTS claimed_at;

ALTER TABLE billing_quote_requests
    DROP CONSTRAINT IF EXISTS billing_quote_requests_status_check;

ALTER TABLE billing_quote_requests
    ADD CONSTRAINT billing_quote_requests_status_check
        CHECK (status IN ('requested', 'approved', 'paid', 'rejected'));
