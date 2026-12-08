// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	_ "embed"
	"fmt"
	"html/template"
	"regexp"
)

// lucideSprite sind die Lucide-Icons des Panels (lucide.dev, ISC) als eine Datei im
// Binary. Kein CDN, kein fremdes Icon-Set (Projektregel „Icons bleiben Lucide",
// Skill data-egress). Erzeugt aus lucide-react — siehe Kopfkommentar der Datei.
//
//go:embed static/lucide.svg
var lucideSprite string

var lucideIcons = func() map[string]string {
	re := regexp.MustCompile(`<symbol id="([a-z0-9-]+)" viewBox="0 0 24 24">(.*?)</symbol>`)
	out := map[string]string{}
	for _, m := range re.FindAllStringSubmatch(lucideSprite, -1) {
		out[m[1]] = m[2]
	}
	return out
}()

// icon gibt ein Lucide-Icon als Inline-SVG aus — kein zusätzlicher Request, und die
// Farbe kommt über currentColor aus dem CSS. Ein unbekannter Name ist ein Fehler
// beim Rendern, kein leerer Fleck: TestEveryPageRenders fängt ihn.
func icon(name string) (template.HTML, error) {
	inner, ok := lucideIcons[name]
	if !ok {
		return "", fmt.Errorf("billing admin: Lucide-Icon %q fehlt in static/lucide.svg", name)
	}
	// Der Inhalt stammt aus der eingebetteten Datei, nie aus Nutzereingaben.
	return template.HTML(`<svg class="i" xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">` + inner + `</svg>`), nil //nolint:gosec // eingebettete, geprüfte Datei
}
