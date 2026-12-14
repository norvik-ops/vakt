-- Mailstatus im Geldweg und Alarm-Drosselung.
--
-- 1. billing_mail_outbox: Jede Mail, die zu einer Rechnung gehört (Erstrechnung mit
--    vorläufigem Schlüssel, Folgerechnung, Vollschlüssel nach der Zahlung), bekommt eine
--    Zeile, und zwar in derselben Transaktion wie die Rechnungs- bzw. Schlüsselzeile.
--    Bisher ging die Mail nach dem Commit ohne Spur raus: Starb der Prozess dazwischen
--    oder scheiterte der Versand, war der Schlüssel gespeichert, aber nichts merkte, dass
--    der Kunde ihn nie bekam.
--
--    Ablauf: pending -> sending (beansprucht, attempts + 1) -> sent.
--    Scheitert der Versand, geht die Zeile zurück auf pending; nach maxMailAttempts auf
--    failed (Alarm). Bleibt eine Zeile auf sending hängen (Absturz WÄHREND des Versands),
--    wird sie nie automatisch wiederholt — die Mail kann schon draußen sein. Sie geht als
--    Alarm an einen Menschen. So entsteht nie eine zweite Mail.
--    UNIQUE (invoice_id, kind): je Rechnung höchstens eine Mail jeder Art.
--
-- 2. billing_alerts: welche Alarme schon per Mail gemeldet wurden. Der Alarm-Lauf meldet
--    einen neuen Befund sofort und erinnert danach höchstens einmal am Tag. Ein erledigter
--    Befund verschwindet aus der Tabelle.
--
-- Additiv: zwei neue Tabellen, bestehende Zeilen bleiben unberührt (alte Rechnungen haben
-- keine Outbox-Zeile und werden nie nachträglich gemailt).

CREATE TABLE IF NOT EXISTS billing_mail_outbox (
    id         UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    invoice_id UUID        NOT NULL REFERENCES billing_invoices (id) ON DELETE CASCADE,
    kind       TEXT        NOT NULL
               CHECK (kind IN ('first_invoice', 'renewal_invoice', 'full_key')),
    status     TEXT        NOT NULL DEFAULT 'pending'
               CHECK (status IN ('pending', 'sending', 'sent', 'failed')),
    attempts   INTEGER     NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (invoice_id, kind)
);

-- Der Abgleich und der Alarm lesen nur, was nicht verschickt ist. Prädikat ohne
-- volatile Funktion (SQLSTATE 42P17).
CREATE INDEX IF NOT EXISTS idx_billing_mail_outbox_open
    ON billing_mail_outbox (status)
    WHERE status <> 'sent';

COMMENT ON TABLE billing_mail_outbox IS
    'Mailstatus je Rechnung und Mailart. pending = noch zu senden, sending = Versand '
    'läuft oder ist abgestürzt (nie automatisch wiederholt), sent = verschickt, '
    'failed = nach mehreren Versuchen aufgegeben (Alarm).';

CREATE TABLE IF NOT EXISTS billing_alerts (
    alert_key      TEXT        PRIMARY KEY,
    first_seen_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_mailed_at TIMESTAMPTZ
);

COMMENT ON TABLE billing_alerts IS
    'Offene Billing-Alarme und wann sie zuletzt per Mail gemeldet wurden (Drosselung). '
    'Ein erledigter Befund wird gelöscht.';
