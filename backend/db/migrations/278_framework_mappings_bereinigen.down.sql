-- Migration 278 DOWN: bewusst no-op.
-- Die UP-Migration löscht nur Zeilen, die nie aufgelöst haben (BSI-Baustein-Ebene, nicht
-- existierende Kontroll-IDs) und benennt "AIACT" in "EUAIACT" um. Die gelöschten Zeilen
-- wiederherzustellen hieße, tote Verweise zurückzuschreiben; der alte Name "AIACT" löste nur
-- zufällig über LIKE '%aiact%' auf. Ein Rückweg hätte keinen fachlichen Nutzen.
SELECT 1;
