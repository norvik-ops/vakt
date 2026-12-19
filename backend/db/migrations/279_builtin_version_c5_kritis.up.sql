-- C5 und KRITIS: Bestandszeilen in ck_frameworks auf die eingebaute Version heben
-- (R1-FA-04-V, FA-04).
--
-- Bis 2026-12 fehlten C5 und KRITIS in policy.BuiltinVersion. EnableFramework
-- (service_frameworks.go) legte sie deshalb mit version = '1.0' und
-- is_builtin = FALSE an, obwohl die Kontrollen aus dem eingebauten Katalog kamen.
-- Folge: ReseedBuiltinControls (liest nur is_builtin = TRUE) hat diese
-- Frameworks beim Start nie nachgezogen, Textkorrekturen und neue Kontrollen
-- kamen dort nicht an, und die Oberfläche zeigte Version 1.0.
--
-- Eng eingegrenzt — eine Zeile wird nur angefasst, wenn sie nachweislich aus dem
-- eingebauten Katalog stammt:
--   * name exakt 'C5' bzw. 'KRITIS' (der Katalog-Schlüssel, UNIQUE(org_id, name)),
--   * is_builtin = FALSE und version = '1.0' (genau das, was EnableFramework
--     ohne BuiltinVersion-Eintrag schrieb),
--   * mindestens eine Kontrolle, und JEDE control_id gehört zum eingebauten
--     Katalog (C5: 174 IDs, KRITIS: 25 IDs, seit Repo-Beginn unverändert).
-- Ein vom Kunden per Plugin installiertes Framework namens "C5" mit eigenen
-- Kontroll-IDs trifft die letzte Bedingung nicht und bleibt unberührt.
--
-- Was danach passiert: Beim nächsten Start gleicht ReseedBuiltinControls die
-- Kontrollen ab. Es setzt nur title/description (ON CONFLICT DO UPDATE) und
-- fügt fehlende Katalog-Kontrollen ein; manual_status, not_applicable,
-- Owner, Nachweise usw. bleiben unberührt. Kunden können title/description
-- eingebauter Kontrollen nirgends ändern, es wird also nichts Eigenes
-- überschrieben.

UPDATE ck_frameworks f
   SET version = '2026', is_builtin = TRUE
 WHERE f.name = 'C5'
   AND f.is_builtin = FALSE
   AND f.version = '1.0'
   AND EXISTS (SELECT 1 FROM ck_controls c WHERE c.framework_id = f.id)
   AND NOT EXISTS (
     SELECT 1 FROM ck_controls c
      WHERE c.framework_id = f.id
        AND c.control_id NOT IN (
        'AM-01', 'AM-02', 'AM-03', 'AM-04', 'AM-05', 'AM-06', 'AM-07', 'AM-08', 'AM-09',
        'AM-10', 'AM-11', 'AM-12', 'BCM-01', 'BCM-02', 'BCM-03', 'BCM-04', 'COM-01', 'COM-02',
        'COM-03', 'COM-04', 'COS-01', 'COS-02', 'COS-03', 'COS-04', 'COS-05', 'COS-06',
        'COS-07', 'COS-08', 'CRY-01', 'CRY-02', 'CRY-03', 'CRY-04', 'CRY-05', 'CRY-06',
        'CRY-07', 'CRY-08', 'CRY-09', 'CRY-10', 'CRY-11', 'CRY-12', 'CRY-13', 'CRY-14',
        'CRY-15', 'CRY-16', 'CRY-17', 'CRY-18', 'CRY-19', 'DEV-01', 'DEV-02', 'DEV-03',
        'DEV-04', 'DEV-05', 'DEV-06', 'DEV-07', 'DEV-08', 'DEV-09', 'DEV-10', 'DEV-11',
        'DEV-12', 'DEV-13', 'DEV-14', 'DEV-15', 'GC-01', 'GC-02', 'GC-03', 'GC-04', 'GC-05',
        'GC-06', 'HR-01', 'HR-02', 'HR-03', 'HR-04', 'HR-05', 'HR-06', 'HR-07', 'HR-08',
        'IAM-01', 'IAM-02', 'IAM-03', 'IAM-04', 'IAM-05', 'IAM-06', 'IAM-07', 'IAM-08',
        'IAM-09', 'INQ-01', 'INQ-02', 'INQ-03', 'INQ-04', 'OIS-01', 'OIS-02', 'OIS-03',
        'OIS-04', 'OIS-05', 'OIS-06', 'OIS-07', 'OIS-08', 'OIS-09', 'OIS-10', 'OPS-01',
        'OPS-02', 'OPS-03', 'OPS-04', 'OPS-05', 'OPS-06', 'OPS-07', 'OPS-08', 'OPS-09',
        'OPS-10', 'OPS-11', 'OPS-12', 'OPS-13', 'OPS-14', 'OPS-15', 'OPS-16', 'OPS-17',
        'OPS-18', 'OPS-19', 'OPS-20', 'OPS-21', 'OPS-22', 'OPS-23', 'OPS-24', 'OPS-25',
        'OPS-26', 'OPS-27', 'OPS-28', 'OPS-29', 'OPS-30', 'OPS-31', 'OPS-32', 'OPS-33',
        'OPS-34', 'OPS-35', 'PI-01', 'PI-02', 'PI-03', 'PSS-01', 'PSS-02', 'PSS-03', 'PSS-04',
        'PSS-05', 'PSS-06', 'PSS-07', 'PSS-08', 'PSS-09', 'PSS-10', 'PSS-11', 'PSS-12',
        'PS-01', 'PS-02', 'PS-03', 'PS-04', 'PS-05', 'PS-06', 'PS-07', 'PS-08', 'SIM-01',
        'SIM-02', 'SIM-03', 'SIM-04', 'SIM-05', 'SIM-06', 'SP-01', 'SP-02', 'SP-03', 'SSO-01',
        'SSO-02', 'SSO-03', 'SSO-04', 'SSO-05', 'SSO-06', 'SSO-07', 'SSO-08'
        )
   );

UPDATE ck_frameworks f
   SET version = '2026', is_builtin = TRUE
 WHERE f.name = 'KRITIS'
   AND f.is_builtin = FALSE
   AND f.version = '1.0'
   AND EXISTS (SELECT 1 FROM ck_controls c WHERE c.framework_id = f.id)
   AND NOT EXISTS (
     SELECT 1 FROM ck_controls c
      WHERE c.framework_id = f.id
        AND c.control_id NOT IN (
        'DG.1', 'DG.2', 'DG.3', 'DG.4', 'DG.5', 'DG.6', 'DG.7', 'DG.8', 'DG.9', 'DG.10',
        'DG.11', 'DG.12', 'DG.13', 'DG.14', 'DG.15', 'DG.16', 'DG.18', 'DG.19', 'DG.20',
        'DG.21', 'DG.22', 'DG.23', 'DG.24', 'DG.25', 'DG.26'
        )
   );
