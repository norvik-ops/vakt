// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/matharnica/vakt/internal/billing/licensing"
)

// TestSeatsDB_ParallelIssueRespectsSeatCap: Zehn gleichzeitige Ausgaben für zehn
// verschiedene Organisationen gegen ein Abo mit zwei bezahlten Plätzen ergeben genau
// zwei signierte Lizenzen. Vorher lasen alle Anfragen „1 Platz frei" und signierten je
// einen Schlüssel (Prüfen-dann-Schreiben ohne Sperre, lokal 7–10 Lizenzen je Lauf).
//
// Gegen echtes Postgres — die Sperre ist eine Eigenschaft der Datenbank, nicht des Go-Codes.
func TestSeatsDB_ParallelIssueRespectsSeatCap(t *testing.T) {
	db := linkDB(t)
	ctx := context.Background()
	tag := linkTag(t)

	var subID string
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO billing_quote_requests (company_name, email, approval_token_hash, status, product, interval, quantity, paid_at)
		VALUES ('ZZZ Seat Race', $1, 'not-a-real-hash', 'paid', 'pro', 'year', 2, NOW())
		RETURNING id::text`, "zzz-seat-"+tag+"@example.invalid").Scan(&subID))
	t.Cleanup(func() {
		c := context.Background()
		_, _ = db.Exec(c, `DELETE FROM billing_invoices WHERE subscription_id = $1::uuid`, subID)
		_, _ = db.Exec(c, `DELETE FROM billing_licenses WHERE subscription_id = $1::uuid`, subID)
		_, _ = db.Exec(c, `DELETE FROM billing_quote_requests WHERE id = $1::uuid`, subID)
	})
	addPaidInvoice(t, db, subID, time.Now().AddDate(1, 0, 0))

	sink := newSMTPSink(t)
	host, port, err := net.SplitHostPort(sink.addr)
	require.NoError(t, err)
	iss := licensing.NewIssuer(testSigningKey(t),
		licensing.SMTPConfig{Host: host, Port: port, From: "billing@example.invalid"})
	seats := NewSeats(db, iss)

	const parallel = 10
	var (
		wg               sync.WaitGroup
		mu               sync.Mutex
		issued, rejected int
		other            []error
	)
	start := make(chan struct{})
	for i := 0; i < parallel; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, err := seats.Issue(ctx, subID, fmt.Sprintf("ZZZ Kunde %d", i), "", "test")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				issued++
			case errors.Is(err, ErrNoSeatsLeft):
				rejected++
			default:
				other = append(other, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	require.Empty(t, other, "unerwartete Fehler")
	require.Equal(t, 2, issued, "genau zwei Plätze bezahlt")
	require.Equal(t, parallel-2, rejected)

	var rows, signed int
	require.NoError(t, db.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE license_key <> '')
		  FROM billing_licenses WHERE subscription_id = $1::uuid`, subID).Scan(&rows, &signed))
	require.Equal(t, 2, rows, "Lizenzzeilen in der DB")
	require.Equal(t, 2, signed, "signierte Schlüssel in der DB")

	// Neuausstellung für eine Organisation, die schon einen Platz hat, bleibt erlaubt.
	var known string
	require.NoError(t, db.QueryRow(ctx,
		`SELECT org_name FROM billing_licenses WHERE subscription_id = $1::uuid LIMIT 1`, subID).Scan(&known))
	_, err = seats.Issue(ctx, subID, known, "", "test")
	require.NoError(t, err, "Neuausstellung für eine bekannte Organisation")
}
