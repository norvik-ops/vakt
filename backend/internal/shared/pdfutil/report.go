// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package pdfutil

import (
	"fmt"
	"strings"
	"time"

	"github.com/go-pdf/fpdf"
)

// Berichtsstil: gemeinsame Gestaltung der Prüfberichte (Compliance-Übersicht,
// Statement of Applicability). Ziel ist das ruhige Bild eines Prüfberichts:
// Tinte und Grau, eine Akzentfarbe, gedämpfte Statusfarben, die immer auch als
// Text oder Symbol dastehen — nie nur als Farbe.
//
// Was dieser Stil NICHT tut: Inhalte berechnen oder umformulieren. Er setzt nur,
// was der Aufrufer übergibt. Er lädt keine Schrift von außen; er nutzt die
// eingebettete DejaVu Sans aus RegisterFonts. Deren Ziffern sind gleich breit,
// rechtsbündige Zahlenspalten stehen deshalb sauber untereinander.

// rgb ist eine Farbe des Berichtsstils.
type rgb struct{ r, g, b int }

var (
	colInk    = rgb{24, 28, 36}    // Überschriften, Werte
	colBody   = rgb{52, 58, 68}    // Fließtext, Tabellenzellen
	colMuted  = rgb{100, 107, 118} // Beschriftungen, Kopf-/Fußzeile
	colRule   = rgb{222, 225, 230} // Trennlinien
	colTrack  = rgb{235, 237, 241} // leerer Balken
	colAccent = rgb{32, 60, 98}    // Wortmarke, Kennzahl-Balken
)

// Tone ist die Statusfarbe einer Kennzeichnung. Jede Tönung trägt zusätzlich
// ein Symbol, damit der Status auch in Graustufen-Drucken lesbar bleibt.
type Tone int

const (
	ToneNeutral Tone = iota
	ToneOK
	TonePartial
	ToneMissing
)

func (t Tone) fg() rgb {
	switch t {
	case ToneOK:
		return rgb{36, 108, 70}
	case TonePartial:
		return rgb{146, 98, 18}
	case ToneMissing:
		return rgb{158, 50, 44}
	default:
		return rgb{92, 98, 110}
	}
}

func (t Tone) bg() rgb {
	switch t {
	case ToneOK:
		return rgb{230, 242, 234}
	case TonePartial:
		return rgb{249, 240, 221}
	case ToneMissing:
		return rgb{248, 231, 229}
	default:
		return rgb{237, 239, 242}
	}
}

// bar ist die Farbe des Tons in Balken: etwas heller als die Schrift.
func (t Tone) bar() rgb {
	switch t {
	case ToneOK:
		return rgb{74, 140, 102}
	case TonePartial:
		return rgb{204, 160, 72}
	case ToneMissing:
		return rgb{190, 98, 90}
	default:
		return rgb{170, 175, 184}
	}
}

func (t Tone) symbol() string {
	switch t {
	case ToneOK:
		return "✓"
	case TonePartial:
		return "◐"
	case ToneMissing:
		return "✕"
	default:
		return "–"
	}
}

// ReportMeta beschreibt den Bericht für Titelblock, Kopf- und Fußzeile.
type ReportMeta struct {
	Kicker      string // Dokumentart, z. B. „Compliance-Übersicht“
	Title       string // Haupttitel, z. B. der Framework-Name
	Org         string // Organisation; leer wird als „—“ gesetzt
	Subject     string // Kurzbezeichnung für die laufende Kopf-/Fußzeile
	GeneratedAt time.Time
}

// MetaField ist ein Feld im Titelblock (Beschriftung über Wert).
type MetaField struct {
	Label string
	Value string
}

// Report ist ein Dokument im Berichtsstil. Es bettet *fpdf.Fpdf ein, damit
// Aufrufer für Sonderfälle direkt zeichnen können.
type Report struct {
	*fpdf.Fpdf
	meta                     ReportMeta
	left, right, top, bottom float64
	pageW, pageH             float64
}

// NewReport legt ein A4-Dokument im Berichtsstil an ("P" hoch, "L" quer).
// Kopfzeile (Wortmarke, „Vertraulich“) und Fußzeile (Organisation, Gegenstand,
// Seite x/y) stehen auf jeder Seite.
func NewReport(orientation string, meta ReportMeta) *Report {
	pdf := New(orientation)
	r := &Report{Fpdf: pdf, meta: meta, left: 20, right: 20, top: 24, bottom: 20}
	if orientation == "L" {
		r.left, r.right = 15, 15
	}
	r.pageW, r.pageH = pdf.GetPageSize()
	pdf.SetMargins(r.left, r.top, r.right)
	pdf.SetAutoPageBreak(true, r.bottom)
	pdf.SetHeaderFuncMode(r.header, true)
	pdf.SetFooterFunc(r.footer)
	pdf.AliasNbPages("{nb}")
	return r
}

// ContentWidth ist die Breite zwischen den Rändern.
func (r *Report) ContentWidth() float64 { return r.pageW - r.left - r.right }

// Left ist der linke Rand.
func (r *Report) Left() float64 { return r.left }

func (r *Report) text(c rgb)     { r.SetTextColor(c.r, c.g, c.b) }
func (r *Report) fill(c rgb)     { r.SetFillColor(c.r, c.g, c.b) }
func (r *Report) draw(c rgb)     { r.SetDrawColor(c.r, c.g, c.b) }
func (r *Report) limit() float64 { return r.pageH - r.bottom }

func (r *Report) orgLabel() string {
	if strings.TrimSpace(r.meta.Org) == "" {
		return "—"
	}
	return r.meta.Org
}

func (r *Report) header() {
	y := 11.0
	// Wortmarke: kleines Quadrat in der Akzentfarbe, „Vakt Comply“.
	r.fill(colAccent)
	r.Rect(r.left, y+0.6, 2.6, 2.6, "F")
	r.SetXY(r.left+4, y)
	r.SetFont("Helvetica", "B", 8.5)
	r.text(colInk)
	r.CellFormat(r.GetStringWidth("Vakt")+0.8, 4, "Vakt", "", 0, "L", false, 0, "")
	r.SetFont("Helvetica", "", 8.5)
	r.text(colMuted)
	r.CellFormat(20, 4, "Comply", "", 0, "L", false, 0, "")

	if r.PageNo() > 1 {
		r.SetFont("Helvetica", "", 7.5)
		r.SetXY(r.left+40, y)
		r.CellFormat(r.ContentWidth()-80, 4, r.meta.Kicker+" · "+r.meta.Subject, "", 0, "C", false, 0, "")
	}

	r.SetFont("Helvetica", "B", 7)
	r.text(colMuted)
	r.SetXY(r.pageW-r.right-40, y)
	r.CellFormat(40, 4, "VERTRAULICH", "", 0, "R", false, 0, "")

	r.draw(colRule)
	r.SetLineWidth(0.25)
	r.Line(r.left, y+6, r.pageW-r.right, y+6)
	r.text(colBody)
}

func (r *Report) footer() {
	y := r.pageH - 13
	r.draw(colRule)
	r.SetLineWidth(0.25)
	r.Line(r.left, y, r.pageW-r.right, y)
	r.SetFont("Helvetica", "", 7)
	r.text(colMuted)
	w := r.ContentWidth()
	r.SetXY(r.left, y+2)
	r.CellFormat(w*0.6, 4, r.orgLabel()+" · "+r.meta.Subject, "", 0, "L", false, 0, "")
	r.SetXY(r.left+w*0.6, y+2)
	r.CellFormat(w*0.4, 4, fmt.Sprintf("Seite %d/{nb}", r.PageNo()), "", 0, "R", false, 0, "")
}

// EnsureSpace beginnt eine neue Seite, wenn weniger als h mm Platz bleibt.
// Rückgabe: ob umgebrochen wurde.
func (r *Report) EnsureSpace(h float64) bool {
	if r.GetY()+h > r.limit() {
		r.AddPage()
		return true
	}
	return false
}

// TitleBlock setzt den ruhigen Kopf der ersten Seite: Dokumentart, Titel und
// eine Zeile mit Metadaten (Organisation, Framework, Datum …).
func (r *Report) TitleBlock(fields []MetaField) {
	w := r.ContentWidth()
	r.SetXY(r.left, r.top+4)
	r.SetFont("Helvetica", "B", 8)
	r.text(colAccent)
	r.CellFormat(w, 5, strings.ToUpper(r.meta.Kicker), "", 1, "L", false, 0, "")
	r.SetX(r.left)
	r.SetFont("Helvetica", "B", 21)
	r.text(colInk)
	for _, line := range r.SplitText(r.meta.Title, w) {
		r.SetX(r.left)
		r.CellFormat(w, 10, line, "", 1, "L", false, 0, "")
	}

	if len(fields) == 0 {
		r.SetY(r.GetY() + 4)
		return
	}
	y := r.GetY() + 5
	r.draw(colRule)
	r.SetLineWidth(0.25)
	r.Line(r.left, y, r.left+w, y)
	colW := w / float64(len(fields))
	maxH := 0.0
	for i, f := range fields {
		x := r.left + float64(i)*colW
		r.SetXY(x, y+3)
		r.SetFont("Helvetica", "B", 6.8)
		r.text(colMuted)
		r.CellFormat(colW-3, 4, strings.ToUpper(f.Label), "", 0, "L", false, 0, "")
		r.SetFont("Helvetica", "", 9.5)
		r.text(colInk)
		lines := r.SplitText(f.Value, colW-4)
		if len(lines) == 0 {
			lines = []string{""}
		}
		for j, line := range lines {
			r.SetXY(x, y+7.5+float64(j)*4.6)
			r.CellFormat(colW-3, 4.6, line, "", 0, "L", false, 0, "")
		}
		if h := 7.5 + float64(len(lines))*4.6; h > maxH {
			maxH = h
		}
	}
	y += maxH + 3
	r.Line(r.left, y, r.left+w, y)
	r.SetXY(r.left, y+2)
	r.text(colBody)
}

// Section setzt eine Abschnittsüberschrift mit optionaler Erläuterung. Sie
// steht nie allein am Seitenende: reicht der Platz nicht für die Überschrift
// plus minRest mm Inhalt, beginnt eine neue Seite.
func (r *Report) Section(title, note string, minRest float64) {
	r.EnsureSpace(16 + minRest)
	r.SetXY(r.left, r.GetY()+6)
	r.SetFont("Helvetica", "B", 11.5)
	r.text(colInk)
	r.CellFormat(r.ContentWidth(), 6, title, "", 1, "L", false, 0, "")
	if note != "" {
		r.paragraph(note, 8, colMuted)
	}
	r.SetY(r.GetY() + 2.5)
	r.text(colBody)
}

// Note setzt einen gedämpften Hinweistext über die volle Breite.
func (r *Report) Note(text string) { r.paragraph(text, 8, colMuted) }

// Body setzt normalen Fließtext über die volle Breite.
func (r *Report) Body(text string) { r.paragraph(text, 9, colBody) }

// paragraph setzt umbrochenen Text Zeile für Zeile (jede Zeile eine Zelle).
func (r *Report) paragraph(text string, size float64, c rgb) {
	r.SetFont("Helvetica", "", size)
	r.text(c)
	lh := size * 0.48
	for _, line := range r.SplitText(text, r.ContentWidth()) {
		r.EnsureSpace(lh)
		r.SetX(r.left)
		r.CellFormat(r.ContentWidth(), lh, line, "", 1, "L", false, 0, "")
	}
}

// Callout setzt einen hervorgehobenen Hinweis (z. B. „Entwurf“) als dezent
// getönte Fläche mit Randstrich in der Tonfarbe.
func (r *Report) Callout(title, text string, tone Tone) {
	w := r.ContentWidth()
	r.SetFont("Helvetica", "", 8.5)
	lines := r.SplitText(text, w-12)
	h := 6.5 + float64(len(lines))*4.2 + 3
	r.EnsureSpace(h + 2)
	y := r.GetY()
	r.fill(tone.bg())
	r.Rect(r.left, y, w, h, "F")
	r.fill(tone.fg())
	r.Rect(r.left, y, 1.2, h, "F")
	r.SetXY(r.left+5, y+2.5)
	r.SetFont("Helvetica", "B", 8.5)
	r.text(tone.fg())
	r.CellFormat(w-10, 4.5, tone.symbol()+"  "+title, "", 1, "L", false, 0, "")
	r.SetFont("Helvetica", "", 8.5)
	r.text(colBody)
	for _, line := range lines {
		r.SetX(r.left + 5)
		r.CellFormat(w-10, 4.2, line, "", 1, "L", false, 0, "")
	}
	r.SetY(y + h + 3)
}

// ProgressBar zeichnet einen flachen Fortschrittsbalken (pct 0–100) in der
// Akzentfarbe auf grauer Spur.
func (r *Report) ProgressBar(x, y, w, h, pct float64) {
	r.fill(colTrack)
	r.Rect(x, y, w, h, "F")
	if pct > 100 {
		pct = 100
	}
	if pct > 0 {
		r.fill(colAccent)
		r.Rect(x, y, w*pct/100, h, "F")
	}
}

// Segment ist ein Teil eines gestapelten Balkens.
type Segment struct {
	Value int
	Tone  Tone
}

// StackedBar zeichnet die Anteile der Segmente nebeneinander. Ohne Werte
// bleibt nur die graue Spur.
func (r *Report) StackedBar(x, y, w, h float64, segs []Segment) {
	r.fill(colTrack)
	r.Rect(x, y, w, h, "F")
	total := 0
	for _, s := range segs {
		total += s.Value
	}
	if total == 0 {
		return
	}
	cx := x
	for _, s := range segs {
		if s.Value <= 0 {
			continue
		}
		sw := w * float64(s.Value) / float64(total)
		r.fill(s.Tone.bar())
		r.Rect(cx, y, sw, h, "F")
		cx += sw
	}
	// Feine weiße Fugen zwischen den Segmenten.
	r.SetDrawColor(255, 255, 255)
	r.SetLineWidth(0.4)
	cx = x
	for _, s := range segs[:len(segs)-1] {
		if s.Value <= 0 {
			continue
		}
		cx += w * float64(s.Value) / float64(total)
		r.Line(cx, y, cx, y+h)
	}
}

// LegendItem setzt ein Farbfeld und daneben den Text als eigenen Textlauf
// (Textprüfungen lesen „Abgedeckt: 8“ als eine Zeile). Rückgabe: Breite.
func (r *Report) LegendItem(x, y float64, text string, tone Tone, swatch bool) float64 {
	r.SetFont("Helvetica", "", 8.5)
	tx := x
	if swatch {
		r.fill(tone.bar())
		r.Rect(x, y+1.2, 2.6, 2.6, "F")
		tx = x + 4.2
	}
	r.text(colBody)
	r.SetXY(tx, y)
	tw := r.GetStringWidth(text) + 1
	r.CellFormat(tw, 5, text, "", 0, "L", false, 0, "")
	return tx - x + tw
}

// BadgeWidth ist die Breite eines Badges mit diesem Text.
func (r *Report) BadgeWidth(label string, tone Tone) float64 {
	r.SetFont("Helvetica", "B", 7.2)
	return r.GetStringWidth(tone.symbol()) + r.GetStringWidth(label) + 5.4
}

// Badge zeichnet eine Statuskennzeichnung: getönte Fläche, Symbol und Text in
// der Tonfarbe. Rückgabe: Breite.
func (r *Report) Badge(x, y float64, label string, tone Tone) float64 {
	w := r.BadgeWidth(label, tone)
	r.fill(tone.bg())
	r.RoundedRect(x, y, w, 4.8, 1.1, "1234", "F")
	r.text(tone.fg())
	r.SetFont("Helvetica", "B", 7.2)
	sw := r.GetStringWidth(tone.symbol())
	r.SetXY(x+1.6, y)
	r.CellFormat(sw+0.2, 4.8, tone.symbol(), "", 0, "L", false, 0, "")
	r.SetXY(x+1.6+sw+1.2, y)
	r.CellFormat(r.GetStringWidth(label)+0.4, 4.8, label, "", 0, "L", false, 0, "")
	return w
}

// Column beschreibt eine Tabellenspalte. Align: "L", "R" oder "C".
type Column struct {
	Header string
	Width  float64
	Align  string
}

// Cell ist eine Tabellenzelle. Text wird umbrochen; Badge steht über dem Text;
// Bar zeichnet einen Mini-Balken (0–100) links neben dem Text.
type Cell struct {
	Text   string
	Badge  string
	Tone   Tone
	Bar    float64
	HasBar bool
	Bold   bool
}

// Table setzt Tabellen mit dezenten Trennlinien. Zeilen werden nie über einen
// Seitenumbruch zerschnitten, und der Tabellenkopf wiederholt sich auf jeder
// Folgeseite.
type Table struct {
	r            *Report
	cols         []Column
	pendingGroup string
}

const (
	tableFont  = 8.2
	tableLineH = 4.0
	tablePadY  = 1.6
	tablePadX  = 1.6
	badgeH     = 4.8
	barW       = 24.0
)

// NewTable legt eine Tabelle an. Die Spaltenbreiten sollten zusammen
// ContentWidth ergeben.
func (r *Report) NewTable(cols []Column) *Table { return &Table{r: r, cols: cols} }

func (t *Table) width() float64 {
	w := 0.0
	for _, c := range t.cols {
		w += c.Width
	}
	return w
}

// Header zeichnet den Tabellenkopf.
func (t *Table) Header() {
	r := t.r
	r.EnsureSpace(7 + 9)
	y := r.GetY()
	x := r.left
	r.SetFont("Helvetica", "B", 7.2)
	r.text(colMuted)
	for _, c := range t.cols {
		r.SetXY(x+tablePadX, y)
		r.CellFormat(c.Width-2*tablePadX, 6.5, c.Header, "", 0, c.Align, false, 0, "")
		x += c.Width
	}
	r.draw(colMuted)
	r.SetLineWidth(0.35)
	r.Line(r.left, y+6.5, r.left+t.width(), y+6.5)
	r.SetXY(r.left, y+6.5)
	r.text(colBody)
}

func (t *Table) cellLines(c Cell, col Column) []string {
	if c.Text == "" {
		return nil
	}
	w := col.Width - 2*tablePadX
	if c.HasBar {
		w -= barW + 2
	}
	t.r.setCellFont(c)
	return t.r.SplitText(c.Text, w)
}

func (r *Report) setCellFont(c Cell) {
	if c.Bold {
		r.SetFont("Helvetica", "B", tableFont)
	} else {
		r.SetFont("Helvetica", "", tableFont)
	}
}

// GroupRow setzt eine Zwischenüberschrift über die volle Tabellenbreite. Sie
// wird erst mit der folgenden Zeile gezeichnet, damit beide zusammen auf einer
// Seite stehen; bricht die Seite um, kommt der Tabellenkopf mit.
func (t *Table) GroupRow(label string) { t.pendingGroup = label }

const groupRowH = 6.4

func (t *Table) drawGroup(label string) {
	r := t.r
	y := r.GetY()
	r.fill(rgb{246, 247, 249})
	r.Rect(r.left, y, t.width(), groupRowH, "F")
	r.SetXY(r.left+tablePadX, y)
	r.SetFont("Helvetica", "B", 8)
	r.text(colInk)
	r.CellFormat(t.width()-2*tablePadX, groupRowH, label, "", 0, "L", false, 0, "")
	r.SetXY(r.left, y+groupRowH)
	r.text(colBody)
}

// Row setzt eine Tabellenzeile. Passt sie nicht mehr auf die Seite, beginnt
// eine neue Seite mit wiederholtem Tabellenkopf.
func (t *Table) Row(cells ...Cell) {
	r := t.r
	lines := make([][]string, len(t.cols))
	h := tableLineH
	for i, col := range t.cols {
		if i >= len(cells) {
			break
		}
		c := cells[i]
		lines[i] = t.cellLines(c, col)
		ch := float64(len(lines[i])) * tableLineH
		if c.Badge != "" {
			ch += badgeH
			if len(lines[i]) > 0 {
				ch += 1
			}
		}
		if ch > h {
			h = ch
		}
	}
	h += 2 * tablePadY
	need := h
	if t.pendingGroup != "" {
		need += groupRowH
	}
	if r.EnsureSpace(need) {
		t.Header()
	}
	if t.pendingGroup != "" {
		t.drawGroup(t.pendingGroup)
		t.pendingGroup = ""
	}

	y := r.GetY()
	x := r.left
	for i, col := range t.cols {
		if i >= len(cells) {
			break
		}
		c := cells[i]
		cy := y + tablePadY
		inner := col.Width - 2*tablePadX
		if c.Badge != "" {
			bx := x + tablePadX
			if col.Align == "R" {
				bx = x + col.Width - tablePadX - r.BadgeWidth(c.Badge, c.Tone)
			}
			r.Badge(bx, cy-0.4, c.Badge, c.Tone)
			cy += badgeH + 1
		}
		tx := x + tablePadX
		tw := inner
		if c.HasBar {
			r.ProgressBar(x+tablePadX, cy+1.3, barW, 1.6, c.Bar)
			tx += barW + 2
			tw -= barW + 2
		}
		r.setCellFont(c)
		if c.Bold {
			r.text(colInk)
		} else {
			r.text(colBody)
		}
		for j, line := range lines[i] {
			r.SetXY(tx, cy+float64(j)*tableLineH)
			r.CellFormat(tw, tableLineH, line, "", 0, col.Align, false, 0, "")
		}
		x += col.Width
	}
	r.draw(colRule)
	r.SetLineWidth(0.2)
	r.Line(r.left, y+h, r.left+t.width(), y+h)
	r.SetXY(r.left, y+h)
}

// GermanDate formatiert ein Datum als „06.12.2026“.
func GermanDate(t time.Time) string { return t.Format("02.01.2006") }

// GermanDateTime formatiert einen Zeitpunkt als „06.12.2026, 14:03“.
func GermanDateTime(t time.Time) string { return t.Format("02.01.2006, 15:04") }
