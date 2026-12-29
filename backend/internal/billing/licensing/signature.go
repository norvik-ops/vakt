// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package licensing

import (
	"context"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

// DefaultSignature steht unter jeder Kunden-Mail, solange im Panel keine eigene
// Signatur gespeichert ist — und immer dann, wenn die gespeicherte nicht lesbar ist.
//
// Entscheid Stefan 2026-12-29 (Story billing-mail-und-signatur-editor.md):
// Firmenname zusammengeschrieben, dazu eine Kontaktzeile. Im Panel änderbar
// (GET /mails/signatur).
const DefaultSignature = "Viele Grüße\nStefan\nNorvikOps\nvakt.norvikops.de · hello@norvikops.de"

// SignatureSource liefert die im Panel gespeicherte Signatur.
//
// ok = false heißt: keine eigene Signatur (nie gesetzt oder auf Standard
// zurückgesetzt). Ein Fehler heißt: nicht lesbar — dann gilt DefaultSignature.
// Der Fehlertext darf die Signatur nicht enthalten, er landet im Log.
type SignatureSource interface {
	CurrentSignature(ctx context.Context) (sig string, ok bool, err error)
}

// signatureTimeout begrenzt das Lesen der Signatur. Eine hängende Datenbank darf
// die Schlüssel-Mail (Kernweg 1) nicht aufhalten — nach dieser Zeit geht sie mit
// der Standardsignatur raus. Variable nur, damit der Test nicht zwei Sekunden wartet.
var signatureTimeout = 2 * time.Second

// SetSignatureSource hängt die Textquelle an. Ohne Quelle (Admin-CLI, Tests) gilt
// immer DefaultSignature. Nur beim Aufbau aufrufen, bevor Mails verschickt werden.
func (i *Issuer) SetSignatureSource(src SignatureSource) {
	if i != nil {
		i.signatures = src
	}
}

// Signature ist die Signatur, die jetzt unter eine Kunden-Mail gehört.
//
// Sie scheitert nie: Fehlt die Quelle, ist nichts gespeichert oder lässt sich die
// gespeicherte nicht lesen, kommt DefaultSignature. Der Versand darf nie an der
// Signatur scheitern (AK 5). Gelesen wird bei jedem Aufruf, damit eine im Panel
// gespeicherte Signatur sofort für die nächste Mail gilt.
func (i *Issuer) Signature() string {
	if i == nil {
		return DefaultSignature
	}
	return SignatureFrom(i.signatures)
}

// SignatureFrom ist die Regel hinter Issuer.Signature, ohne Issuer: Die Lese-Vorschau
// im Panel (GET /mails) zeigt damit genau die Signatur, die die nächste Mail trägt —
// mit demselben Rückfall auf DefaultSignature.
func SignatureFrom(src SignatureSource) string {
	if src == nil {
		return DefaultSignature
	}
	ctx, cancel := context.WithTimeout(context.Background(), signatureTimeout)
	defer cancel()
	sig, ok, err := src.CurrentSignature(ctx)
	if err != nil {
		// Ohne Signaturtext: Der Fehler stammt aus der Quelle, die ihn bewusst nicht
		// enthält (SignatureSource).
		log.Warn().Err(err).Msg("billing: signature unreadable — mail goes out with the default signature")
		return DefaultSignature
	}
	if !ok || strings.TrimSpace(sig) == "" {
		return DefaultSignature
	}
	return sig
}

// Signed hängt die Signatur nach einer Leerzeile an den Mailtext. Jede Kunden-Mail
// endet über diese eine Funktion — es gibt keine zweite Stelle, an der eine
// Signatur im Code steht.
func Signed(text, sig string) string {
	return strings.TrimRight(text, "\r\n") + "\n\n" + sig + "\n"
}

// Beispielwerte der Vorschau. Erkennbar keine echten Werte; die Vorschau liest
// nichts aus der Datenbank (AK 7).
const (
	PreviewKey   = "BEISPIEL-SCHLUESSEL"
	PreviewToken = "BEISPIEL-TOKEN"
	PreviewOrg   = "Beispiel GmbH"
	// PreviewEmail steht in keinem Mailtext; nur der Versand braucht einen Empfänger.
	PreviewEmail      = "kunde@example.invalid"
	PreviewPortalLink = "https://billing.example.invalid/portal/BEISPIEL-LINK"
)

// PreviewExpires ist das Beispiel-Ablaufdatum der Vorschau (31.12.2027).
func PreviewExpires() time.Time { return time.Date(2027, 12, 31, 12, 0, 0, 0, time.UTC) }

// PreviewFullKeyMail baut die Vollschlüssel-Mail (Mail 2, nach Zahlungseingang)
// mit Beispielwerten und der übergebenen Signatur — dieselbe Funktion wie der
// Versand, damit die Vorschau zeigt, was rausgeht.
func PreviewFullKeyMail(sig string) (subject, body string) {
	l := ForLicence(PreviewToken, PreviewOrg, PreviewEmail, "year")
	return licenseMailSigned(l.r, PreviewKey, PreviewExpires(), sig)
}
