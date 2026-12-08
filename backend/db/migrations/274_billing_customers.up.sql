-- Kundenverwaltung im Billing-Panel, Slice 1 (Story docs/stories/billing-crm-und-panel-design.md).
--
-- Bis hierhin gab es keine Kundentabelle: Ein Abo war eine Zeile in
-- billing_quote_requests, Firmenname und Mail standen JE ABO. Ein Kunde mit zwei Abos
-- hatte seine Daten zweimal, und eine Notiz hing am Abo, nicht am Kunden.
--
-- Additiv und rueckwaertskompatibel: Die alten Spalten am Abo bleiben stehen und
-- werden weiter gelesen (Rechnung, Lexware-Kontakt). Neu ist nur die Klammer darum.

CREATE TABLE IF NOT EXISTS billing_customers (
    id                 UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    stage              TEXT        NOT NULL DEFAULT 'lead',
    source             TEXT        NOT NULL DEFAULT 'manuell',
    company_name       TEXT        NOT NULL,
    contact_name       TEXT        NOT NULL DEFAULT '',
    email              TEXT        NOT NULL DEFAULT '',
    phone              TEXT        NOT NULL DEFAULT '',
    vat_id             TEXT        NOT NULL DEFAULT '',
    street             TEXT        NOT NULL DEFAULT '',
    zip                TEXT        NOT NULL DEFAULT '',
    city               TEXT        NOT NULL DEFAULT '',
    country_code       TEXT        NOT NULL DEFAULT 'DE',
    -- NULL = nicht verknuepft (Lead, Freilizenz). UNIQUE laesst beliebig viele NULL zu.
    lexware_contact_id TEXT        UNIQUE,
    -- Abgleich-Stand (Slice 2). Nur Metadaten, keine Kopie der Lexware-Daten.
    lexware_version    INTEGER,
    sync_state         TEXT        NOT NULL DEFAULT 'nicht_verknuepft',
    sync_checked_at    TIMESTAMPTZ,
    sync_diff_fields   TEXT[],     -- nur Feldnamen, nie Werte
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT billing_customers_stage_check
        CHECK (stage IN ('lead', 'kunde', 'ehemalig')),
    CONSTRAINT billing_customers_source_check
        CHECK (source IN ('formular', 'manuell', 'lexware')),
    CONSTRAINT billing_customers_sync_state_check
        CHECK (sync_state IN ('abgeglichen', 'abweichung', 'nicht_verknuepft', 'nicht_geprueft'))
);

CREATE INDEX IF NOT EXISTS idx_billing_customers_email
    ON billing_customers (lower(email));

CREATE TABLE IF NOT EXISTS billing_customer_notes (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    customer_id UUID        NOT NULL REFERENCES billing_customers (id) ON DELETE CASCADE,
    body        TEXT        NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_by  TEXT        NOT NULL DEFAULT '',

    CONSTRAINT billing_customer_notes_body_check
        CHECK (char_length(body) BETWEEN 1 AND 4000)
);

CREATE INDEX IF NOT EXISTS idx_billing_customer_notes_customer
    ON billing_customer_notes (customer_id, created_at DESC);

COMMENT ON TABLE billing_customer_notes IS
    'Freitext-Notizen je Kunde. Personenbezogen: Der Text wird nie geloggt.';

ALTER TABLE billing_quote_requests
    ADD COLUMN IF NOT EXISTS customer_id UUID REFERENCES billing_customers (id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS idx_billing_quote_requests_customer
    ON billing_quote_requests (customer_id);

-- Stufe aus den Abos: Ein nicht gekuendigtes, freigegebenes oder bezahltes Abo macht
-- den Kunden zum Kunden; sind alle gekuendigt, ist er ehemalig; sonst Lead.
-- Slice 1 hat keine Handpflege der Stufe — sie folgt den Abos. Kommt die Handpflege
-- (Slice 3), muss entschieden werden, ob sie diese Ableitung uebersteuert.
CREATE OR REPLACE FUNCTION billing_derive_stage(p_customer UUID) RETURNS TEXT
LANGUAGE sql STABLE AS $$
    SELECT CASE
             WHEN bool_or(status IN ('approved', 'paid') AND cancelled_at IS NULL) THEN 'kunde'
             WHEN bool_or(status IN ('approved', 'paid')) THEN 'ehemalig'
             ELSE 'lead'
           END
      FROM billing_quote_requests
     WHERE customer_id = p_customer
$$;

-- Ordnet EIN Abo genau einem Kunden zu. Eine Regel fuer die Uebernahme hier unten und
-- fuer Abos, die spaeter dazukommen (das Panel ruft sie fuer Abos ohne Kunde auf) —
-- zwei Implementierungen derselben Regel liefen auseinander.
--
-- Regel (Story 3.2):
--   1. Gleicher Lexware-Kontakt -> derselbe Kunde.
--   2. Sonst gleiche E-Mail (ohne Gross-/Kleinschreibung) -> derselbe Kunde, wenn es
--      GENAU EINEN Kandidaten gibt und keine zwei verschiedenen Lexware-Kontakte
--      vermischt wuerden. Mehrdeutig -> eigener Kunde (lieber doppelt als falsch
--      zusammengelegt; zusammenfuehren kann ein Mensch, auseinanderziehen kaum).
--   3. Sonst ein neuer Kunde aus den Daten dieses Abos.
-- Idempotent: Ein Abo mit Kunde bleibt unveraendert.
CREATE OR REPLACE FUNCTION billing_assign_customer(p_sub UUID) RETURNS UUID
LANGUAGE plpgsql AS $$
DECLARE
    s       billing_quote_requests%ROWTYPE;
    contact TEXT;
    mail    TEXT;
    cid     UUID;
    n       INTEGER;
BEGIN
    SELECT * INTO s FROM billing_quote_requests WHERE id = p_sub FOR UPDATE;
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;
    IF s.customer_id IS NOT NULL THEN
        RETURN s.customer_id;
    END IF;

    contact := NULLIF(btrim(COALESCE(s.lexware_contact_id, '')), '');
    mail    := lower(btrim(s.email));

    IF contact IS NOT NULL THEN
        SELECT id INTO cid FROM billing_customers WHERE lexware_contact_id = contact;
    END IF;

    IF cid IS NULL AND mail <> '' THEN
        SELECT count(*) INTO n
          FROM billing_customers c
         WHERE lower(c.email) = mail
           AND (contact IS NULL OR c.lexware_contact_id IS NULL);
        IF n = 1 THEN
            SELECT id INTO cid
              FROM billing_customers c
             WHERE lower(c.email) = mail
               AND (contact IS NULL OR c.lexware_contact_id IS NULL);
            IF contact IS NOT NULL THEN
                UPDATE billing_customers
                   SET lexware_contact_id = contact, sync_state = 'nicht_geprueft', updated_at = NOW()
                 WHERE id = cid AND lexware_contact_id IS NULL;
            END IF;
        END IF;
    END IF;

    IF cid IS NULL THEN
        INSERT INTO billing_customers
            (stage, source, company_name, contact_name, email, vat_id, street, zip, city,
             country_code, lexware_contact_id, sync_state, created_at)
        VALUES
            ('lead',
             CASE WHEN s.note = 'von Hand im Panel angelegt' THEN 'manuell' ELSE 'formular' END,
             s.company_name, s.contact_name, btrim(s.email), s.vat_id, s.street, s.zip, s.city,
             s.country_code, contact,
             CASE WHEN contact IS NULL THEN 'nicht_verknuepft' ELSE 'nicht_geprueft' END,
             s.created_at)
        RETURNING id INTO cid;
    END IF;

    UPDATE billing_quote_requests SET customer_id = cid WHERE id = p_sub;
    UPDATE billing_customers
       SET stage = billing_derive_stage(cid), updated_at = NOW()
     WHERE id = cid AND stage IS DISTINCT FROM billing_derive_stage(cid);
    RETURN cid;
END
$$;

-- Uebernahme der Bestandsabos. Erst die mit Lexware-Kontakt (sie legen die Kunden an,
-- an die sich Anfragen derselben Mail haengen), jeweils das juengste zuerst — dessen
-- Kontaktdaten werden die des Kunden.
DO $$
DECLARE
    r RECORD;
BEGIN
    FOR r IN
        SELECT id
          FROM billing_quote_requests
         WHERE customer_id IS NULL
         ORDER BY (NULLIF(btrim(COALESCE(lexware_contact_id, '')), '') IS NULL), created_at DESC, id
    LOOP
        PERFORM billing_assign_customer(r.id);
    END LOOP;
END
$$;
