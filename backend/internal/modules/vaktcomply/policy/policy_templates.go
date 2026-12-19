// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package policy

// PolicyTemplate is a pre-built policy template with German content.
type PolicyTemplate struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Category    string `json:"category"`
	Description string `json:"description"`
	Content     string `json:"content"` // the policy body text
}

// BuiltinPolicyTemplates returns the built-in German policy templates.
func BuiltinPolicyTemplates() []PolicyTemplate {
	return []PolicyTemplate{
		{
			ID:          "isms-policy",
			Title:       "Informationssicherheitsrichtlinie",
			Category:    "ISMS",
			Description: "Grundlegende Richtlinie für das Informationssicherheitsmanagementsystem der Organisation.",
			Content: `# Informationssicherheitsrichtlinie

## 1. Zweck und Geltungsbereich
Diese Richtlinie legt die grundlegenden Anforderungen an die Informationssicherheit innerhalb der Organisation fest. Sie gilt für alle Mitarbeiter, externen Dienstleister und Systeme, die auf Informationen der Organisation zugreifen.

## 2. Grundsätze
Die Organisation verpflichtet sich zur Wahrung der Vertraulichkeit, Integrität und Verfügbarkeit aller Informationswerte. Informationssicherheit ist eine gemeinsame Verantwortung aller Mitarbeiter.

## 3. Verantwortlichkeiten
- Geschäftsführung: Bereitstellung von Ressourcen und Unterstützung des ISMS
- IT-Sicherheitsbeauftragter (ISB): Koordination und Überwachung der Umsetzung
- Mitarbeiter: Einhaltung aller Sicherheitsrichtlinien und Meldung von Vorfällen

## 4. Risikomanagement
Die Organisation identifiziert, bewertet und behandelt Informationssicherheitsrisiken systematisch nach einem dokumentierten Verfahren zur Risikobeurteilung und Risikobehandlung (ISO/IEC 27001:2022, Abschnitte 6.1.2 und 6.1.3). Die Risiken werden im Risikoregister geführt.

## 5. Überprüfung
Diese Richtlinie wird jährlich oder bei wesentlichen Änderungen überprüft und bei Bedarf aktualisiert.`,
		},
		{
			ID:          "password-policy",
			Title:       "Passwort-Richtlinie",
			Category:    "Zugangskontrolle",
			Description: "Anforderungen an sichere Passwörter und Authentifizierung.",
			Content: `# Passwort-Richtlinie

## 1. Mindestanforderungen an Passwörter
- Mindestlänge: 15 Zeichen, wenn das Passwort der einzige Faktor ist; 8 Zeichen, wenn zusätzlich MFA genutzt wird
- Privilegierte und administrative Konten: immer mit MFA, Passwort mindestens 16 Zeichen; Passkey oder Hardware-Token (FIDO2) werden bevorzugt
- Lange Passphrasen sind erwünscht; Systeme unterstützen mindestens 64 Zeichen
- Keine erzwungenen Zeichenklassen (Groß-/Kleinbuchstaben, Ziffern, Sonderzeichen): Länge schützt besser als Komplexität
- Neue Passwörter werden gegen eine Liste bekannter, häufiger oder kompromittierter Passwörter geprüft
- Kein Bezug zu persönlichen Daten (Name, Geburtsdatum)

## 2. Passwort-Verwaltung
- Passwörter dürfen nicht schriftlich notiert oder unverschlüsselt gespeichert werden
- Nutzung eines genehmigten Passwort-Managers ist empfohlen
- Passwörter dürfen nicht mit anderen Personen geteilt werden

## 3. Passwortwechsel
- Kein anlassloser, zeitgesteuerter Passwortwechsel (BSI IT-Grundschutz ORP.4.A23; NIST SP 800-63B-4).
- Sofortige Änderung bei Verdacht oder Nachweis einer Kompromittierung, wenn das Passwort in einem bekannten Datenleck auftaucht, und beim Wechsel von Initial- oder Standardpasswörtern. Der Verdacht wird dem ISB gemeldet.
- Gemeinsam genutzte, privilegierte und Dienstkonto-Passwörter werden geändert, sobald eine Person mit Kenntnis des Passworts ausscheidet oder die Aufgabe wechselt.

## 4. Multi-Faktor-Authentifizierung
Für alle administrativen Zugänge und Remote-Zugriffe ist eine Multi-Faktor-Authentifizierung (MFA) verpflichtend.`,
		},
		{
			ID:          "acceptable-use-policy",
			Title:       "Richtlinie zur akzeptablen Nutzung",
			Category:    "Nutzung",
			Description: "Regelungen zur erlaubten Nutzung von IT-Systemen und Ressourcen.",
			Content: `# Richtlinie zur akzeptablen Nutzung von IT-Ressourcen

## 1. Erlaubte Nutzung
IT-Ressourcen der Organisation dürfen ausschließlich für dienstliche Zwecke genutzt werden. Eine eingeschränkte private Nutzung ist toleriert, sofern sie die dienstliche Arbeit nicht beeinträchtigt.

## 2. Verbotene Aktivitäten
- Download oder Verbreitung von urheberrechtlich geschütztem Material ohne Genehmigung
- Zugriff auf pornografische, extremistische oder anderweitig illegale Inhalte
- Installation nicht genehmigter Software
- Überbrückung von Sicherheitsmaßnahmen
- Nutzung für kommerzielle Eigeninteressen

## 3. Internet und E-Mail
- E-Mail-Kommunikation repräsentiert die Organisation
- Phishing-E-Mails und verdächtige Anhänge sind dem IT-Support zu melden
- Vertrauliche Daten dürfen nicht unverschlüsselt per E-Mail übertragen werden

## 4. Monitoring
Die Organisation behält sich vor, die Nutzung von IT-Ressourcen im gesetzlich zulässigen Rahmen zu überwachen.`,
		},
		{
			ID:          "home-office-policy",
			Title:       "Homeoffice- und Fernarbeitsrichtlinie",
			Category:    "Fernarbeit",
			Description: "Sicherheitsanforderungen für das Arbeiten außerhalb der Unternehmensräume.",
			Content: `# Homeoffice- und Fernarbeitsrichtlinie

## 1. Voraussetzungen
Fernarbeit ist nur mit ausdrücklicher Genehmigung und über gesicherte Verbindungen (VPN) zulässig.

## 2. Technische Anforderungen
- Aktuelles Betriebssystem mit automatischen Sicherheitsupdates
- Aktive Firewall und Antivirensoftware
- Verschlüsselte Festplatte (BitLocker / FileVault)
- VPN-Verbindung für den Zugriff auf interne Ressourcen

## 3. Physische Sicherheit
- Bildschirm vor unbefugten Blicken schützen (Clean Screen)
- Dokumente mit vertraulichen Informationen sicher aufbewahren
- Bei Verlassen des Arbeitsplatzes: Bildschirm sperren

## 4. Nutzung privater Geräte
Die Nutzung privater Endgeräte (BYOD) für dienstliche Zwecke ist nur nach Genehmigung und Einhaltung der MDM-Anforderungen zulässig.`,
		},
		{
			ID:          "data-classification-policy",
			Title:       "Datenklassifizierungsrichtlinie",
			Category:    "Datenschutz",
			Description: "Klassifizierung und Handhabung von Informationen nach Schutzbedarf.",
			Content: `# Datenklassifizierungsrichtlinie

## 1. Klassifizierungsstufen
| Klasse | Beschreibung | Beispiele |
|--------|-------------|-----------|
| Öffentlich | Frei zugänglich | Pressemitteilungen, Produktbroschüren |
| Intern | Nur für Mitarbeiter | Interne Rundschreiben, Prozessdokumente |
| Vertraulich | Eingeschränkter Zugang | Kundendaten, Verträge, Finanzdaten |
| Streng vertraulich | Sehr eingeschränkt | Geschäftsgeheimnisse, M&A-Informationen |

## 2. Handhabungsanforderungen
- Vertrauliche Daten: nur über verschlüsselte Kanäle übertragen
- Streng vertrauliche Daten: Zwei-Augen-Prinzip bei Zugriff
- Alle Klassen: Daten nur für den dienstlichen Zweck verwenden

## 3. Kennzeichnung
Dokumente müssen ihrer Klassifizierungsstufe entsprechend gekennzeichnet werden (Kopf-/Fußzeile).`,
		},
		{
			ID:          "incident-response-policy",
			Title:       "Incident-Response-Richtlinie",
			Category:    "Vorfallsmanagement",
			Description: "Verfahren zur Erkennung, Meldung und Behandlung von Sicherheitsvorfällen.",
			Content: `# Incident-Response-Richtlinie

## 1. Definition eines Sicherheitsvorfalls
Ein Sicherheitsvorfall ist jedes Ereignis, das die Vertraulichkeit, Integrität oder Verfügbarkeit von Informationen gefährdet oder gefährden könnte.

## 2. Meldepflicht
Alle Mitarbeiter sind verpflichtet, erkannte oder vermutete Sicherheitsvorfälle unverzüglich zu melden:
- Intern: security@[organisation].de oder Ticket im IT-Helpdesk
- Hotline: [Telefonnummer eintragen]

## 3. Reaktionsphasen
1. **Erkennung**: Identifikation und erste Bewertung
2. **Eindämmung**: Begrenzung des Schadens
3. **Beseitigung**: Entfernung der Ursache
4. **Wiederherstellung**: Rückkehr zum Normalbetrieb
5. **Nachbereitung**: Lessons-learned und Dokumentation

## 4. DSGVO-Meldepflicht
Bei Datenpannen: Meldung an die Aufsichtsbehörde innerhalb von 72 Stunden (Art. 33 DSGVO).`,
		},
		{
			ID:          "change-management-policy",
			Title:       "Änderungsmanagement-Richtlinie",
			Category:    "Betrieb",
			Description: "Kontrolle und Steuerung von Änderungen an IT-Systemen und Prozessen.",
			Content: `# Änderungsmanagement-Richtlinie

## 1. Geltungsbereich
Diese Richtlinie gilt für alle geplanten Änderungen an Produktivsystemen, Anwendungen, Netzwerken und kritischen Prozessen.

## 2. Änderungskategorien
- **Standard**: Vorab definierte, risikoarme Änderungen (keine Freigabe erforderlich)
- **Normal**: Geplante Änderungen mit mittlerem Risiko (Freigabe durch IT-Leiter)
- **Notfall**: Ungeplante Änderungen bei kritischen Vorfällen (nachträgliche Dokumentation)

## 3. Prozess
1. Änderungsantrag mit Beschreibung, Risikobewertung und Rollback-Plan
2. Review und Genehmigung
3. Test in Nicht-Produktivumgebung
4. Implementierung mit Dokumentation
5. Post-Implementation Review

## 4. Dokumentation
Alle Änderungen werden im Change-Log dokumentiert und für mindestens 3 Jahre aufbewahrt.`,
		},
		{
			ID:          "access-control-policy",
			Title:       "Zugangs- und Zugriffskontrollrichtlinie",
			Category:    "Zugangskontrolle",
			Description: "Regelungen für die Vergabe und Verwaltung von Zugriffsrechten.",
			Content: `# Zugangs- und Zugriffskontrollrichtlinie

## 1. Grundsatz
Jeder Mitarbeiter erhält nur die Zugriffsrechte, die für seine Aufgaben zwingend erforderlich sind (Minimalprinzip / Need-to-know).

## 2. Benutzerkonten
- Persönliche Benutzerkonten sind nicht übertragbar
- Administrationskonten werden nur für administrative Tätigkeiten genutzt
- Gemeinsam genutzte Konten sind grundsätzlich verboten

## 3. Berechtigungsverwaltung
- Zugriffsrechte werden bei Rollenwechsel oder Ausscheiden sofort angepasst
- Quartalsweise Überprüfung aller Berechtigungen
- Privilegierte Zugriffsrechte werden halbjährlich rezertifiziert

## 4. Fernzugriff
Fernzugriff auf interne Systeme ist nur über VPN mit MFA zulässig. Alle Fernzugriffe werden protokolliert.`,
		},
		{
			ID:          "backup-policy",
			Title:       "Datensicherungsrichtlinie",
			Category:    "Verfügbarkeit",
			Description: "Anforderungen an Datensicherung und Wiederherstellung.",
			Content: `# Datensicherungsrichtlinie

## 1. Backup-Strategie
Die Organisation folgt der 3-2-1-Regel:
- **3** Kopien der Daten
- **2** verschiedene Speichermedien
- **1** Kopie an einem externen Standort

## 2. Backup-Intervalle
| Datenklasse | Frequenz | Aufbewahrung |
|-------------|----------|--------------|
| Kritische Produktivdaten | Täglich | 90 Tage |
| Datenbanken | Stündlich (inkrementell) | 30 Tage |
| Konfigurationen | Wöchentlich | 1 Jahr |
| Archivdaten | Monatlich | 7 Jahre |

## 3. Wiederherstellungstests
Backups werden mindestens quartalsweise auf Wiederherstellbarkeit getestet. Ergebnisse werden dokumentiert.

## 4. RTO und RPO
- Recovery Time Objective (RTO): max. 4 Stunden für kritische Systeme
- Recovery Point Objective (RPO): max. 1 Stunde Datenverlust`,
		},
		{
			ID:          "supplier-security-policy",
			Title:       "Lieferanten- und Dienstleistersicherheit",
			Category:    "Lieferantenmanagement",
			Description: "Sicherheitsanforderungen an externe Dienstleister und Lieferanten.",
			Content: `# Richtlinie zur Lieferanten- und Dienstleistersicherheit

## 1. Geltungsbereich
Diese Richtlinie gilt für alle externen Dienstleister, die Zugang zu Systemen, Netzwerken oder Daten der Organisation haben.

## 2. Sicherheitsanforderungen
Dienstleister müssen:
- Nachweisbare Informationssicherheitsmaßnahmen implementiert haben (z. B. ISO 27001)
- Die Datenschutz-Grundverordnung (DSGVO) einhalten
- Sicherheitsvorfälle innerhalb von 24 Stunden melden

## 3. Vertragsliche Anforderungen
- Auftragsverarbeitungsvertrag (AVV) gemäß Art. 28 DSGVO
- Vertraulichkeitsvereinbarung (NDA)
- Recht auf Auditierung oder Zertifikatsnachweise

## 4. Laufende Überwachung
- Jährliche Überprüfung aller aktiven Dienstleister
- Einholen aktueller Sicherheitsnachweise (Zertifikate, Auditberichte)
- Sofortige Kündigung bei schwerwiegenden Sicherheitsverstößen`,
		},
		{
			ID:          "cryptography-policy",
			Title:       "Kryptographierichtlinie",
			Category:    "Technische Sicherheit",
			Description: "Richtlinie für den Einsatz kryptographischer Verfahren und Schlüsselverwaltung (ISO 27001 A.8.24, BSI CON.1).",
			Content: `# Kryptographierichtlinie

## 1. Zweck und Geltungsbereich
Diese Richtlinie regelt den Einsatz kryptographischer Verfahren zum Schutz der Vertraulichkeit, Integrität und Authentizität von Informationen. Sie gilt für alle IT-Systeme, Anwendungen und Übertragungswege der Organisation.

## 2. Zugelassene Algorithmen
Folgende Algorithmen sind für den Einsatz zugelassen:
- **Symmetrische Verschlüsselung:** AES-256-GCM, AES-128-GCM (bevorzugt), ChaCha20-Poly1305
- **Asymmetrische Verfahren:** RSA-4096 (Minimum RSA-2048), ECDSA P-256/P-384, Ed25519
- **Hashing:** SHA-256, SHA-384, SHA-512, BLAKE2b
- **TLS:** TLS 1.2 (Minimum), TLS 1.3 (bevorzugt)

## 3. Verbotene / Veraltete Algorithmen
Folgende Algorithmen dürfen nicht mehr eingesetzt werden:
- MD5, SHA-1 (für kryptographische Zwecke)
- DES, 3DES, RC4, RC2, Blowfish
- RSA < 2048 bit, DSA < 2048 bit
- SSL 2.0/3.0, TLS 1.0/1.1

## 4. Schlüsselverwaltung
- Alle kryptographischen Schlüssel werden im Krypto-Schlüssel-Register (Vakt Comply) dokumentiert
- Rotationsintervalle: Signing-Keys 1 Jahr, TLS-Zertifikate max. 1 Jahr, Symmetric Keys 2 Jahre
- Schlüssel werden sicher erzeugt (CSPRNG), nie im Klartext gespeichert
- Kompromittierte Schlüssel werden sofort rotiert und der Vorfall gemeldet

## 5. Verantwortlichkeiten
- IT-Sicherheitsbeauftragter: Pflege des Schlüssel-Registers, Überwachung der Rotationsfristen
- Systemverantwortliche: Implementierung zugelassener Algorithmen in ihren Systemen

## 6. Überprüfung
Diese Richtlinie wird jährlich überprüft und bei neuen kryptographischen Erkenntnissen aktualisiert.`,
		},
		{
			ID:          "information-classification-policy",
			Title:       "Informationsklassifizierungsrichtlinie",
			Category:    "Informationsschutz",
			Description: "4-stufiges Klassifizierungsschema für Informationswerte (ISO 27001 A.5.12, A.5.13).",
			Content: `# Informationsklassifizierungsrichtlinie

## 1. Zweck
Diese Richtlinie definiert, wie Informationswerte der Organisation klassifiziert, gekennzeichnet und geschützt werden. Ziel ist die angemessene Handhabung von Informationen je nach ihrem Schutzbedarf (ISO 27001 A.5.12, A.5.13).

## 2. Klassifizierungsstufen

### Öffentlich (Public)
- Für die Öffentlichkeit bestimmt oder freigegeben
- Keine besonderen Schutzmaßnahmen erforderlich
- Beispiele: Marketingmaterial, öffentliche Dokumentation, Pressemitteilungen

### Intern (Internal)
- Nur für Mitarbeiter der Organisation bestimmt
- Keine Weitergabe an Externe ohne Genehmigung
- Beispiele: interne Prozessdokumentationen, allgemeine Mitarbeiterinformationen

### Vertraulich (Confidential)
- Zugang nur für autorisierte Personen mit definiertem Bedarf
- Verschlüsselte Übertragung und Speicherung erforderlich
- Beispiele: Kundendaten, Finanzdaten, Verträge, Personalakten, technische Spezifikationen

### Streng Vertraulich (Restricted)
- Höchster Schutzbedarf, streng limitierter Personenkreis
- Starke Verschlüsselung, Multi-Faktor-Authentifizierung, Audit-Logging erforderlich
- Beispiele: Encryption-Keys, Zugangsdaten, M&A-Informationen, sicherheitskritischer Quellcode

## 3. Klassifizierungspflichten
- Alle neu erstellten digitalen Assets werden klassifiziert (Default: Intern)
- Klassifizierung wird regelmäßig überprüft, besonders bei Änderungen des Informationszwecks
- Klassifizierung ist sichtbar (Beschriftung, Metadaten), in Vakt Comply am Asset und an der Richtlinie

## 4. Handhabung nach Klassifizierung
| Stufe | Übertragung | Speicherung | Löschung |
|-------|-------------|-------------|---------|
| Öffentlich | Unverschlüsselt OK | Standard | Normal |
| Intern | TLS erforderlich | Zugriffskontrolle | Normal |
| Vertraulich | TLS + End-to-End | Verschlüsselt | Sicheres Löschen |
| Streng Vertraulich | TLS + E2E + MFA | Verschlüsselt + Audit | Zertifiziertes Löschen |

## 5. Überprüfung
Jährliche Überprüfung aller als "Vertraulich" oder "Streng Vertraulich" klassifizierten Assets.`,
		},
	}
}
