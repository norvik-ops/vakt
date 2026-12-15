// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// Eine Rechnung gilt nur als bezahlt, wenn echtes Geld sie ausgleicht.
//
// Live belegt (2026-12-15): Eine per Gutschrift stornierte Rechnung meldet Lexware als
// paymentStatus "balanced", voucherStatus "paid", openAmount 0 — mit einem einzigen
// Posten vom Typ partPaymentCreditNote. Die alte Regel (nur "balanced") stellte dafür
// den Vollschlüssel aus und rückte den Abrechnungszyklus vor.
func TestPaymentSettlement(t *testing.T) {
	cases := []struct {
		name string
		body string
		want settlement
	}{
		{"offen", `{"openAmount":355.81,"paymentStatus":"openRevenue","voucherStatus":"open","paymentItems":[]}`,
			settlementOpen},
		{"Teilzahlung", `{"openAmount":255.81,"paymentStatus":"openRevenue","voucherStatus":"open",
			"paymentItems":[{"paymentItemType":"partPaymentFinancialTransaction","amount":100}]}`,
			settlementOpen},
		{"Überweisung", `{"openAmount":0,"paymentStatus":"balanced","voucherStatus":"paid",
			"paymentItems":[{"paymentItemType":"partPaymentFinancialTransaction","amount":355.81}]}`,
			settlementPaid},
		{"Kasse und Einlage mit Skonto", `{"openAmount":0,"paymentStatus":"balanced","voucherStatus":"paid",
			"paymentItems":[{"paymentItemType":"partPaymentCashBox","amount":100},
			{"paymentItemType":"manualPayment","amount":248.70},{"paymentItemType":"cashDiscount","amount":7.11}]}`,
			settlementPaid},
		{"nur Gutschrift (Live-Fall RE2026-0012)", `{"openAmount":0,"paymentStatus":"balanced","voucherStatus":"paid",
			"paymentItems":[{"paymentItemType":"partPaymentCreditNote","amount":355.81}]}`,
			settlementVoided},
		{"in Lexware storniert", `{"openAmount":0,"paymentStatus":"balanced","voucherStatus":"voided","paymentItems":[]}`,
			settlementVoided},
		{"gemischt: Zahlung und Gutschrift", `{"openAmount":0,"paymentStatus":"balanced","voucherStatus":"paid",
			"paymentItems":[{"paymentItemType":"partPaymentFinancialTransaction","amount":300},
			{"paymentItemType":"partPaymentCreditNote","amount":55.81}]}`,
			settlementUnclear},
		{"Forderungsausfall", `{"openAmount":0,"paymentStatus":"balanced","voucherStatus":"paid",
			"paymentItems":[{"paymentItemType":"irrecoverableReceivable","amount":355.81}]}`,
			settlementUnclear},
		{"unbekannter Typ", `{"openAmount":0,"paymentStatus":"balanced","voucherStatus":"paid",
			"paymentItems":[{"paymentItemType":"partPaymentFinancialTransaction","amount":300},
			{"paymentItemType":"somethingNew","amount":55.81}]}`,
			settlementUnclear},
		{"ausgeglichen ohne Posten", `{"openAmount":0,"paymentStatus":"balanced","voucherStatus":"paid"}`,
			settlementUnclear},
		{"nur Skonto", `{"openAmount":0,"paymentStatus":"balanced","voucherStatus":"paid",
			"paymentItems":[{"paymentItemType":"cashDiscount","amount":355.81}]}`,
			settlementUnclear},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var p Payment
			require.NoError(t, json.Unmarshal([]byte(c.body), &p))
			got, why := p.Settlement()
			require.Equal(t, c.want, got, why)
			if got != settlementPaid && got != settlementOpen {
				require.NotEmpty(t, why, "ein nicht bezahlter Ausgleich braucht einen Grund fürs Log")
			}
		})
	}

	var nilPay *Payment
	got, _ := nilPay.Settlement()
	require.Equal(t, settlementOpen, got)
}
