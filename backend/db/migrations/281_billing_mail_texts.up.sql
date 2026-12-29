-- Signatur und (später) Texte der Kunden-Mails, änderbar im Billing-Panel.
-- Story: docs/stories/billing-mail-und-signatur-editor.md (Slice 1).
--
-- Nur anhängend: Jede Änderung ist eine neue Zeile, die jüngste Zeile je kind gilt.
-- Damit sind Verlauf (wer, wann) und Zurücksetzen dieselbe Sache: body = NULL heißt
-- „auf den Standardtext aus dem Code zurückgesetzt“. Gelöscht wird nie — der Verlauf
-- belegt, welcher Text an Kunden ging.
--
-- Slice 1 nutzt nur kind = 'signature'. Der CHECK enthält schon die neun Mail-Arten
-- aus Slice 2, damit dafür keine weitere Migration nötig ist. subject ist bei
-- 'signature' immer NULL.
--
-- Kein Fremdschlüssel: created_by ist die Access-Mail bzw. „local (ssh tunnel)“.
-- Additiv: neue Tabelle, nichts Bestehendes ändert sich. Ohne Zeile gilt überall der
-- Standardtext aus dem Code.

CREATE TABLE IF NOT EXISTS billing_mail_texts (
    id         UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    kind       TEXT        NOT NULL
               CHECK (kind IN ('signature', 'first_invoice', 'full_key', 'seat_key',
                               'renewal_invoice', 'reminder', 'resend_key', 'free_key',
                               'expiring_key', 'portal_link')),
    subject    TEXT        NULL,
    body       TEXT        NULL,
    created_by TEXT        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (kind <> 'signature' OR subject IS NULL),
    -- Obergrenzen als letzte Sicherung. Die eigentliche Prüfung (Signatur: 500 Zeichen,
    -- 8 Zeilen) macht der Handler.
    CHECK (body IS NULL OR char_length(body) <= 20000),
    CHECK (subject IS NULL OR char_length(subject) <= 300)
);

CREATE INDEX IF NOT EXISTS idx_billing_mail_texts_kind_created
    ON billing_mail_texts (kind, created_at DESC);

COMMENT ON TABLE billing_mail_texts IS
    'Signatur und Texte der Kunden-Mails, nur anhängend. Jüngste Zeile je kind gilt; '
    'body NULL = Standardtext aus dem Code. Verlauf = alle Zeilen.';
