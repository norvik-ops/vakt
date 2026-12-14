// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/billing/licensing"
	"github.com/matharnica/vakt/internal/license"
	shareddb "github.com/matharnica/vakt/internal/shared/db"
	"github.com/matharnica/vakt/internal/shared/logsafe"
)

// RenewDue raises the next invoice for every subscription whose period is running
// out, then sleeps. It is the piece that makes a subscription a subscription.
//
// Without it, Approve() sent exactly one invoice and the story ended there: a
// customer who bought "Monatslizenz — 299 €" got a 35-day key and, on day 36,
// silence. This sweep is what turns that into a cycle.
//
// Three rules, each of which exists to stop a specific way of billing someone
// wrongly — the failure mode here is not a crash, it is a wrong invoice in a real
// customer's inbox, and that is very expensive to take back:
//
//   - Cancelled subscriptions are never invoiced again (cancelled_at IS NOT NULL).
//   - A subscription with an OPEN invoice is never invoiced again. Somebody who has
//     not paid month 1 must not receive a bill for month 2 — that is dunning, and
//     dunning by accident is worse than no dunning at all.
//   - next_invoice_at is only ever set by settle(), i.e. when money actually landed.
//     A subscription that was never paid has it NULL and drops out of the query
//     entirely.
//
// Runs on the billing instance only, in its own goroutine, alongside PollPayments.
func (h *Handler) RenewDue(ctx context.Context, every time.Duration) {
	if h.db == nil || !h.client.Enabled() || !h.issuer.Enabled() {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	h.renewOnce(ctx) // once at boot: a restart must not skip a due renewal
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.renewOnce(ctx)
		}
	}
}

type dueSubscription struct {
	id        string
	company   string
	email     string
	product   string
	interval  string
	quantity  int
	discount  int  // carried on the SUBSCRIPTION, so it survives into every renewal
	isFree    bool // a licence with no invoice — see free.go
	contactID string
	periodEnd time.Time

	// Land und USt-IdNr. bestimmen die Steuerbehandlung (tax.go). Sie stehen auf
	// derselben Zeile wie alles andere — die Subscription IST die Quote-Request-Zeile
	// (Migration 236) —, wurden bis S130 aber nicht selektiert.
	//
	// Ohne sie hätte die Verlängerung eines AT- oder CH-Kunden die Steuerbehandlung gar
	// nicht bestimmen können: die Erstrechnung korrekt, jede Folgerechnung still falsch.
	// Genau die Klasse Fehler, die niemand bemerkt, weil niemand Verlängerungen ansieht.
	country string
	vatID   string
}

func (h *Handler) renewOnce(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT s.id, s.company_name, s.email, s.product, s.interval, s.quantity,
		       s.discount_percent, s.is_free, COALESCE(s.lexware_contact_id, ''),
		       s.country_code, s.vat_id,
		       (SELECT MAX(bi.period_end) FROM billing_invoices bi WHERE bi.subscription_id = s.id)
		  FROM billing_quote_requests s
		 WHERE s.status = 'paid'
		   AND s.cancelled_at IS NULL
		   AND s.next_invoice_at IS NOT NULL
		   AND s.next_invoice_at <= NOW()
		   -- Eine Freilizenz hat keinen Lexware-Kontakt und braucht auch keinen. Ohne
		   -- diese Ausnahme waere sie aus dem Sweep gefallen und nach der ersten Periode
		   -- lautlos ausgelaufen — genau der Fehler, den dieser Sweep verhindern soll.
		   AND (s.is_free OR s.lexware_contact_id IS NOT NULL)
		   AND NOT EXISTS (
		         SELECT 1 FROM billing_invoices bi
		          WHERE bi.subscription_id = s.id AND bi.status = 'open')`)
	if err != nil {
		log.Error().Err(err).Msg("billing: renewal sweep query")
		return
	}
	var due []dueSubscription
	for rows.Next() {
		var d dueSubscription
		var end *time.Time
		if err := rows.Scan(&d.id, &d.company, &d.email, &d.product, &d.interval, &d.quantity,
			&d.discount, &d.isFree, &d.contactID, &d.country, &d.vatID, &end); err != nil {
			log.Error().Err(err).Msg("billing: renewal sweep scan")
			continue
		}
		if end == nil {
			// Paid, due, but no invoice on record. Cannot compute the next period
			// without inventing one — and inventing a billing period is exactly the
			// kind of guess that produces a wrong invoice.
			log.Error().Str("subscription_id", d.id).
				Msg("billing: subscription is due but has no invoice history — skipped, needs a look")
			continue
		}
		d.periodEnd = *end
		due = append(due, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		log.Error().Err(err).Msg("billing: renewal sweep iterate")
		return
	}

	// Der stille Ausfall, nach dem sonst niemand sucht.
	//
	// Die Sweep-Bedingung oben verlangt „gratis ODER Lexware-Kontakt". Ein Abo mit
	// WEDER dem einen NOCH dem anderen ist faellig und faellt trotzdem heraus: es wird
	// nie in Rechnung gestellt, nie verlaengert, und der Schluessel des Kunden laeuft
	// irgendwann aus — ohne eine einzige Fehlermeldung. Genau dorthin fuehrt ein
	// is_free = false, das jemand von Hand in der DB setzt (ConvertToPaid legt den
	// Kontakt an, ein UPDATE in psql nicht).
	//
	// Eine Bedingung, die still ausschliesst, muss zaehlen, was sie ausschliesst.
	var orphans int
	if err := h.db.QueryRow(ctx, `
		SELECT count(*) FROM billing_quote_requests s
		 WHERE s.status = 'paid' AND s.cancelled_at IS NULL
		   AND s.next_invoice_at IS NOT NULL AND s.next_invoice_at <= NOW()
		   AND NOT s.is_free AND s.lexware_contact_id IS NULL`).Scan(&orphans); err == nil && orphans > 0 {
		log.Error().Int("count", orphans).
			Msg("billing: CRITICAL — faellige Abos ohne Lexware-Kontakt und ohne is_free. " +
				"Sie werden NIE abgerechnet und laufen lautlos aus. Meist die Folge eines " +
				"is_free=false von Hand: die Umwandlung gehoert ins Panel (ConvertToPaid), " +
				"weil sie den Lexware-Kontakt mit anlegt")
	}

	for _, d := range due {
		if err := h.renewOne(ctx, d); err != nil {
			// Loud, but not fatal to the sweep: one customer's failed renewal must
			// not stop everyone else's.
			log.Error().Err(err).
				Str("subscription_id", d.id).
				Str("email_redacted", logsafe.RedactEmail(d.email)).
				Msg("billing: renewal failed — customer will NOT be invoiced this cycle")
		}
	}
}

// renewOne raises one follow-up invoice.
//
// It deliberately does NOT issue a new licence key. The key comes when the money
// lands (settle), exactly as it does for the first invoice — the customer's current
// key is still valid for GraceDays past the period end, which is the whole point of
// sending this LeadDays early.
func (h *Handler) renewOne(ctx context.Context, d dueSubscription) error {
	// A free licence is extended, not invoiced. Nothing below this line may run for one:
	// it would create a real Lexware invoice for someone who was promised none.
	if d.isFree {
		return h.renewFree(ctx, d)
	}

	// Beanspruchen, bevor Lexware gerufen wird (Migration 276): nur ein noch fälliges,
	// nicht gekündigtes Abo, an dem kein anderer Vorgang läuft. Zwei gleichzeitige Läufe
	// des Sweeps oder ein gleichzeitiges Löschen im Panel finden so nichts mehr vor.
	claimedAt, ok, err := h.claimSub(ctx, d.id, claimRenewing, `status = 'paid' AND cancelled_at IS NULL AND NOT is_free
		AND next_invoice_at IS NOT NULL AND next_invoice_at <= NOW()`)
	if err != nil {
		return fmt.Errorf("claim: %w", err)
	}
	if !ok {
		log.Info().Str("subscription_id", d.id).
			Msg("billing: renewal skipped — subscription busy, unclear, or no longer due")
		return nil
	}
	created, err := h.renewInvoice(ctx, d)
	// Freigeben nur bei Erfolg oder wenn SICHER keine Rechnung entstanden ist. Sonst
	// bleibt das Abo als „renew_unclear" gesperrt — der nächste Sweep würde sonst eine
	// zweite Rechnung stellen.
	h.endClaim(d.id, claimRenewing, claimedAt, err != nil && (created || !NotCreated(err)))
	return err
}

// renewInvoice stellt die Rechnung für eine Periode — ohne Anspruch; der Aufrufer
// (renewOne oder ConvertToPaid) hält ihn. created = in Lexware ist eine Rechnung
// entstanden (dann ist jeder spätere Fehler „unklar", nie „nichts passiert").
func (h *Handler) renewInvoice(ctx context.Context, d dueSubscription) (created bool, err error) {
	plan, err := PlanFor(d.product, d.interval)
	if err != nil {
		return false, notCreated(err)
	}

	// The discount is read from the SUBSCRIPTION, not copied from the last invoice.
	// It is a property of the customer ("you get 20 % as long as you stay"), so it
	// applies to this period too — and a rebate that quietly stopped at the first
	// renewal would be a promise broken in the one place nobody looks.
	charge, err := plan.Charge(d.quantity, d.discount)
	if err != nil {
		return false, notCreated(err)
	}

	from, to := plan.Period(d.periodEnd)

	// USt-IdNr. eines EU-Auslandskunden HIER erneut über VIES prüfen, nicht aus der
	// Erstbestellung kopieren: Reverse Charge verlangt eine zum Zeitpunkt DES UMSATZES
	// gültige Nummer, eine ein Jahr alte Bestätigung belegt das nicht. Derselbe Weg wie
	// bei der Freigabe (verifyVATID, fail-closed, Nachweis in billing_vat_checks).
	//
	// Vorher stand hier fest false. Unter Regelbesteuerung warf damit jede Folgerechnung
	// eines EU-Auslandskunden ErrVATIDRequired — der Sweep versuchte es alle 6 h ohne
	// Erfolg, und der Schlüssel des Kunden lief nach Periodenende still aus.
	//
	// Kein EU-Ausland: (false, "") — die Steuerbehandlung hängt dann nicht an der Nummer.
	// VIES nicht erreichbar oder Nummer ungültig: nichts erstellt, der nächste Sweep
	// versucht es wieder.
	//
	// Nur unter Regelbesteuerung: Unter § 19 UStG hängt die Steuer nicht an der Nummer
	// (taxTreatmentFor kürzt vorher ab). Dort zu prüfen hieße, eine Rechnung, die ohne
	// Prüfung korrekt wäre, an einem VIES-Ausfall oder einer fehlenden Nummer scheitern
	// zu lassen — und den Schlüssel des Kunden still auslaufen.
	vatVerified := false
	if h.client.vatIDMatters() {
		var vatMsg string
		vatVerified, vatMsg = h.verifyVATID(ctx, d.id, d.country, d.vatID)
		if vatMsg != "" {
			// Sichtbar machen, ohne Kundendaten: nur die Abo-ID. Der Anspruch wird
			// freigegeben (notCreated), next_invoice_at bleibt — der nächste Sweep
			// (alle 6 h) versucht es erneut.
			log.Warn().Str("subscription_id", d.id).
				Msg("billing: Rechnung zurueckgestellt — USt-IdNr. nicht bestaetigt (VIES nicht erreichbar, ungueltig oder fehlt); naechster Lauf versucht es erneut")
			return false, notCreated(fmt.Errorf("USt-IdNr.-Prüfung für Abo %s: %s", d.id, vatMsg))
		}
	}

	// Betraege aus derselben Funktion wie die Rechnung selbst. Scheitert die Einordnung,
	// wird KEINE Rechnung gestellt — eine Verlaengerung mit falscher Steuerbehandlung
	// waere schlimmer als eine, die auffaellt und nachgeholt wird.
	amounts, err := h.client.InvoiceAmountsFor(charge.NetCents, d.country, vatVerified)
	if err != nil {
		return false, notCreated(fmt.Errorf("steuerliche Einordnung fuer Abo %s: %w", d.id, err))
	}

	invoiceID, err := h.client.CreateInvoice(ctx, InvoiceInput{
		ContactID: d.contactID,
		Title:     plan.Title,
		Intro: fmt.Sprintf("hier ist die Rechnung für den nächsten Abrechnungszeitraum (%s – %s).",
			from.Format("02.01.2006"), to.Format("02.01.2006")),
		Description: plan.LineDesc(d.quantity),
		Charge:      charge,
		DueInDays:   plan.DueDays,
		CountryCode: d.country,

		// Ergebnis der VIES-Prüfung oben: true nur bei qualifiziert gültiger Nummer.
		VATIDVerified: vatVerified,

		// Leistungszeitraum auf der Rechnung. Vorher stand dort shippingType "service"
		// mit dem Rechnungsdatum — und die Folgerechnung entsteht 21 bzw. 10 Tage VOR
		// dem Zeitraum, das Leistungsdatum lag also vor der Leistung.
		ServiceFrom: from,
		ServiceTo:   to,
	})
	if err != nil {
		return false, fmt.Errorf("create invoice: %w", err)
	}
	// Die Rechnung ist draußen: Speichern und Mail laufen auch weiter, wenn der Aufrufer
	// (Panel-Tab, Sweep beim Herunterfahren) abbricht.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), afterInvoiceTimeout)
	defer cancel()

	// Record it BEFORE mailing, in one transaction with the pending mail: if the row is
	// missing, the payment webhook has nothing to match against and a paying customer
	// would never get their key; if the mail row is missing, nobody notices the customer
	// never got the invoice.
	//
	// next_invoice_at goes back to NULL in the same transaction: the cycle only continues
	// if this invoice is paid. settle() sets the next date. An unpaid customer quietly
	// falls out.
	outboxID, err := h.recordRenewalInvoice(ctx, d, invoiceID, from, to, charge, amounts)
	if err != nil {
		return true, fmt.Errorf("persist invoice %s: %w", invoiceID, err)
	}

	if err := h.deliverMail(ctx, outboxID); err != nil {
		// The invoice exists and is recorded; only the mail is missing. The next poll
		// retries it (mailout.go), so warn rather than fail the whole renewal.
		log.Error().Err(err).Str("invoice_id", invoiceID).
			Msg("billing: renewal invoice created but mail failed — the next poll retries it")
	}

	log.Info().
		Str("subscription_id", d.id).
		Str("invoice_id", invoiceID).
		Str("period", from.Format("2006-01-02")+"→"+to.Format("2006-01-02")).
		Msg("billing: renewal invoice sent")
	return true, nil
}

// recordRenewalInvoice speichert Rechnungszeile, Zyklusende und vorgemerkte Mail in EINER
// Transaktion.
func (h *Handler) recordRenewalInvoice(ctx context.Context, d dueSubscription, invoiceID string,
	from, to time.Time, charge Charge, amounts InvoiceAmounts) (string, error) {
	tx, err := h.db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var rowID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO billing_invoices
			(subscription_id, lexware_invoice_id, period_start, period_end,
			 net_amount_cents, list_amount_cents, discount_percent, status,
			 gross_amount_cents, tax_amount_cents, tax_rate_pct, tax_type)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'open', $8, $9, $10, $11)
		RETURNING id::text`,
		d.id, invoiceID, from, to,
		charge.NetCents, charge.ListCents, charge.Percent,
		amounts.GrossCents, amounts.TaxCents, amounts.TaxRatePct, amounts.TaxType).Scan(&rowID); err != nil {
		return "", err
	}
	// Genau das Abo dieser Rechnung — fehlt es, rollt alles zurück.
	if err := shareddb.MustAffect(tx.Exec(ctx,
		`UPDATE billing_quote_requests SET next_invoice_at = NULL WHERE id = $1`, d.id)); err != nil {
		return "", fmt.Errorf("clear next_invoice_at: %w", err)
	}
	outboxID, err := enqueueMail(ctx, tx, rowID, mailRenewalInvoice)
	if err != nil {
		return "", fmt.Errorf("queue mail: %w", err)
	}
	return outboxID, tx.Commit(ctx)
}

// Cancel ends a subscription at the end of the period the customer already paid
// for. No refund, no clawback, no key revocation — the key simply is not renewed.
//
// Deliberately not an HTTP endpoint: cancellations arrive by e-mail ("Antworte
// einfach auf diese Mail"), and a self-service cancel button on a product with a
// handful of customers is machinery nobody needs. Called from the admin CLI.
// Cancel takes the pool, not a narrower interface.
//
// A minimal Execer interface here would have to mirror pgx's variadic untyped
// arguments — and this codebase deliberately ratchets untyped parameters DOWN
// (scripts/check_interface_ratchet.py). Adding one so the admin CLI could pass a
// *pgx.Conn is a bad trade: the CLI can simply open a pool.
func Cancel(ctx context.Context, db *pgxpool.Pool, subscriptionID string) error {
	tag, err := db.Exec(ctx, `
		UPDATE billing_quote_requests
		   SET cancelled_at = NOW(), next_invoice_at = NULL
		 WHERE id = $1 AND cancelled_at IS NULL`, subscriptionID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("billing: no active subscription %s (already cancelled, or unknown)", subscriptionID)
	}
	return nil
}

// MailExpiringKeys is the safety net for customers who never set VAKT_LICENSE_TOKEN.
//
// Their key normally arrives on payment (settle) and is valid through the period they
// paid for, plus grace — they need nothing else, and our being down cannot hurt them.
// But mail fails, people delete things, and a key issued by hand can be short. This
// sweep catches a licence whose key is about to run out while the customer is STILL
// ENTITLED to one, signs a fresh key up to their paid-through date, and mails it.
//
// The cap is the point. It never extends anyone beyond what they paid for: someone who
// stopped paying is simply not selected, no key is mailed, and theirs runs out. Cutting
// a customer off does not require detecting that they are running — it requires not
// handing them the next key. That distinction is the whole reason Vakt need not phone
// home, and it is why the renewal token can stay opt-in.
//
// A customer WITH the token rarely reaches this: their instance already re-fetched.
func (h *Handler) MailExpiringKeys(ctx context.Context, every time.Duration) {
	if h.db == nil || !h.issuer.Enabled() {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	h.mailExpiringOnce(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.mailExpiringOnce(ctx)
		}
	}
}

// renewalProgress is the minimum a fresh key must gain over the one the customer
// already holds before it is worth a mail.
//
// A bare "later than what they hold" would be a one-microsecond test, and
// billing_invoices.period_end is a DATE while billing_licenses.expires_at is a
// timestamptz — a rounding difference is not a reason to write to a customer. Real
// progress is a whole billing period, so a day sits far below anything genuine and
// far above any rounding. It is deliberately NOT a "we mailed recently" window: this
// measures whether there is something new to give, which is the condition that can
// actually clear itself.
const renewalProgress = 24 * time.Hour

func (h *Handler) mailExpiringOnce(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	rows, err := h.db.Query(ctx, `
		SELECT bl.renewal_token, bl.org_name, bl.expires_at, s.email, s.interval
		  FROM billing_licenses bl
		  JOIN billing_quote_requests s ON s.id = bl.subscription_id
		 WHERE bl.revoked_at IS NULL
		   AND bl.license_key <> ''
		   AND bl.kind <> 'trial'
		   AND s.status = 'paid'
		   AND s.cancelled_at IS NULL
		   AND bl.expires_at < $1`,
		// Cutoff computed in Go, not as ($1 || ' days')::interval — that construction
		// is a documented pgx trap (the driver cannot type a bound param inside a cast)
		// and it has broken a query in this codebase before.
		time.Now().Add(license.MailBelowDays*24*time.Hour))
	if err != nil {
		log.Error().Err(err).Msg("billing: expiring-key sweep")
		return
	}

	type due struct {
		token, org, email, interval string
		keyExpires                  time.Time
	}
	var list []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.token, &d.org, &d.keyExpires, &d.email, &d.interval); err == nil {
			list = append(list, d)
		}
	}
	rows.Close()

	var mailed, skippedNoProgress int
	for _, d := range list {
		// Never past what they paid for. A customer whose period has run out and whose
		// next invoice is unpaid gets nothing — that IS the cut-off.
		expiry, err := EntitlementByToken(ctx, h.db, d.token)
		if err != nil || !expiry.After(time.Now()) {
			continue
		}

		// The sweep has to make PROGRESS, and its own action did not.
		//
		// Selection is expires_at < NOW() + MailBelowDays (35). The action sets
		// expires_at to the entitlement — period end plus grace — which on the monthly
		// plan is 33 to 36 days out, so it stayed under the cutoff. The condition that
		// selected the row was still true on the next pass, twelve hours later, and on
		// every pass after that: roughly 58 licence-key mails a month to a customer for
		// whom nothing was wrong. It is the mirror image of the reconcile bug this file
		// already records ("die Warnung LOESCHTE SICH SELBST") — here the condition
		// never clears itself.
		//
		// The condition that actually terminates is not a timer and not a counter: it
		// is whether we have anything NEW to hand over. Below renewalProgress the key
		// we would sign expires when the one they already hold does, so the mail
		// carries nothing. The moment the entitlement really moves — a renewal invoice
		// is booked, an MSP extends and its seat rows fall behind — this is true again
		// and exactly one mail goes out. Silence here would be worse than the spam, so
		// the guard is deliberately tied to progress and not to "we mailed recently":
		// a failed send leaves expires_at untouched and is retried on the next pass.
		if !expiry.After(d.keyExpires.Add(renewalProgress)) {
			skippedNoProgress++
			continue
		}

		key, err := h.issuer.SignUntil(
			// With the token: the whole point of this mail is that the customer can
			// stop receiving it, and that only works if the key carries the token the
			// text tells them to set. Without it the mail also broke the auto-renewal
			// of anyone who HAD set it (see GetLicense).
			licensing.ForLicence(d.token, d.org, d.email, d.interval), expiry)
		if err != nil {
			log.Error().Err(err).Str("org", d.org).Msg("billing: could not sign renewal key")
			continue
		}

		body := fmt.Sprintf(`Hallo,

hier ist der neue Lizenzschlüssel für %s. Der bisherige läuft demnächst aus —
trag den neuen einfach in deiner Vakt-Instanz ein (Einstellungen → Lizenz) oder in
die .env:

  VAKT_LICENSE_KEY=%s

Gültig bis %s.

Das geht auch von allein: Trägst du zusätzlich

  VAKT_LICENSE_TOKEN=%s

ein, holt sich deine Instanz den jeweils aktuellen Schlüssel selbst und du bekommst
diese Mail nie wieder. Übertragen wird dabei ausschließlich dieser Token — keine
Daten aus deiner Instanz, keine Nutzungsstatistik, nichts über deine Compliance.
Freiwillig: Ohne den Token bekommst du weiter alle paar Wochen einen Schlüssel von
uns, und deine Instanz spricht nie mit uns.

Viele Grüße
Stefan
Norvik Ops
`, d.org, key, expiry.Format("02.01.2006"), d.token)

		if err := h.issuer.Send(d.email, "Dein neuer Vakt-Lizenzschlüssel", body, nil, ""); err != nil {
			// Do NOT store the key if the mail failed: the customer does not have it, and
			// pretending they do would leave them locked out with a key only we can see.
			log.Error().Err(err).Str("org", d.org).
				Msg("billing: CRITICAL — renewal key could not be mailed; customer will go dark")
			continue
		}

		if _, err := h.db.Exec(ctx, `
			UPDATE billing_licenses SET license_key = $2, expires_at = $3
			 WHERE renewal_token = $1::uuid`, d.token, key, expiry); err != nil {
			log.Error().Err(err).Str("org", d.org).Msg("billing: renewal key mailed but not stored")
		}

		mailed++
		log.Info().Str("org", d.org).Str("expires", expiry.Format("2006-01-02")).
			Str("email_redacted", logsafe.RedactEmail(d.email)).
			Msg("billing: renewal key mailed")
	}

	// The denominator, so a sweep that suppresses too much is visible instead of
	// merely quiet. skipped_no_progress is the normal steady state: every monthly
	// customer sits permanently below the 35-day cutoff and is passed over on every
	// run until their entitlement actually moves.
	log.Info().Int("selected", len(list)).Int("mailed", mailed).
		Int("skipped_no_progress", skippedNoProgress).
		Msg("billing: expiring-key sweep done")
}
