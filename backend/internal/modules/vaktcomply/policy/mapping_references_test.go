// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package policy

// Existenz-Gate für Framework-Querverweise.
//
// Was es prüft:
//   - Jeder Verweis (Framework + Kontroll-ID) in jeder Mapping-Quelle des Pakets zeigt auf eine
//     Kontroll-ID, die BuiltinControls(<Framework>) wirklich erzeugt. Der Lookup zur Laufzeit
//     (repository_controls.go GetMappingsForControl) joint exakt auf ck_controls.control_id —
//     ein Verweis auf Baustein-Ebene ("BSI-ORP.1") oder eine erfundene ID löst dort nie auf.
//   - Der Framework-Name jedes Verweises ist ein BuiltinControls-Schlüssel (fängt "AIACT" statt
//     "EUAIACT", das nur zufällig über LIKE '%aiact%' auflöst).
//   - Vollständigkeit der Quellenliste: Jede paketweite Variable vom Typ []frameworkPair muss in
//     mappingSources() stehen, und kein []frameworkPair-Literal darf funktionslokal stehen. So
//     wird eine neue Quelle nicht still übersehen.
//
// Was es NICHT prüft:
//   - ob ein Paar fachlich stimmt (equivalent/partial ist eine Fachaussage, kein Existenzfakt);
//   - ob eine Quelle zur Laufzeit überhaupt geseedet wird (das prüft
//     TestMappingCatalogue_CoversAllSources);
//   - den Inhalt bestehender Datenbanken (alte Zeilen räumt Migration 278 ab);
//   - die org-spezifische UUID-Tabelle ck_framework_mappings (Fremdschlüssel, kann nicht verwaisen);
//   - Frameworks ohne eingebaute Kontrollen — sie werden benannt übersprungen und gezählt.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// mappingRef is one side of one mapping entry.
type mappingRef struct {
	source string // Quelle, z. B. "c5BSIMappings"
	fw     string
	code   string
}

// frameworksWithoutControls lists frameworks that legitimately have no built-in controls.
// Verweise darauf werden übersprungen und mit Grund gezählt — nie still.
var frameworksWithoutControls = map[string]string{
	"PREN18286": "prEN 18286 hat keine eingebauten Kontrollen und ist nicht aktivierbar",
}

// frameworkPairSources lists every package-level []frameworkPair variable. The AST check in
// TestMappingSources_ListIsComplete fails if a new one is added without appearing here.
func frameworkPairSources() map[string][]frameworkPair {
	return map[string][]frameworkPair{
		"craMappings":                 craMappings,
		"craNIS2Mappings":             craNIS2Mappings,
		"nis2DORAMappings":            nis2DORAMappings,
		"nis2DORASimplifiedMappings":  nis2DORASimplifiedMappings,
		"nis2BSIMappings":             nis2BSIMappings,
		"nis2CISMappings":             nis2CISMappings,
		"euAIActISO42001Mappings":     euAIActISO42001Mappings,
		"euAIActISO27001Mappings":     euAIActISO27001Mappings,
		"iso42001ISO27001Mappings":    iso42001ISO27001Mappings,
		"prEN18286ISO42001Mappings":   prEN18286ISO42001Mappings,
		"c5ISO27001Mappings":          c5ISO27001Mappings,
		"c5NIS2Mappings":              c5NIS2Mappings,
		"kritisISO27001Mappings":      kritisISO27001Mappings,
		"kritisNIS2Mappings":          kritisNIS2Mappings,
		"prEN18286EUAIActMappings":    prEN18286EUAIActMappings,
		"kritisDORAMappings":          kritisDORAMappings,
		"bsiKRITISMappings":           bsiKRITISMappings,
		"c5BSIMappings":               c5BSIMappings,
		"tisaxNIS2Mappings":           tisaxNIS2Mappings,
		"iso27017ISO27001Mappings":    iso27017ISO27001Mappings,
		"iso27018ISO27001Mappings":    iso27018ISO27001Mappings,
		"iso27017NIS2Mappings":        iso27017NIS2Mappings,
		"iso27017C5Mappings":          iso27017C5Mappings,
		"iso27018DsgvoTOMMappings":    iso27018DsgvoTOMMappings,
		"dsgvoTOMISO27001Mappings":    dsgvoTOMISO27001Mappings,
		"tisaxISO27001Mappings":       tisaxISO27001Mappings,
		"bsiDORAMappings":             bsiDORAMappings,
		"iso27017BSIMappings":         iso27017BSIMappings,
		"iso27018C5Mappings":          iso27018C5Mappings,
		"iso27017DORAMappings":        iso27017DORAMappings,
		"iso27017KRITISMappings":      iso27017KRITISMappings,
		"iso42001NIS2Mappings":        iso42001NIS2Mappings,
		"craC5Mappings":               craC5Mappings,
		"craBSIMappings":              craBSIMappings,
		"tisaxC5Mappings":             tisaxC5Mappings,
		"euAIActNIS2Mappings":         euAIActNIS2Mappings,
		"iso27001BSIMappings":         iso27001BSIMappings,
		"nis2BSIExtendedMappings":     nis2BSIExtendedMappings,
		"dsgvoTOMNIS2Mappings":        dsgvoTOMNIS2Mappings,
		"dsgvoTOMBSIMappings":         dsgvoTOMBSIMappings,
		"cisISO27001Mappings":         cisISO27001Mappings,
		"cisBSIMappings":              cisBSIMappings,
		"tisaxBSIMappings":            tisaxBSIMappings,
		"tisaxDSGVOTOMMappings":       tisaxDSGVOTOMMappings,
		"startupISO27001NIS2Mappings": startupISO27001NIS2Mappings,
		"startupISO27001BSIMappings":  startupISO27001BSIMappings,
		"startupISO27001CISMappings":  startupISO27001CISMappings,
	}
}

// mappingSources flattens every mapping source of the package — the []frameworkPair slices
// plus the sources with their own shape (maps, der4CrossMappings, prerequisite chains).
func mappingSources() []mappingRef {
	var refs []mappingRef
	for name, pairs := range frameworkPairSources() {
		for _, p := range pairs {
			refs = append(refs,
				mappingRef{name, p.src, p.srcCode},
				mappingRef{name, p.tgt, p.tgtCode})
		}
	}
	for _, p := range der4CrossMappings {
		refs = append(refs,
			mappingRef{"der4CrossMappings", p.src, p.srcCode},
			mappingRef{"der4CrossMappings", p.tgt, p.tgtCode})
	}
	for dora, isoRaw := range DoraISO27001Mapping {
		refs = append(refs, mappingRef{"DoraISO27001Mapping", "DORA", dora})
		for _, iso := range splitCodes(isoRaw) {
			refs = append(refs, mappingRef{"DoraISO27001Mapping", "ISO27001", iso})
		}
	}
	for tisax, iso := range TisaxToISO27001Mappings {
		refs = append(refs,
			mappingRef{"TisaxToISO27001Mappings", "TISAX", tisax},
			mappingRef{"TisaxToISO27001Mappings", "ISO27001", iso})
	}
	for _, e := range buildPrerequisiteChains() {
		refs = append(refs,
			mappingRef{"buildPrerequisiteChains", e.ControlFW, e.ControlCode},
			mappingRef{"buildPrerequisiteChains", e.PrereqFW, e.PrereqCode})
	}
	return refs
}

// builtinControlIDs returns the control IDs BuiltinControls produces for fw. DORA is the union
// of both variants, since a mapping may target either.
func builtinControlIDs(fw string) map[string]bool {
	ids := map[string]bool{}
	variants := []string{"full"}
	if fw == "DORA" {
		variants = append(variants, "simplified")
	}
	for _, v := range variants {
		for _, c := range BuiltinControls("fw", "org", fw, v) {
			ids[c.ControlID] = true
		}
	}
	return ids
}

func TestMappingReferences_AllResolveToBuiltinControls(t *testing.T) {
	refs := mappingSources()
	cache := map[string]map[string]bool{}

	checked := 0
	skipped := map[string]int{}
	var dead []string
	for _, r := range refs {
		if reason, ok := frameworksWithoutControls[r.fw]; ok {
			skipped[r.fw+" — "+reason]++
			continue
		}
		ids, ok := cache[r.fw]
		if !ok {
			ids = builtinControlIDs(r.fw)
			cache[r.fw] = ids
		}
		checked++
		switch {
		case len(ids) == 0:
			dead = append(dead, r.source+": unbekanntes Framework "+r.fw+" ("+r.code+")")
		case !ids[r.code]:
			dead = append(dead, r.source+": "+r.fw+"/"+r.code+" existiert nicht")
		}
	}

	totalSkipped := 0
	reasons := make([]string, 0, len(skipped))
	for reason, n := range skipped {
		totalSkipped += n
		reasons = append(reasons, reason)
	}
	sort.Strings(reasons)
	t.Logf("geprüft: %d · übersprungen: %d (%s)", checked, totalSkipped, strings.Join(reasons, "; "))

	if len(dead) > 0 {
		sort.Strings(dead)
		t.Errorf("%d Mapping-Verweise ohne Ziel-Kontrolle:\n  %s", len(dead), strings.Join(dead, "\n  "))
	}
}

// mapMappingSources lists the package-level maps that carry mappings and are flattened in
// mappingSources(). TestMappingSources_ListIsComplete fails on a new map whose name contains
// "Mapping" and that is missing here.
var mapMappingSources = map[string]bool{
	"DoraISO27001Mapping":     true,
	"TisaxToISO27001Mappings": true,
}

// TestMappingSources_ListIsComplete keeps the source lists honest: every package-level
// []frameworkPair must be in frameworkPairSources(), every package-level map whose name
// contains "Mapping" in mapMappingSources, and no []frameworkPair literal may hide inside a
// function. Not detected: a mapping map whose name lacks "Mapping", or slices of another type
// (der4CrossMappings is listed by hand in mappingSources()).
func TestMappingSources_ListIsComplete(t *testing.T) {
	files := parsePackageFiles(t)

	found := map[string]bool{}
	foundMaps := map[string]bool{}
	var local []string
	for name, f := range files {
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok != token.VAR {
					continue
				}
				for _, spec := range d.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, id := range vs.Names {
						if isFrameworkPairSlice(vs.Type) ||
							(i < len(vs.Values) && isFrameworkPairSliceLit(vs.Values[i])) {
							found[id.Name] = true
						}
						if strings.Contains(id.Name, "Mapping") && i < len(vs.Values) {
							if cl, ok := vs.Values[i].(*ast.CompositeLit); ok {
								if _, isMap := cl.Type.(*ast.MapType); isMap {
									foundMaps[id.Name] = true
								}
							}
						}
					}
				}
			case *ast.FuncDecl:
				if d.Body == nil {
					continue
				}
				ast.Inspect(d.Body, func(n ast.Node) bool {
					if e, ok := n.(ast.Expr); ok && isFrameworkPairSliceLit(e) {
						local = append(local, name+": "+d.Name.Name)
					}
					return true
				})
			}
		}
	}

	listed := frameworkPairSources()
	for name := range found {
		if _, ok := listed[name]; !ok {
			t.Errorf("Mapping-Quelle %s fehlt in frameworkPairSources() — sonst wird sie nicht geprüft", name)
		}
	}
	for name := range listed {
		if !found[name] {
			t.Errorf("frameworkPairSources() nennt %s, im Code gibt es diese Variable nicht", name)
		}
	}
	for _, l := range local {
		t.Errorf("[]frameworkPair-Literal in Funktion %s — paketweit anlegen und in frameworkPairSources() eintragen", l)
	}
	for name := range foundMaps {
		if !mapMappingSources[name] {
			t.Errorf("Mapping-Map %s fehlt in mapMappingSources/mappingSources() — sonst wird sie nicht geprüft", name)
		}
	}
	for name := range mapMappingSources {
		if !foundMaps[name] {
			t.Errorf("mapMappingSources nennt %s, im Code gibt es diese Map nicht", name)
		}
	}
	t.Logf("geprüft: %d []frameworkPair-Quellen · %d Mapping-Maps", len(found), len(foundMaps))
}

// parsePackageFiles parses all non-test Go files of this package.
func parsePackageFiles(t *testing.T) map[string]*ast.File {
	t.Helper()
	matches, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	for _, m := range matches {
		if strings.HasSuffix(m, "_test.go") {
			continue
		}
		src, err := os.ReadFile(m)
		if err != nil {
			t.Fatalf("read %s: %v", m, err)
		}
		f, err := parser.ParseFile(fset, m, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", m, err)
		}
		files[m] = f
	}
	if len(files) == 0 {
		t.Fatal("keine Go-Dateien gefunden — läuft der Test im Paketverzeichnis?")
	}
	return files
}

func isFrameworkPairSlice(e ast.Expr) bool {
	at, ok := e.(*ast.ArrayType)
	if !ok || at.Len != nil {
		return false
	}
	id, ok := at.Elt.(*ast.Ident)
	return ok && id.Name == "frameworkPair"
}

func isFrameworkPairSliceLit(e ast.Expr) bool {
	cl, ok := e.(*ast.CompositeLit)
	return ok && cl.Type != nil && isFrameworkPairSlice(cl.Type)
}

// perOrgSeedersAllowed names the remaining Seed*Mappings methods that take an orgID. Both are
// dead code (no caller) and do not feed the global catalogue; they stay named here so a new
// per-org seeder cannot slip in unnoticed.
var perOrgSeedersAllowed = map[string]string{
	"SeedDORAMappings":  "Altfassung ohne Aufrufer; DORA↔ISO kommt über doraISO27001Pairs() in den Katalog",
	"SeedTISAXMappings": "schreibt die org-spezifische UUID-Tabelle ck_framework_mappings; kein Aufrufer",
}

// TestMappingCatalogue_CoversAllSources: every pair of every mapping source is written by the
// start-up seeder (globalMappingCatalogue), in its own direction or reversed. A list that is
// only reachable through framework activation would never reach existing instances.
//
// Was es NICHT prüft: ob der Start-Seeder tatsächlich läuft (cmd/api/routes.go) und ob die
// Datenbank die Zeilen annimmt — das belegt TestSeedFrameworkMappings_RealDB.
func TestMappingCatalogue_CoversAllSources(t *testing.T) {
	type key struct{ src, srcCode, tgt, tgtCode string }
	catalogue := map[key]bool{}
	for _, p := range globalMappingCatalogue() {
		catalogue[key{p.src, p.srcCode, p.tgt, p.tgtCode}] = true
	}
	covered := func(src, srcCode, tgt, tgtCode string) bool {
		return catalogue[key{src, srcCode, tgt, tgtCode}] || catalogue[key{tgt, tgtCode, src, srcCode}]
	}

	checked := 0
	var missing []string
	check := func(source, src, srcCode, tgt, tgtCode string) {
		checked++
		if !covered(src, srcCode, tgt, tgtCode) {
			missing = append(missing, source+": "+src+"/"+srcCode+" → "+tgt+"/"+tgtCode)
		}
	}
	for name, pairs := range frameworkPairSources() {
		for _, p := range pairs {
			check(name, p.src, p.srcCode, p.tgt, p.tgtCode)
		}
	}
	for _, p := range der4CrossMappings {
		check("der4CrossMappings", p.src, p.srcCode, p.tgt, p.tgtCode)
	}
	for dora, isoRaw := range DoraISO27001Mapping {
		for _, iso := range splitCodes(isoRaw) {
			check("DoraISO27001Mapping", "DORA", dora, "ISO27001", iso)
		}
	}
	t.Logf("geprüft: %d Paare · Katalog: %d Zeilen · nicht geprüft: TisaxToISO27001Mappings (UUID-Tabelle), Voraussetzungsketten (eigene Tabelle)",
		checked, len(catalogue))
	if len(missing) > 0 {
		sort.Strings(missing)
		t.Errorf("%d Paare fehlen im Start-Katalog (globalMappingCatalogue/mappingRegistry):\n  %s",
			len(missing), strings.Join(missing, "\n  "))
	}
}

// TestMappingSeeders_NoPerOrgSeeders: mapping lists go into mappingRegistry(), not into a
// Seed*Mappings(ctx, orgID) method that only runs when a framework is enabled.
func TestMappingSeeders_NoPerOrgSeeders(t *testing.T) {
	found := map[string]bool{}
	for _, f := range parsePackageFiles(t) {
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || !isServiceRecv(fd.Recv) {
				continue
			}
			name := fd.Name.Name
			if strings.HasPrefix(name, "Seed") && strings.Contains(name, "Mappings") && hasOrgIDParam(fd) {
				found[name] = true
			}
		}
	}
	for name := range found {
		if _, ok := perOrgSeedersAllowed[name]; !ok {
			t.Errorf("%s seedet Mappings je Org — Liste stattdessen in mappingRegistry() eintragen", name)
		}
	}
	for name := range perOrgSeedersAllowed {
		if !found[name] {
			t.Errorf("perOrgSeedersAllowed nennt %s, die Methode gibt es nicht mehr — Ausnahme streichen", name)
		}
	}
	t.Logf("geprüft: %d Seed*Mappings-Methoden mit orgID · davon benannte Ausnahmen: %d", len(found), len(perOrgSeedersAllowed))
}

func hasOrgIDParam(fd *ast.FuncDecl) bool {
	for _, field := range fd.Type.Params.List {
		for _, n := range field.Names {
			if n.Name == "orgID" {
				return true
			}
		}
	}
	return false
}

func isServiceRecv(fl *ast.FieldList) bool {
	if len(fl.List) != 1 {
		return false
	}
	star, ok := fl.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	id, ok := star.X.(*ast.Ident)
	return ok && id.Name == "Service"
}

// bsiBausteinOf returns the Baustein of a BSI requirement ID: "BSI-ORP.1.A1" → "BSI-ORP.1".
// IDs without a requirement suffix are returned unchanged.
func bsiBausteinOf(code string) string {
	i := strings.LastIndex(code, ".A")
	if i < 0 || i+2 >= len(code) {
		return code
	}
	for _, r := range code[i+2:] {
		if r < '0' || r > '9' {
			return code
		}
	}
	return code[:i]
}

func TestBSIBausteinOf(t *testing.T) {
	for in, want := range map[string]string{
		"BSI-ORP.1.A1":     "BSI-ORP.1",
		"BSI-OPS.1.1.2.A2": "BSI-OPS.1.1.2",
		"BSI-ISMS.1.A10":   "BSI-ISMS.1",
		"BSI-ORP.1":        "BSI-ORP.1",
		"BSI-APP.1.A":      "BSI-APP.1.A",
		"BSI-SYS.1.1.A1x":  "BSI-SYS.1.1.A1x",
	} {
		if got := bsiBausteinOf(in); got != want {
			t.Errorf("bsiBausteinOf(%q) = %q, want %q", in, got, want)
		}
	}
}
