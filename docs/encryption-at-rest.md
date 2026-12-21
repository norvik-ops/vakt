# Verschlüsselung at-Rest

Vakt selbst verschlüsselt gespeicherte Geheimnisse mit AES-256-GCM und Schlüsseln, die
aus dem `VAKT_SECRET_KEY` abgeleitet werden (TOTP-Seeds, SSO-Client-Secrets, SMTP- und
LDAP-Passwörter, Zugangsdaten des Backup-Ziels, Webhook-Secrets). Die **rohe
Datenbank** — Compliance-Daten, Risiken, Audit-Logs — speichert PostgreSQL
standardmäßig **unverschlüsselt** auf dem Volume, ebenso liegen die Evidence-Dateien
unverschlüsselt im Volume `<projekt>_uploads_data`.

Diese Seite beschreibt die drei Wege, at-Rest-Verschlüsselung für deine Vakt-Instanz
herzustellen, geordnet nach Aufwand und Schutzwirkung.

---

## TL;DR — Was wir empfehlen

| Schutzziel | Empfehlung |
|------------|------------|
| Verlorene/gestohlene Hardware | **LUKS-Volume-Verschlüsselung** (Standard für DSGVO Art. 32) |
| Cloud-Hosting (AWS/Azure/GCP) | Cloud-Provider-eigene Volume-Verschlüsselung aktivieren |
| Einzelne hochsensible Spalten | Optional `pgcrypto` (Spalten-Level, bereits in Postgres enthalten) |

Für ISO 27001 / NIS2 reicht **eine** dieser Maßnahmen — sie wird als
TOM gemäß DSGVO Art. 32 dokumentiert (Vakt Comply → Framework "DSGVO-TOM",
Maßnahme TOM-10 „Verschlüsselung“).

---

## Variante 1 — LUKS (empfohlen für eigene Hardware)

LUKS verschlüsselt das gesamte Datenträger-Volume transparent. PostgreSQL
merkt nichts davon — und Vakt auch nicht. Das ist der DACH-Standard für
"Verschlüsselung at-Rest" im Sinne der DSGVO und des BSI-Grundschutz.

### Setup auf dem Vakt-Host

```bash
# Vor dem ersten docker compose up:
cryptsetup luksFormat /dev/sdX                     # neues, leeres Volume
cryptsetup open /dev/sdX vakt-data
mkfs.ext4 /dev/mapper/vakt-data
mkdir -p /var/lib/vakt
mount /dev/mapper/vakt-data /var/lib/vakt
echo "/dev/mapper/vakt-data /var/lib/vakt ext4 defaults 0 2" >> /etc/fstab
```

Dann die Docker-Compose-Volumes für Datenbank **und** Evidence-Dateien auf
`/var/lib/vakt` umbiegen (die Verzeichnisse vorher anlegen:
`mkdir -p /var/lib/vakt/postgres /var/lib/vakt/uploads`):

```yaml
# docker-compose.override.yml
volumes:
  postgres_data:
    driver: local
    driver_opts:
      type: none
      device: /var/lib/vakt/postgres
      o: bind
  uploads_data:
    driver: local
    driver_opts:
      type: none
      device: /var/lib/vakt/uploads
      o: bind
```

Das wirkt nur für Volumes, die es noch nicht gibt. Bei einer bestehenden Installation
erst ein Backup erstellen, dann umziehen. Einfachere Alternative: das ganze
Docker-Datenverzeichnis (`/var/lib/docker`) auf das LUKS-Volume legen.

### Beim Reboot

LUKS fragt beim Bootvorgang nach der Passphrase. Für **headless Server**
empfiehlt sich `crypttab` mit einem Keyfile oder die Anbindung an einen
externen Keyserver (Tang / Clevis für Network-Bound Disk Encryption).

---

## Variante 2 — Cloud-Provider-Volume-Encryption

Wenn Vakt in einer Cloud-VM läuft, aktiviere die provider-eigene
Verschlüsselung. Sie ist transparent, hat keinen Performance-Overhead
und ist im jeweiligen Compliance-Audit-Trail nachweisbar.

| Cloud | Mechanismus | Standard? |
|-------|-------------|-----------|
| **AWS** | EBS-Encryption mit KMS | Empfohlen, opt-in |
| **Azure** | Disk Encryption mit Azure Key Vault | Empfohlen, opt-in |
| **GCP** | CMEK (Customer-Managed Encryption Keys) | Standard-Encryption ist immer aktiv |
| **Hetzner / OVH** | Volume-Encryption beim Anlegen wählen | opt-in |
| **STRATO / IONOS** | Datacenter-Disk-Encryption (oft Standard) | DC-Standard |

Frage beim Provider explizit nach der **Key-Management-Policy** — wer hält die
Master-Keys, gibt es Rotation, gibt es Customer-Managed-Keys.

---

## Variante 3 — `pgcrypto` für sensible Spalten (optional)

`pgcrypto` ist eine Postgres-Extension, die symmetrische Verschlüsselung auf
Spalten-Ebene erlaubt. Anwendungsfall: einzelne, besonders sensible Felder
in eigenen Tabellen verschlüsseln, **ohne** den gesamten Server umzustellen.

```sql
CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- Verschlüsselung beim INSERT:
INSERT INTO sensitive_table (name, encrypted_data)
VALUES ('row1', pgp_sym_encrypt('Klartext', current_setting('app.pgcrypto_key')));

-- Entschlüsselung beim SELECT:
SELECT name, pgp_sym_decrypt(encrypted_data::bytea, current_setting('app.pgcrypto_key'))
FROM sensitive_table;
```

> **Hinweis:** Vakt nutzt `pgcrypto` nicht von sich aus und liest keine
> pgcrypto-verschlüsselten Spalten. Die Tabellen von Vakt selbst lassen sich damit
> **nicht** verschlüsseln, ohne dass die Anwendung bricht. Für die Daten von Vakt ist
> deshalb Variante 1 oder 2 der Weg; `pgcrypto` deckt die Anforderung
> „Datenbank verschlüsselt“ für Vakt nicht ab.

---

## Was Vakt **immer** schon verschlüsselt (zusätzlich, nicht statt)

| Datentyp | Verfahren | Wo |
|----------|-----------|----|
| TOTP-Secrets | AES-256-GCM | `totp_secrets.secret` |
| TOTP-Backup-Codes | bcrypt (Hash) | `totp_secrets.backup_codes` |
| SSO-Client-Secrets (OIDC) | AES-256-GCM | `org_oidc_configs.client_secret_enc` |
| SAML-SP-Schlüssel | AES-256-GCM | `org_saml_configs.key_pem` |
| SMTP-/LDAP-Passwort, Backup-Passphrase und -Ziel | AES-256-GCM | `organizations.*_enc` |
| Webhook-Secrets | AES-256-GCM | `webhooks.secret` |
| Altdaten des archivierten Vakt Vault | AES-256-GCM | `so_secrets.encrypted_value` |
| API-Keys (Lookup) | SHA-256 (Hash) | `api_keys` |
| Refresh-Token | SHA-256 (Hash) | `refresh_sessions.token_hash` |
| Passwörter | bcrypt (cost 12) | `users.password_hash` |

Der Master-Schlüssel (`VAKT_SECRET_KEY`) wird über die Umgebung bzw. als Datei
(`VAKT_SECRET_KEY_FILE`, im Compose-Stack als Docker-Secret) an die App gereicht —
niemals in der Datenbank gespeichert. Bei einem kompromittierten Datenbank-Dump ohne
den Key bleiben die verschlüsselten Werte oben geschützt; die gehashten Werte
lassen sich nicht zurückrechnen.

---

## Installations-Checklist (DSGVO Art. 32)

Vor dem Go-Live bestätigen:

- [ ] Variante 1 (LUKS) oder 2 (Cloud-Volume) ist für Datenbank und Evidence-Dateien aktiv
- [ ] `VAKT_SECRET_KEY` wurde mit `openssl rand -hex 32` generiert
- [ ] `VAKT_SECRET_KEY` liegt **nicht** im Git und nicht im Image. Im Backup-Archiv von
      `scripts/backup.sh` liegt er nur passphrase-verschlüsselt (`secret.key.enc`); die
      Backup-Passphrase wird getrennt vom Archiv aufbewahrt
- [ ] Datenbank-Backups sind verschlüsselt (`scripts/backup.sh` macht das automatisch)
- [ ] TOM-Eintrag in Vakt Comply (Framework "DSGVO-TOM" → TOM-10 „Verschlüsselung“)

---

## Verifikation

```bash
# LUKS aktiv?
lsblk -o NAME,FSTYPE,MOUNTPOINT
# → erwartet "crypto_LUKS" auf dem Datenträger

# Cloud-Volume verschlüsselt?
# AWS:
aws ec2 describe-volumes --volume-ids vol-xxx --query 'Volumes[0].Encrypted'
# Azure:
az disk show --name xxx --query "encryption.type"

# pgcrypto installiert?
docker compose exec postgres psql -U vakt -c "\dx" | grep pgcrypto
```
