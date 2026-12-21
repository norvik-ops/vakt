// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

// Package csvsafe entschaerft Werte, die eine Tabellenkalkulation als Formel
// lesen wuerde.
//
// R1-24-D03 (deckt R1-22-I09/SA-22): kein einziger der CSV-Schreiber im Baum
// hatte einen Formel-Schutz. csvEscape in handler_bsi.go quotet Komma,
// Anfuehrungszeichen und Zeilenumbruch — das sind die Zeichen, die das
// CSV-FORMAT braucht, nicht die, die Excel oder LibreOffice zur Auswertung
// bringen. encoding/csv macht dasselbe und auch nicht mehr.
//
// Gemessen am SoA-Export: PATCH /vaktcomply/soa/:control_id mit
// justification = "=cmd|/c calc!A1" antwortet 204, die Exportzeile traegt den
// Wert danach woertlich mit fuehrendem Gleichheitszeichen. Ein Auditor, der die
// SoA in Excel oder LibreOffice oeffnet — der Normalfall — fuehrt die Formel
// aus.
package csvsafe

import (
	"regexp"
	"strings"
)

// dangerous sind die Zeichen, mit denen Excel, LibreOffice Calc und Google
// Sheets eine Zelle als Formel bzw. als Befehl auffassen. Tabulator und
// Wagenruecklauf stehen mit auf der Liste, weil sie beim Einfuegen als
// Zelltrenner wirken und den naechsten Wert an den Zellanfang schieben.
const dangerous = "=+-@\t\r"

// separators sind die Zeichen, an denen irgendeine Tabellenkalkulation eine
// Zelle oder Zeile beginnen laesst: Komma, Semikolon (deutsches Excel),
// Tabulator, CR, LF.
const separators = ",;\t\r\n"

// signedNumber erkennt eine schlichte Zahl mit Vorzeichen ("-5", "+3.5",
// "1e-3"). Bewusst kein strconv.ParseFloat: das nimmt auch "-Inf", "NaN" und
// Hex-Werte an, und "-Inf" liest Excel als Formel. Geprueft wird der Rohwert
// ohne TrimSpace, damit "\t5" oder " -5" nicht als Zahl durchrutschen.
var signedNumber = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$`)

// Cell gibt s so zurueck, dass eine Tabellenkalkulation den Wert als Text
// liest. Vor ein Formelzeichen am Anfang eines Abschnitts kommt ein einfaches
// Anfuehrungszeichen — die uebliche Entschaerfung, die den Wert beim Lesen
// sichtbar laesst.
//
// Ein Abschnitt beginnt am Feldanfang UND nach jedem eingebetteten Trenner
// (separators), jeweils nach fuehrenden Leerzeichen und Anfuehrungszeichen.
// Grund ist ein Parser-Unterschied: Deutsches Excel oeffnet eine
// komma-getrennte Datei, trennt am ';' und beachtet Anfuehrungszeichen nur am
// Feldanfang. Aus der Zeile abc,"x;=cmd" wird dort die Zelle =cmd" — eine
// Formel, obwohl das Feld gequotet ist. Quoten allein reicht also nicht.
//
// Zahlen bleiben unangetastet, wenn der ganze Wert eine Zahl ist: "-5" und
// "+3.5" sind Messwerte, keine Formeln. Ohne diese Ausnahme wuerde der Schutz
// jede negative Zahl in Text verwandeln und Summen in Auswertungen
// kaputtmachen.
func Cell(s string) string {
	if s == "" || signedNumber.MatchString(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 2)
	atStart := true
	// Alle Steuer- und Formelzeichen sind ASCII; Folgebytes von UTF-8
	// (>= 0x80) kollidieren mit keinem davon, byteweises Lesen ist also sicher.
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case atStart && (c == ' ' || c == '"'):
			// Zellanfang bleibt offen: " =1" und "\"=1" sind ebenso gefaehrlich.
		case atStart && strings.IndexByte(dangerous, c) >= 0:
			b.WriteByte('\'')
			// Tab und CR sind selbst Trenner, danach beginnt wieder ein Abschnitt.
			atStart = c == '\t' || c == '\r'
		case strings.IndexByte(separators, c) >= 0:
			atStart = true
		default:
			atStart = false
		}
		b.WriteByte(c)
	}
	return b.String()
}

// Row wendet Cell auf jedes Feld an und gibt eine neue Zeile zurueck.
// Die uebergebene Zeile bleibt unveraendert.
func Row(fields []string) []string {
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = Cell(f)
	}
	return out
}
