// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

// Package controlref ordnet Kontrollnummern so, wie ein Mensch sie liest:
// A.5.2 vor A.5.10, NIS2-E.2 vor NIS2-E.10, A.8.1 vor A.8.2 vor A.8.10.
//
// Hintergrund: Die Datenbank sortiert control_id als Text. Dann steht A.5.10
// vor A.5.2, und ein Prüfer sucht in jedem Export die Kontrolle an einer
// anderen Stelle als im Normtext. Alle Berichte (Compliance-Übersicht,
// Statement of Applicability, Audit-Bericht) sortieren deshalb mit Compare.
//
// Was Compare NICHT tut: Groß-/Kleinschreibung angleichen, römische Ziffern
// oder Unterkapitel mit Buchstaben („A.5.1a“) besonders behandeln — Buchstaben
// werden als Text verglichen.
package controlref

import "strings"

// Compare vergleicht zwei Kontrollnummern in natürlicher Reihenfolge:
// Ziffernfolgen zählen als Zahl, alles andere als Text. Rückgabe wie
// strings.Compare (−1, 0, +1); nutzbar mit slices.SortStableFunc.
func Compare(a, b string) int {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		da, db := isDigit(a[ia]), isDigit(b[ib])
		switch {
		case da && db:
			ea, eb := digitEnd(a, ia), digitEnd(b, ib)
			if c := compareNumber(a[ia:ea], b[ib:eb]); c != 0 {
				return c
			}
			ia, ib = ea, eb
		case da != db:
			// Ziffer gegen Nicht-Ziffer: wie Text (Ziffern stehen vor Buchstaben).
			return strings.Compare(a[ia:ia+1], b[ib:ib+1])
		default:
			ea, eb := textEnd(a, ia), textEnd(b, ib)
			if c := strings.Compare(a[ia:ea], b[ib:eb]); c != 0 {
				return c
			}
			ia, ib = ea, eb
		}
	}
	switch {
	case ia < len(a):
		return 1
	case ib < len(b):
		return -1
	}
	// Gleich nach Zahlwert (z. B. „A.05“ und „A.5“): feste Reihenfolge über den Text.
	return strings.Compare(a, b)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func digitEnd(s string, i int) int {
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	return i
}

func textEnd(s string, i int) int {
	for i < len(s) && !isDigit(s[i]) {
		i++
	}
	return i
}

// compareNumber vergleicht zwei Ziffernfolgen nach Zahlwert, ohne sie in
// einen Integer zu wandeln (kein Überlauf bei langen Nummern).
func compareNumber(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}
