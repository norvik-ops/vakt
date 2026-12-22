# SSO, SCIM & SIEM — Setup-Guide

**Gilt ab:** v0.16.0, Ergänzungen ab v0.18.0 · **Stand:** v0.46.22  
**Tier:** SAML Pro · OIDC/Casdoor Pro · SCIM/SIEM Pro

> **Hinweis (2026-12-22): Grenzen des Anmelde-Wegs im Browser.** Diese Seite beschreibt, was der
> Code heute tut:
> - **SAML:** Die Anmeldeseite zeigt keinen SAML-Button. Ein vom IdP gestarteter Login (Kachel im
>   IdP-Portal) wird abgelehnt (`saml_assertion_invalid`), weil Vakt nur Antworten auf eine selbst
>   gestartete Anfrage annimmt. Der Einstieg `GET /api/v1/auth/saml/initiate` gibt JSON zurück,
>   keine Weiterleitung. Einen Anmelde-Weg per Klick gibt es damit derzeit nicht. Ohne Lizenz
>   leiten `saml/initiate` und `saml/acs` auf `/login?error=sso_unavailable` (früher 402).
> - **OIDC/Casdoor:** Der Browserweg ist vollständig (Abschnitt 1b). Ein automatischer Test
>   klickt ihn bei jeder Änderung am SSO-Code gegen einen echten Casdoor (v4.38.0) durch:
>   Chromium, frische Instanz. Das Cookie-Verhalten nach der Rückkehr vom IdP ist zusätzlich
>   einmalig in Firefox und WebKit geprüft. Nicht geprüft: Safari mit Tracking-Schutz (ITP),
>   Firefox mit strengem Tracking-Schutz und andere IdPs (Entra ID, Okta, Keycloak).
>   Der Login liest nur die Umgebungsvariablen `CASDOOR_*`; die in der Oberfläche gespeicherte
>   OIDC-Konfiguration wird beim Login noch nicht benutzt.
>
> SSO vor dem Produktivbetrieb mit einem Testkonto prüfen und den Passwort-Login für Admins
> behalten.

---

## Übersicht

| Feature | Tier | Endpunkt |
|---------|------|----------|
| SAML 2.0 SP (direkter IdP) | Pro | `/api/v1/auth/saml/*` |
| OIDC/Casdoor | Pro | Umgebungsvariablen `CASDOOR_*` (die Oberflächen-Konfiguration `/api/v1/admin/org/oidc-config` wirkt beim Login nicht, siehe 1b) |
| SCIM 2.0 Provisioning | Pro | `/api/v1/scim/v2/*` |
| SIEM Audit-Forwarder | Pro | konfigurierbar über Admin-Settings |

---

## 1. SAML 2.0 — Single Sign-On

Vakt agiert als **Service Provider (SP)** und validiert Assertions direkt — kein Casdoor-Sidecar nötig.  
Unterstützte IdPs: Azure Entra ID (Microsoft 365), Okta, OneLogin, Google Workspace.

### 1.1 AzureAD / Microsoft Entra ID

1. **Enterprise-App erstellen**
   - Azure Portal → **Entra ID** → **Enterprise Applications** → **New application** → **Create your own application**
   - Name: `Vakt`, wähle *"Integrate any other application you don't find in the gallery"*

2. **SAML konfigurieren**
   - App → **Single sign-on** → **SAML**
   - **Basic SAML Configuration:**
     - Identifier (Entity ID): `https://DEINE-DOMAIN/saml`
     - Reply URL (ACS URL): `https://DEINE-DOMAIN/api/v1/auth/saml/acs`
     - Sign on URL: leer lassen. `…/api/v1/auth/saml/initiate` eignet sich nicht, weil es JSON
       zurückgibt statt weiterzuleiten (siehe 1.5).

3. **IdP Metadata herunterladen**
   - Abschnitt *SAML Certificates* → **Federation Metadata XML** herunterladen

4. **In Vakt eintragen** (Admin → Einstellungen → Single Sign-On)
   - SP Entity ID: `https://DEINE-DOMAIN/saml`
   - ACS URL: `https://DEINE-DOMAIN/api/v1/auth/saml/acs`
   - IdP Metadata XML: Inhalt der heruntergeladenen Datei einfügen
   - **Speichern** — Vakt generiert automatisch ein SP-Zertifikat

5. **SP Zertifikat in Azure eintragen**
   - Vakt Admin → SSO-Einstellungen → *SP Zertifikat* kopieren
   - Azure → Enterprise App → SAML → *SAML Signing Certificate* → *Upload certificate* → PEM einfügen

6. **Test** — Nutzer über Azure-App zuweisen, dann Login testen

> **Attribute Mapping:** Vakt liest die E-Mail aus `email` oder dem Claim
> `http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress` und den Namen aus
> `displayName` oder dem Claim `http://schemas.xmlsoap.org/ws/2005/05/identity/claims/givenname`.
> Azure sendet `emailaddress` und `givenname` standardmäßig.

> **Pflicht: E-Mail-Attribut.** Der IdP muss die E-Mail als Attribut `email` (oder als Claim
> `http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress`) senden. Fehlt es, lehnt
> Vakt den Login mit `saml_missing_email` ab. Die NameID wird seit 2026-11-09 nicht mehr als
> E-Mail verwendet (GO-2026-6909: die SAML-Bibliothek prüft ihren Namespace nicht).
>
> **Bindung an die Organisation.** Direct-SAML meldet nur Konten an, die Mitglied der Organisation
> sind, deren IdP die Assertion signiert hat. Gehört die NameID oder die E-Mail einem Konto einer
> anderen Organisation, schlägt der Login mit `saml_provision_failed` fehl. Die
> NameID wird je Organisation gespeichert; dieselbe NameID in zwei Organisationen ergibt zwei
> getrennte Konten. Grenze: Eine E-Mail-Adresse gibt es instanzweit nur einmal. Existiert sie
> schon als Konto einer anderen Organisation, kann Direct-SAML dafür kein zweites Konto anlegen.

---

### 1.2 Okta

1. **App Integration erstellen**
   - Okta Admin → **Applications** → **Create App Integration** → **SAML 2.0**

2. **SAML Settings**
   - Single sign-on URL (ACS): `https://DEINE-DOMAIN/api/v1/auth/saml/acs`
   - Audience URI (Entity ID): `https://DEINE-DOMAIN/saml`
   - Attribute Statements:
     - `email` → `user.email`
     - `displayName` → `user.displayName`

3. **IdP Metadata**
   - App → **Sign On** → **View SAML setup instructions** → **Identity Provider metadata** (XML) kopieren

4. **In Vakt eintragen** wie oben beschrieben.

---

### 1.3 OneLogin

1. **App erstellen**
   - OneLogin Admin → **Applications** → **Add App** → nach "SAML Test Connector" suchen

2. **Configuration**
   - ACS URL: `https://DEINE-DOMAIN/api/v1/auth/saml/acs`
   - Recipient: `https://DEINE-DOMAIN/api/v1/auth/saml/acs`
   - Audience: `https://DEINE-DOMAIN/saml`
   - ACS URL Validator: `https://DEINE-DOMAIN/api/v1/auth/saml/acs`

3. **Metadata herunterladen** → **More Actions** → **SAML Metadata**

---

### 1.4 Google Workspace

1. **SAML-App einrichten**
   - Google Admin → **Apps** → **Web and mobile apps** → **Add app** → **Add custom SAML app**

2. **Service provider details**
   - ACS URL: `https://DEINE-DOMAIN/api/v1/auth/saml/acs`
   - Entity ID: `https://DEINE-DOMAIN/saml`

3. **Attribute mapping**
   - Primary email → `email`
   - First name → `displayName` (optional; Vakt liest `givenName`/`surname` nicht)

4. **IdP Metadata** → *Download Metadata* auf der "Google Identity Provider details"-Seite

---

### 1.5 SP-initiierter Login (deep link)

Der SP-initiierte Einstieg ist:
```
GET /api/v1/auth/saml/initiate
```
Er braucht kein Token; Vakt nimmt die Organisation der Instanz. Die Antwort ist JSON
`{ "redirect_url": "https://idp.example.com/...?SAMLRequest=..." }` und setzt ein kurzlebiges
Cookie, an das Vakt die Antwort des IdP bindet. Wer `redirect_url` im selben Browser öffnet,
wird nach der Anmeldung beim IdP an die ACS-URL zurückgeleitet und angemeldet.

Stand v0.46.22 ruft die Anmeldeseite diesen Einstieg nicht auf, und vom IdP gestartete Logins
ohne vorherige Anfrage lehnt Vakt ab (siehe Hinweis oben).

---

### 1.6 SP-Zertifikat erneuern

```
POST /api/v1/admin/org/saml-config/regenerate-cert
Authorization: Bearer <admin-paseto>
```

Nach Erneuerung muss das neue Zertifikat im IdP eingetragen werden.

---

### 1.7 IdP-Metadaten via URL importieren (ab v0.18.0)

Statt das XML manuell einzufügen, kann eine Metadata-URL übergeben werden:

```
POST /api/v1/admin/org/saml-config/fetch-metadata
Authorization: Bearer <admin-paseto>
Content-Type: application/json

{ "url": "https://idp.example.com/metadata" }
```

Gibt `{ "metadata": "<xml>..." }` zurück. Das XML kann dann im Settings-UI übernommen werden.  
Limit: 512 KB · Timeout: 10 s · Nur öffentliche IP-Adressen (SSRF-Schutz).

---

### 1.8 JIT-Provisioning (ab v0.18.0)

**Just-in-Time Provisioning** legt Nutzer automatisch an, wenn sie sich zum ersten Mal via SAML einloggen (Email aus der Assertion, Rolle `Viewer` (nur lesen), kein Passwort; höhere Rechte vergibt ein Admin danach). Kein manuelles Voranlegen per Invite nötig.

- Standard: **an**
- Toggle: Admin → Einstellungen → Zugang → SAML 2.0 → „Neue Nutzer bei SAML-Login automatisch anlegen"
- Bei deaktiviertem JIT: Login schlägt fehl mit Redirect `/login?error=saml_user_not_provisioned`

---

### 1.9 SAML-Fehlercodes (ab v0.18.0)

SAML-ACS-Fehler werden als Browser-Redirects zurückgegeben:

| Error-Param | Ursache |
|-------------|---------|
| `saml_assertion_invalid` | Assertion abgelaufen oder Signatur ungültig |
| `saml_missing_email` | IdP hat kein E-Mail-Attribut übermittelt (die NameID zählt nicht als E-Mail) |
| `saml_user_not_provisioned` | JIT deaktiviert, Nutzer nicht in Vakt vorhanden |
| `saml_provision_failed` | Interner Fehler beim Anlegen, oder NameID/E-Mail gehört einem Konto einer anderen Organisation |

---

## 1b. OIDC/Casdoor (Pro)

> Hinweis (2026-12-22): Der OIDC-Login ist seit diesem Release ein reiner Browserweg mit an den
> Browser gebundenem State. Wer von einer älteren Version kommt: Redirect-URI in Casdoor
> umstellen, siehe [Upgrade-Hinweise](../UPGRADE.md).

**Konfiguration per Umgebungsvariable.** Der OIDC-Login liest diese Werte aus der `.env`
(Übersicht: [Konfiguration](configuration.md)):

```env
CASDOOR_URL=https://auth.example.com
CASDOOR_CLIENT_ID=<Client-ID der Vakt-Anwendung in Casdoor>
CASDOOR_CLIENT_SECRET=<Client-Secret, nicht in Git>
# optional, Standard false:
CASDOOR_JIT_PROVISIONING=false
```

Danach `docker compose up -d` (die Werte werden beim Start gelesen). Die drei ersten Variablen
gelten nur zusammen: Fehlt eine, ist OIDC aus und das Log nennt beim Start die fehlende Variable.

**In Casdoor als Redirect-URI eintragen:**

```
<VAKT_FRONTEND_URL>/api/v1/auth/oidc/callback
```

**Ablauf.**

1. Die Anmeldeseite fragt `GET /api/v1/auth/sso/methods`. Nur bei `oidc: true` zeigt sie den
   Knopf „Mit SSO anmelden“. `oidc` ist true mit Pro-Lizenz (nicht abgelaufen), ohne
   Demo-Modus und mit vollständiger Konfiguration. Community sieht keinen Knopf.
2. Der Knopf führt auf `GET /api/v1/auth/oidc/initiate`. Vakt legt einen State an (10 Minuten
   gültig), setzt das Cookie `oidc_state` und leitet zu Casdoor weiter.
3. Casdoor schickt den Browser auf `GET /api/v1/auth/oidc/callback` zurück. Vakt prüft, dass
   der State zum Cookie dieses Browsers passt, und verbraucht ihn. Ein Link aus einem anderen
   Browser oder ein zweiter Aufruf mit demselben State wird abgelehnt.
4. Bei Erfolg setzt Vakt die Sitzungs-Cookies wie beim Passwort-Login und leitet auf
   `/auth/sso-complete`; die Seite lädt das Konto und öffnet das Dashboard. Kein Token steht in
   einer URL. Verlangt die Organisation TOTP, müssen auch SSO-Nutzer TOTP in Vakt einrichten;
   ohne Einrichtung bekommen sie `MFA_REQUIRED`. Mit Einrichtung gilt der SSO-Login als
   nachgewiesener zweiter Faktor, Vakt fragt danach kein TOTP ab. Ob Vakt der MFA des IdP
   vertraut, ist noch nicht entschieden (Backlog).

**Welche Konten sich anmelden dürfen.**

- Ein Konto wird über Subject **und** Issuer gefunden. Der Issuer ist `casdoor:<CASDOOR_URL>`.
  Dasselbe Subject eines anderen IdP trifft also nie ein fremdes Konto.
- Ohne Treffer sucht Vakt das Konto über die E-Mail. Verknüpft wird nur, wenn der IdP die
  E-Mail als bestätigt meldet. Ein Wechsel des IdP (neue `CASDOOR_URL`) verknüpft so neu und
  schreibt den Audit-Eintrag `sso_identity_relinked`.
- Das Konto muss aktiv und Mitglied der Organisation dieser Instanz sein.
- Unbekannte Nutzer legt Vakt nur mit `CASDOOR_JIT_PROVISIONING=true` an, als Viewer der
  Organisation dieser Instanz. Standard ist aus.
- Die Rolle eines bestehenden Kontos ändert der SSO-Login nicht.

**Fehlercodes.** Jeder Fehler endet als Weiterleitung auf `/login?error=<code>`. Die
Anmeldeseite zeigt dazu einen Text und entfernt den Parameter.

| Code | Ursache |
|------|---------|
| `sso_rate_limited` | Mehr als 60 Einstiege oder Rückwege je Minute und IP |
| `sso_unavailable` | Keine oder abgelaufene Pro-Lizenz, Demo-Modus, Konfiguration unvollständig, Redis nicht erreichbar |
| `sso_state_invalid` | State fehlt, passt nicht zum Cookie, ist verbraucht oder abgelaufen |
| `sso_cancelled` | Abbruch beim IdP |
| `sso_no_email` | Der IdP liefert keine E-Mail |
| `sso_account_inactive` | Konto deaktiviert oder nicht Mitglied der Organisation dieser Instanz |
| `sso_email_not_verified` | Konto per E-Mail gefunden, aber die E-Mail ist beim IdP nicht bestätigt |
| `sso_user_not_provisioned` | Unbekannter Nutzer, JIT aus |
| `sso_failed` | Alles andere, etwa Casdoor nicht erreichbar oder Token-Tausch fehlgeschlagen, oder das Konto ist schon an eine andere Identität desselben IdP gebunden |

**Oberflächen-Konfiguration wirkt beim Login noch nicht.** Unter *Admin → Einstellungen* gibt
es ein Formular „SSO / OIDC (Casdoor)“ (verschlüsselt mit `VAKT_SECRET_KEY` gespeichert). Der
Login liest diese Werte noch nicht, und sie blenden auch keinen Knopf mehr ein. Die zugehörige
API (`GET`/`PUT`/`DELETE /api/v1/admin/org/oidc-config`) speichert und liest nur diese Werte.
Bis das umgesetzt ist, die Konfiguration über die Umgebungsvariablen vornehmen.

---

## 2. SCIM 2.0 — Automatisches Provisioning (Pro)

SCIM ermöglicht automatisches Anlegen, Aktualisieren und Deaktivieren von Nutzern und Gruppen aus dem IdP.

**Base URL:** `https://DEINE-DOMAIN/api/v1/scim/v2`  
**Auth:** Bearer Token (SCIM-Token aus Admin-Einstellungen, getrennt von API-Keys)

### 2.1 SCIM Token erstellen

Die Oberfläche hat dafür keinen Bereich; das Token wird als Admin über die API erzeugt:

```
POST /api/v1/admin/scim/tokens
Content-Type: application/json

{ "name": "Okta Provisioning", "expires_in_days": 365 }
```

Die Anfrage braucht eine Admin-Sitzung (mit CSRF-Header, siehe [API-Referenz](api-reference.md#authentication)).
`expires_in_days: 0` heißt: läuft nicht ab. Die Antwort enthält das Feld `token` **genau einmal** —
danach ist es nicht mehr abrufbar, gespeichert wird nur sein Hash. Auflisten:
`GET /api/v1/admin/scim/tokens`, widerrufen: `DELETE /api/v1/admin/scim/tokens/:id`.

### 2.2 AzureAD SCIM-Setup

1. Enterprise App → **Provisioning** → **Automatic**
2. Tenant URL: `https://DEINE-DOMAIN/api/v1/scim/v2`
3. Secret Token: erzeugten SCIM-Token einfügen
4. **Test Connection** → **Save**
5. Provisioning Scope → **Sync only assigned users and groups**

**Attribute Mapping (automatisch übernommen):**
- `userName` ↔ `mail`
- `displayName` ↔ `displayName`
- `active` ↔ Kontostatus

### 2.3 Okta SCIM-Setup

1. App Integration → **Provisioning** → **Configure API Integration**
2. SCIM connector base URL: `https://DEINE-DOMAIN/api/v1/scim/v2`
3. Unique identifier field: `userName`
4. Authentication Mode: **HTTP Header**
5. Header: `Authorization: Bearer <SCIM-TOKEN>`

### 2.4 Unterstützte Operationen

| Operation | Endpunkt | Beschreibung |
|-----------|----------|--------------|
| List Users | `GET /Users` | Paginiert, Filter mit `?filter=userName+eq+"alice"` |
| Get User | `GET /Users/:id` | |
| Create User | `POST /Users` | Legt User + Org-Mitgliedschaft an |
| Update User | `PUT /Users/:id` | Vollständiges Update |
| Patch User | `PATCH /Users/:id` | Partial Update (active, displayName) |
| Deactivate | `PATCH /Users/:id` `{"active":false}` | Entfernt Org-Mitgliedschaft |
| Delete User | `DELETE /Users/:id` | |
| List Groups | `GET /Groups` | |
| Get Group | `GET /Groups/:id` | |
| Create Group | `POST /Groups` | Erzeugt Rolle/Gruppe in Vakt |
| Replace Group | `PUT /Groups/:id` | Vollständiges Update |
| Patch Group | `PATCH /Groups/:id` | Mitglieder hinzufügen/entfernen |
| Delete Group | `DELETE /Groups/:id` | |

### 2.5 ServiceProviderConfig

```
GET /api/v1/scim/v2/ServiceProviderConfig
```
Liefert JSON mit unterstützten Features (`filter`, `patch`, `bulk`).

---

## 3. SIEM Audit-Forwarder (Pro)

Vakt forwarded Audit-Log-Einträge automatisch alle 5 Minuten an ein SIEM.

**Unterstützte Adapter:**
- **Splunk HEC** (HTTP Event Collector)
- **Elasticsearch** (Bulk API)
- **Generic Webhook** (JSON Array, optional Bearer Token)

### 3.1 Splunk HEC Setup

1. Splunk → **Settings** → **Data Inputs** → **HTTP Event Collector** → **New Token**
2. Token kopieren
3. Vakt Admin → **Einstellungen** → **SIEM-Integration**:
   - Adapter: `Splunk HEC`
   - Endpunkt: `https://splunk.company.com:8088`
   - Token: HEC-Token einfügen
4. **Test-Event** senden → prüfen ob Event in Splunk erscheint

### 3.2 Elasticsearch Setup

1. Elasticsearch API-Key erstellen:
   ```bash
   POST /_security/api_key
   {"name": "vakt-siem", "role_descriptors": {"vakt-writer": {"cluster": ["monitor"], "index": [{"names": ["vakt-audit-*"], "privileges": ["create", "create_index"]}]}}}
   ```
2. Vakt Admin → SIEM-Integration:
   - Adapter: `Elasticsearch`
   - Endpunkt: `https://elastic.company.com:9200/vakt-audit-events/_bulk`
   - Token: `<id>:<api_key>` (Base64 wird intern erledigt)

### 3.3 Webhook Setup

Vakt sendet ein JSON Array mit Audit-Events an den konfigurierten Endpunkt:
```json
[
  {"event_type": "login", "actor": "user@example.com", "timestamp": "...", "ip": "..."},
  ...
]
```

Optional: Bearer Token für Authentifizierung.

### 3.4 Forwarding-Logik

- Worker-Job läuft alle **5 Minuten**
- Forwarded bis zu **100 Einträge pro Durchlauf** pro Org
- Markiert `forwarded_to_siem = NOW()` nach Erfolg
- Bei Fehler: keine Retry-Queue (Best-Effort; nächster Lauf versucht es erneut)
- **Test-Event** über Admin-UI sendet einen synthetischen Event ohne DB-Eintrag

---

## 4. Anmelde-Historie

SAML-Logins landen in der Anmelde-Historie (`login_history`), nicht im Audit-Log:
- `source: "saml_direct"`
- `result: "ok"` oder `"provision_failed"`

Abgelehnte Assertions (`saml_assertion_invalid`) werden nur im Server-Log vermerkt.
SCIM-Operationen schreiben derzeit keinen eigenen Audit-Log-Eintrag.

---

## 5. Troubleshooting

| Problem | Mögliche Ursache | Lösung |
|---------|-----------------|--------|
| SAML: "assertion validation failed" | Zertifikat-Mismatch oder abgelaufenes SP-Cert | Zertifikat in Vakt und IdP synchronisieren |
| SAML: "missing email claim" / `saml_missing_email` | IdP sendet nur die NameID, kein `email`-Attribut | Attribut `email` im Attribute Mapping des IdP ergänzen |
| SCIM: 401 Unauthorized | Token falsch oder widerrufen | Neues SCIM-Token erstellen |
| SCIM: User wird nicht angelegt | Filter-Syntax falsch | `?filter=userName+eq+"user%40example.com"` |
| SIEM: Kein Event in Splunk | HEC-Token oder Endpunkt falsch | Test-Event in Admin-UI senden und Splunk-HEC-Logs prüfen |

---

*Weitere Fragen? → [GitHub Issues](https://github.com/norvik-ops/vakt/issues) oder Community-Forum.*
