// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0
// See LICENSE file in the project root for terms.

package lexware

import (
	"bytes"
	"fmt"
	"html/template"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/rs/zerolog/log"
)

// Die Freigabe-Seite ist das Letzte, was ein Mensch nach einer UNUMKEHRBAREN Aktion
// liest (finalisierte Rechnung, verschickter Schlüssel). Sie war eine nackte Textzeile;
// jetzt ist sie eine kleine HTML-Seite, die genau die Fragen beantwortet, die danach
// offen sind: Hat es geklappt? Für wen? Welche Rechnung, welcher Betrag? Wohin ging der
// Schlüssel? Was ist jetzt zu tun?
//
// Bewusst NICHT auf der Seite:
//   - der Token aus der URL (die Seite kann in einem geteilten Screenshot landen),
//   - interne Fehlertexte (Lexware-Antworten, DB-Fehler). Die stehen in
//     ApproveResult.Message — das Admin-Panel zeigt sie beim erneuten Freigeben.
//
// html/template escapt jeden Wert. Firmenname und E-Mail stammen aus dem öffentlichen
// Bestellformular und sind damit fremde Eingabe.

// pageKind steuert Farbe, Icon und Überschrift.
type pageKind string

const (
	pageOK      pageKind = "ok"
	pageAlready pageKind = "already"
	pagePartial pageKind = "partial"
	pageError   pageKind = "error"
	pageConfirm pageKind = "confirm"
)

type pageRow struct {
	Label string
	Value string
	Mono  bool // technische ID: Monospace, eine Zeile, Ellipse + voller Wert im title
}

type approvePage struct {
	Kind     pageKind
	Title    string
	Lead     string
	Rows     []pageRow
	NextStep string

	// Token ist nur auf der Bestätigungsseite gesetzt: Er geht als verstecktes Feld im
	// Formular-Body an ApproveConfirm (POST). Sichtbar wird er nicht — dieselbe Regel
	// wie oben, die Seite kann in einem Screenshot landen.
	Token string
}

// confirmPageFor ist die Seite hinter dem Mail-Link (GET): Sie zeigt, was freigegeben
// würde, und erst der Knopf darauf führt die Freigabe aus. Beträge netto aus dem Tarif;
// die Steuer hängt an der VIES-Prüfung, die erst bei der Freigabe läuft.
func confirmPageFor(token, company, email, product, interval string, quantity, discount int, isFree bool) approvePage {
	p := approvePage{
		Kind:  pageConfirm,
		Title: "Bestellung freigeben?",
		Token: token,
	}
	if isFree {
		p.Lead = "Freilizenz: Es wird keine Rechnung erstellt. Der Schlüssel geht an die E-Mail unten."
		p.NextStep = "Erst „Jetzt freigeben“ stellt die Freilizenz aus. Dieses Fenster nur zu schließen löst nichts aus."
	} else {
		p.Lead = "Mit der Freigabe entsteht eine finalisierte Lexware-Rechnung, und der Kunde bekommt sie mit einem vorläufigen Lizenzschlüssel. Das lässt sich nicht zurücknehmen."
		p.NextStep = "Firma prüfen, dann „Jetzt freigeben“. Dieses Fenster nur zu schließen löst nichts aus."
	}
	add := func(label, value string) {
		if value != "" {
			p.Rows = append(p.Rows, pageRow{Label: label, Value: value})
		}
	}
	add("Firma", company)
	add("E-Mail", email)
	add("Laufzeit", intervalLabel(interval))
	add("Menge", fmt.Sprintf("%d", quantity))
	if !isFree {
		if plan, err := PlanFor(product, interval); err == nil {
			if ch, err := plan.Charge(quantity, discount); err == nil {
				add("Betrag", fmtEUR(float64(ch.NetCents)/100)+" netto")
				if ch.Percent > 0 {
					add("Rabatt", fmt.Sprintf("%d %% auf %s (dauerhaft)", ch.Percent, fmtEUR(float64(ch.ListCents)/100)))
				}
			}
		}
	}
	return p
}

// approvePageFor übersetzt das Ergebnis in die Seite — ohne res.Message zu übernehmen.
func approvePageFor(res ApproveResult) approvePage {
	p := approvePage{}
	switch {
	case res.OK && res.Free:
		p.Kind = pageOK
		p.Title = "Freilizenz ausgestellt"
		p.Lead = "Es wurde keine Rechnung erstellt und kein Lexware-Kontakt angelegt."
	case res.OK:
		p.Kind = pageOK
		p.Title = "Bestellung freigegeben"
		p.Lead = "Die Rechnung ist finalisiert und mit einem vorläufigen Lizenzschlüssel an den Kunden verschickt."
		p.NextStep = "Zahlung in Lexware zuordnen – den Vollschlüssel verschickt Vakt automatisch."
	case res.Already:
		p.Kind = pageAlready
		p.Title = "Bereits freigegeben"
		p.Lead = "Diese Bestellung wurde schon bearbeitet. Es wurde nichts erneut erstellt."
	case res.InvoiceID != "" || res.Partial:
		p.Kind = pagePartial
		p.Title = "Freigabe nur teilweise erfolgt"
		p.Lead = "Ein Teil ist bereits erstellt und lässt sich nicht zurücknehmen, ein anderer Schritt ist fehlgeschlagen."
		p.NextStep = "Bestellung im Admin-Panel öffnen und prüfen – dort steht der genaue Grund. Nicht erneut über diesen Link freigeben."
	default:
		p.Kind = pageError
		p.Title = "Freigabe fehlgeschlagen"
		p.Lead = "Es wurde keine Rechnung erstellt."
		p.NextStep = "Bestellung im Admin-Panel erneut freigeben – dort steht der genaue Grund."
	}

	add := func(label, value string) {
		if value != "" {
			p.Rows = append(p.Rows, pageRow{Label: label, Value: value})
		}
	}
	add("Firma", res.Company)
	if res.InvoiceID != "" {
		p.Rows = append(p.Rows, pageRow{Label: "Lexware-Beleg-ID", Value: res.InvoiceID, Mono: true})
	}
	if res.Amounts.NetCents > 0 && !res.Free {
		add("Betrag", fmtEUR(float64(res.Amounts.NetCents)/100)+" netto")
		add("Brutto", grossLine(res.Amounts))
		if res.DiscountPct > 0 {
			add("Rabatt", fmt.Sprintf("%d %% auf %s (dauerhaft)", res.DiscountPct, fmtEUR(float64(res.ListCents)/100)))
		}
	}
	if res.OK && res.Email != "" {
		if res.Free {
			add("Schlüssel an", res.Email)
		} else {
			add("Schlüssel an", res.Email)
			if !res.TrialUntil.IsZero() {
				add("Gültig bis", res.TrialUntil.Format("02.01.2006")+" (vorläufig)")
			}
		}
	}
	return p
}

// grossLine nennt den Bruttobetrag, wie er auf dem Beleg steht. Steuerfreie Belege
// bekommen statt einer erfundenen Zahl den Grund, warum keine USt. ausgewiesen ist.
func grossLine(a InvoiceAmounts) string {
	switch a.TaxType {
	case taxTypeSmallBusiness:
		return "keine USt. (Kleinunternehmer, § 19 UStG)"
	case taxTypeEUReverseCharge:
		return "keine USt. (Steuerschuldnerschaft des Leistungsempfängers)"
	case taxTypeThirdCountry:
		return "keine USt. (Leistung ins Drittland)"
	}
	if a.TaxCents > 0 {
		return fmt.Sprintf("%s inkl. %s USt.", fmtEUR(float64(a.GrossCents)/100), fmtPct(a.TaxRatePct))
	}
	return ""
}

func fmtPct(v float64) string {
	if v == float64(int64(v)) {
		return fmt.Sprintf("%d %%", int64(v))
	}
	return fmt.Sprintf("%.1f %%", v)
}

// renderApprovePage schreibt die Seite. Der Statuscode bleibt beim Aufrufer: 200 für
// alles, was ApproveRequest zurückgibt (Cloudflare ersetzt 5xx durch eine eigene
// Seite), 4xx nur für einen kaputten Link.
func renderApprovePage(c echo.Context, status int, p approvePage) error {
	var buf bytes.Buffer
	if err := approveTmpl.Execute(&buf, p); err != nil {
		log.Error().Err(err).Msg("billing: approve page render")
		return c.String(http.StatusInternalServerError, "Seite konnte nicht erstellt werden.")
	}
	h := c.Response().Header()
	// Die URL trägt den Freigabe-Token: nicht cachen, nirgendwohin als Referrer senden.
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	// form-action nur auf der Bestätigungsseite offen, und nur zum eigenen Ursprung.
	formAction := "'none'"
	if p.Token != "" {
		formAction = "'self'"
	}
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action "+formAction+"; frame-ancestors 'none'")
	return c.HTMLBlob(status, buf.Bytes())
}

// linkErrorPage ist die Seite für einen kaputten Link. Ein Text für „fehlt", „unbekannt"
// und „falsch": Wer nur rät, soll an der Antwort nicht ablesen, was er richtig hatte.
func linkErrorPage() approvePage {
	return approvePage{
		Kind:     pageError,
		Title:    "Link ungültig",
		Lead:     "Dieser Freigabe-Link ist ungültig. Es wurde nichts erstellt.",
		NextStep: "Den Link aus der Bestell-Mail vollständig öffnen oder die Bestellung im Admin-Panel freigeben.",
	}
}

var approveTmpl = template.Must(template.New("approve").Parse(`<!doctype html>
<html lang="de">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex, nofollow">
<title>{{.Title}} – Vakt Billing</title>
<style>
:root{--bg:#0f1117;--surface:#1a1d27;--border:#2d3148;--text:#f1f5f9;--text2:#94a3b8;
--ok:#22c55e;--already:#60a5fa;--partial:#f59e0b;--error:#f87171;--confirm:#60a5fa}
*{box-sizing:border-box}
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;
padding:24px 16px;background:var(--bg);color:var(--text);
font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;line-height:1.5}
.card{width:100%;max-width:680px;background:var(--surface);border:1px solid var(--border);
border-radius:12px;padding:28px}
.head{display:flex;align-items:center;gap:12px;margin-bottom:8px}
.head svg{flex:none;width:28px;height:28px}
.ok svg{color:var(--ok)} .already svg{color:var(--already)}
.partial svg{color:var(--partial)} .error svg{color:var(--error)} .confirm svg{color:var(--confirm)}
form{margin:0 0 20px}
button{font:inherit;font-weight:600;color:#0f1117;background:var(--confirm);border:0;border-radius:8px;
padding:10px 18px;cursor:pointer}
button:focus-visible{outline:2px solid var(--text);outline-offset:2px}
h1{font-size:20px;margin:0}
.lead{color:var(--text2);margin:0 0 20px}
dl{display:grid;grid-template-columns:180px minmax(0,1fr);gap:8px 16px;margin:0 0 20px;
padding:16px 0;border-top:1px solid var(--border);border-bottom:1px solid var(--border)}
dt{color:var(--text2)} dd{margin:0;overflow-wrap:anywhere;min-width:0}
dd.mono{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:13px;
white-space:nowrap;overflow:hidden;text-overflow:ellipsis;overflow-wrap:normal;padding-top:2px}
.next{margin:0;padding:12px 14px;border-radius:8px;background:#1e2235;font-size:14px}
.next b{display:block;font-size:12px;text-transform:uppercase;letter-spacing:.04em;color:var(--text2);margin-bottom:2px}
.brand{margin-top:20px;font-size:12px;color:var(--text2)}
@media (max-width:480px){.card{padding:20px}dl{grid-template-columns:minmax(0,1fr);gap:2px}dd{margin-bottom:10px}}
</style>
</head>
<body>
<main class="card {{.Kind}}">
<div class="head">
{{- if eq .Kind "ok"}}<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><path d="m9 12 2 2 4-4"/></svg>
{{- else if or (eq .Kind "already") (eq .Kind "confirm")}}<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><path d="M12 16v-4"/><path d="M12 8h.01"/></svg>
{{- else if eq .Kind "partial"}}<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3"/><path d="M12 9v4"/><path d="M12 17h.01"/></svg>
{{- else}}<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><line x1="12" x2="12" y1="8" y2="12"/><line x1="12" x2="12.01" y1="16" y2="16"/></svg>
{{- end}}
<h1>{{.Title}}</h1>
</div>
<p class="lead">{{.Lead}}</p>
{{- if .Rows}}
<dl>
{{- range .Rows}}
<dt>{{.Label}}</dt>{{if .Mono}}<dd class="mono" title="{{.Value}}">{{.Value}}</dd>{{else}}<dd>{{.Value}}</dd>{{end}}
{{- end}}
</dl>
{{- end}}
{{- if .Token}}
<form method="post">
<input type="hidden" name="token" value="{{.Token}}">
<button type="submit">Jetzt freigeben</button>
</form>
{{- end}}
{{- if .NextStep}}
<p class="next"><b>Nächster Schritt</b>{{.NextStep}}</p>
{{- end}}
<div class="brand">Vakt Billing</div>
</main>
</body>
</html>
`))
