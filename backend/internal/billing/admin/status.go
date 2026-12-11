// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import "time"

// subFacts ist alles, woraus sich der Status eines Abos ableitet. Er wird nie
// gespeichert: Abo-Zeile, Schlüssel und Rechnungen sind die Wahrheit, ein
// gespeichertes Feld wäre eine vierte, die auseinanderlaufen kann.
type subFacts struct {
	Raw          string     // billing_quote_requests.status: requested | approving | approved | paid | rejected
	Cancelled    bool       // cancelled_at gesetzt
	IsFree       bool       // Freilizenz: es gibt nie eine Rechnung
	Licences     int        // ausgestellte Schlüssel insgesamt
	LiveLicences int        // davon nicht gesperrt
	RunsUntil    *time.Time // spätestes Ablaufdatum eines nicht gesperrten Schlüssels
	Open         int        // offene Rechnungen
	Overdue      int        // davon älter als das längste Zahlungsziel (14 Tage)
	LatestVoided bool       // die jüngste Rechnung ist in Lexware storniert
	Unclear      string     // unklar ausgegangener Lexware-Vorgang (unclearSQL), "" = keiner
}

// subState ist, was der Mensch im Badge liest — und ob das Abo als aktiv zählt.
type subState struct {
	Label string // aktiv | Zahlung offen | überfällig | gekündigt (läuft bis …) | gesperrt | Rechnung storniert | angefragt | Rechnung raus
	Tone  string // ok | warn | bad | neutral — die pill-Klasse
	Live  bool   // zählt in MRR und „Aktive Abos"
}

// deriveState macht aus den Fakten EINEN ehrlichen Status.
//
// Vorher stand hier „bezahlt", sobald das Abo einmal bezahlt war — auch wenn alle
// Schlüssel gesperrt waren oder Lexware die Rechnung storniert hatte. Ein Badge, das
// „bezahlt" sagt, während kein Geld kommt, ist schlimmer als keins.
//
// Die Reihenfolge ist die Rangfolge: Was am endgültigsten ist, gewinnt.
// Gekündigt schlägt gesperrt (die Kündigung beendet auch die Rechnungen), gesperrt
// schlägt jeden Rechnungszustand (ohne Schlüssel nützt dem Kunden die Zahlung nichts
// mehr), ein Storno schlägt „offen", überfällig schlägt „offen".
//
// Live heißt: Wir erwarten von diesem Abo Geld. Gekündigt, gesperrt und storniert
// tun das nicht; „überfällig" schon — der Kunde ist noch in seinem bezahlten
// Zeitraum, nur die Verlängerung steht aus (dieselbe Begründung wie beim MRR in
// loadSubs). Vor der ersten Zahlung ist nichts live: Es ist noch kein Kunde.
func deriveState(f subFacts, now time.Time) subState {
	// Ein unklar ausgegangener Lexware-Vorgang schlägt alles: Womöglich steht eine
	// Rechnung in Lexware, von der diese Datenbank nichts weiß. Live bleibt, was es war —
	// ein bezahltes Abo zahlt weiter, nur seine Verlängerung ist offen.
	if f.Unclear != "" {
		return subState{f.Unclear + " unklar — in Lexware prüfen", "bad", f.Raw == "paid" && !f.Cancelled}
	}
	switch {
	case f.Raw == "requested":
		return subState{"angefragt", "neutral", false}

	// Die Freigabe ruft gerade Lexware (Migration 276). Bleibt es dabei, ist die Rechnung
	// womöglich schon dort und nur der Abschluss fehlte — deshalb warn, nicht neutral.
	case f.Raw == "approving":
		return subState{"wird freigegeben", "warn", false}

	case f.Raw == "rejected":
		return subState{"abgelehnt", "neutral", false}

	case f.Cancelled:
		if f.RunsUntil != nil && f.RunsUntil.After(now) {
			return subState{"gekündigt (läuft bis " + day(*f.RunsUntil) + ")", "warn", false}
		}
		return subState{"gekündigt", "bad", false}

	case f.Licences > 0 && f.LiveLicences == 0:
		return subState{"gesperrt", "bad", false}

	case f.LatestVoided && f.Open == 0:
		return subState{"Rechnung storniert", "bad", false}
	}

	paid := f.Raw == "paid"
	switch {
	case f.Overdue > 0:
		return subState{"überfällig", "bad", paid}
	case f.Open > 0:
		return subState{"Zahlung offen", "warn", paid}
	case paid:
		return subState{"aktiv", "ok", true}
	default:
		// approved ohne offene Rechnung: kommt praktisch nur kurz zwischen Freigabe
		// und dem Buchen der Rechnung vor.
		return subState{"Rechnung raus", "neutral", false}
	}
}

// maskKey kürzt einen Lizenzschlüssel für die Anzeige.
//
// Ein Schlüssel ist eine bezahlte Pro-Lizenz. Im Klartext auf dem Bildschirm landet
// er in Screenshots, im Browser-Verlauf und über die Schulter gelesen. Anfang und
// Ende reichen, um ihn am Telefon mit dem Kunden abzugleichen; den vollen Schlüssel
// gibt es nur auf Klick über POST /licences/:id/key.
func maskKey(k string) string {
	switch {
	case k == "":
		return "—"
	case len(k) <= 24:
		// Zu kurz, um Anfang UND Ende zu zeigen, ohne fast alles zu zeigen.
		if len(k) <= 8 {
			return "…"
		}
		return k[:4] + "…"
	default:
		return k[:12] + "…" + k[len(k)-6:]
	}
}
