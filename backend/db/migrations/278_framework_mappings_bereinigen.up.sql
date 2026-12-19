-- Migration 278: Framework-Querverweise in Bestandsdatenbanken bereinigen.
--
-- Warum: Die globalen Mappings werden mit ON CONFLICT DO NOTHING geschrieben. Korrigierte
-- Seed-Listen (policy/service_framework_mappings.go, service_frameworks.go) ersetzen alte Zeilen
-- deshalb nicht — tote Paare bleiben in bestehenden Instanzen liegen. Diese Migration löscht sie.
--
-- Was gelöscht wird:
--   1. BSI-Verweise auf Baustein-Ebene (BSI-ORP.1, BSI-OPS.1.1.2, …). ck_controls enthält nur
--      Anforderungen (BSI-ORP.1.A1); GetMappingsForControl joint exakt auf control_id, diese
--      Zeilen lösen nie auf. Muster: "BSI-" + Großbuchstaben + beliebig viele ".<Zahl>"-Glieder
--      ohne ".A<n>"-Endung. (Nur ein optionales Zahlenglied würde BSI-OPS.1.1.2 übersehen.)
--      Gilt für ck_framework_control_mappings und ck_control_prerequisites.
--   2. ISO 27017 "27017-9.4.1" und ISO 42001 "42001-9.3": IDs, die es in Vakt nicht gibt.
--   3. Framework-Name "AIACT" wird zu "EUAIACT" (der Name, unter dem das Framework aktiviert
--      wird). Hat eine Zeile schon ein EUAIACT-Gegenstück, wird die AIACT-Zeile gelöscht.
--
-- Was NICHT passiert: Korrigierte Paare werden hier nicht eingefügt. Sie kommen über die
-- Seeder in die Tabelle (beim Start bzw. beim Aktivieren eines Frameworks).
-- Org-Daten, Nachweise und ck_controls bleiben unberührt; beide Tabellen sind globale
-- Referenzdaten ohne org_id.

-- 1a. Baustein-Ebene, Mapping-Tabelle
DELETE FROM ck_framework_control_mappings
WHERE (source_framework = 'BSI' AND source_control_code ~ '^BSI-[A-Z]+(\.[0-9]+)+$')
   OR (target_framework = 'BSI' AND target_control_code ~ '^BSI-[A-Z]+(\.[0-9]+)+$');

-- 1b. Baustein-Ebene, Voraussetzungsketten
DELETE FROM ck_control_prerequisites
WHERE (control_framework = 'BSI' AND control_code ~ '^BSI-[A-Z]+(\.[0-9]+)+$')
   OR (prerequisite_framework = 'BSI' AND prerequisite_code ~ '^BSI-[A-Z]+(\.[0-9]+)+$');

-- 2. Nicht existierende Einzel-IDs
DELETE FROM ck_framework_control_mappings
WHERE (source_framework = 'ISO27017' AND source_control_code = '27017-9.4.1')
   OR (target_framework = 'ISO27017' AND target_control_code = '27017-9.4.1')
   OR (source_framework = 'ISO42001' AND source_control_code = '42001-9.3')
   OR (target_framework = 'ISO42001' AND target_control_code = '42001-9.3');

-- 3. AIACT → EUAIACT, ohne den UNIQUE-Schlüssel zu verletzen
DELETE FROM ck_framework_control_mappings a
USING ck_framework_control_mappings b
WHERE a.source_framework = 'AIACT'
  AND b.source_framework = 'EUAIACT'
  AND b.source_control_code = a.source_control_code
  AND b.target_framework = a.target_framework
  AND b.target_control_code = a.target_control_code;

UPDATE ck_framework_control_mappings
SET source_framework = 'EUAIACT'
WHERE source_framework = 'AIACT';

DELETE FROM ck_framework_control_mappings a
USING ck_framework_control_mappings b
WHERE a.target_framework = 'AIACT'
  AND b.target_framework = 'EUAIACT'
  AND b.target_control_code = a.target_control_code
  AND b.source_framework = a.source_framework
  AND b.source_control_code = a.source_control_code;

UPDATE ck_framework_control_mappings
SET target_framework = 'EUAIACT'
WHERE target_framework = 'AIACT';
