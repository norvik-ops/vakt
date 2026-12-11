// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rs/zerolog/log"
)

// Die Freigabe beansprucht eine Anfrage, bevor sie Lexware ruft (Migration 276, Story
// billing-crm-und-panel-design Abschnitt 11). Hier stehen die beiden Ränder davon:
// was eine Freigabe antwortet, die nichts mehr zu beanspruchen fand, und wie eine
// abgebrochene Freigabe die Anfrage wieder freigibt.

// StatusApproving ist der Zwischenstatus einer laufenden Freigabe, StatusApprovalUnclear
// der einer Freigabe, deren Ausgang in Lexware unklar ist (die Rechnung kann entstanden
// sein). Aus dem zweiten holt nur ein Mensch die Anfrage heraus.
const (
	StatusApproving       = "approving"
	StatusApprovalUnclear = "approval_unclear"
)

// Ansprüche an bezahlten Abos (billing_quote_requests.lexware_claim): Umwandeln und
// Verlängern ändern den Status nicht, davon hängt die Lizenz ab.
const (
	claimConverting = "converting"
	claimRenewing   = "renewing"
)

// releaseTimeout: Das Freigeben läuft mit eigenem Kontext — auch wenn der Aufrufer
// (Browser geschlossen, Zeitlimit) schon weg ist, darf die Anfrage nicht auf
// „approving" hängen bleiben, wenn in Lexware nichts entstanden ist.
const releaseTimeout = 5 * time.Second

// afterInvoiceTimeout: So lange darf der Rest einer Freigabe nach der angelegten Rechnung
// dauern (PDF, Lizenzzeile, Signatur, Mail mit 30 s SMTP-Zeitlimit, Abschluss). Deutlich
// unter claimStaleAfter im Panel (zehn Minuten).
const afterInvoiceTimeout = 2 * time.Minute

// notClaimable erklärt, warum eine Freigabe nichts beanspruchen konnte: Anfrage weg,
// gerade in einer anderen Freigabe, oder schon erledigt. Es wird nichts erstellt.
func (h *Handler) notClaimable(ctx context.Context, id string) ApproveResult {
	var status, company string
	if err := h.db.QueryRow(ctx,
		`SELECT status, company_name FROM billing_quote_requests WHERE id = $1`, id).
		Scan(&status, &company); err != nil {
		return ApproveResult{Message: "Anfrage nicht gefunden."}
	}
	if status == StatusApprovalUnclear {
		return ApproveResult{Already: true, Company: company,
			Message: "Die letzte Freigabe dieser Anfrage ist unklar ausgegangen — die Rechnung kann in " +
				"Lexware entstanden sein. Es wurde nichts erneut erstellt. Erst in Lexware nachsehen, " +
				"dann im Panel „Zurück auf angefragt“."}
	}
	if status == StatusApproving {
		return ApproveResult{Already: true, Company: company,
			Message: "Diese Anfrage wird gerade freigegeben. Es wurde nichts erneut erstellt. " +
				"Bleibt sie so stehen, ist die Rechnung womöglich schon in Lexware — dort nachsehen, " +
				"bevor du etwas anderes tust."}
	}
	return ApproveResult{Already: true, Company: company,
		Message: "Diese Anfrage wurde bereits bearbeitet (Status: " + status + "). Es wurde nichts erneut erstellt."}
}

// releaseClaim setzt eine beanspruchte Anfrage zurück auf „requested" — nur solange in
// Lexware noch keine Rechnung steht (der Aufrufer entscheidet das). Nur aus
// „approving": Eine Freigabe, die inzwischen abgeschlossen ist, bleibt unberührt.
func (h *Handler) releaseClaim(id string, claimedAt time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
	defer cancel()
	tag, err := h.db.Exec(ctx, `
		UPDATE billing_quote_requests SET status = 'requested', claimed_at = NULL
		 WHERE id = $1 AND status = 'approving' AND claimed_at = $2`, id, claimedAt)
	if err != nil {
		log.Error().Err(err).Str("request_id", id).
			Msg("billing: approval aborted, but the request could not be released — it stays on approving")
		return
	}
	if tag.RowsAffected() != 1 {
		// Kein Fehler: Ein Teilerfolg (Freilizenz verbucht, nur die Mail scheiterte) hat
		// den Status schon weitergesetzt.
		log.Info().Str("request_id", id).Msg("billing: approval claim already moved on")
		return
	}
	log.Info().Str("request_id", id).Msg("billing: approval aborted before Lexware — request released")
}

// markApprovalUnclear: Der Ausgang in Lexware ist unklar. Die Anfrage bleibt gesperrt
// und das Panel zeigt sie als „Freigabe unklar — in Lexware prüfen".
func (h *Handler) markApprovalUnclear(id string, claimedAt time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
	defer cancel()
	tag, err := h.db.Exec(ctx, `
		UPDATE billing_quote_requests SET status = 'approval_unclear'
		 WHERE id = $1 AND status = 'approving' AND claimed_at = $2`, id, claimedAt)
	if err != nil || tag.RowsAffected() != 1 {
		log.Error().Err(err).Str("request_id", id).
			Msg("billing: approval outcome unclear and could not be marked — check Lexware by hand")
		return
	}
	log.Error().Str("request_id", id).
		Msg("billing: approval outcome unclear — invoice may exist in Lexware, request locked for a human")
}

// claimSub beansprucht ein bezahltes Abo für einen Lexware-Schreibvorgang (Umwandeln,
// Verlängern). cond ist eine FESTE Bedingung aus diesem Paket (nie Nutzereingabe), die
// zusätzlich gelten muss — etwa „noch fällig". false = nicht beansprucht: Ein anderer
// Vorgang läuft, der letzte ist unklar ausgegangen, oder die Bedingung gilt nicht mehr.
// Gelöscht wird ein beanspruchtes Abo nie (admin/delete.go).
//
// Der zurückgegebene Zeitpunkt ist die Kennung DIESES Anspruchs: Jedes spätere Update
// prüft ihn mit (AND claimed_at = …). Hat ein Mensch den Anspruch inzwischen
// zurückgesetzt und ein neuer Vorgang läuft, schreibt der alte Lauf nichts mehr.
func (h *Handler) claimSub(ctx context.Context, id, claim, cond string) (time.Time, bool, error) {
	var at time.Time
	err := h.db.QueryRow(ctx, `
		UPDATE billing_quote_requests SET lexware_claim = $2, claimed_at = clock_timestamp()
		 WHERE id = $1 AND lexware_claim IS NULL AND (`+cond+`)
		RETURNING claimed_at`, id, claim).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return at, true, nil
}

// endClaim gibt den Anspruch frei (Erfolg, oder sicher nichts in Lexware entstanden)
// bzw. markiert ihn als unklar (unclear = true): Dann bleibt das Abo für Verlängern,
// Umwandeln und Löschen gesperrt, bis ein Mensch es im Panel zurücksetzt.
func (h *Handler) endClaim(id, claim string, claimedAt time.Time, unclear bool) {
	ctx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
	defer cancel()
	q := `UPDATE billing_quote_requests SET lexware_claim = NULL, claimed_at = NULL
	       WHERE id = $1 AND lexware_claim = $2 AND claimed_at = $3`
	if unclear {
		q = `UPDATE billing_quote_requests
		        SET lexware_claim = CASE $2::text WHEN 'converting' THEN 'convert_unclear' ELSE 'renew_unclear' END
		      WHERE id = $1 AND lexware_claim = $2 AND claimed_at = $3`
	}
	tag, err := h.db.Exec(ctx, q, id, claim, claimedAt)
	if err != nil || tag.RowsAffected() != 1 {
		log.Error().Err(err).Str("subscription_id", id).Str("claim", claim).Bool("unclear", unclear).
			Msg("billing: could not end the Lexware claim — check the subscription by hand")
		return
	}
	if unclear {
		log.Error().Str("subscription_id", id).Str("claim", claim).
			Msg("billing: Lexware outcome unclear — invoice may exist, subscription locked for a human")
	}
}
