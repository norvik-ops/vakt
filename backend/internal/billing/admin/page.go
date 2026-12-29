// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/labstack/echo/v4"
)

// page is what every template gets. It carries the chrome — title, which nav item
// is active, the sidebar counts, who is looking — so no handler has to remember to
// fill it in and no page can silently render without navigation.
type page struct {
	Title      string
	Nav        string // overview | customers | followups | subs | invoices | licences | lexware | tax | mails
	Who        string
	CSRF       string
	Flash      string
	ShowLogout bool // Abmelden-Link anzeigen — nur im Cloudflare-Access-Modus
	N          counts
}

// counts feed the little badges in the sidebar. They are the one thing on every
// screen, so they are computed in one place — a per-page COUNT(*) that drifts from
// the list below it is worse than no badge at all.
type counts struct {
	Subs         int // paid, not cancelled
	Pending      int // waiting for approval
	OpenInvoices int // billed, not paid — the number that costs money if ignored
	Licences     int // issued keys still alive
	Followups    int // Wiedervorlagen heute oder überfällig, nicht erledigt (Slice 3)
}

func (h *Handler) chrome(c echo.Context, title, nav string) page {
	p := page{
		Title:      title,
		Nav:        nav,
		Who:        requestEmail(c),
		CSRF:       csrfOf(c),
		Flash:      c.QueryParam("flash"),
		ShowLogout: h.showLogout,
	}
	if n, err := h.counts(c.Request().Context()); err == nil {
		p.N = n
	}
	return p
}

func (h *Handler) counts(ctx context.Context) (counts, error) {
	var n counts
	err := h.db.QueryRow(ctx, `
		SELECT
		  -- Dieselbe Regel wie deriveState(...).Live: bezahlt, nicht gekündigt, nicht
		  -- komplett gesperrt, jüngste Rechnung nicht storniert. Sonst zeigt die
		  -- Seitenleiste eine andere Zahl als die Liste „Aktive Abos" darunter.
		  (SELECT count(*) FROM billing_quote_requests s
		    WHERE s.status = 'paid' AND s.cancelled_at IS NULL
		      AND NOT (EXISTS (SELECT 1 FROM billing_licenses bl WHERE bl.subscription_id = s.id)
		               AND NOT EXISTS (SELECT 1 FROM billing_licenses bl
		                                WHERE bl.subscription_id = s.id AND bl.revoked_at IS NULL))
		      AND COALESCE((SELECT bi.status = 'voided' FROM billing_invoices bi
		                     WHERE bi.subscription_id = s.id ORDER BY bi.created_at DESC LIMIT 1)
		                   AND NOT EXISTS (SELECT 1 FROM billing_invoices bi
		                                    WHERE bi.subscription_id = s.id AND bi.status = 'open'),
		                   false) = false),
		  (SELECT count(*) FROM billing_quote_requests WHERE status = 'requested'),
		  (SELECT count(*) FROM billing_invoices WHERE status = 'open'),
		  (SELECT count(*) FROM billing_licenses
		    WHERE revoked_at IS NULL AND expires_at > NOW()),
		  `+dueFollowupsSQL, today(nowFunc())).
		Scan(&n.Subs, &n.Pending, &n.OpenInvoices, &n.Licences, &n.Followups)
	return n, err
}

// eur formats cents the German way: 2.990,00 €. Money is read by a human here, and
// "299000" is not a number anybody can check at a glance.
func eur(cents int64) string {
	neg := cents < 0
	if neg {
		cents = -cents
	}
	whole, frac := cents/100, cents%100

	// Thousands separator, by hand — no locale package, no dependency.
	s := fmt.Sprint(whole)
	var out []byte
	for i, d := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, '.')
		}
		out = append(out, d)
	}
	sign := ""
	if neg {
		sign = "−"
	}
	return fmt.Sprintf("%s%s,%02d €", sign, out, frac)
}

func day(t time.Time) string { return t.Format("02.01.2006") }
func dayp(t *time.Time) string {
	if t == nil {
		return "—"
	}
	return day(*t)
}

// dayOrEmpty: leer für den Nullwert („nie"), sonst das Datum.
func dayOrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return day(t)
}

func urlq(s string) string { return url.QueryEscape(s) }
