-- Kundenverwaltung im Billing-Panel, Slice 3 (Story docs/stories/billing-crm-und-panel-design.md,
-- Abschnitt 5 und 10).
--
-- 1. Wiedervorlagen: ein Termin je Kunde, an dem er wieder auf den Tisch soll.
-- 2. Lead bei der Anfrage: Die Zuordnung Abo -> Kunde, die Slice 1 erst beim Öffnen
--    der Kundenliste machte, läuft jetzt auch direkt beim Anlegen der Anfrage und nach
--    der Freigabe. Dafür zwei Funktionen um billing_assign_customer (Migration 274),
--    damit die Regel weiter genau EINMAL in SQL steht.
--
-- Additiv: neue Tabelle, neue Funktionen, keine Änderung an bestehenden Spalten.

CREATE TABLE IF NOT EXISTS billing_followups (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    customer_id UUID        NOT NULL REFERENCES billing_customers (id) ON DELETE CASCADE,
    due_on      DATE        NOT NULL,
    title       TEXT        NOT NULL,
    done_at     TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_by  TEXT        NOT NULL DEFAULT '',

    CONSTRAINT billing_followups_title_check
        CHECK (char_length(title) BETWEEN 1 AND 200)
);

-- Die offenen, nach Fälligkeit: Übersicht, Navigationszähler, Liste. Das Prädikat
-- ist unveränderlich (kein NOW() im WHERE eines Partial-Index, SQLSTATE 42P17).
CREATE INDEX IF NOT EXISTS idx_billing_followups_open
    ON billing_followups (due_on) WHERE done_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_billing_followups_customer
    ON billing_followups (customer_id, due_on);

COMMENT ON TABLE billing_followups IS
    'Wiedervorlagen je Kunde. Der Titel ist Freitext und wird nie geloggt.';

-- Wie billing_assign_customer, aber unter derselben Transaktionssperre, die das Panel
-- beim Zuordnen nimmt (assignOrphans). Ohne sie können eine Anfrage und ein
-- gleichzeitiger Aufruf der Kundenliste für dieselbe Mail zwei Kunden anlegen.
CREATE OR REPLACE FUNCTION billing_assign_customer_locked(p_sub UUID) RETURNS UUID
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(hashtext('billing_assign_customer'));
    RETURN billing_assign_customer(p_sub);
END
$$;

-- Nach der Freigabe eines Abos: Kunde sicherstellen, Lexware-Kontakt am Kunden
-- verknüpfen, Stufe nachziehen (freigegeben -> kunde, billing_derive_stage).
--
-- Verknüpft wird nur, wenn der Kunde noch keinen Kontakt hat UND kein anderer Kunde
-- diesen Kontakt schon trägt (UNIQUE). Sonst bleibt alles, wie es ist — zusammenführen
-- zweier Kunden ist eine Entscheidung für einen Menschen, keine für einen Trigger.
-- Idempotent: Ein zweiter Aufruf ändert nichts.
CREATE OR REPLACE FUNCTION billing_customer_after_approval(p_sub UUID) RETURNS UUID
LANGUAGE plpgsql AS $$
DECLARE
    cid     UUID;
    contact TEXT;
BEGIN
    cid := billing_assign_customer_locked(p_sub);
    IF cid IS NULL THEN
        RETURN NULL;
    END IF;

    SELECT NULLIF(btrim(COALESCE(lexware_contact_id, '')), '') INTO contact
      FROM billing_quote_requests WHERE id = p_sub;

    IF contact IS NOT NULL THEN
        UPDATE billing_customers
           SET lexware_contact_id = contact, sync_state = 'nicht_geprueft', updated_at = NOW()
         WHERE id = cid
           AND lexware_contact_id IS NULL
           AND NOT EXISTS (SELECT 1 FROM billing_customers o WHERE o.lexware_contact_id = contact);
    END IF;

    UPDATE billing_customers
       SET stage = billing_derive_stage(cid), updated_at = NOW()
     WHERE id = cid AND stage IS DISTINCT FROM billing_derive_stage(cid);
    RETURN cid;
END
$$;
