// Copyright (c) 2026 NorvikOps. All rights reserved.
// SPDX-License-Identifier: Elastic-2.0

package policy

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/matharnica/vakt/internal/db"
	"github.com/matharnica/vakt/internal/shared/notify"
)

// ErrFrameworkDraft is returned by EnableFramework when the requested
// framework is still in draft status (see builtinAvailable). Handlers should
// map this to a 4xx, not a generic 500 — it's an expected business-rule
// rejection, not an internal failure.
var ErrFrameworkDraft = errors.New("framework is in draft status and cannot be enabled yet")

// ErrFrameworkUnknown is returned when an enable request names a framework that is
// not in the canonical built-in catalogue (S131-R-M01).
var ErrFrameworkUnknown = errors.New("unknown framework")

// --- Frameworks ---

// ListFrameworks returns all frameworks enabled for the given organisation.
func (s *Service) ListFrameworks(ctx context.Context, orgID string) ([]Framework, error) {
	frameworks, err := s.repo.ListFrameworks(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("list frameworks: %w", err)
	}

	// R1-18-D3: ohne diesen Schritt blieb ReadinessScore auf 0 und fiel wegen
	// `omitempty` ganz aus der Antwort — das Auditor-Portal zeigte
	// "Bereitschaft %" ohne Zahl. Gerechnet wird in EINER Abfrage ueber alle
	// Controls mit ResolveStatus und ReadinessScore, also wie in
	// ComputeReadinessReport. UX-15: die Zaehlung (umgesetzt, in Bearbeitung,
	// anwendbar) geht mit, damit die Karte sie neben dem Prozentwert zeigt. Ein Fehler beim Rechnen darf die Liste nicht
	// scheitern lassen; dann fehlt eben die Kennzahl wie bisher, aber
	// protokolliert statt stillschweigend.
	byFW, scoreErr := s.repo.ReadinessByFramework(ctx, orgID)
	if scoreErr != nil {
		log.Warn().Err(scoreErr).Str("org_id", orgID).
			Msg("list frameworks: Bereitschaftsgrad nicht berechenbar — Feld bleibt leer")
		return frameworks, nil
	}
	for i := range frameworks {
		r := byFW[frameworks[i].ID]
		frameworks[i].ReadinessScore = r.Score
		frameworks[i].ImplementedControls = r.Covered
		frameworks[i].PartialControls = r.Partial
		frameworks[i].ApplicableControls = r.Applicable
	}
	return frameworks, nil
}

// DeleteFramework removes a framework and all associated data.
func (s *Service) DeleteFramework(ctx context.Context, orgID, frameworkID string) error {
	return s.repo.DeleteFramework(ctx, orgID, frameworkID)
}

// EnableFramework creates a new framework (and seeds its controls) for the organisation.
// If the framework is already enabled, it returns the existing record.
// variant is "full" or "simplified" (only meaningful for DORA); empty string defaults to "full".
// name is normalised to upper-case before any look-up so "bsi" and "BSI" behave identically.
func (s *Service) EnableFramework(ctx context.Context, orgID, name, variant string) (*Framework, error) {
	name = strings.ToUpper(name)
	if variant == "" {
		variant = "full"
	}

	// S131-R-M01: validate the name against the canonical catalogue. EnableFramework
	// only handles built-ins (custom frameworks go through InstallFrameworkPlugin) —
	// without this check a typo'd or bogus name silently created a junk framework
	// (isBuiltin=false, version "1.0", zero controls). Draft frameworks are rejected
	// in the same pass.
	known := false
	for _, b := range builtinAvailable {
		if strings.EqualFold(b.name, name) {
			known = true
			if b.status == "draft" {
				return nil, fmt.Errorf("%s: %w", name, ErrFrameworkDraft)
			}
			break
		}
	}
	if !known {
		return nil, fmt.Errorf("%s: %w", name, ErrFrameworkUnknown)
	}

	exists, err := s.repo.FrameworkExists(ctx, orgID, name)
	if err != nil {
		return nil, err
	}
	if exists {
		// Return the already-enabled framework.
		frameworks, err := s.repo.ListFrameworks(ctx, orgID)
		if err != nil {
			return nil, err
		}
		for i := range frameworks {
			if frameworks[i].Name == name {
				return &frameworks[i], nil
			}
		}
	}

	// Determine version from built-in templates.
	version := BuiltinVersion(name)
	isBuiltin := version != ""
	if version == "" {
		version = "1.0"
	}

	fw, err := s.repo.CreateFramework(ctx, orgID, name, version, isBuiltin, variant)
	if err != nil {
		return nil, fmt.Errorf("enable framework %s: %w", name, err)
	}

	// Seed controls from built-in template.
	controls := BuiltinControls(fw.ID, orgID, name, variant)
	if len(controls) > 0 {
		if err := s.repo.BulkInsertControls(ctx, controls); err != nil {
			log.Warn().Err(err).Str("framework", name).Msg("failed to seed controls")
		}
	}

	// S76-1: Populate requirement_level for BSI controls (Basis/Standard/Erhöht).
	if name == "BSI" {
		levels := bsiRequirementLevels()
		if len(levels) > 0 {
			if err := s.repo.UpdateBSIRequirementLevels(ctx, fw.ID, orgID, levels); err != nil {
				log.Warn().Err(err).Str("framework", name).Msg("failed to update BSI requirement levels")
			}
		}
	}

	// Cross-framework mappings are not seeded here. SeedFrameworkMappings writes the whole
	// catalogue into the global table at every API start, and an org can only enable a
	// framework while the API runs — so the pairs already exist. Writing them again here would
	// only repeat ON CONFLICT no-ops (2026-12-19).

	return fw, nil
}

// ListAvailableFrameworks returns all frameworks that can be enabled, merged with current org state.
func (s *Service) ListAvailableFrameworks(ctx context.Context, orgID string) ([]AvailableFramework, error) {
	enabled, err := s.repo.ListFrameworks(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("list frameworks: %w", err)
	}
	enabledByName := make(map[string]bool, len(enabled))
	for _, fw := range enabled {
		enabledByName[fw.Name] = true
	}

	result := make([]AvailableFramework, 0, len(builtinAvailable))
	for _, b := range builtinAvailable {
		result = append(result, AvailableFramework{
			Name:                b.name,
			Version:             BuiltinVersion(b.name),
			Description:         b.description,
			IsBuiltin:           true,
			IsEnabled:           enabledByName[b.name],
			Status:              b.status,
			ExpectedPublication: b.expectedPublication,
		})
	}
	return result, nil
}

// InstallFrameworkPlugin parses a FrameworkPlugin and creates the framework with its controls.
func (s *Service) InstallFrameworkPlugin(ctx context.Context, orgID string, plugin *FrameworkPlugin) (*Framework, error) {
	if plugin.Name == "" {
		return nil, fmt.Errorf("plugin name is required")
	}
	version := plugin.Version
	if version == "" {
		version = "1.0"
	}

	fw, err := s.repo.CreateFramework(ctx, orgID, plugin.Name, version, false, "full")
	if err != nil {
		return nil, fmt.Errorf("create plugin framework %s: %w", plugin.Name, err)
	}

	controls := make([]Control, 0, len(plugin.Controls))
	for _, pc := range plugin.Controls {
		evType := pc.EvidenceType
		if evType == "" {
			evType = "manual"
		}
		controls = append(controls, Control{
			FrameworkID:  fw.ID,
			OrgID:        orgID,
			ControlID:    pc.ID,
			Title:        pc.Title,
			Description:  pc.Description,
			Domain:       pc.Domain,
			EvidenceType: evType,
			Weight:       pc.Weight,
		})
	}
	if len(controls) > 0 {
		if err := s.repo.BulkInsertControls(ctx, controls); err != nil {
			return nil, fmt.Errorf("seed plugin controls: %w", err)
		}
	}
	return fw, nil
}

// ReseedBuiltinControls reseeds controls for all builtin frameworks across all orgs.
// Called on startup after migrations to ensure controls are up-to-date.
func (s *Service) ReseedBuiltinControls(ctx context.Context) {
	frameworks, err := s.repo.ListAllBuiltinFrameworks(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("reseed: failed to list builtin frameworks")
		return
	}
	for _, fw := range frameworks {
		controls := BuiltinControls(fw.ID, fw.OrgID, fw.Name, fw.FrameworkVariant)
		if len(controls) == 0 {
			continue
		}
		if err := s.repo.BulkInsertControls(ctx, controls); err != nil {
			log.Warn().Err(err).Str("framework", fw.Name).Msg("reseed: failed to insert controls")
		} else {
			log.Info().Str("framework", fw.Name).Int("controls", len(controls)).Msg("reseeded builtin controls")
		}
	}
}

// SwitchDORAVariant switches an enabled DORA framework between "full" (Art. 5–15)
// and "simplified" (Art. 16) variants.
//
// When switching:
//   - Controls from the OLD variant are marked not_applicable (evidence is preserved).
//   - Controls from the NEW variant that don't yet exist are inserted as not_implemented.
//   - The framework_variant column is updated.
func (s *Service) SwitchDORAVariant(ctx context.Context, orgID, frameworkID, newVariant string) (*Framework, error) {
	fw, err := s.repo.GetFramework(ctx, orgID, frameworkID)
	if err != nil {
		return nil, fmt.Errorf("get framework: %w", err)
	}
	if fw.Name != "DORA" {
		return nil, fmt.Errorf("framework is not DORA")
	}
	if fw.FrameworkVariant == newVariant {
		return fw, nil // already on requested variant — nothing to do
	}

	// Determine which control ID prefix belongs to the OLD variant.
	oldPrefix := "DORA-"      // full variant: DORA-1.x … DORA-5.x
	if newVariant == "full" { // switching from simplified → the old ones have DORA-S. prefix
		oldPrefix = "DORA-S."
	}

	// Load all current controls.
	allControls, err := s.repo.ListControls(ctx, orgID, frameworkID)
	if err != nil {
		return nil, fmt.Errorf("list controls: %w", err)
	}

	// Mark old-variant controls as not_applicable.
	for _, ctrl := range allControls {
		isOldVariant := false
		if newVariant == "full" {
			// we're switching full→simplified, old controls have numeric prefix e.g. DORA-1.1
			isOldVariant = strings.HasPrefix(ctrl.ControlID, "DORA-") && !strings.HasPrefix(ctrl.ControlID, "DORA-S.")
		} else {
			// switching simplified→full, old controls have DORA-S. prefix
			isOldVariant = strings.HasPrefix(ctrl.ControlID, oldPrefix)
		}
		if !isOldVariant {
			continue
		}
		_ = s.repo.UpdateControl(ctx, orgID, ctrl.ID, true, "not applicable — switched to "+newVariant+" framework variant", "", "", nil, nil)
	}

	// Seed new-variant controls (BulkInsertControls is ON CONFLICT DO UPDATE for title/desc).
	newControls := BuiltinControls(frameworkID, orgID, "DORA", newVariant)
	if len(newControls) > 0 {
		if err := s.repo.BulkInsertControls(ctx, newControls); err != nil {
			return nil, fmt.Errorf("seed new variant controls: %w", err)
		}
	}

	// Persist new variant in DB.
	if err := s.repo.UpdateFrameworkVariant(ctx, orgID, frameworkID, newVariant); err != nil {
		return nil, fmt.Errorf("update framework variant: %w", err)
	}

	fw.FrameworkVariant = newVariant
	return fw, nil
}

// GetControlMappings returns all global cross-framework mappings for a given control,
// resolved to org-specific control UUIDs.
func (s *Service) GetControlMappings(ctx context.Context, orgID, controlID string) ([]ControlMapping, error) {
	mappings, err := s.repo.GetMappingsForControl(ctx, orgID, controlID)
	if err != nil {
		return nil, fmt.Errorf("get control mappings: %w", err)
	}
	return mappings, nil
}

// Global mappings seeded on every start by SeedFrameworkMappings (both directions).
// Framework names must match the lower(name) LIKE '%<name>%' pattern used at query time.

// ISO 27001:2022 ↔ NIS2 / §30 BISG bidirectional mappings.
// Source: BSI Onepager "NIS-2 und ISO/IEC 27001:2022" (§30 Abs. 2 S. 2 Nr. 1–10).
// §30 BISG Nr. = NIS2 Art. 21 §2 sub-clause (a)–(j); NIS2 control IDs as stored in DB.
var startupISO27001NIS2Mappings = []frameworkPair{
	// §30 Nr. 1 / §2(a) — Risikoanalyse + IT-Sicherheitskonzept → NIS2-A.1
	{"ISO27001", "A.5.1", "NIS2", "NIS2-A.1", "equivalent"},  // Policies for IS
	{"ISO27001", "A.5.2", "NIS2", "NIS2-A.1", "partial"},     // IS roles and responsibilities
	{"ISO27001", "A.5.3", "NIS2", "NIS2-A.1", "partial"},     // Segregation of duties
	{"ISO27001", "A.5.4", "NIS2", "NIS2-A.1", "partial"},     // Management responsibilities
	{"ISO27001", "A.5.7", "NIS2", "NIS2-A.1", "partial"},     // Threat intelligence
	{"ISO27001", "A.5.31", "NIS2", "NIS2-A.1", "partial"},    // Legal/regulatory requirements
	{"ISO27001", "A.5.35", "NIS2", "NIS2-A.1", "partial"},    // Independent review of IS
	{"ISO27001", "A.5.36", "NIS2", "NIS2-A.1", "equivalent"}, // Compliance with IS policies
	{"ISO27001", "A.8.34", "NIS2", "NIS2-A.1", "partial"},    // Protection during audit testing

	// §30 Nr. 2 / §2(b) — Bewältigung von Sicherheitsvorfällen → NIS2-B.1, NIS2-B.5
	{"ISO27001", "A.5.24", "NIS2", "NIS2-B.1", "equivalent"}, // Incident management planning
	{"ISO27001", "A.5.25", "NIS2", "NIS2-B.1", "partial"},    // Assessment of IS events
	{"ISO27001", "A.5.26", "NIS2", "NIS2-B.1", "partial"},    // Response to IS incidents
	{"ISO27001", "A.5.27", "NIS2", "NIS2-B.1", "partial"},    // Learning from incidents
	{"ISO27001", "A.5.28", "NIS2", "NIS2-B.1", "partial"},    // Collection of evidence
	{"ISO27001", "A.6.8", "NIS2", "NIS2-B.1", "partial"},     // IS event reporting
	{"ISO27001", "A.8.15", "NIS2", "NIS2-B.1", "partial"},    // Logging (incident evidence)
	{"ISO27001", "A.8.16", "NIS2", "NIS2-B.1", "partial"},    // Monitoring activities
	{"ISO27001", "A.8.17", "NIS2", "NIS2-B.1", "partial"},    // Clock synchronisation
	{"ISO27001", "A.6.8", "NIS2", "NIS2-B.5", "equivalent"},  // IS event reporting (24h-Meldung)
	{"ISO27001", "A.5.24", "NIS2", "NIS2-B.5", "partial"},    // Incident planning includes notification

	// §30 Nr. 3 / §2(c) — Business Continuity Management → NIS2-C.1, NIS2-C.4
	{"ISO27001", "A.5.29", "NIS2", "NIS2-C.1", "equivalent"}, // IS during disruption
	{"ISO27001", "A.5.30", "NIS2", "NIS2-C.1", "equivalent"}, // ICT readiness for BCM
	{"ISO27001", "A.5.26", "NIS2", "NIS2-C.1", "partial"},    // Response to incidents (crisis)
	{"ISO27001", "A.7.11", "NIS2", "NIS2-C.1", "partial"},    // Supporting utilities
	{"ISO27001", "A.8.14", "NIS2", "NIS2-C.1", "partial"},    // Redundancy of processing
	{"ISO27001", "A.8.13", "NIS2", "NIS2-C.4", "equivalent"}, // Information backup

	// §30 Nr. 4 / §2(d) — Sichere Lieferkette → NIS2-D.1
	{"ISO27001", "A.5.19", "NIS2", "NIS2-D.1", "equivalent"}, // IS in supplier relationships
	{"ISO27001", "A.5.20", "NIS2", "NIS2-D.1", "equivalent"}, // IS in supplier agreements
	{"ISO27001", "A.5.21", "NIS2", "NIS2-D.1", "partial"},    // IS in ICT supply chain
	{"ISO27001", "A.5.22", "NIS2", "NIS2-D.1", "partial"},    // Supplier service monitoring
	{"ISO27001", "A.8.30", "NIS2", "NIS2-D.1", "partial"},    // Outsourced development

	// §30 Nr. 5 / §2(e) — Sicherheitsmaßnahmen + Schwachstellenmanagement → NIS2-E.3, NIS2-E.4
	{"ISO27001", "A.8.8", "NIS2", "NIS2-E.3", "equivalent"}, // Technical vulnerability management
	{"ISO27001", "A.8.9", "NIS2", "NIS2-E.3", "partial"},    // Configuration management
	{"ISO27001", "A.8.7", "NIS2", "NIS2-E.3", "partial"},    // Protection against malware
	{"ISO27001", "A.5.23", "NIS2", "NIS2-E.3", "partial"},   // IS for use of cloud services
	{"ISO27001", "A.5.21", "NIS2", "NIS2-E.3", "partial"},   // IS in ICT supply chain
	{"ISO27001", "A.7.3", "NIS2", "NIS2-E.3", "partial"},    // Securing offices, rooms, facilities
	{"ISO27001", "A.7.5", "NIS2", "NIS2-E.3", "partial"},    // Protecting against physical threats
	{"ISO27001", "A.7.13", "NIS2", "NIS2-E.3", "partial"},   // Equipment maintenance
	{"ISO27001", "A.8.16", "NIS2", "NIS2-E.3", "partial"},   // Monitoring activities
	{"ISO27001", "A.8.20", "NIS2", "NIS2-E.3", "partial"},   // Network security
	{"ISO27001", "A.8.22", "NIS2", "NIS2-E.3", "partial"},   // Segregation of networks
	{"ISO27001", "A.8.25", "NIS2", "NIS2-E.3", "partial"},   // Secure development life cycle
	{"ISO27001", "A.8.29", "NIS2", "NIS2-E.3", "partial"},   // Security testing
	{"ISO27001", "A.8.31", "NIS2", "NIS2-E.3", "partial"},   // Separation of dev/test/prod
	{"ISO27001", "A.8.33", "NIS2", "NIS2-E.3", "partial"},   // Test information
	{"ISO27001", "A.8.34", "NIS2", "NIS2-E.3", "partial"},   // Protection during audit testing
	{"ISO27001", "A.8.8", "NIS2", "NIS2-E.4", "equivalent"}, // Vuln mgmt covers patching
	{"ISO27001", "A.8.32", "NIS2", "NIS2-E.4", "partial"},   // Change management (patches)

	// §30 Nr. 7 / §2(g) — Schulungen + Sensibilisierungsmaßnahmen → NIS2-G.2
	{"ISO27001", "A.6.3", "NIS2", "NIS2-G.2", "equivalent"}, // IS awareness, education, training
	{"ISO27001", "A.8.7", "NIS2", "NIS2-G.2", "partial"},    // Malware protection (user-behaviour)

	// §30 Nr. 8 / §2(h) — Kryptografische Verfahren → NIS2-H.1
	{"ISO27001", "A.8.24", "NIS2", "NIS2-H.1", "equivalent"}, // Use of cryptography
	{"ISO27001", "A.5.31", "NIS2", "NIS2-H.1", "partial"},    // Legal requirements on cryptography

	// §30 Nr. 9 / §2(i) — Personalsicherheit, Zugriffskontrolle + Assetmanagement
	// Asset management → NIS2-A.8
	{"ISO27001", "A.5.9", "NIS2", "NIS2-A.8", "equivalent"}, // Inventory of assets
	{"ISO27001", "A.5.10", "NIS2", "NIS2-A.8", "partial"},   // Acceptable use of assets
	{"ISO27001", "A.5.11", "NIS2", "NIS2-A.8", "partial"},   // Return of assets
	{"ISO27001", "A.5.12", "NIS2", "NIS2-A.8", "partial"},   // Classification of information
	{"ISO27001", "A.5.13", "NIS2", "NIS2-A.8", "partial"},   // Labelling of information
	{"ISO27001", "A.5.14", "NIS2", "NIS2-A.8", "partial"},   // Information transfer
	{"ISO27001", "A.7.10", "NIS2", "NIS2-A.8", "partial"},   // Storage media
	// HR / people security → NIS2-A.6
	{"ISO27001", "A.6.1", "NIS2", "NIS2-A.6", "equivalent"}, // Screening
	{"ISO27001", "A.6.2", "NIS2", "NIS2-A.6", "partial"},    // Terms and conditions of employment
	{"ISO27001", "A.6.4", "NIS2", "NIS2-A.6", "partial"},    // Disciplinary process
	{"ISO27001", "A.6.5", "NIS2", "NIS2-A.6", "partial"},    // Responsibilities after termination
	{"ISO27001", "A.7.1", "NIS2", "NIS2-A.6", "partial"},    // Physical security perimeters
	{"ISO27001", "A.7.4", "NIS2", "NIS2-A.6", "partial"},    // Physical security monitoring
	{"ISO27001", "A.7.7", "NIS2", "NIS2-A.6", "partial"},    // Clear desk and clear screen
	// Access control → NIS2-F.1
	{"ISO27001", "A.5.15", "NIS2", "NIS2-F.1", "equivalent"}, // Access control policy
	{"ISO27001", "A.5.16", "NIS2", "NIS2-F.1", "equivalent"}, // Identity management
	{"ISO27001", "A.5.17", "NIS2", "NIS2-F.1", "partial"},    // Authentication information
	{"ISO27001", "A.5.18", "NIS2", "NIS2-F.1", "partial"},    // Access rights
	{"ISO27001", "A.5.28", "NIS2", "NIS2-F.1", "partial"},    // Collection of evidence
	{"ISO27001", "A.8.2", "NIS2", "NIS2-F.1", "partial"},     // Privileged access rights
	{"ISO27001", "A.8.3", "NIS2", "NIS2-F.1", "partial"},     // Information access restriction
	{"ISO27001", "A.8.18", "NIS2", "NIS2-F.1", "partial"},    // Use of privileged utility programs
	{"ISO27001", "A.8.21", "NIS2", "NIS2-F.1", "partial"},    // Security of network services

	// §30 Nr. 10 / §2(j) — Multi-Faktor-Authentisierung + gesicherte Kommunikation
	// MFA → NIS2-F.1 (secure authentication is part of access control)
	{"ISO27001", "A.8.5", "NIS2", "NIS2-F.1", "equivalent"}, // Secure authentication (incl. MFA)
	// Secure communications → NIS2-E.8
	{"ISO27001", "A.8.20", "NIS2", "NIS2-E.8", "equivalent"}, // Network security
	{"ISO27001", "A.8.21", "NIS2", "NIS2-E.8", "equivalent"}, // Security of network services
	{"ISO27001", "A.8.22", "NIS2", "NIS2-E.8", "partial"},    // Segregation of networks
	{"ISO27001", "A.7.2", "NIS2", "NIS2-E.8", "partial"},     // Physical entry controls

	// ENISA TIG v1.2 — additions: Req. 6.x (Secure Development) → NIS2-E.1
	// Source: ENISA Technical Implementation Guidance EU 2024/2690, Req. 6.2.1
	{"ISO27001", "A.8.26", "NIS2", "NIS2-E.1", "equivalent"}, // Application security requirements
	{"ISO27001", "A.8.27", "NIS2", "NIS2-E.1", "partial"},    // Secure systems architecture
	{"ISO27001", "A.8.28", "NIS2", "NIS2-E.1", "partial"},    // Secure coding
	{"ISO27001", "A.5.8", "NIS2", "NIS2-E.1", "partial"},     // IS in project management

	// ENISA TIG v1.2 — Req. 13.x (Physical Security) missing A.7.x entries
	{"ISO27001", "A.7.8", "NIS2", "NIS2-E.3", "partial"},  // Workplace security (clean desk/area)
	{"ISO27001", "A.7.12", "NIS2", "NIS2-E.3", "partial"}, // Cabling security
}

// ISO 27001:2022 ↔ BSI IT-Grundschutz bidirectional mappings.
// BSI codes are requirement IDs (BSI-ORP.1.A1), never Baustein IDs — ck_controls holds only
// requirements, and the lookup joins on the exact control_id.
var startupISO27001BSIMappings = []frameworkPair{
	{"ISO27001", "A.5.2", "BSI", "BSI-ORP.1.A1", "partial"},       // IS roles ↔ Organisation
	{"ISO27001", "A.6.1", "BSI", "BSI-ORP.2.A1", "partial"},       // Screening ↔ Personnel
	{"ISO27001", "A.6.2", "BSI", "BSI-ORP.2.A2", "partial"},       // Terms ↔ Personnel
	{"ISO27001", "A.5.9", "BSI", "BSI-OPS.1.1.2.A2", "partial"},   // Asset inventory ↔ IT-Admin
	{"ISO27001", "A.5.37", "BSI", "BSI-OPS.1.1.2.A2", "partial"},  // Documented procedures ↔ IT-Admin
	{"ISO27001", "A.8.13", "BSI", "BSI-CON.3.A1", "equivalent"},   // Backup ↔ Data Backup Policy
	{"ISO27001", "A.5.24", "BSI", "BSI-DER.2.1.A1", "equivalent"}, // Incident mgmt ↔ Incident Handling
	{"ISO27001", "A.8.20", "BSI", "BSI-NET.1.1.A1", "equivalent"}, // Network security ↔ Network Architecture
}

// CIS Controls v8 (IG1) ↔ ISO 27001:2022 bidirectional mappings.
// CIS group codes as stored in DB (e.g. "CIS-1.1") mapped to ISO 27001:2022 control IDs.
var startupISO27001CISMappings = []frameworkPair{
	// CIS 1 (Asset Inventory) ↔ ISO A.5.9 (Inventory of assets)
	{"ISO27001", "A.5.9", "CIS", "CIS-1.1", "equivalent"},
	{"ISO27001", "A.5.9", "CIS", "CIS-1.2", "partial"},
	// CIS 2 (Software Inventory) ↔ ISO A.5.9
	{"ISO27001", "A.5.9", "CIS", "CIS-2.1", "equivalent"},
	// CIS 3 (Data Protection) ↔ ISO A.5.12 (Classification) + A.7.10 (Media)
	{"ISO27001", "A.5.12", "CIS", "CIS-3.2", "equivalent"},
	{"ISO27001", "A.7.10", "CIS", "CIS-3.3", "equivalent"},
	// CIS 4 (Secure Configuration) ↔ ISO A.8.8 (Technical vulnerability mgmt / hardening)
	{"ISO27001", "A.8.8", "CIS", "CIS-4.1", "equivalent"},
	{"ISO27001", "A.8.8", "CIS", "CIS-4.4", "partial"},
	// CIS 5 (Account Management) ↔ ISO A.5.16 (Identity management)
	{"ISO27001", "A.5.16", "CIS", "CIS-5.1", "equivalent"},
	{"ISO27001", "A.5.16", "CIS", "CIS-5.3", "equivalent"},
	// CIS 6 (Access Control) ↔ ISO A.5.15 (Access control policy) + A.8.3 (Access restriction)
	{"ISO27001", "A.5.15", "CIS", "CIS-6.1", "equivalent"},
	{"ISO27001", "A.8.3", "CIS", "CIS-6.3", "equivalent"},
	// CIS 7 (Vulnerability Management) ↔ ISO A.8.8
	{"ISO27001", "A.8.8", "CIS", "CIS-7.1", "equivalent"},
	{"ISO27001", "A.8.8", "CIS", "CIS-7.2", "equivalent"},
	// CIS 8 (Audit Logs) ↔ ISO A.8.15 (Logging)
	{"ISO27001", "A.8.15", "CIS", "CIS-8.2", "equivalent"},
	{"ISO27001", "A.8.15", "CIS", "CIS-8.4", "equivalent"},
	// CIS 9 (Email/Web) ↔ ISO A.6.3 (Awareness training covers email/web threats)
	{"ISO27001", "A.6.3", "CIS", "CIS-9.3", "partial"},
	// CIS 10 (Malware) ↔ ISO A.8.7 (Protection against malware)
	{"ISO27001", "A.8.7", "CIS", "CIS-10.1", "equivalent"},
	// CIS 11 (Data Recovery) ↔ ISO A.8.13 (Information backup)
	{"ISO27001", "A.8.13", "CIS", "CIS-11.1", "equivalent"},
	{"ISO27001", "A.8.13", "CIS", "CIS-11.2", "equivalent"},
	{"ISO27001", "A.8.13", "CIS", "CIS-11.4", "partial"},
	// CIS 12 (Network Infrastructure) ↔ ISO A.8.20 (Network security)
	{"ISO27001", "A.8.20", "CIS", "CIS-12.1", "equivalent"},
	// CIS 13 (Network Monitoring) ↔ ISO A.8.15 (Logging)
	{"ISO27001", "A.8.15", "CIS", "CIS-13.1", "partial"},
	// CIS 14 (Security Awareness) ↔ ISO A.6.3 (IS awareness, education and training)
	{"ISO27001", "A.6.3", "CIS", "CIS-14.1", "equivalent"},
	{"ISO27001", "A.6.3", "CIS", "CIS-14.2", "equivalent"},
	{"ISO27001", "A.6.3", "CIS", "CIS-14.3", "partial"},
	// CIS 15 (Service Provider Management) ↔ ISO A.5.19 (IS in supplier relationships)
	{"ISO27001", "A.5.19", "CIS", "CIS-15.1", "equivalent"},
	{"ISO27001", "A.5.19", "CIS", "CIS-15.2", "equivalent"},
	// CIS 16 (Application Security) ↔ ISO A.8.26 (Application security requirements)
	{"ISO27001", "A.8.26", "CIS", "CIS-16.1", "equivalent"},
	{"ISO27001", "A.8.26", "CIS", "CIS-16.3", "partial"},
	// CIS 17 (Incident Response) ↔ ISO A.5.24 (Incident management planning)
	{"ISO27001", "A.5.24", "CIS", "CIS-17.1", "equivalent"},
	{"ISO27001", "A.5.24", "CIS", "CIS-17.2", "partial"},
	// CIS 18 (Penetration Testing) ↔ ISO A.8.8 (Vulnerability management)
	{"ISO27001", "A.8.8", "CIS", "CIS-18.2", "informative"},
}

// SeedFrameworkMappings writes the complete cross-framework mapping catalogue into the global
// table ck_framework_control_mappings. Called on every API start (cmd/api/routes.go).
//
// It runs regardless of which frameworks an org has enabled: the table is global (no org_id),
// the lookup (GetMappingsForControl) only resolves pairs whose controls exist in the org, so a
// pair for an inactive framework is inert. Running at start is what brings corrected pairs into
// existing instances — before 2026-12-19 most lists were written only when a framework was
// enabled, and Migration 278 deletes the dead pairs those lists used to contain.
//
// One statement for the whole catalogue (about 2,000 rows); existing pairs are skipped by
// ON CONFLICT DO NOTHING. A failure is logged at error level and returned; the caller keeps
// the API running, because missing mappings degrade the cross-reference view, not the ISMS.
func (s *Service) SeedFrameworkMappings(ctx context.Context) error {
	rows := globalMappingCatalogue()
	inserted, err := seedGlobalMappings(ctx, s.repo, rows)
	if err != nil {
		log.Error().Err(err).Int("catalogue_pairs", len(rows)).
			Msg("framework mapping catalogue NOT written — cross-framework references may be incomplete")
		return err
	}
	log.Info().Int64("inserted", inserted).Int("catalogue_pairs", len(rows)).
		Msg("framework mapping catalogue written")
	return nil
}

// seedGlobalMappings writes rows in one batch and returns the number of newly inserted rows.
func seedGlobalMappings(ctx context.Context, repo *Repository, rows []frameworkPair) (int64, error) {
	return repo.SeedGlobalControlMappingsBatch(ctx, rows)
}

// globalMappingCatalogue returns every mapping pair Vakt ships, deduplicated on the table's
// UNIQUE key (source framework/code, target framework/code; first entry wins).
//
// Direction follows what each list was written as before: the start-up lists, the S75 DACH
// lists and DER.4 in both directions, the registry lists as stored (one direction).
// GetMappingsForControl reads both directions via UNION, so one direction resolves.
func globalMappingCatalogue() []frameworkPair {
	type key struct{ src, srcCode, tgt, tgtCode string }
	seen := map[key]bool{}
	var out []frameworkPair
	add := func(p frameworkPair) {
		k := key{p.src, p.srcCode, p.tgt, p.tgtCode}
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, p)
	}
	addBoth := func(p frameworkPair) {
		add(p)
		add(frameworkPair{src: p.tgt, srcCode: p.tgtCode, tgt: p.src, tgtCode: p.srcCode, mtype: p.mtype})
	}
	both := func(pairs []frameworkPair) {
		for _, p := range pairs {
			addBoth(p)
		}
	}

	both(startupISO27001NIS2Mappings)
	both(startupISO27001BSIMappings)
	both(startupISO27001CISMappings)
	// S75: DACH lists, historically seeded in both directions at start.
	for _, pairs := range [][]frameworkPair{
		iso27001BSIMappings, nis2BSIExtendedMappings, dsgvoTOMNIS2Mappings, dsgvoTOMBSIMappings,
		cisISO27001Mappings, cisBSIMappings, tisaxBSIMappings, tisaxDSGVOTOMMappings,
	} {
		both(pairs)
	}
	// S86: DER.4 ↔ ISO 27001:2022 + NIS2 + DORA
	for _, p := range der4CrossMappings {
		addBoth(frameworkPair{src: p.src, srcCode: p.srcCode, tgt: p.tgt, tgtCode: p.tgtCode, mtype: p.mtype})
	}
	for _, e := range mappingRegistry() {
		for _, p := range e.pairs {
			add(p)
		}
	}
	return out
}

// GetFramework returns a single framework by ID, enriched with catalog metadata where available.
func (s *Service) GetFramework(ctx context.Context, orgID, frameworkID string) (*Framework, error) {
	fw, err := s.repo.GetFramework(ctx, orgID, frameworkID)
	if err != nil {
		return nil, err
	}
	if p, ok := catalogRegistry[fw.Name]; ok {
		fw.CatalogEdition = p.Metadata().Edition
	}
	return fw, nil
}

// GetReadinessReport computes a full readiness report for a framework.
func (s *Service) GetReadinessReport(ctx context.Context, orgID, frameworkID string) (*ReadinessReport, error) {
	fw, err := s.repo.GetFramework(ctx, orgID, frameworkID)
	if err != nil {
		return nil, fmt.Errorf("get framework: %w", err)
	}

	controls, err := s.repo.ListControls(ctx, orgID, frameworkID)
	if err != nil {
		return nil, fmt.Errorf("list controls: %w", err)
	}

	evidenceCounts, err := s.repo.CountEvidenceByControl(ctx, orgID, frameworkID)
	if err != nil {
		return nil, fmt.Errorf("count evidence: %w", err)
	}

	report := ComputeReadinessReport(fw, controls, evidenceCounts)
	if fw.Name == "TISAX" {
		report.TISAXMaturity = ComputeTISAXMaturity(controls)
	}
	return report, nil
}

// GetGapAnalysis returns controls that are missing or at-risk evidence.
func (s *Service) GetGapAnalysis(ctx context.Context, orgID, frameworkID string) (*GapAnalysis, error) {
	controls, err := s.repo.ListControls(ctx, orgID, frameworkID)
	if err != nil {
		return nil, fmt.Errorf("list controls: %w", err)
	}

	evidenceCounts, err := s.repo.CountEvidenceByControl(ctx, orgID, frameworkID)
	if err != nil {
		return nil, fmt.Errorf("count evidence: %w", err)
	}

	// Expiring evidence: anything expiring in the next 30 days.
	threshold := time.Now().UTC().Add(30 * 24 * time.Hour)
	expiring, err := s.repo.GetExpiringEvidence(ctx, orgID, frameworkID, threshold)
	if err != nil {
		return nil, fmt.Errorf("get expiring evidence: %w", err)
	}

	// Build expiry map keyed by control UUID.
	expiryMap := make(map[string]*time.Time)
	for i := range expiring {
		expiryMap[expiring[i].ControlID] = expiring[i].ExpiresAt
	}

	// FA-06: Lückenliste (API und Compliance-PDF) nennt die Rechtsgrundlage.
	EnrichControlsWithNIS2Meta(controls)
	return BuildGapAnalysis(frameworkID, controls, evidenceCounts, expiryMap), nil
}

// BuildGapAnalysis lists the controls without evidence or with evidence that
// expires soon. A control excluded as not applicable (ck_controls.not_applicable,
// written by the control and by the SoA since ADR-0094) is never a gap: the
// readiness report does not count it, so the list must not show it either —
// otherwise the compliance PDF says "Nicht anwendbar: 1" and lists the same
// control as "Kein Nachweis".
func BuildGapAnalysis(frameworkID string, controls []Control, evidenceCounts map[string]int, expiryMap map[string]*time.Time) *GapAnalysis {
	analysis := &GapAnalysis{FrameworkID: frameworkID}
	for i := range controls {
		c := controls[i]
		if c.NotApplicable {
			continue
		}
		count := evidenceCounts[c.ID]
		if count == 0 {
			analysis.Gaps = append(analysis.Gaps, ControlGap{
				Control: c,
				Reason:  "no_evidence",
			})
		} else if ea, ok := expiryMap[c.ID]; ok {
			analysis.Gaps = append(analysis.Gaps, ControlGap{
				Control:   c,
				Reason:    "evidence_expiring",
				ExpiresAt: ea,
			})
		}
	}
	return analysis
}

// --- Controls ---

// ListControls returns all controls for a framework within an organisation.
func (s *Service) ListControls(ctx context.Context, orgID, frameworkID string) ([]Control, error) {
	controls, err := s.repo.ListControls(ctx, orgID, frameworkID)
	if err != nil {
		return nil, fmt.Errorf("list controls: %w", err)
	}

	if err := s.resolveControls(ctx, orgID, frameworkID, controls); err != nil {
		return nil, err
	}
	return controls, nil
}

// ListControlsCursor returns one keyset page of a framework's controls
// (limit+1 rows, so the caller can detect has_more), with the same derived
// fields as ListControls.
//
// R1-KW-5: the frontend pages through ALL controls of a framework with this
// branch (ISO 27001 has 93, the old single page held 25). Before, the cursor
// rows went out raw — without evidence_count and without `status` — so the
// switch to this branch would have shown every control as "Offen".
func (s *Service) ListControlsCursor(ctx context.Context, orgID, frameworkID, cursorControlID, cursorID string, limit int) ([]Control, error) {
	controls, err := s.repo.ListControlsCursor(ctx, orgID, frameworkID, cursorControlID, cursorID, limit)
	if err != nil {
		return nil, err
	}
	if err := s.resolveControls(ctx, orgID, frameworkID, controls); err != nil {
		return nil, err
	}
	return controls, nil
}

// resolveControls fills the derived fields every control response carries:
// evidence_count, the effective `status` (ADR-0086: ResolveStatus —
// not_applicable > manual_status > evidence count) and the DORA→ISO mapping.
// One place, so list, cursor page and detail cannot drift apart (R1-KW-10).
func (s *Service) resolveControls(ctx context.Context, orgID, frameworkID string, controls []Control) error {
	if len(controls) == 0 {
		return nil
	}
	counts, err := s.repo.CountEvidenceByControl(ctx, orgID, frameworkID)
	if err != nil {
		return fmt.Errorf("count evidence for controls: %w", err)
	}
	for i := range controls {
		controls[i].EvidenceCount = counts[controls[i].ID]
		controls[i].Status = ResolveStatus(controls[i])
		if strings.HasPrefix(controls[i].ControlID, "DORA-") {
			if m, ok := DoraISO27001Mapping[controls[i].ControlID]; ok {
				controls[i].ISO27001Mapping = m
			}
		}
	}
	return nil
}

// UpdateControl updates not_applicable, reason, manual_status, and optionally maturity_score on a control.
func (s *Service) UpdateControl(ctx context.Context, orgID, controlID string, input UpdateControlInput) (*Control, error) {
	return s.UpdateControlDecided(ctx, orgID, controlID, input, nil)
}

// StatusDecider entscheidet unter Zeilensperre, welche Statusfelder geschrieben
// werden: current ist der gesperrte Stand in der Datenbank, requested die
// Eingabe. Ein Fehler bricht das Update ab, ohne etwas zu schreiben.
type StatusDecider func(current, requested ControlStatusFields) (ControlStatusFields, error)

// UpdateControlDecided ist UpdateControl mit einer Entscheidung über die
// Statusfelder, die in derselben Transaktion wie das Schreiben fällt
// (SELECT … FOR UPDATE). requested ist der gesperrte Stand mit den gesendeten
// Statusfeldern darüber (nicht gesendet = unverändert, UpdateControlInput.
// StatusFields). decide == nil schreibt requested unverändert.
func (s *Service) UpdateControlDecided(ctx context.Context, orgID, controlID string, input UpdateControlInput, decide StatusDecider) (*Control, error) {
	if input.MaturityScore != nil && (*input.MaturityScore < 0 || *input.MaturityScore > 3) {
		return nil, fmt.Errorf("maturity_score must be between 0 and 3")
	}
	written, err := s.repo.UpdateControlLocked(ctx, orgID, controlID,
		func(current ControlStatusFields) (ControlStatusFields, error) {
			requested := input.StatusFields(current)
			if decide == nil {
				return requested, nil
			}
			return decide(current, requested)
		},
		input.Owner, input.MaturityScore, input.DueDate)
	if err != nil {
		return nil, fmt.Errorf("update control: %w", err)
	}
	return s.afterStatusWrite(ctx, orgID, controlID, written, input.HasStatusFields())
}

// afterStatusWrite läuft nach einem erfolgreichen Schreiben einer Kontrolle:
// Dashboard-Cache leeren, Kontrolle neu lesen und — bei einer Statusänderung —
// Webhook und Meilenstein-Prüfung. Auch die SoA (ADR-0094) nutzt das, damit
// beide Schreibwege dieselben Folgen haben.
func (s *Service) afterStatusWrite(ctx context.Context, orgID, controlID string, written ControlStatusFields, statusRequested bool) (*Control, error) {
	s.invalidateDashboardCache(ctx, orgID)
	ctrl, err := s.GetControl(ctx, orgID, controlID)
	if err != nil {
		return nil, err
	}
	// Nur eine Anfrage mit Statusfeldern ist eine Statusänderung; Reifegrad,
	// Verantwortlicher und Fälligkeit allein lösen den Webhook nicht aus.
	if statusRequested && (written.ManualStatus != "" || written.NotApplicable) {
		s.triggerWebhook(ctx, orgID, "control.status_changed", map[string]any{
			"id":     ctrl.ID,
			"title":  ctrl.Title,
			"status": ctrl.Status,
			"org_id": orgID,
		})
		// Non-blocking: check if this update pushed the framework past a milestone.
		go s.checkFrameworkMilestone(ctx, orgID, ctrl.FrameworkID)
	}
	return ctrl, nil
}

// checkFrameworkMilestone computes the current readiness score for a framework
// and sends a one-time in-app notification when it crosses 60 %, 80 %, or 100 %.
// Deduplication key stored in user_notifications.module as "<frameworkID>:<threshold>".
func (s *Service) checkFrameworkMilestone(ctx context.Context, orgID, frameworkID string) {
	controls, err := s.repo.ListControls(ctx, orgID, frameworkID)
	if err != nil || len(controls) == 0 {
		return
	}

	var covered, partial, total int
	for _, c := range controls {
		status := ResolveStatus(c)
		if status == "not_applicable" {
			continue
		}
		total++
		switch status {
		case "covered", "implemented":
			covered++
		case "partial", "in_progress":
			partial++
		}
	}
	score := ReadinessScore(covered, partial, total)

	fw, err := s.repo.GetFramework(ctx, orgID, frameworkID)
	if err != nil {
		return
	}

	for _, threshold := range []int{60, 80, 100} {
		if int(score) < threshold {
			continue
		}
		dedupeKey := fmt.Sprintf("%s:%d", frameworkID, threshold)
		already, err := s.q.CountCKFrameworkMilestoneNotifs(ctx, db.CountCKFrameworkMilestoneNotifsParams{
			OrgID:     orgID,
			DedupeKey: dedupeKey,
		})
		if err != nil {
			// S13-18: bei Fehler defensiv abbrechen — sonst wuerden wir die
			// Milestone-Notification potenziell doppelt versenden.
			log.Warn().Err(err).
				Str("framework_id", frameworkID).Int("threshold", threshold).
				Msg("milestone dedupe lookup failed — skipping notification")
			continue
		}
		if already > 0 {
			continue
		}
		// R1-W4A-N1: Die Entdopplung liest genau die Zeile, die Send
		// schreibt (CountCKFrameworkMilestoneNotifs ueber dedupeKey). Sie
		// unterdrueckt also nur, was auch wirklich geschrieben wurde — ein
		// Fehlschlag laesst den Meilenstein beim naechsten Lauf erneut zu.
		// Genau deshalb darf der Fehler hier nicht verschwinden.
		if err := notify.Send(ctx, s.db, orgID,
			fmt.Sprintf("%d %% Compliance-Meilenstein erreicht", threshold),
			fmt.Sprintf("%s hat %d %% Umsetzungsgrad erreicht.", fw.Name, threshold),
			"framework_milestone",
			dedupeKey,
		); err != nil {
			log.Error().Err(err).Str("org_id", orgID).
				Str("framework_id", frameworkID).Int("threshold", threshold).
				Msg("milestone notification NICHT geschrieben")
		}
	}
}

// FilterTISAXByProtectionLevel filters controls based on protection level.
// When protectionLevel != "very_high", controls with ControlID prefix "TISAX-15" are excluded.
func FilterTISAXByProtectionLevel(controls []Control, protectionLevel string) []Control {
	if protectionLevel == "very_high" {
		return controls
	}
	filtered := make([]Control, 0, len(controls))
	for _, c := range controls {
		if !strings.HasPrefix(c.ControlID, "TISAX-15") {
			filtered = append(filtered, c)
		}
	}
	return filtered
}

// BuildTISAXGapAnalysis constructs a TISAXGapAnalysis from a control slice.
func BuildTISAXGapAnalysis(frameworkID string, controls []Control) *TISAXGapAnalysis {
	analysis := &TISAXGapAnalysis{
		FrameworkID: frameworkID,
		TargetScore: 3,
	}
	for _, c := range controls {
		if c.MaturityScore < 3 {
			analysis.Gaps = append(analysis.Gaps, TISAXControlGap{
				Control:      c,
				MaturityGap:  3 - c.MaturityScore,
				CurrentScore: c.MaturityScore,
			})
		}
	}
	return analysis
}

// ComputeTISAXMaturity computes the TISAX maturity summary from a set of controls.
// Controls are grouped by Domain; per-domain stats (avg, total, fully_mature, color) are computed.
// Chapters are sorted by domain name for stable output.
func ComputeTISAXMaturity(controls []Control) *TISAXMaturitySummary {
	if len(controls) == 0 {
		return &TISAXMaturitySummary{
			AvgScore:         0.0,
			ByChapter:        []ChapterMaturity{},
			ReadinessPercent: 0.0,
		}
	}

	// Group by domain.
	type domainAcc struct {
		sum         int
		total       int
		fullyMature int
	}
	domainMap := make(map[string]*domainAcc)
	var totalSum, totalCount int
	for _, c := range controls {
		acc := domainMap[c.Domain]
		if acc == nil {
			acc = &domainAcc{}
			domainMap[c.Domain] = acc
		}
		acc.sum += c.MaturityScore
		acc.total++
		if c.MaturityScore == 3 {
			acc.fullyMature++
		}
		totalSum += c.MaturityScore
		totalCount++
	}

	// Sort domain names.
	domains := make([]string, 0, len(domainMap))
	for d := range domainMap {
		domains = append(domains, d)
	}
	sort.Strings(domains)

	chapters := make([]ChapterMaturity, 0, len(domains))
	for _, d := range domains {
		acc := domainMap[d]
		avg := float64(acc.sum) / float64(acc.total)
		color := "red"
		if avg >= 2.5 {
			color = "green"
		} else if avg >= 1.5 {
			color = "yellow"
		}
		chapters = append(chapters, ChapterMaturity{
			Domain:        d,
			AvgScore:      avg,
			TotalControls: acc.total,
			FullyMature:   acc.fullyMature,
			Color:         color,
		})
	}

	var avgScore float64
	if totalCount > 0 {
		avgScore = float64(totalSum) / float64(totalCount)
	}

	return &TISAXMaturitySummary{
		AvgScore:         avgScore,
		ByChapter:        chapters,
		ReadinessPercent: (avgScore / 3.0) * 100.0,
	}
}

// ListTISAXControls returns controls for a TISAX framework, filtered by protection level.
// When protectionLevel != "very_high", controls with ControlID prefix "TISAX-15" are excluded.
func (s *Service) ListTISAXControls(ctx context.Context, orgID, frameworkID, protectionLevel string) ([]Control, error) {
	controls, err := s.ListControls(ctx, orgID, frameworkID)
	if err != nil {
		return nil, fmt.Errorf("list tisax controls: %w", err)
	}
	return FilterTISAXByProtectionLevel(controls, protectionLevel), nil
}

// GetTISAXGapAnalysis returns TISAX controls that have not yet reached full maturity (score < 3).
func (s *Service) GetTISAXGapAnalysis(ctx context.Context, orgID, frameworkID string) (*TISAXGapAnalysis, error) {
	controls, err := s.ListControls(ctx, orgID, frameworkID)
	if err != nil {
		return nil, fmt.Errorf("get tisax gap analysis: %w", err)
	}
	return BuildTISAXGapAnalysis(frameworkID, controls), nil
}

// TisaxToISO27001Mappings is the static TISAX → ISO 27001:2022 control mapping table.
// All target IDs use 2022 Annex A numbering (A.5.x–A.8.x).
var TisaxToISO27001Mappings = map[string]string{
	// TISAX 1.x — Information Security Policies
	"TISAX-1.1.1": "A.5.1", "TISAX-1.1.2": "A.5.1", "TISAX-1.1.3": "A.5.2",
	// TISAX 2.x — Organization of Information Security
	"TISAX-2.1.1": "A.5.2", "TISAX-2.1.3": "A.5.8", "TISAX-2.1.4": "A.8.1",
	// TISAX 3.x — Human Resource Security
	"TISAX-3.1.1": "A.6.1", "TISAX-3.1.2": "A.6.3", "TISAX-3.1.3": "A.6.4", "TISAX-3.1.4": "A.6.5",
	// TISAX 4.x — Asset Management
	"TISAX-4.1.1": "A.5.9", "TISAX-4.1.2": "A.5.9", "TISAX-4.1.3": "A.5.12", "TISAX-4.1.4": "A.5.13", "TISAX-4.1.5": "A.7.10",
	// TISAX 5.x — Access Control
	"TISAX-5.1.1": "A.5.15", "TISAX-5.1.2": "A.5.16", "TISAX-5.1.3": "A.8.2", "TISAX-5.1.4": "A.8.5", "TISAX-5.1.5": "A.5.15",
	// TISAX 6.x — Cryptography
	"TISAX-6.1.1": "A.8.24", "TISAX-6.1.2": "A.8.24", "TISAX-6.1.3": "A.8.24",
	// TISAX 7.x — Physical and Environmental Security
	"TISAX-7.1.1": "A.7.1", "TISAX-7.1.2": "A.7.2", "TISAX-7.1.3": "A.7.8", "TISAX-7.1.4": "A.7.7",
	// TISAX 8.x — Operations Security
	"TISAX-8.1.2": "A.8.32", "TISAX-8.1.3": "A.8.7", "TISAX-8.1.4": "A.8.13", "TISAX-8.1.5": "A.8.15", "TISAX-8.1.6": "A.8.8",
	// TISAX 9.x — Communications Security
	"TISAX-9.1.1": "A.8.20", "TISAX-9.1.2": "A.5.14", "TISAX-9.1.3": "A.6.6",
	// TISAX 11.x — Supplier Relationships
	"TISAX-11.1.1": "A.5.19", "TISAX-11.1.2": "A.5.20", "TISAX-11.1.3": "A.5.22",
	// TISAX 12.x — Incident Management
	"TISAX-12.1.1": "A.5.24", "TISAX-12.1.2": "A.6.8", "TISAX-12.1.4": "A.5.27",
	// TISAX 13.x — Business Continuity Management
	"TISAX-13.1.1": "A.5.29", "TISAX-13.1.2": "A.5.29",
	// TISAX 14.x — Compliance
	"TISAX-14.1.1": "A.5.31", "TISAX-14.1.2": "A.5.36",
}

// SeedTISAXMappings idempotently seeds the static TISAX → ISO 27001 mappings into ck_framework_mappings.
// Returns nil if either framework is not yet enabled.
func (s *Service) SeedTISAXMappings(ctx context.Context, orgID string) error {
	tisaxFW, err := s.repo.FindFrameworkByName(ctx, orgID, "TISAX")
	if err != nil {
		return fmt.Errorf("find TISAX framework: %w", err)
	}
	if tisaxFW == nil {
		return nil // TISAX not enabled yet — skip silently
	}

	isoFW, err := s.repo.FindFrameworkByName(ctx, orgID, "ISO27001")
	if err != nil {
		return fmt.Errorf("find ISO27001 framework: %w", err)
	}
	if isoFW == nil {
		return nil // ISO27001 not enabled yet — skip silently
	}

	// Build lookup maps: controlID string → UUID string
	tisaxControls, err := s.repo.ListControls(ctx, orgID, tisaxFW.ID)
	if err != nil {
		return fmt.Errorf("list TISAX controls for seed: %w", err)
	}
	isoControls, err := s.repo.ListControls(ctx, orgID, isoFW.ID)
	if err != nil {
		return fmt.Errorf("list ISO27001 controls for seed: %w", err)
	}

	tisaxByControlID := make(map[string]string, len(tisaxControls))
	for _, c := range tisaxControls {
		tisaxByControlID[c.ControlID] = c.ID
	}
	isoByControlID := make(map[string]string, len(isoControls))
	for _, c := range isoControls {
		isoByControlID[c.ControlID] = c.ID
	}

	for tisaxID, isoID := range TisaxToISO27001Mappings {
		tisaxUUID, ok1 := tisaxByControlID[tisaxID]
		isoUUID, ok2 := isoByControlID[isoID]
		if !ok1 || !ok2 {
			continue // control not found in DB — skip silently
		}
		if _, err := s.repo.CreateMapping(ctx, orgID, tisaxUUID, isoUUID); err != nil {
			log.Warn().Err(err).Str("tisax", tisaxID).Str("iso", isoID).Msg("seed mapping failed")
		}
	}
	return nil
}

// GetTISAXCoverageByISO computes, for each TISAX control, whether the mapped ISO 27001 control is covered.
// A control is covered when its manual_status == "implemented" OR evidence_count >= 1.
func (s *Service) GetTISAXCoverageByISO(ctx context.Context, orgID, tisaxFrameworkID string) ([]MappingResult, error) {
	tisaxControls, err := s.ListControls(ctx, orgID, tisaxFrameworkID)
	if err != nil {
		return nil, fmt.Errorf("list TISAX controls: %w", err)
	}

	// Find ISO27001 framework — if not enabled, return all covered=false.
	isoFW, err := s.repo.FindFrameworkByName(ctx, orgID, "ISO27001")
	if err != nil {
		return nil, fmt.Errorf("find ISO27001 framework: %w", err)
	}

	var isoControls []Control
	var evidenceCounts map[string]int
	if isoFW != nil {
		isoControls, err = s.ListControls(ctx, orgID, isoFW.ID)
		if err != nil {
			return nil, fmt.Errorf("list ISO27001 controls: %w", err)
		}
		evidenceCounts, err = s.repo.CountEvidenceByControl(ctx, orgID, isoFW.ID)
		if err != nil {
			return nil, fmt.Errorf("count ISO27001 evidence: %w", err)
		}
	}

	// Build lookup: ISO control UUID → Control
	isoByUUID := make(map[string]Control, len(isoControls))
	for _, c := range isoControls {
		isoByUUID[c.ID] = c
	}

	// Load mappings for all TISAX control UUIDs.
	tisaxUUIDs := make([]string, 0, len(tisaxControls))
	for _, c := range tisaxControls {
		tisaxUUIDs = append(tisaxUUIDs, c.ID)
	}
	mappings, err := s.repo.GetMappingsBySourceControlIDs(ctx, orgID, tisaxUUIDs)
	if err != nil {
		return nil, fmt.Errorf("get framework mappings: %w", err)
	}

	results := make([]MappingResult, 0, len(tisaxControls))
	for _, tc := range tisaxControls {
		mr := MappingResult{
			TISAXControlID:    tc.ControlID,
			TISAXControlTitle: tc.Title,
		}

		if mapping, hasMapped := mappings[tc.ID]; hasMapped {
			if iso, hasISO := isoByUUID[mapping.TargetControlID]; hasISO {
				mr.ISOControlID = iso.ControlID
				mr.ISOControlTitle = iso.Title
				// Covered if implemented or has evidence.
				mr.Covered = iso.ManualStatus == "implemented" || evidenceCounts[iso.ID] >= 1
			}
		}

		results = append(results, mr)
	}
	return results, nil
}

// GetTISAXGapsAfterISO returns TISAX controls that are NOT covered by the mapped ISO 27001 control.
func (s *Service) GetTISAXGapsAfterISO(ctx context.Context, orgID, tisaxFrameworkID string) ([]Control, error) {
	results, err := s.GetTISAXCoverageByISO(ctx, orgID, tisaxFrameworkID)
	if err != nil {
		return nil, err
	}

	// Load all TISAX controls to return full Control objects.
	allControls, err := s.ListControls(ctx, orgID, tisaxFrameworkID)
	if err != nil {
		return nil, fmt.Errorf("list tisax controls for gap filter: %w", err)
	}
	controlByID := make(map[string]Control, len(allControls))
	for _, c := range allControls {
		controlByID[c.ControlID] = c
	}

	var gaps []Control
	for _, r := range results {
		if !r.Covered {
			if c, ok := controlByID[r.TISAXControlID]; ok {
				gaps = append(gaps, c)
			}
		}
	}
	return gaps, nil
}

// FindFrameworkByName returns a framework by name for an organisation, or nil if not found.
func (s *Service) FindFrameworkByName(ctx context.Context, orgID, name string) (*Framework, error) {
	return s.repo.FindFrameworkByName(ctx, orgID, name)
}

// ListFrameworkMappings returns all framework mappings for an organisation.
func (s *Service) ListFrameworkMappings(ctx context.Context, orgID string) ([]FrameworkMapping, error) {
	return s.repo.ListMappingsByOrg(ctx, orgID)
}

// DeleteFrameworkMapping removes a framework mapping by ID within an organisation.
func (s *Service) DeleteFrameworkMapping(ctx context.Context, orgID, mappingID string) error {
	return s.repo.DeleteMapping(ctx, orgID, mappingID)
}

// GetControl returns a single control by its UUID.
func (s *Service) GetControl(ctx context.Context, orgID, controlID string) (*Control, error) {
	c, err := s.repo.GetControl(ctx, orgID, controlID)
	if err != nil {
		return nil, fmt.Errorf("get control: %w", err)
	}
	// R1-KW-10: without this the detail response had no `status`; the control
	// page fell back to "Offen" while the framework list said "Umgesetzt".
	one := []Control{*c}
	if err := s.resolveControls(ctx, orgID, c.FrameworkID, one); err != nil {
		return nil, fmt.Errorf("get control: %w", err)
	}
	// FA-06: Die Detailansicht zeigt die Rechtsgrundlage; die Liste setzt sie
	// im Handler, das Detail lieferte regulation_source bisher nie aus.
	EnrichControlsWithNIS2Meta(one)
	return &one[0], nil
}

// SeedDORAMappings idempotently seeds the DORA ↔ ISO 27001 cross-framework mappings
// into ck_framework_control_mappings. S37-2.
func (s *Service) SeedDORAMappings(ctx context.Context, orgID string) error {
	doraFW, err := s.repo.FindFrameworkByName(ctx, orgID, "DORA")
	if err != nil {
		return fmt.Errorf("find DORA framework: %w", err)
	}
	if doraFW == nil {
		return nil // DORA not enabled yet — skip silently
	}

	isoFW, err := s.repo.FindFrameworkByName(ctx, orgID, "ISO27001")
	if err != nil {
		return fmt.Errorf("find ISO27001 framework: %w", err)
	}
	if isoFW == nil {
		return nil // ISO27001 not enabled yet — skip silently
	}

	DoraControls, err := s.repo.ListControls(ctx, orgID, doraFW.ID)
	if err != nil {
		return fmt.Errorf("list DORA controls for seed: %w", err)
	}
	isoControls, err := s.repo.ListControls(ctx, orgID, isoFW.ID)
	if err != nil {
		return fmt.Errorf("list ISO27001 controls for seed: %w", err)
	}

	doraByControlID := make(map[string]string, len(DoraControls))
	for _, c := range DoraControls {
		doraByControlID[c.ControlID] = c.ID
	}
	isoByControlID := make(map[string]string, len(isoControls))
	for _, c := range isoControls {
		isoByControlID[c.ControlID] = c.ID
	}

	// DoraISO27001Mapping maps DORA control IDs → comma-separated ISO 27001 Annex A IDs.
	// Expand comma-separated entries into individual mappings.
	for doraCode, isoRaw := range DoraISO27001Mapping {
		doraUUID, ok := doraByControlID[doraCode]
		if !ok {
			continue
		}
		for _, isoCode := range strings.Split(isoRaw, ",") {
			isoCode = strings.TrimSpace(isoCode)
			isoUUID, ok2 := isoByControlID[isoCode]
			if !ok2 {
				continue
			}
			if _, err := s.repo.CreateMapping(ctx, orgID, doraUUID, isoUUID); err != nil {
				log.Warn().Err(err).Str("dora", doraCode).Str("iso", isoCode).Msg("seed DORA mapping failed")
			}
		}
	}
	return nil
}
