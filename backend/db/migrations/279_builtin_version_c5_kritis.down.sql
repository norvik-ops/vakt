-- Bewusst kein Rückbau (R1-FA-04-V).
--
-- Nach dem Up lassen sich die hier gehobenen Zeilen nicht mehr von C5-/KRITIS-
-- Frameworks unterscheiden, die EnableFramework seitdem regulär mit
-- version = '2026' und is_builtin = TRUE angelegt hat. Ein Zurücksetzen auf
-- '1.0'/FALSE würde beide treffen und ReseedBuiltinControls für sie wieder
-- abschalten — also genau den Fehler zurückbringen, den 279 behebt.
-- Die Kontrollen selbst ändert 279 nicht; es gibt nichts wiederherzustellen.
SELECT 1;
