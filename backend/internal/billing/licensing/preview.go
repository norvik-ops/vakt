// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package licensing

// Lese-Vorschau der Kunden-Mails, Slice 2 (neu) der Story
// docs/stories/billing-mail-und-signatur-editor.md (AK 31–36).
//
// Jede Vorschau ruft dieselbe reine Funktion wie der Versand — hier
// licenseMailSigned, im Paket lexware die Texte der Mails 4–9. Es gibt keine zweite
// Kopie eines Mailtexts. Alle Werte sind Beispielwerte (PreviewKey usw.); nichts
// wird signiert, nichts aus der Datenbank gelesen.

// PreviewMail ist eine Mail in einer Variante, so wie sie mit Beispielwerten rausginge.
type PreviewMail struct {
	No         int    // Nummer aus der Tabelle „Heutige Kunden-Mails“ der Story
	Kind       string // Schlüssel der Mail, z. B. first_invoice
	Title      string // wofür die Mail ist
	Variant    string // welche Variante, leer wenn es nur eine gibt
	Subject    string
	Body       string
	Attachment string // leer = kein Anhang
}

// PreviewAttachmentInvoice beschreibt den Anhang der Mails mit Rechnung.
const PreviewAttachmentInvoice = "Rechnung als PDF (aus Lexware)"

// PreviewLicenceMails liefert die Mails 1–3 (Rechnung mit vorläufigem Schlüssel,
// Vollschlüssel, Platz-Schlüssel) in allen Varianten, die licenseMailSigned
// unterscheidet: Jahr oder Monat (Mails 1 und 2; die Platz-Mail nennt keine
// Laufzeit) und mit oder ohne Verlängerungs-Token (ohne Token: von Hand signierte
// Schlüssel aus der Admin-CLI).
func PreviewLicenceMails(sig string) []PreviewMail {
	type variant struct {
		label, interval, token string
	}
	terms := []variant{
		{"Jahr, mit Verlängerungs-Token", "year", PreviewToken},
		{"Jahr, ohne Verlängerungs-Token", "year", ""},
		{"Monat, mit Verlängerungs-Token", "month", PreviewToken},
		{"Monat, ohne Verlängerungs-Token", "month", ""},
	}
	var out []PreviewMail
	add := func(no int, kind, title, label, attachment string, l LicenceRequest) {
		subject, body := licenseMailSigned(l.r, PreviewKey, PreviewExpires(), sig)
		out = append(out, PreviewMail{No: no, Kind: kind, Title: title, Variant: label,
			Subject: subject, Body: body, Attachment: attachment})
	}
	for _, v := range terms {
		add(1, "first_invoice", "Rechnung und vorläufiger Schlüssel", v.label, PreviewAttachmentInvoice,
			ForLicence(v.token, PreviewOrg, PreviewEmail, v.interval).AsTrial())
	}
	for _, v := range terms {
		add(2, "full_key", "Vollschlüssel nach Zahlungseingang", v.label, "",
			ForLicence(v.token, PreviewOrg, PreviewEmail, v.interval))
	}
	for _, v := range []variant{
		{"mit Verlängerungs-Token", "year", PreviewToken},
		{"ohne Verlängerungs-Token", "year", ""},
	} {
		add(3, "seat_key", "Platz-Schlüssel für den Endkunden eines MSP", v.label, "",
			ForLicence(v.token, PreviewOrg, PreviewEmail, v.interval).ForSeat())
	}
	return out
}
