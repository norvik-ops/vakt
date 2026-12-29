// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"fmt"
	"time"

	"github.com/matharnica/vakt/internal/billing/licensing"
)

// Die Texte der Kunden-Mails dieses Pakets, als reine Funktionen: ohne SMTP und ohne
// Datenbank prüfbar, und die Signatur kommt als Argument (licensing.Issuer.Signature
// beim Versand, licensing.DefaultSignature im Test). Die Signatur hängt nur
// licensing.Signed an — sie steht an keiner anderen Stelle im Code.
// Weitere Texte: renewalInvoiceMail und portalLinkMail (mailout.go),
// licensing.licenseMailSigned (Mails 1–3).

// Betreffzeilen der Mails 4–9. Benannt, damit Versand und Lese-Vorschau (PreviewMails)
// denselben Betreff zeigen; die Mails 1–3 bekommen ihren aus licenseMailSigned.
const (
	subjectRenewalInvoice = "Deine Vakt-Rechnung für den nächsten Zeitraum"
	subjectResendKey      = "Dein Vakt-Lizenzschlüssel"
	subjectFreeKey        = "Euer Vakt-Lizenzschlüssel"
	subjectExpiringKey    = "Dein neuer Vakt-Lizenzschlüssel"
	subjectPortalLink     = "Eure Vakt-Lizenzverwaltung"
)

// reminderSubject: Betreff der Zahlungserinnerung (Mail 5).
func reminderSubject(company string) string { return "Erinnerung: offene Rechnung für " + company }

// reminderMail: Zahlungserinnerung (Knopf „Erinnern“ im Panel, Mail 5).
func reminderMail(created time.Time, cents int64, sig string) string {
	return licensing.Signed(fmt.Sprintf(`Hallo,

eine kurze Erinnerung: Die Rechnung vom %s über %s ist bei uns noch nicht als bezahlt
eingegangen. Anbei noch einmal die Rechnung.

Falls die Überweisung schon unterwegs ist, betrachte diese Mail bitte als gegenstandslos —
Zahlungen brauchen ein paar Tage, bis sie bei uns ankommen.

Dein Lizenzschlüssel läuft weiter. Er wird nur nicht verlängert, solange die Rechnung
offen ist.

Fragen? Antworte einfach auf diese Mail.
`, created.Format("02.01.2006"), fmtEUR(float64(cents)/100)), sig)
}

// resendKeyMail: derselbe Schlüssel noch einmal (Knopf im Panel, Mail 6).
func resendKeyMail(orgName, key string, expires time.Time, sig string) string {
	return licensing.Signed(fmt.Sprintf(`Hallo,

hier ist der Lizenzschlüssel für %s noch einmal — es ist derselbe wie beim ersten Mal,
es wurde nichts neu ausgestellt.

  VAKT_LICENSE_KEY=%s

Gültig bis %s.

So aktivierst du ihn:
  1. In deiner Vakt-Instanz auf "Einstellungen" → "Lizenz"
  2. Schlüssel einfügen, speichern — fertig.
`, orgName, key, expires.Format("02.01.2006")), sig)
}

// freeKeyMail: Freilizenz, ohne Rechnung (Mail 7).
func freeKeyMail(key string, until time.Time, renewalToken, sig string) string {
	return licensing.Signed(fmt.Sprintf(`Hallo,

hier ist euer Lizenzschlüssel für Vakt Pro — kostenlos, es kommt keine Rechnung.

  VAKT_LICENSE_KEY=%s

Gültig bis %s.

So aktiviert ihr ihn:
  1. In eurer Vakt-Instanz auf "Einstellungen" → "Lizenz"
  2. Schlüssel einfügen, speichern — fertig.

Damit er sich von allein verlängert, könnt ihr zusätzlich

  VAKT_LICENSE_TOKEN=%s

eintragen. Dann holt sich eure Instanz den jeweils aktuellen Schlüssel selbst.
Übertragen wird dabei ausschließlich dieser Token — keine Daten aus eurer Instanz,
keine Nutzungsstatistik, nichts über eure Compliance.
`, key, until.Format("02.01.2006"), renewalToken), sig)
}

// expiringKeyMail: neuer Schlüssel vor Ablauf des alten (Sweep, Mail 8).
func expiringKeyMail(org, key string, expiry time.Time, token, sig string) string {
	return licensing.Signed(fmt.Sprintf(`Hallo,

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
`, org, key, expiry.Format("02.01.2006"), token), sig)
}
