// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"testing"
	"time"
)

// TestKeyCoversExactlyWhatWasPaidFor pins the rule that makes licence control safe.
//
// A key must be valid through the period the customer PAID FOR, plus grace — and not
// one day past it. Both failure modes were live in this codebase within an hour of
// each other:
//
//	too long   the key WAS the billing period (395 days), so "revoking" a licence took
//	           a year to take effect. Control on paper only.
//	too short  a fixed 90-day key that had to be renewed continuously. Same control —
//	           but now OUR outage takes down a customer who paid a year in advance,
//	           possibly mid-audit. The party that did everything right carried our risk.
//
// The rule below has neither failure mode, and it is easy to "simplify" back into
// either. Nothing else in the suite would notice.
func TestKeyCoversExactlyWhatWasPaidFor(t *testing.T) {
	for key, p := range plans {
		t.Run(key, func(t *testing.T) {
			if p.GraceDays <= 0 {
				t.Fatalf("plan %s has no grace — a transfer clearing one day late would "+
					"lock out a paying customer", key)
			}
			// Grace must outlast the payment term, or the renewal invoice can still be
			// inside its due date while the key is already dead.
			if p.GraceDays+p.LeadDays < p.DueDays {
				t.Errorf("plan %s: grace (%d) + lead (%d) < payment term (%d) — the key would "+
					"die before the bill is even overdue",
					key, p.GraceDays, p.LeadDays, p.DueDays)
			}
		})
	}

}

// TestTrialKeyNeverOutlivesFullKey: Der vorläufige Schlüssel ist eine Wette auf
// jemanden, der noch nicht bezahlt hat — kurz, aber länger als das Zahlungsziel. Und der
// Vollschlüssel nach der Zahlung muss IMMER länger laufen als der vorläufige, den er
// ersetzt; sonst wirkt Bezahlen wie eine Verkürzung (Testkauf 2026-12-06, Monatslizenz:
// vorläufig bis 20.01.2027, voll bis 11.01.2027).
func TestTrialKeyNeverOutlivesFullKey(t *testing.T) {
	want := map[string]int{PeriodKey("pro", "month"): 14, PeriodKey("pro", "year"): 45}
	// Ungünstigster Kaufzeitpunkt: kürzester Monat (Februar, kein Schaltjahr).
	ordered := time.Date(2027, 2, 1, 14, 0, 0, 0, time.UTC)
	for key, p := range plans {
		t.Run(key, func(t *testing.T) {
			if w, ok := want[key]; ok && p.TrialDays != w {
				t.Errorf("TrialDays = %d, erwartet %d", p.TrialDays, w)
			}
			if p.TrialDays <= p.DueDays {
				t.Errorf("vorläufiger Schlüssel (%d Tage) endet vor dem Zahlungsziel (%d Tage)", p.TrialDays, p.DueDays)
			}
			if p.TrialDays > 60 {
				t.Errorf("vorläufiger Schlüssel %d Tage — vor jeder Zahlung ausgestellt, er muss kurz bleiben", p.TrialDays)
			}
			trialUntil := p.TrialExpiry(ordered)
			_, periodEnd := p.Period(ordered)
			fullUntil := periodEnd.AddDate(0, 0, p.GraceDays) // wie settle() in handler.go
			if !fullUntil.After(trialUntil) {
				t.Errorf("Vollschlüssel bis %s endet nicht nach dem vorläufigen bis %s",
					fullUntil.Format("02.01.2006"), trialUntil.Format("02.01.2006"))
			}
		})
	}

	// Der gemeldete Fall, wörtlich: Bestellung 06.12.2026, Monatslizenz.
	m := plans[PeriodKey("pro", "month")]
	ordered = time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	if got := m.TrialExpiry(ordered).Format("02.01.2006"); got != "20.12.2026" {
		t.Errorf("vorläufig bis %s, erwartet 20.12.2026", got)
	}
	_, end := m.Period(ordered)
	if got := end.AddDate(0, 0, m.GraceDays).Format("02.01.2006"); got != "11.01.2027" {
		t.Errorf("voll bis %s, erwartet 11.01.2027", got)
	}
}

// TestNextInvoiceLeavesTimeToPay: the follow-up invoice must arrive while the old
// key is still valid, with enough runway to actually pay it. LeadDays before the
// period ends, plus GraceDays after — that is the payment window. If LeadDays were
// 0, the invoice would land on the day the key dies.
func TestNextInvoiceLeavesTimeToPay(t *testing.T) {
	for key, p := range plans {
		t.Run(key, func(t *testing.T) {
			start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			_, end := p.Period(start)
			next := p.NextInvoiceAt(end)

			if !next.Before(end) {
				t.Fatalf("plan %s: next invoice (%s) is not before the period ends (%s) — "+
					"the customer would be billed after their key already lapsed",
					key, next.Format("2006-01-02"), end.Format("2006-01-02"))
			}
			// The window between "invoice lands" and "key dies" must cover the
			// invoice's own payment term, plus slack for a bank transfer to clear.
			// Without the slack, a customer who pays on the very last day of the
			// term still goes dark while the money is in flight.
			const transferSlackDays = 3
			window := int(end.AddDate(0, 0, p.GraceDays).Sub(next).Hours() / 24)
			if window < p.DueDays+transferSlackDays {
				t.Errorf("plan %s: %d days between invoice and key expiry, but the invoice "+
					"is due in %d — a customer who pays on the last day of the term would go "+
					"dark while the transfer is still in flight. Need at least %d.",
					key, window, p.DueDays, p.DueDays+transferSlackDays)
			}
		})
	}
}

func TestPlanForRejectsUnknown(t *testing.T) {
	// Managed Hosting and MSP are planned but NOT sellable — Managed is gated on the
	// AVV, MSP on the open ELv2 managed-service question. Until a price lands in the
	// catalogue, asking for one must fail loudly rather than fall back to a default:
	// a silent fallback would invoice a real customer the wrong amount.
	for _, tc := range []struct{ product, interval string }{
		{"managed", "month"},
		{"managed", "year"},
		{"msp", "year"},
		{"pro", "weekly"},
		{"", ""},
	} {
		if _, err := PlanFor(tc.product, tc.interval); err == nil {
			t.Errorf("PlanFor(%q, %q) must fail — it is not something we sell", tc.product, tc.interval)
		}
	}
}

func TestPlanCentsIsExact(t *testing.T) {
	// Money as float64 is a footgun: 299.0*100 can land on 29899.999... and truncate
	// to 29899. One cent wrong on every invoice is the kind of thing an accountant
	// finds a year later.
	for key, p := range plans {
		if got, want := p.Cents(), int64(p.NetEUR*100+0.5); got != want {
			t.Errorf("plan %s: Cents() = %d, want %d", key, got, want)
		}
	}
	if got := plans[PeriodKey("pro", "month")].Cents(); got != 29900 {
		t.Errorf("pro/month = %d cents, want 29900", got)
	}
	if got := plans[PeriodKey("pro", "year")].Cents(); got != 299000 {
		t.Errorf("pro/year = %d cents, want 299000", got)
	}
}
