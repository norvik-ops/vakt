// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"context"
	"time"
)

// Verlauf eines Kunden, Slice 3 (Story 3.2 und AK 2): Notizen, Wiedervorlagen, Abo-,
// Rechnungs- und Lizenz-Ereignisse chronologisch, neueste zuerst.
//
// Keine eigene Tabelle. Jede Zeile ist ein Zeitstempel, der ohnehin gespeichert ist —
// eine Ereignistabelle wäre eine zweite Kopie derselben Fakten, und die zwei liefen
// auseinander. Grenze daraus: Was keinen Zeitstempel hat, erscheint nicht (Storno
// einer Rechnung, Rabatt-Änderung, die Abo-Notiz). Abgleich-Ereignisse kommen mit dem
// Abgleich-Log aus Slice 2.

// historyRow ist ein Eintrag im Verlauf.
type historyRow struct {
	At   string // 02.01.2006, 15:04
	Kind string // note | followup | sub | invoice | licence — wählt das Icon
	Text string // die Zeile, die der Mensch liest
	Body string // nur bei Notizen: der Notiztext
	By   string // nur bei Notizen und Wiedervorlagen
	Href string // optional: wohin die Zeile führt

	// NoteID: nur bei Notizen — die ID für „Notiz löschen" (delete.go).
	NoteID string
}

// historyIcon ordnet der Art ein Lucide-Icon zu.
func (r historyRow) Icon() string {
	switch r.Kind {
	case "note":
		return "sticky-note"
	case "followup":
		return "calendar-clock"
	case "invoice":
		return "receipt"
	case "licence":
		return "key-round"
	default:
		return "repeat"
	}
}

// historyLimit begrenzt die Länge — bei einem Ein-Personen-Betrieb großzügig, aber
// keine Seite mit zehntausend Zeilen, wenn ein Test-Kunde Jahre lang verlängert.
const historyLimit = 300

func (s customerStore) history(ctx context.Context, customerID string) ([]historyRow, error) {
	rows, err := s.db.Query(ctx, `
		WITH subs AS (
			SELECT id, product, interval, created_at, approved_at, paid_at, cancelled_at, is_free
			  FROM billing_quote_requests WHERE customer_id = $1::uuid
		), ev AS (
			SELECT n.created_at AS at, 'note' AS kind, 'Notiz' AS text, n.body AS body, n.created_by AS by, '' AS href, n.id::text AS ref
			  FROM billing_customer_notes n WHERE n.customer_id = $1::uuid
			UNION ALL
			SELECT f.created_at, 'followup', 'Wiedervorlage angelegt für den ' || to_char(f.due_on, 'DD.MM.YYYY') || ': ' || f.title,
			       '', f.created_by, '', ''
			  FROM billing_followups f WHERE f.customer_id = $1::uuid
			UNION ALL
			SELECT f.done_at, 'followup', 'Wiedervorlage erledigt: ' || f.title, '', '', '', ''
			  FROM billing_followups f WHERE f.customer_id = $1::uuid AND f.done_at IS NOT NULL
			UNION ALL
			SELECT s.created_at, 'sub', CASE WHEN s.is_free THEN 'Freilizenz angelegt' ELSE 'Anfrage eingegangen' END
			       || ' (' || s.product || '/' || s.interval || ')', '', '', '/subscriptions/' || s.id::text, ''
			  FROM subs s
			UNION ALL
			SELECT s.approved_at, 'sub', CASE WHEN s.is_free THEN 'Freilizenz freigegeben' ELSE 'Freigegeben, Rechnung erstellt' END,
			       '', '', '/subscriptions/' || s.id::text, ''
			  FROM subs s WHERE s.approved_at IS NOT NULL
			UNION ALL
			SELECT s.paid_at, 'sub', 'Abo bezahlt', '', '', '/subscriptions/' || s.id::text, ''
			  FROM subs s WHERE s.paid_at IS NOT NULL AND NOT s.is_free
			UNION ALL
			SELECT s.cancelled_at, 'sub', 'Abo gekündigt', '', '', '/subscriptions/' || s.id::text, ''
			  FROM subs s WHERE s.cancelled_at IS NOT NULL
			UNION ALL
			SELECT i.created_at, 'invoice', 'Rechnung ' || i.lexware_invoice_id || ' erstellt', '', '',
			       '/invoices/' || i.lexware_invoice_id || '/pdf', ''
			  FROM billing_invoices i JOIN subs s ON s.id = i.subscription_id
			UNION ALL
			SELECT i.paid_at, 'invoice', 'Rechnung ' || i.lexware_invoice_id || ' bezahlt', '', '',
			       '/invoices/' || i.lexware_invoice_id || '/pdf', ''
			  FROM billing_invoices i JOIN subs s ON s.id = i.subscription_id
			 WHERE i.paid_at IS NOT NULL AND i.net_amount_cents > 0
			UNION ALL
			SELECT i.reminded_at, 'invoice', 'Zahlungserinnerung zu ' || i.lexware_invoice_id || ' verschickt', '', '',
			       '/invoices/' || i.lexware_invoice_id || '/pdf', ''
			  FROM billing_invoices i JOIN subs s ON s.id = i.subscription_id
			 WHERE i.reminded_at IS NOT NULL
			UNION ALL
			SELECT l.created_at, 'licence',
			       CASE l.kind WHEN 'trial' THEN 'Vorläufiger Schlüssel ausgestellt' ELSE 'Schlüssel ausgestellt' END
			       || ' für ' || l.org_name, '', '', '/subscriptions/' || s.id::text, ''
			  FROM billing_licenses l JOIN subs s ON s.id = l.subscription_id
			UNION ALL
			SELECT l.revoked_at, 'licence', 'Schlüssel gesperrt für ' || l.org_name, '', '', '/subscriptions/' || s.id::text, ''
			  FROM billing_licenses l JOIN subs s ON s.id = l.subscription_id
			 WHERE l.revoked_at IS NOT NULL
		)
		SELECT at, kind, text, body, by, href, ref FROM ev ORDER BY at DESC, kind LIMIT $2`, customerID, historyLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []historyRow
	for rows.Next() {
		var r historyRow
		var at time.Time
		if err := rows.Scan(&at, &r.Kind, &r.Text, &r.Body, &r.By, &r.Href, &r.NoteID); err != nil {
			return nil, err
		}
		r.At = at.In(berlin).Format("02.01.2006, 15:04")
		out = append(out, r)
	}
	return out, rows.Err()
}
