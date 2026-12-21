// Same rules as backend/internal/shared/csvsafe (Cell + Writer).
//
// DANGEROUS: characters that make Excel, LibreOffice Calc and Google Sheets read
// a cell as a formula or command (tab and CR also act as cell separators).
const DANGEROUS = '=+-@\t\r'
// SEPARATORS: where some spreadsheet locale starts a new cell or row — comma,
// semicolon (German Excel), tab, CR, LF.
const SEPARATORS = ',;\t\r\n'
// A plain signed number ("-5", "+3.5") is a value, not a formula — prefixing it
// would turn it into text and break sums. Checked on the raw string, so a
// leading tab, CR or space is never exempt.
const SIGNED_NUMBER = /^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$/

/**
 * Neutralises formula characters with an apostrophe at the start of every
 * segment: at the start of the value AND after each embedded separator, each
 * time after leading spaces and quotes.
 *
 * Why not only at the start: German Excel opens a comma-separated file, splits
 * at ';' and honours quotes only at the very start of a field. The line
 * abc,"x;=cmd" gives it the cell =cmd" — a formula, although the field is
 * quoted. Quoting alone is therefore not enough.
 */
function neutralise(value: string): string {
  if (value === '' || SIGNED_NUMBER.test(value)) return value
  let out = ''
  let atStart = true
  for (const c of value) {
    if (atStart && (c === ' ' || c === '"')) {
      // still at the start of the cell: " =1" is as dangerous as "=1"
    } else if (atStart && DANGEROUS.includes(c)) {
      out += "'"
      // tab and CR are separators themselves, so a new segment starts after them
      atStart = c === '\t' || c === '\r'
    } else {
      atStart = SEPARATORS.includes(c)
    }
    out += c
  }
  return out
}

/**
 * One CSV cell, safe to open in a spreadsheet: formula characters neutralised
 * (see neutralise), then quoted if the value contains a comma, semicolon,
 * quote, CR, LF or starts with a space.
 */
export function csvCell(value: string): string {
  const safe = neutralise(value)
  if (/[",;\r\n]/.test(safe) || safe.startsWith(' ') || safe.startsWith('\t')) {
    return `"${safe.replace(/"/g, '""')}"`
  }
  return safe
}

/**
 * One CSV line. Every client-side export builds its lines here, so none of
 * them can pick another separator or skip the cell rules.
 */
export function csvRow(values: readonly string[]): string {
  return values.map(csvCell).join(',')
}

/**
 * Client-side CSV export utility.
 * Converts an array of plain objects to a CSV file and triggers a browser download.
 */
export function exportToCSV(filename: string, rows: Record<string, unknown>[]): void {
  if (rows.length === 0) return

  const headers = Object.keys(rows[0])

  function cellText(value: unknown): string {
    if (value === null || value === undefined) return ''
    if (typeof value === 'object' || typeof value === 'function') {
      return JSON.stringify(value)
    }
    // value is string | number | boolean | symbol | bigint here
    return (value as { toString(): string }).toString()
  }

  const csvLines: string[] = [
    csvRow(headers),
    ...rows.map((row) => csvRow(headers.map((h) => cellText(row[h])))),
  ]

  const blob = new Blob([csvLines.join('\n')], { type: 'text/csv;charset=utf-8;' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = filename.endsWith('.csv') ? filename : `${filename}.csv`
  document.body.appendChild(a)
  a.click()
  document.body.removeChild(a)
  URL.revokeObjectURL(url)
}
