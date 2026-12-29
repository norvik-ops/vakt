// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package admin

import (
	"embed"
	"fmt"
	"html/template"
	"io"

	"github.com/labstack/echo/v4"
)

//go:embed templates/*.html
var files embed.FS

// Renderer renders one page at a time.
//
// Each page gets its OWN template set, because layout.html calls {{template
// "content" .}} and both pages define "content" — parsed into a single set, the
// second definition would silently win and every page would render the same body.
type Renderer struct {
	pages map[string]*template.Template
}

// fuRowData ist das Modell für {{template "furow"}}: eine Wiedervorlage, der
// CSRF-Token und wohin die Aktion zurückführt.
type fuRowData struct {
	F    followupRow
	CSRF string
	Back string
}

// rowMenu ist das Modell für {{template "rowmenu"}}: ein Abo plus der CSRF-Token,
// den jedes Formular darin braucht. Ein Template bekommt nur EIN Argument.
type rowMenu struct {
	Sub  subRow
	CSRF string
}

// licDelData ist das Modell für {{template "licdelete"}}: eine gesperrte Lizenz, der
// CSRF-Token und wohin das Löschen zurückführt („liste" oder leer = Abo).
type licDelData struct {
	L    licenceRow
	CSRF string
	Back string
}

var funcs = template.FuncMap{
	"menu":       func(s subRow, csrf string) rowMenu { return rowMenu{Sub: s, CSRF: csrf} },
	"licDel":     func(l licenceRow, csrf, back string) licDelData { return licDelData{L: l, CSRF: csrf, Back: back} },
	"urlq":       urlq,
	"fuRow":      func(f followupRow, csrf, back string) fuRowData { return fuRowData{F: f, CSRF: csrf, Back: back} },
	"icon":       icon,
	"stageLabel": stageLabel,
	"initial":    initial,
}

func NewRenderer() (*Renderer, error) {
	r := &Renderer{pages: map[string]*template.Template{}}
	// Diese Liste ist die Registrierung. Eine Datei unter templates/ allein genuegt
	// NICHT — sie waere vorhanden, eingebettet und trotzdem nicht aufrufbar
	// ("no such page"). Wer hier eine Seite ergaenzt, ergaenzt sie auch in
	// TestEveryPageRenders; genau der Test hat das Fehlen von tax.html gefangen.
	for _, page := range []string{"dashboard.html", "subscriptions.html", "invoices.html", "licences.html", "lexware.html", "subscription.html", "new.html", "tax.html", "customers.html", "customer.html", "customer_new.html", "followups.html", "signature.html", "mails.html"} {
		t, err := template.New(page).Funcs(funcs).ParseFS(files, "templates/layout.html", "templates/"+page)
		if err != nil {
			return nil, fmt.Errorf("billing admin: parse %s: %w", page, err)
		}
		r.pages[page] = t
	}
	return r, nil
}

func (r *Renderer) Render(w io.Writer, name string, data any, _ echo.Context) error {
	t, ok := r.pages[name]
	if !ok {
		return fmt.Errorf("billing admin: no such page %q", name)
	}
	return t.ExecuteTemplate(w, "layout", data)
}
