import fs from 'node:fs'
import path from 'node:path'
import { test, expect, type Page } from '@playwright/test'
import { KW, openAs, openControlFromTable, openIsoDetail, saveDialogUntilClosed, closeContexts } from './lib/kw'
import { unzip, xlsxRows } from './lib/zip'
import { pdfTexts } from './lib/pdf'

/**
 * Kernweg 6 — Anwendbarkeit & Kontrollen (docs/launch-gate.md)
 * Erfüllt, wenn: Anwendbarkeitserklärung (SoA) pflegen, Kontrollstatus setzen,
 * Fortschritt stimmt überall mit derselben Zahl.
 *
 * Baut auf Kernweg 5 auf (ISO 27001 ist aktiv).
 */

const UUID = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/i


/** Öffnet den Bearbeiten-Dialog einer SoA-Zeile; klappt die Gruppe (A.5 … A.8) auf, wenn nötig. */
async function editSoARow(page: Page, ref: string, group: string) {
  await expect(page.getByRole('row', { name: /^A\.\d+\.\d+ / }).first()).toBeVisible()
  const row = page.getByRole('row', { name: new RegExp(`^${ref.replace(/\./g, '\\.')} `) })
  if (!(await row.isVisible())) await page.getByRole('button', { name: new RegExp(`^${group.replace(/\./g, '\\.')} `) }).click()
  await row.getByRole('button').click()
  const dlg = page.getByRole('dialog', { name: new RegExp(`^${ref.replace(/\./g, '\\.')} —`) })
  await expect(dlg).toBeVisible()
  return dlg
}

/** CSV aus dem Audit-Paket in Zeilen und Zellen (wie in 80-nachweise-export). */
function csvRows(buf: Buffer | undefined): string[][] {
  if (!buf) return []
  return buf.toString('utf8').trim().split(/\r?\n/).map((l) =>
    [...l.matchAll(/("(?:[^"]|"")*"|[^,]*)(,|$)/g)].map((m) => m[1].replace(/^"|"$/g, '').replace(/""/g, '"')).slice(0, -1),
  )
}

/** Die Umsetzungsgrad-Zahl im Kopf der Framework-Detailseite („1% Umsetzungsgrad"). */
async function detailReadiness(page: Page): Promise<number> {
  // Seit fix/zahlen-konsistent heißt die Kopfzahl „Umsetzungsgrad" statt „Readiness
  // Score". Gelesen wird dieselbe Prozentzahl direkt vor der Beschriftung.
  const txt = await page.getByText(/\d+%\s*Umsetzungsgrad/).first().innerText()
  return Number(/(\d+)%/.exec(txt)![1])
}

test.describe('KW6 Anwendbarkeit & Kontrollen', () => {
  test.afterEach(closeContexts)

  test('KW6 Kontrollstatus setzen: A.5.1 → Umgesetzt, Kopfzahlen ziehen mit', async ({ browser }) => {
    const page = await openAs(browser, 'admin')
    await openIsoDetail(page)
    await expect(page.getByText(/0\s*Umgesetzt/).first()).toBeVisible()
    const row = page.getByRole('row', { name: /A\.5\.1 Richtlinien zur Informationssicherheit/ })
    await row.getByRole('combobox').click()
    await page.getByRole('option', { name: 'Umgesetzt', exact: true }).click()
    await expect(row.getByRole('combobox')).toHaveText('Umgesetzt')
    // Kopf: 1 von 93 umgesetzt → 1 %.
    await expect(page.getByText(/1\s*Umgesetzt/).first()).toBeVisible()
    // Beschriftung seit fix/zahlen-konsistent „Umsetzungsgrad" statt „Readiness Score";
    // geprüft wird weiter exakt 1 %.
    await expect(page.getByText(/1%\s*Umsetzungsgrad/)).toBeVisible()
    await page.reload()
    await expect(page.getByRole('row', { name: /A\.5\.1 Richtlinien/ }).getByRole('combobox')).toHaveText('Umgesetzt')
  })

  // FrameworkDetailPage lädt nur die erste Seite (useFrameworkControls: limit=25) und
  // hat keine Blätterfunktion. Der Kopf sagt „93 Gesamt", der Reiter „Controls (25)",
  // und die Kontrollen 26–93 (u. a. alle A.8-Technikmaßnahmen) sind dort nicht
  // erreichbar. Der Reiter rechnet seinen Prozentwert auf 25 statt 93 (4 % statt 1 %).
  test('KW6 R1-KW-5 Framework-Detail zeigt alle 93 Kontrollen, Reiter und Kopf rechnen gleich', async ({ browser }) => {
    const page = await openAs(browser, 'admin')
    await openIsoDetail(page)
    await expect(page.getByText(/93\s*Gesamt/)).toBeVisible()
    await expect(page.getByRole('tab', { name: 'Controls (93)' })).toBeVisible({ timeout: 5000 })
  })

  // Nach Kernweg-6-Test 1 ist A.5.1 umgesetzt. Detail und Dashboard zeigen 1 %, die
  // Karte in der Framework-Übersicht bleibt bei 0 %.
  test('KW6 R1-KW-6 Fortschritt: Übersicht, Detail und Dashboard zeigen dieselbe Zahl', async ({ browser }) => {
    const page = await openAs(browser, 'admin')
    await openIsoDetail(page)
    const detail = await detailReadiness(page)
    expect(detail, 'Vorbedingung: A.5.1 ist umgesetzt (1 von 93)').toBe(1)

    await page.goto('/')
    // Seit fix/framework-anzeigenamen nennt „Framework-Fortschritt" den Anzeigenamen
    // („ISO 27001") statt des internen Schlüssels; geprüft wird weiter „1 / 93".
    const fw = page.getByText(/ISO 27001\s*1 \/ 93/).first()
    await expect(fw, 'Dashboard „Framework-Fortschritt" zeigt 1 / 93').toBeVisible()
    // Die Zeile nennt seit fix/zahlen-konsistent auch die Kontrollen in Bearbeitung
    // („X / N umgesetzt · Y in Bearbeitung · Z%"). Y ist hier exakt 0: Die Detailseite
    // zeigt 1 % (oben geprüft), und schon eine Kontrolle in Bearbeitung ergäbe
    // (1 + 0,5) / 93 ≈ 1,6 % → 2 %. Umgesetzt-Zahl und Prozent bleiben exakt geprüft.
    await expect(page.getByText(`1 / 93 umgesetzt · 0 in Bearbeitung · ${detail}%`)).toBeVisible()

    await page.goto('/vaktcomply/frameworks')
    // Karte des aktiven Frameworks trägt jetzt den Anzeigenamen („ISO 27001").
    const card = page.getByRole('heading', { name: 'ISO 27001', exact: true, level: 3 }).locator('xpath=ancestor::div[.//button][1]')
    await expect(card).toContainText(`${detail}%`, { timeout: 5000 })
  })

  // Die Kontroll-Detailseite liest einen anderen Status als die Framework-Liste: nach
  // „Umgesetzt" in der Liste steht dort „Offen" — die Änderungshistorie direkt darunter
  // sagt „→ implemented".
  test('KW6 R1-KW-10 Kontroll-Detail zeigt denselben Status wie die Framework-Liste', async ({ browser }) => {
    const page = await openAs(browser, 'admin')
    await openIsoDetail(page)
    await expect(page.getByRole('row', { name: /A\.5\.1 Richtlinien/ }).getByRole('combobox')).toHaveText('Umgesetzt')
    await openControlFromTable(page, 'Richtlinien zur Informationssicherheit')
    await expect(page.getByText('→ implemented')).toBeVisible()
    await expect(page.getByRole('main').getByRole('combobox').first()).toHaveText('Umgesetzt', { timeout: 5000 })
  })

  test('KW6 SoA initialisieren, Ausschluss begründen, Status pflegen, Version genehmigen', async ({ browser }) => {
    test.setTimeout(240_000)
    const page = await openAs(browser, 'admin')
    await page.goto('/vaktcomply/soa')
    await page.getByRole('button', { name: 'SoA initialisieren' }).click()
    await expect(page.getByText(/Entwurf\s*Version 1/)).toBeVisible()
    await expect(page.getByText(/93\s*Kontrollen gesamt/)).toBeVisible()

    // Ausschluss mit Begründung: A.7.4 (physische Sicherheitsüberwachung) — reines Homeoffice-KMU.
    let dlg = await editSoARow(page, 'A.7.4', 'A.7')
    await dlg.getByRole('combobox').first().click()
    await page.getByRole('option', { name: 'Nein — nicht anwendbar' }).click()
    await dlg.getByPlaceholder(/Warum ist diese Maßnahme nicht anwendbar/).fill('Keine eigenen Geschäftsräume — reines Homeoffice.')
    await saveDialogUntilClosed(dlg)

    // Umsetzungsstatus: A.5.1 umgesetzt, mit Nachweisnotiz.
    dlg = await editSoARow(page, 'A.5.1', 'A.5')
    await dlg.getByPlaceholder('Warum ist diese Maßnahme anwendbar?').fill('Pflicht aus ISO 27001 Kap. 5.2.')
    await dlg.getByRole('combobox').nth(1).click()
    await page.getByRole('option', { name: 'Umgesetzt', exact: true }).click()
    await dlg.getByPlaceholder('Verweis auf Dokumentation, Policy, o.ä.').fill('Informationssicherheitsleitlinie v1.0')
    await saveDialogUntilClosed(dlg)

    await expect(page.getByText(/92\s*Anwendbar/)).toBeVisible()
    await expect(page.getByText(/1\s*Ausgeschlossen/)).toBeVisible()
    await expect(page.getByText(/0\s*Ohne Begründung/)).toBeVisible()
    if (!(await page.getByRole('row', { name: /^A\.5\.1 / }).isVisible())) await page.getByRole('button', { name: /^A\.5 / }).click()
    await expect(page.getByRole('row', { name: /^A\.5\.1 / })).toContainText('Umgesetzt')

    await page.getByRole('button', { name: 'Version genehmigen' }).click()
    const confirm = page.getByRole('alertdialog').or(page.getByRole('dialog')).filter({ hasText: /genehmig/i })
    if (await confirm.isVisible().catch(() => false)) {
      await confirm.getByRole('button', { name: /genehmig/i }).last().click()
    }
    await expect(page.getByText(/Version 1 genehmigt|genehmigt am|Genehmigt/).first()).toBeVisible()
  })

  // Sperre gegen Rückkehr von R1-20-06 / R1-20-07 (GATE-6, gefixt): die SoA-XLSX nennt
  // keine UUID als Verantwortlichen und spricht Deutsch.
  test('KW6 SoA-Export (XLSX): deutsch, keine UUID, Ausschluss und Status wie in der Oberfläche', async ({ browser }) => {
    const page = await openAs(browser, 'admin')
    await page.goto('/vaktcomply/soa')
    await expect(page.getByText(/93\s*Kontrollen gesamt/)).toBeVisible()
    const [dl] = await Promise.all([page.waitForEvent('download'), page.getByRole('button', { name: 'XLSX' }).click()])
    const rows = xlsxRows(fs.readFileSync((await dl.path())!))
    const flat = rows.flat().join(' | ')
    expect(flat).not.toMatch(UUID)
    expect(flat).not.toMatch(/\bimplemented\b|\bnot_started\b|\bApplicable\b/)
    const a51 = rows.find((r) => r.some((c) => c.trim() === 'A.5.1'))
    const a74 = rows.find((r) => r.some((c) => c.trim() === 'A.7.4'))
    // Die Oberfläche sagt „Umgesetzt", der Export „Implementiert" (SoAStatusLabel wie im PDF) —
    // beides deutsch; der Wortunterschied steht als Beobachtung im PR, nicht als Befund.
    expect(a51?.join(' | ')).toMatch(/Umgesetzt|Implementiert/)
    expect(a74?.join(' | ')).toContain('Homeoffice')
    // 93 Datenzeilen + Kopf (ggf. Titelzeilen davor).
    expect(rows.filter((r) => /^A\.\d+\.\d+$/.test(r[0]?.trim() ?? '') || r.some((c) => /^A\.\d+\.\d+$/.test(c.trim()))).length).toBe(93)
  })

  // R1-KW-113: Ein Ausschluss in der SoA („Nein — nicht anwendbar" mit Begründung) landet
  // nur in ck_soa_entries (policy/repository_soa_dedicated.go UpdateSoAEntry). SoA und
  // SoA-Export zählen die Kontrolle als nicht anwendbar; Kontrolle (GET /controls/:id),
  // Framework-Kopf, Dashboard, controls.csv im Audit-Paket und die Compliance-Übersicht
  // (PDF) lesen ck_controls.not_applicable und zählen sie weiter als offene, anwendbare
  // Kontrolle. Umfang laut Entscheid Stefan 2026-12-05: der SoA-ENTWURF und die NEUESTE
  // Version müssen zum Live-Stand passen; ältere genehmigte Versionen bleiben eingefroren.
  //
  // Ablauf: Version 1 ist genehmigt (Test oben, A.7.4 ausgeschlossen). Ein Mensch schließt
  // jetzt A.7.3 aus — das legt den Entwurf Version 2 an, der A.7.4 aus Version 1 mitnimmt.
  // Erwartet: überall genau 2 nicht anwendbare Kontrollen, 91 anwendbare.
  //
  // Alles vor test.fail() ist Vorbedingung und wird hart geprüft: scheitert das Anlegen,
  // ein Download oder das Lesen eines Exports, ist der Test ROT, nicht erwartet-rot.
  // Erst danach stehen die Zählungen, die heute am Befund scheitern.
  test('KW6 R1-KW-113 SoA-Ausschluss im Entwurf zählt überall als nicht anwendbar', async ({ browser }) => {
    // Die Compliance-Übersicht als PDF ist Pro (`audit_pdf`); den Schlüssel aktiviert
    // 30-kauf-lizenz. Ohne Generator (Public Mirror) wie dort übersprungen, nicht still grün.
    test.skip(!fs.existsSync(path.join(KW.dir, 'license-pro.key')),
      'kein Test-Pro-Schlüssel — Compliance-PDF (audit_pdf) nicht abrufbar')
    test.setTimeout(240_000)
    const page = await openAs(browser, 'admin')

    // 1. Wie ein Mensch: A.7.3 in der SoA ausschließen, mit Begründung.
    await page.goto('/vaktcomply/soa')
    await expect(page.getByText(/93\s*Kontrollen gesamt/)).toBeVisible()
    const dlg = await editSoARow(page, 'A.7.3', 'A.7')
    await dlg.getByRole('combobox').first().click()
    await page.getByRole('option', { name: 'Nein — nicht anwendbar' }).click()
    await dlg.getByPlaceholder(/Warum ist diese Maßnahme nicht anwendbar/).fill('Keine eigenen Büroräume — Arbeitsplätze ausschließlich im Homeoffice.')
    await saveDialogUntilClosed(dlg)
    await expect(page.getByText(/Entwurf Version 2/)).toBeVisible()
    await expect(page.getByText(/91\s*Anwendbar/)).toBeVisible()
    await expect(page.getByText(/2\s*Ausgeschlossen/)).toBeVisible()
    await expect(page.getByText(/0\s*Ohne Begründung/)).toBeVisible()
    const soaExcluded = 2

    // Die SoA nennt je Eintrag die verknüpfte Kontrolle (dieselbe Liste, die die Seite lädt).
    const entriesRes = await page.request.get('/api/v1/vaktcomply/soa/entries')
    expect(entriesRes.ok(), `GET /soa/entries → HTTP ${entriesRes.status()}`).toBe(true)
    const entries = (await entriesRes.json()) as { control_ref: string; applicable: boolean; linked_control_id?: string | null }[]
    const excludedRefs = entries.filter((e) => !e.applicable).map((e) => e.control_ref).sort()
    expect(excludedRefs, 'SoA-Entwurf: genau A.7.3 und A.7.4 ausgeschlossen').toEqual(['A.7.3', 'A.7.4'])
    const linked = Object.fromEntries(entries.filter((e) => !e.applicable).map((e) => [e.control_ref, e.linked_control_id]))
    expect(linked['A.7.3'], 'A.7.3 ist mit einer ISO-Kontrolle verknüpft').toMatch(UUID)
    expect(linked['A.7.4'], 'A.7.4 ist mit einer ISO-Kontrolle verknüpft').toMatch(UUID)

    // 2. Alle anderen Stellen einsammeln — noch ohne Urteil über die Zählung.
    const controlNA: Record<string, unknown> = {}
    for (const ref of ['A.7.3', 'A.7.4']) {
      const r = await page.request.get(`/api/v1/vaktcomply/controls/${linked[ref]!}`)
      expect(r.ok(), `GET /controls/:id (${ref}) → HTTP ${r.status()}`).toBe(true)
      const body = (await r.json()) as { control_id?: string; not_applicable?: unknown }
      expect(body.control_id, `GET /controls/:id liefert ${ref}`).toBe(ref)
      controlNA[ref] = body.not_applicable
    }

    // Framework-Kopf („Umsetzungsgrad"-Kasten) und die Zeile „X / Y umgesetzt".
    await openIsoDetail(page)
    const head = page.getByTestId('readiness-head')
    await expect(head).toContainText('Nicht anwendbar')
    const headText = await head.innerText()
    const headNA = Number(/(\d+)\s*Nicht anwendbar/.exec(headText)?.[1])
    const headTotal = Number(/(\d+)\s*Gesamt/.exec(headText)?.[1])
    const headApplicable = Number(/\d+\s*\/\s*(\d+)\s*umgesetzt/.exec(headText)?.[1])
    expect(headTotal, `Framework-Kopf nennt 93 Gesamt (gelesen: ${JSON.stringify(headText)})`).toBe(93)
    expect(Number.isFinite(headNA) && Number.isFinite(headApplicable), `Kopf lesbar: ${JSON.stringify(headText)}`).toBe(true)
    const frameworkId = /\/vaktcomply\/frameworks\/([0-9a-f-]{36})$/.exec(page.url())![1]

    // Compliance-Übersicht als PDF („PDF Export" auf der Detailseite, Pro `audit_pdf`).
    const [pdfDl] = await Promise.all([
      page.waitForEvent('download'),
      page.getByRole('button', { name: 'PDF Export' }).click(),
    ])
    const pdfLines = pdfTexts(fs.readFileSync((await pdfDl.path())!))
    const pdfNum = (label: string): number => {
      const l = pdfLines.find((x) => x.startsWith(`${label}: `))
      expect(l, `Compliance-PDF nennt „${label}: …" (gelesen: ${JSON.stringify(pdfLines.slice(0, 20))})`).toBeTruthy()
      return Number(/(\d+)/.exec(l!)![1])
    }
    expect(pdfNum('Gesamt'), 'Compliance-PDF: 93 Controls gesamt').toBe(93)
    const pdfCounted = pdfNum('Abgedeckt') + pdfNum('Teilweise') + pdfNum('Fehlend')

    // Dashboard „Framework-Fortschritt": „1 / Y umgesetzt", Y = anwendbare Kontrollen.
    await page.goto('/')
    // Selektor wie im Test R1-KW-6 oben: die Zeile des ISO-Frameworks (NIS2 steht daneben).
    const dash = page.getByText(/ISO 27001\s*\d+ \/ \d+/).first()
    await expect(dash).toBeVisible()
    const dashText = await dash.innerText()
    const dashApplicable = Number(/ISO 27001\s*\d+\s*\/\s*(\d+)/.exec(dashText)?.[1])
    expect(Number.isFinite(dashApplicable), `Dashboard-Zeile lesbar: ${JSON.stringify(dashText)}`).toBe(true)

    // Audit-Paket → controls.csv (ISO-Zeilen, Spalte Status).
    await page.goto('/vaktcomply/frameworks')
    const [zipDl] = await Promise.all([
      page.waitForEvent('download'),
      page.getByRole('button', { name: 'Audit-Paket exportieren' }).click(),
    ])
    const zip = unzip(fs.readFileSync((await zipDl.path())!))
    const iso = csvRows(zip.get('controls.csv')).filter((r) => r[1] === 'ISO27001')
    expect(iso.length, 'controls.csv: alle 93 ISO-Kontrollen').toBe(93)
    const csvStatus = (ref: string) => iso.find((r) => r[3] === ref)?.[5]
    const csvNA = iso.filter((r) => r[5] === 'not_applicable').length

    // 3. Befund: überall dieselbe Zählung wie in der SoA. Heute rot (R1-KW-113).
    expect(frameworkId).toMatch(UUID)
    test.fail(true, 'R1-KW-113: SoA-Ausschluss schreibt nur ck_soa_entries — Kontrolle, Framework-Kopf, Dashboard, controls.csv und Compliance-PDF zählen die Kontrolle weiter als anwendbar')
    expect.soft(controlNA, 'GET /controls/:id: not_applicable wie in der SoA').toEqual({ 'A.7.3': true, 'A.7.4': true })
    expect.soft(headNA, 'Framework-Kopf „Nicht anwendbar" = SoA „Ausgeschlossen"').toBe(soaExcluded)
    expect.soft(headApplicable, 'Framework-Kopf „X / Y umgesetzt": Y = 93 − ausgeschlossen').toBe(93 - soaExcluded)
    expect.soft(pdfCounted, 'Compliance-PDF: Abgedeckt + Teilweise + Fehlend = 93 − ausgeschlossen').toBe(93 - soaExcluded)
    expect.soft(dashApplicable, 'Dashboard „X / Y umgesetzt": Y = 93 − ausgeschlossen').toBe(93 - soaExcluded)
    expect.soft({ 'A.7.3': csvStatus('A.7.3'), 'A.7.4': csvStatus('A.7.4') }, 'controls.csv: Status nicht anwendbar').toEqual({ 'A.7.3': 'not_applicable', 'A.7.4': 'not_applicable' })
    expect(csvNA, 'controls.csv: Anzahl nicht anwendbar = SoA „Ausgeschlossen"').toBe(soaExcluded)
  })
})
