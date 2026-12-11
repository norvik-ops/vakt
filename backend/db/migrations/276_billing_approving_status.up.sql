-- Lexware-Schreibvorgänge beanspruchen ihr Abo, bevor Lexware gerufen wird (Story
-- docs/stories/billing-crm-und-panel-design.md, Abschnitt 11).
--
-- Bisher las die Freigabe den Status ohne Sperre, legte Kontakt und Rechnung in Lexware
-- an und schrieb erst danach in die Datenbank. In diesem Fenster konnte dieselbe Anfrage
-- ein zweites Mal freigegeben werden (zwei finalisierte Rechnungen) oder ihr Lead bzw.
-- ihr Abo gelöscht werden (eine Rechnung in Lexware ohne Anfrage). Dieselbe Lücke hatten
-- „In zahlendes Abo umwandeln" und die Verlängerung.
--
-- 1. Freigabe: neuer Status 'approving', atomar gesetzt per
--    UPDATE … WHERE status = 'requested' RETURNING. Ist der Ausgang in Lexware UNKLAR
--    (Zeitlimit, Transportfehler, 5xx — die Rechnung kann trotzdem entstanden sein),
--    wechselt die Anfrage auf 'approval_unclear' und wartet auf einen Menschen. Zurück
--    auf 'requested' geht sie nur, wenn sicher nichts angelegt wurde.
-- 2. Umwandeln und Verlängern ändern den Status eines bezahlten Abos nicht (davon hängt
--    die Lizenz ab). Sie beanspruchen das Abo über lexware_claim: 'converting'/'renewing'
--    während des Vorgangs, '…_unclear' bei unklarem Ausgang.
-- 3. claimed_at: seit wann beansprucht. Hängt ein Anspruch länger als zehn Minuten
--    (Absturz mitten im Vorgang), zeigt das Panel ihn ebenfalls als unklar.
--
-- Additiv: ein erweiterter CHECK und zwei neue, leere Spalten. billing_derive_stage
-- zählt 'approving' und 'approval_unclear' wie 'requested' (Lead).

ALTER TABLE billing_quote_requests
    DROP CONSTRAINT IF EXISTS billing_quote_requests_status_check;

ALTER TABLE billing_quote_requests
    ADD CONSTRAINT billing_quote_requests_status_check
        CHECK (status IN ('requested', 'approving', 'approval_unclear', 'approved', 'paid', 'rejected'));

ALTER TABLE billing_quote_requests
    ADD COLUMN IF NOT EXISTS claimed_at    TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS lexware_claim TEXT;

ALTER TABLE billing_quote_requests
    ADD CONSTRAINT billing_quote_requests_lexware_claim_check
        CHECK (lexware_claim IN ('converting', 'renewing', 'convert_unclear', 'renew_unclear'));

COMMENT ON COLUMN billing_quote_requests.lexware_claim IS
    'Laufender (converting/renewing) oder unklar ausgegangener (…_unclear) Lexware-'
    'Schreibvorgang an einem bezahlten Abo. NULL = nichts läuft. Ein …_unclear-Wert '
    'sperrt Verlängern, Umwandeln und Löschen, bis ein Mensch in Lexware nachgesehen hat.';
