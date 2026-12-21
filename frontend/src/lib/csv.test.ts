/**
 * CSV-Formel-Injection: Excel, LibreOffice und Google Sheets werten eine Zelle,
 * die mit = + - @ (oder Tab/CR) beginnt, als Formel aus. Ein Wert wie
 * resource_name „=HYPERLINK(…)“ aus dem Audit-Log liefe sonst beim Öffnen der
 * Datei. Gleiche Regel wie backend/internal/shared/csvsafe.
 */
import { describe, it, expect } from 'vitest'
import { csvCell, csvRow } from './csv'

/**
 * Schneidet eine CSV-Zeile an jedem Zeichen, an dem irgendeine Tabellenkalkulation
 * eine neue Zelle oder Zeile beginnt (Komma, Semikolon, Tab, CR, LF), und entfernt,
 * was ein naiver Parser am Zellanfang überspringt: Leerzeichen und
 * Anführungszeichen. Deutsches Excel beachtet Anführungszeichen nur am Feldanfang.
 */
function splitLikeAnySpreadsheet(line: string): string[] {
  return line
    .split(/[,;\t\r\n]/)
    .map((f) => f.replace(/^[ "]+/, ''))
    .filter((f) => f !== '')
}

describe('csvCell', () => {
  it.each([
    ['=HYPERLINK("http://x","klick")', `"'=HYPERLINK(""http://x"",""klick"")"`],
    ['=1+1', "'=1+1"],
    ['+cmd', "'+cmd"],
    ['-2+3', "'-2+3"],
    ['@SUM(A1)', "'@SUM(A1)"],
    ['\tTAB', "'\tTAB"],
    ['\r=1', `"'\r'=1"`],
  ])('entschärft %j', (input, expected) => {
    expect(csvCell(input)).toBe(expected)
  })

  it('lässt Zahlen mit Vorzeichen stehen', () => {
    expect(csvCell('-5')).toBe('-5')
    expect(csvCell('+3.5')).toBe('+3.5')
  })

  it('prüft die Zahl am Rohwert: Tab oder CR davor ist keine Zahl', () => {
    expect(csvCell('\t5')).toBe("'\t5")
    expect(csvCell('\r5')).toBe(`"'\r5"`)
  })

  it('entschärft Formelzeichen nach führenden Leerzeichen', () => {
    expect(csvCell(' =1')).toBe(`" '=1"`)
    expect(csvCell('  @SUM(A1)')).toBe(`"  '@SUM(A1)"`)
  })

  it('quotet Komma, Anführungszeichen, Zeilenumbruch und Wagenrücklauf', () => {
    expect(csvCell('a,b')).toBe('"a,b"')
    expect(csvCell('sagt "ja"')).toBe('"sagt ""ja"""')
    expect(csvCell('a\nb')).toBe('"a\nb"')
    expect(csvCell('a\rb')).toBe('"a\rb"')
  })

  it('quotet Semikolon und entschärft danach: „x;=1+1;“', () => {
    expect(csvCell('x;=1+1;')).toBe(`"x;'=1+1;"`)
  })

  it('entschärft Formelzeichen nach jedem eingebetteten Trenner', () => {
    expect(csvCell('x;=cmd')).toBe(`"x;'=cmd"`)
    expect(csvCell('a,"b;=1"')).toBe(`"a,""b;'=1"""`)
    expect(csvCell('foo\n=1')).toBe(`"foo\n'=1"`)
    expect(csvCell('a=b;c')).toBe('"a=b;c"')
  })

  it('lässt harmlose Werte unverändert', () => {
    expect(csvCell('Kontrolle A.5.1')).toBe('Kontrolle A.5.1')
    expect(csvCell('')).toBe('')
  })
})

describe('csvRow — Parser-Unterschied deutsches Excel', () => {
  // Deutsches Excel öffnet eine komma-getrennte Datei, trennt am Semikolon und
  // beachtet Anführungszeichen nur am Feldanfang: Aus abc,"x;=cmd" wird dort die
  // Zelle =cmd" — eine Formel. Kein Teilstück darf mit einem Formelzeichen beginnen.
  it('kein Teilstück beginnt mit einem Formelzeichen, egal ob an ; oder , getrennt', () => {
    const line = csvRow(['abc', 'x;=cmd', 'a,"b;=1"', 'foo\n=1', 't\t+2', 's; -4', 'q;"=5', ' =6', '-5', '+3.5'])
    for (const frag of splitLikeAnySpreadsheet(line)) {
      if (frag === '-5' || frag === '+3.5') continue // ganze Zahl im Feld bleibt Zahl
      expect(frag[0], `Teilstück ${JSON.stringify(frag)} in ${JSON.stringify(line)}`).not.toMatch(/[=+\-@]/)
    }
  })

  it('trennt mit Komma', () => {
    expect(csvRow(['a', 'b', 'c'])).toBe('a,b,c')
  })
})
