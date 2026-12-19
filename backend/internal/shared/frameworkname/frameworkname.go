// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

// Package frameworkname übersetzt den internen Framework-Schlüssel
// (ck_frameworks.name, z. B. „ISO27001“, „EUAIACT“) in den Namen, den ein
// Prüfer im Dokument erwartet („ISO/IEC 27001:2022“, „EU AI Act“).
//
// Der Audit-Bericht liegt in shared und darf das Compliance-Modul nicht
// importieren; die Tabelle liegt deshalb hier. Das Modul prüft per Test, dass
// jedes eingebaute Framework (builtinAvailable) einen Eintrag hat.
//
// Was Display NICHT tut: unbekannte Namen umformulieren. Ein Framework aus
// einem Plugin oder ein bereits ausgeschriebener Name bleibt, wie er ist.
package frameworkname

// displayNames: Schlüssel → Anzeigename in Dokumenten.
var displayNames = map[string]string{
	"NIS2":      "NIS2",
	"ISO27001":  "ISO/IEC 27001:2022",
	"BSI":       "BSI IT-Grundschutz",
	"GSPP":      "BSI Grundschutz++",
	"CRA":       "EU Cyber Resilience Act",
	"DORA":      "DORA",
	"EUAIACT":   "EU AI Act",
	"ISO42001":  "ISO/IEC 42001:2023",
	"TISAX":     "TISAX® / VDA ISA",
	"DSGVO-TOM": "DSGVO Art. 32 TOM",
	"CIS":       "CIS Controls v8.1",
	"KRITIS":    "KRITIS-DachG",
	"C5":        "BSI C5:2026",
	"ISO27017":  "ISO/IEC 27017:2015",
	"ISO27018":  "ISO/IEC 27018:2019",
	"prEN18286": "EN 18286:2026",
}

// Display gibt den Anzeigenamen zu einem Framework-Schlüssel zurück; ohne
// Eintrag den Schlüssel selbst.
func Display(key string) string {
	if name, ok := displayNames[key]; ok {
		return name
	}
	return key
}

// Known meldet, ob für den Schlüssel ein Anzeigename hinterlegt ist.
func Known(key string) bool {
	_, ok := displayNames[key]
	return ok
}
