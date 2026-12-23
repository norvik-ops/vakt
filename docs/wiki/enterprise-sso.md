# SSO, SCIM & SIEM — Setup-Guide

**Gilt ab:** v0.16.0, Ergänzungen ab v0.18.0 · **Stand:** v0.46.22  
**Tier:** SAML Pro · OIDC/Casdoor Pro · SCIM/SIEM Pro

> **Hinweis (2026-12-22): Grenzen des Anmelde-Wegs im Browser.** Diese Seite beschreibt, was der
> Code heute tut:
> - **SAML:** Hinweis (2026-12-23): Die Anmeldeseite zeigt „Mit SAML anmelden“, sobald Direkt-SAML
>   aktiv und ladbar ist (Abschnitt 1.5). Der Weg ist ein reiner Browserweg mit Weiterleitungen,
>   ohne JSON. **SAML braucht HTTPS** (Abschnitt 1.0). Ein vom IdP gestarteter Login (Kachel im
>   IdP-Portal) wird weiter abgelehnt (`saml_assertion_invalid`), weil Vakt nur Antworten auf eine
>   selbst gestartete Anfrage annimmt. Ohne Lizenz leiten `saml/initiate` und `saml/acs` auf
>   `/login?error=sso_unavailable`.
> - **OIDC/Casdoor:** Der Browserweg ist vollständig (Abschnitt 1b). Ein automatischer Test
>   klickt ihn bei jeder Änderung am SSO-Code gegen einen echten Casdoor (v4.38.0) durch:
>   Chromium, frische Instanz. Das Cookie-Verhalten nach der Rückkehr vom IdP ist zusätzlich
>   einmalig in Firefox und WebKit geprüft. Nicht geprüft: Safari mit Tracking-Schutz (ITP),
>   Firefox mit strengem Tracking-Schutz und andere IdPs (Entra ID, Okta, Keycloak).
>   OIDC lässt sich per Umgebungsvariable `CASDOOR_*` oder in der Oberfläche einrichten. Ist die
>   Oberflächen-Konfiguration aktiv, hat sie Vorrang (Abschnitt 1b).
>
> SSO vor dem Produktivbetrieb mit einem Testkonto prüfen und den Passwort-Login für Admins
> behalten.

---

## Übersicht

| Feature | Tier | Endpunkt |
|---------|------|----------|
| SAML 2.0 SP (direkter IdP) | Pro | `/api/v1/auth/saml/*` |
| OIDC/Casdoor | Pro | Umgebungsvariablen `CASDOOR_*` oder Oberfläche (`/api/v1/admin/org/oidc-config`, hat Vorrang, siehe 1b) |
| SCIM 2.0 Provisioning | Pro | `/api/v1/scim/v2/*` |
| SIEM Audit-Forwarder | Pro | konfigurierbar über Admin-Settings |

---

## 1. SAML 2.0 — Single Sign-On

Vakt agiert als **Service Provider (SP)** und validiert Assertions direkt — kein Casdoor-Sidecar nötig.  
Unterstützte IdPs: Azure Entra ID (Microsoft 365), Okta, OneLogin, Google Workspace, Casdoor.

### 1.0 Voraussetzungen

- **HTTPS ist Pflicht.** Vakt bindet die Antwort des IdP an ein Cookie (`saml_req_id`). Der IdP
  schickt den Browser per `POST` von seiner Domain zurück; dafür muss das Cookie `SameSite=None`
  sein, und Browser nehmen ein solches Cookie nur mit `Secure` an. Vakt setzt `Secure` deshalb
  immer. Über reines HTTP (außer `localhost`) verwirft der Browser das Cookie, und der Login endet
  mit `saml_assertion_invalid`.
- **Genau eine Audience.** Die Antwort des IdP muss als Audience die **SP Entity ID** aus Vakt
  tragen, und nur diese. Vakt liest je Audience-Block nur einen Eintrag (der letzte gewinnt).
  Ein IdP, der mehrere Audiences in einen Block schreibt, wird deshalb abgelehnt
  (`saml_assertion_invalid`), sobald die Entity ID nicht der letzte Eintrag ist.
- **Persistente NameID nötig.** Vakt bindet ein Konto an die NameID der Antwort. Eine NameID, die
  sich bei jedem Login ändert (Format `transient`), führt ab dem zweiten Login zu
  `saml_provision_failed`. Vakt fragt das Format `unspecified` an; der IdP muss eine stabile
  Kennung senden. **Empfohlen: `persistent`** (eine feste, vom IdP vergebene Kennung). E-Mail oder
  Benutzername als NameID nur, wenn Nutzer dieses Feld im IdP nicht selbst ändern können — sonst
  kann ein Nutzer seine NameID auf die eines anderen setzen. Entra ID, Okta, Keycloak und Casdoor
  senden in der Standardeinstellung eine stabile Kennung, bei AD FS die Claim-Regel prüfen.
- **Bindung an Direkt-SAML.** Ein Konto, das an Direkt-SAML gebunden ist, übernimmt ein OIDC-Login
  nicht per E-Mail (Schutz vor Kontoübernahme). Ein Werkzeug, das diese
  Bindung löst, gibt es derzeit nicht; wer von Direkt-SAML zu OIDC wechselt, braucht dafür Hilfe
  vom Betreiber (Backlog).
- **Kein Casdoor-SAML-Proxy mehr.** Den Weg `POST /api/v1/auth/saml/callback` gibt es seit
  2026-12-23 nicht mehr (Casdoor v4.38.0 hat den Endpunkt `POST /api/saml/login` nicht, den er
  brauchte). SAML läuft nur direkt; Casdoor kann der IdP sein (1.5a). Konten aus dem Proxy
  (`oidc_provider = 'saml'`) übernimmt Direkt-SAML nur bei gleichem Subject und gleicher E-Mail,
  sonst `saml_provision_failed`; Anleitung in `docs/UPGRADE.md`.
- **SP-Metadaten** (`GET /api/v1/auth/saml/metadata`) gibt es nur mit aktiver
  Direkt-SAML-Konfiguration; sonst 404 `AUTH_SAML_NOT_CONFIGURED`, bei einem Lesefehler 503
  `AUTH_SAML_UNAVAILABLE`.
- **Lizenz** mit SAML (Pro), kein Demo-Modus.

### 1.1 AzureAD / Microsoft Entra ID

1. **Enterprise-App erstellen**
   - Azure Portal → **Entra ID** → **Enterprise Applications** → **New application** → **Create your own application**
   - Name: `Vakt`, wähle *"Integrate any other application you don't find in the gallery"*

2. **SAML konfigurieren**
   - App → **Single sign-on** → **SAML**
   - **Basic SAML Configuration:**
     - Identifier (Entity ID): `https://DEINE-DOMAIN/saml`
     - Reply URL (ACS URL): `https://DEINE-DOMAIN/api/v1/auth/saml/acs`
     - Sign on URL: `https://DEINE-DOMAIN/api/v1/auth/saml/initiate` (optional; leitet auf den
       IdP weiter, siehe 1.5).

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

> **Attribute Mapping:** Vakt liest die E-Mail aus `email`, `mail`, dem Claim
> `http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress` oder der OID
> `urn:oid:0.9.2342.19200300.100.1.3`, ohne Rücksicht auf Groß- und Kleinschreibung (Casdoor
> sendet `Email`). Es zählt nur der Attribut-Name, nicht der `FriendlyName`. Tragen mehrere dieser
> Attribute verschiedene Werte, lehnt Vakt den Login ab (`saml_assertion_invalid`), statt einen
> auszuwählen. Den Namen liest Vakt aus `displayName` oder dem Claim
> `http://schemas.xmlsoap.org/ws/2005/05/identity/claims/givenname`.
> Azure sendet `emailaddress` und `givenname` standardmäßig.

> **Pflicht: E-Mail-Attribut.** Der IdP muss die E-Mail in einem der oben genannten Attribute
> senden. Fehlt es, lehnt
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

### 1.5 Anmelden mit „Mit SAML anmelden“

Hinweis (2026-12-23): Seit diesem Release ist SAML ein Browserweg mit Knopf auf der Anmeldeseite.

Die Anmeldeseite zeigt den Knopf, wenn Direkt-SAML gespeichert, **aktiv** und ladbar ist
(SP-Schlüssel entschlüsselbar, IdP-Metadaten lesbar) und die Lizenz SAML enthält. Der Knopf
verlinkt auf den Einstieg:
```
GET /api/v1/auth/saml/initiate
```
Der Ablauf:

1. Der Einstieg leitet mit `302` zum IdP weiter und setzt ein kurzlebiges Cookie `saml_req_id`
   (10 Minuten), an das Vakt die Antwort bindet.
2. Nach der Anmeldung schickt der IdP den Browser per `POST` an die ACS-URL zurück.
3. Vakt prüft das Cookie, verbraucht die Anfrage einmalig (Redis), prüft Signatur, Audience und
   `InResponseTo`, setzt die Sitzungs-Cookies und leitet auf `/auth/sso-complete` weiter.

Dieselbe Antwort ein zweites Mal wird abgelehnt (`saml_assertion_invalid`), auch mit dem
Original-Cookie. Ist Redis nicht erreichbar, lehnt die ACS ab (`sso_unavailable`). Vom IdP
gestartete Logins ohne vorherige Anfrage lehnt Vakt ab (ADR-0036). Jeder Fehler ist eine
Weiterleitung auf `/login?error=<code>` (Tabelle 1.9). SAML-Sitzungen gelten wie OIDC als
MFA-geprüft (`mfa = true`): die Zwei-Faktor-Prüfung liegt beim IdP.

Brechende Änderung: Der Einstieg gab früher JSON `{redirect_url}` zurück, die ACS JSON mit
Tokens. Die ACS fällt ohne Direkt-SAML-Konfiguration auch nicht mehr auf den Casdoor-Proxy
zurück; den Proxy-Weg `POST /api/v1/auth/saml/callback` gibt es nicht mehr.

### 1.5a Casdoor als SAML-IdP

1. In Casdoor eine eigene Anwendung für SAML anlegen (nicht die OIDC-Anwendung mitbenutzen) und
   ihr ein Zertifikat zuweisen.
2. Unter **Redirect URLs** **genau eine** URL eintragen: die **SP Entity ID** aus Vakt. Casdoor
   schreibt jede Redirect-URL zusätzlich als Audience in die Antwort; mit mehr als einer lehnt
   Vakt ab (1.0). Die ACS-URL muss auf demselben Host und Schema liegen.
3. Metadaten: `https://CASDOOR/api/saml/metadata?application=admin/<anwendung>` — in Vakt
   einfügen. Die Standard-Attribute (`Email`, `DisplayName`) passen ohne Anpassung.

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

**Just-in-Time Provisioning** legt Nutzer automatisch an, wenn sie sich zum ersten Mal via SAML einloggen (Email aus der Assertion, Rolle `Viewer` (nur lesen), kein Passwort; höhere Rechte vergibt ein Admin danach). Kein manuelles Voranlegen per Invite nötig. Hat die Person eine offene Einladung, gilt deren Rolle statt Viewer, auch bei JIT aus (Abschnitt 1c).

- Standard: **an**
- Toggle: Admin → Einstellungen → Zugang → SAML 2.0 → „Neue Nutzer bei SAML-Login automatisch anlegen"
- Bei deaktiviertem JIT: Login schlägt fehl mit Redirect `/login?error=saml_user_not_provisioned`

---

### 1.9 SAML-Fehlercodes (ab v0.18.0)

SAML-ACS-Fehler werden als Browser-Redirects zurückgegeben:

| Error-Param | Ursache |
|-------------|---------|
| `saml_assertion_invalid` | Signatur ungültig, Assertion abgelaufen, fremde Audience, `InResponseTo` passt nicht, Antwort schon verbraucht, mehrere E-Mail-Attribute mit verschiedenen Werten, oder kein bzw. manipuliertes Cookie `saml_req_id` (vom IdP gestartet, anderer Browser, HTTP statt HTTPS) |
| `saml_missing_email` | IdP hat kein E-Mail-Attribut übermittelt (die NameID zählt nicht als E-Mail) |
| `saml_user_not_provisioned` | JIT deaktiviert, Nutzer nicht in Vakt vorhanden und ohne gültige Einladung |
| `saml_provision_failed` | Interner Fehler beim Anlegen, NameID/E-Mail gehört einem Konto einer anderen Organisation, oder das Konto mit dieser E-Mail ist schon an eine andere NameID dieses IdP gebunden |
| `sso_cancelled` | Der IdP hat die Anmeldung abgelehnt oder der Nutzer hat abgebrochen (Status ungleich `Success`, an die Anfrage gebunden) |
| `sso_account_inactive` | Das Vakt-Konto ist deaktiviert |
| `sso_unavailable` | Keine Lizenz mit SAML, Demo-Modus, SAML nicht konfiguriert, nicht aktiv oder nicht ladbar, oder Redis nicht erreichbar |
| `sso_rate_limited` | Mehr als 60 Aufrufe je Minute und IP |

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

- Ein Konto wird über Subject **und** Issuer gefunden. Der Issuer ist `casdoor:<Casdoor-URL>` der gerade gültigen Quelle.
  Dasselbe Subject eines anderen IdP trifft also nie ein fremdes Konto.
- Ohne Treffer sucht Vakt das Konto über die E-Mail. Verknüpft wird nur, wenn der IdP die
  E-Mail als bestätigt meldet. Ein Wechsel des IdP (neue `CASDOOR_URL`) verknüpft so neu und
  schreibt den Audit-Eintrag `sso_identity_relinked`.
- Das Konto muss aktiv und Mitglied der Organisation dieser Instanz sein.
- Hat ein unbekannter Nutzer eine offene Einladung, nimmt der SSO-Login sie an, auch bei JIT
  aus (Abschnitt 1c). Seine Rolle kommt aus der Einladung.
- Unbekannte Nutzer ohne Einladung legt Vakt nur mit JIT an (`CASDOOR_JIT_PROVISIONING=true` bzw. Schalter der Oberfläche), als
  Viewer der Organisation dieser Instanz. Standard ist aus.
- Die Rolle eines bestehenden Kontos ändert der SSO-Login nicht.

**Fehlercodes.** Jeder Fehler endet als Weiterleitung auf `/login?error=<code>`. Die
Anmeldeseite zeigt dazu einen Text und entfernt den Parameter.

| Code | Ursache |
|------|---------|
| `sso_rate_limited` | Mehr als 60 Einstiege oder Rückwege je Minute und IP |
| `sso_unavailable` | Keine oder abgelaufene Pro-Lizenz, Demo-Modus, Konfiguration unvollständig, Oberflächen-Konfiguration unlesbar, Redis nicht erreichbar |
| `sso_state_invalid` | State fehlt, passt nicht zum Cookie, ist verbraucht oder abgelaufen |
| `sso_cancelled` | Abbruch beim IdP |
| `sso_no_email` | Der IdP liefert keine E-Mail |
| `sso_account_inactive` | Konto deaktiviert oder nicht Mitglied der Organisation dieser Instanz |
| `sso_email_not_verified` | Konto per E-Mail gefunden oder offene Einladung vorhanden, aber die E-Mail ist beim IdP nicht bestätigt |
| `sso_user_not_provisioned` | Unbekannter Nutzer ohne gültige Einladung, JIT aus |
| `sso_failed` | Alles andere, etwa Casdoor nicht erreichbar oder Token-Tausch fehlgeschlagen, oder das Konto ist schon an eine andere Identität desselben IdP gebunden |

**Konfiguration in der Oberfläche.**

> Hinweis (2026-12-23): neu in diesem Release. Vorher speicherte das Formular nur, der Login las
> nur `CASDOOR_*`.

Unter *Einstellungen → Zugriff & SSO → SSO / OIDC (Casdoor)* trägt ein Admin Casdoor-URL,
Client-ID und Client-Secret ein. Das Formular zeigt die Redirect-URI zum Eintragen in Casdoor
und hat einen eigenen Schalter für JIT (Standard aus). Das Secret wird mit `VAKT_SECRET_KEY`
verschlüsselt gespeichert und nie wieder angezeigt; ein leeres Feld lässt es unverändert. Ausnahme: Nach einer Änderung der Casdoor-URL muss das Secret neu eingegeben werden, auch bei deaktivierter Konfiguration; Vakt gibt ein gespeichertes Secret nie an eine andere URL weiter (`oidc_secret_required`).

- **Vorrang ohne Mischung.** Ist die Oberflächen-Konfiguration aktiv, nutzt der Login sie
  vollständig, auch ihren JIT-Schalter. `CASDOOR_*` gilt nur, wenn sie fehlt oder deaktiviert
  ist. Felder aus beiden Quellen werden nie gemischt. Das Formular zeigt, welche Quelle gerade
  gilt und ob `CASDOOR_*` gesetzt ist.
- **Erneute Bestätigung bei jedem Speichern.** Jede Änderung, auch Aktivieren und
  Deaktivieren, verlangt eine erneute Bestätigung. Ein Konto mit Passwort bestätigt mit dem
  aktuellen Passwort; ein TOTP-Code ersetzt es nicht. Ein Admin ohne Passwort (nur SSO)
  bestätigt mit einem TOTP-Code. Das TOTP muss vor der aktuellen Anmeldung eingerichtet sein:
  Wer es gerade erst eingerichtet hat, meldet sich einmal ab und wieder an
  (`reauth_relogin_required`). Sonst könnte eine gestohlene Sitzung ein eigenes TOTP einrichten
  und damit bestätigen. Fehlversuche zählen in die Login-Sperre (10 je IP und E-Mail,
  15 Minuten).
- **Protokoll und Mail.** Jede gespeicherte Änderung schreibt den Audit-Eintrag
  `oidc_config_updated` (geänderte Felder, alte und neue Version, ohne Secret) und schickt allen
  aktiven Admins eine Mail. Scheitert der Versand, bleibt die Änderung gespeichert; das Log nennt
  den Fehler. Speichern ohne Änderung schreibt nichts.
- **Laufende Logins.** Jede Änderung erhöht eine Version. Ein Login, der vor der Änderung
  begonnen hat, endet mit `sso_state_invalid`, bevor Vakt Casdoor nach einem Token fragt.
- **Deaktivieren.** Das Formular sagt vorher, was danach gilt: die Konfiguration aus
  `CASDOOR_*` (mit URL) oder „SSO per OIDC aus“.
- **Unlesbares Secret** (etwa nach einem Wechsel von `VAKT_SECRET_KEY`): Der Knopf verschwindet,
  der Login endet mit `sso_unavailable`, und das Log nennt die Organisation. Vakt fällt dann
  bewusst **nicht** auf `CASDOOR_*` zurück: Ein veralteter IdP soll nicht unbemerkt wieder
  greifen. Abhilfe: Secret in der Oberfläche neu eintragen oder die Konfiguration deaktivieren.
- **Casdoor-URL.** Nur `https`, ohne Zugangsdaten, Query oder Fragment. `http` nur für Adressen im
  eigenen Netz (Loopback, private Bereiche, auch Compose-Namen, die dorthin auflösen); sonst ginge
  das Client-Secret lesbar übers Netz. Eine vor diesem Release gespeicherte URL, die diese Regeln
  nicht erfüllt, lässt sich unverändert deaktivieren. Adressen, die
  kein IdP hat (Link-Local wie `169.254.169.254`, Multicast, `0.0.0.0`), lehnt Vakt beim
  Speichern und beim Verbinden ab. Weiterleitungen (3xx) von Casdoor folgt Vakt nicht; der Login
  endet dann mit `sso_unavailable`. Interne Adressen und Compose-Namen bleiben erlaubt, weil
  Casdoor meist im selben Netz läuft.

API: `GET`/`PUT /api/v1/admin/org/oidc-config` (Admin, Pro). `DELETE` gibt es nicht mehr;
Deaktivieren ist ein `PUT` mit `enabled: false`.

---

## 1c. Einladung per SSO annehmen

Hinweis (2026-12-23): neu in diesem Release.

Ein Admin lädt eine Person unter *Team → Einladen* ein und wählt die Rolle. Meldet sich die
Person danach per SSO an (OIDC oder Direkt-SAML), legt Vakt ihr Konto an.
Den Link aus der Einladungsmail braucht sie dafür nicht.

- **Was zählt:** eine offene Einladung der Organisation dieser Instanz mit derselben E-Mail
  (Groß- und Kleinschreibung egal), noch nicht angenommen, nicht abgelaufen (7 Tage) und nicht
  widerrufen.
- **Was passiert:** Vakt legt das Konto ohne Passwort an, gibt ihm die **Rolle aus der
  Einladung** und markiert die Einladung als angenommen. Das geschieht in einem Schritt und
  nur einmal. Danach ist die Person eingeloggt.
- **Gilt auch bei JIT aus.** Bei JIT an schlägt die Rolle der Einladung die JIT-Rolle Viewer.
- **OIDC:** Nur wenn der IdP die E-Mail als bestätigt meldet. Sonst endet der Login mit
  `sso_email_not_verified`, die Einladung bleibt offen, und Vakt legt auch per JIT kein Konto
  an. Bei Direkt-SAML gilt die signierte Assertion als Bestätigung.
- **Weitere offene Einladungen derselben Person** in dieser Organisation gelten mit der
  Annahme ebenfalls als angenommen. Es gilt die Rolle der neuesten.
- **Deaktivierte Konten bleiben gesperrt.** Gibt es schon ein Konto mit dieser E-Mail, auch
  in anderer Schreibweise, zählt die Einladung nicht. Ein per SCIM deaktiviertes oder
  entferntes Konto wird mit `sso_account_inactive` abgelehnt, die Einladung bleibt offen.

`POST /api/v1/admin/users/invite` gibt es nicht mehr. Eingeladen wird nur noch über
`/api/v1/admin/invitations` (Team-Dialog). Konten, die der alte Endpunkt angelegt hat, sind
deaktiviert und bleiben gesperrt; was zu tun ist, steht in den
[Upgrade-Hinweisen](../UPGRADE.md).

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

Abgelehnte Assertions (`saml_assertion_invalid`) werden nur im Server-Log vermerkt. Wird ein Konto
von einem anderen Anbieter auf Direkt-SAML umgebunden, schreibt Vakt `sso_identity_relinked` ins
Audit-Log.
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
