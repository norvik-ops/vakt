#!/usr/bin/env python3
"""Richtet Casdoor als Test-IdP fuer die SSO-Wege ein (Story sso-lauffaehig 5.11, X-1).

Aufruf nur ueber scripts/ssowege/ssowege.sh. Legt ueber die Casdoor-API an:

  * Organisation `vakt-sso` (Kopie der eingebauten, ohne Zustimmungsseite),
  * Anwendung `vakt-oidc` mit genau EINER Redirect-URI (Vakt-Rueckweg
    <VAKT_FRONTEND_URL>/api/v1/auth/oidc/callback) und der Client-ID / dem
    Client-Secret aus secrets.env,
  * Anwendung `vakt-saml` (Schritt 4, Teil C) mit genau EINER Redirect-URI = SP Entity ID
    von Vakt (<Basis>/api/v1/auth/saml/metadata). Casdoor schreibt jede Redirect-URI als
    Audience in die Antwort, Vakt liest je Audience-Block nur eine (enterprise-sso.md 1.0).
    Die ACS-URL liegt auf demselben Host und gilt damit als erlaubt. Zertifikat
    `cert-built-in` aus der Vorlage; Standard-Attribute (Email, DisplayName) unveraendert.
  * sechs Testnutzer, alle mit bestaetigter E-Mail:
      sso-admin  E-Mail = E-Mail des Vakt-Admins  -> verknuepft ein bestehendes Konto
      sso-neu    unbekannte E-Mail                -> JIT aus: abgelehnt; JIT an: Viewer
      sso-saml   unbekannte E-Mail, nur fuer den SAML-Weg (eigene Adresse, damit der
                 OIDC-JIT-Test ihn nicht vorher anlegt); Passwort wie sso-neu
      sso-eingeladen       E-Mail mit offener Vakt-Einladung -> OIDC nimmt sie an (F6, G-6a)
      sso-saml-eingeladen  dasselbe fuer den Direkt-SAML-Weg; Passwort wie sso-neu
      sso-ui-neu  unbekannte E-Mail fuer OIDC per Oberflaeche (Teil B, B-7): JIT der
                 Oberflaeche aus -> abgelehnt, an -> Viewer; Passwort wie sso-neu

Eingaben (Umgebung): SSO_SECRETS (Pfad zu secrets.env), SSO_CASDOOR_LOCAL (Basis-URL
vom Host aus), SSO_REDIRECT_URI. Ausgegeben werden nur Schritte und Status — nie ein
Passwort, eine Client-ID oder ein Secret.
"""
from __future__ import annotations

import http.cookiejar
import json
import os
import sys
import urllib.error
import urllib.request

ORG = "vakt-sso"
APP = "vakt-oidc"
SAML_APP = "vakt-saml"
OIDC_CALLBACK_PATH = "/api/v1/auth/oidc/callback"
SAML_ENTITY_PATH = "/api/v1/auth/saml/metadata"
NEW_USER_EMAIL = "neu@ssowege.test"
NEW_USER_NAME = "Nora Neu (SSO)"
SAML_USER_EMAIL = "saml-neu@ssowege.test"
SAML_USER_NAME = "Siri SAML (SSO)"
ADMIN_USER_NAME = "Sabine Admin (SSO)"
INVITED_USER_EMAIL = "eingeladen@ssowege.test"
INVITED_USER_NAME = "Ida Eingeladen (SSO)"
SAML_INVITED_USER_EMAIL = "saml-eingeladen@ssowege.test"
SAML_INVITED_USER_NAME = "Ines SAML-Eingeladen (SSO)"
UI_NEW_USER_EMAIL = "ui-neu@ssowege.test"
UI_NEW_USER_NAME = "Uta UI-Neu (SSO)"


def load_env(path: str) -> dict[str, str]:
    out: dict[str, str] = {}
    with open(path, encoding="utf-8") as f:
        for line in f:
            k, sep, v = line.strip().partition("=")
            if sep and not k.startswith("#"):
                out[k] = v
    return out


class Casdoor:
    def __init__(self, base: str) -> None:
        self.base = base.rstrip("/")
        self.op = urllib.request.build_opener(
            urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

    def call(self, method: str, path: str, body: object | None = None) -> dict:
        data = json.dumps(body).encode() if body is not None else None
        req = urllib.request.Request(self.base + path, data=data, method=method,
                                     headers={"Content-Type": "application/json"})
        try:
            with self.op.open(req, timeout=20) as r:
                raw = r.read().decode()
        except urllib.error.HTTPError as e:
            sys.exit(f"[sso-idp-setup] {method} {path.split('?')[0]} -> HTTP {e.code}")
        try:
            return json.loads(raw)
        except json.JSONDecodeError:
            sys.exit(f"[sso-idp-setup] {method} {path.split('?')[0]}: keine JSON-Antwort")

    def ok(self, step: str, method: str, path: str, body: object | None = None) -> dict:
        res = self.call(method, path, body)
        if res.get("status") != "ok":
            # msg von Casdoor enthaelt keine Secrets (Fehlertexte wie "already exists").
            sys.exit(f"[sso-idp-setup] {step}: status={res.get('status')} msg={res.get('msg')!r}")
        print(f"[sso-idp-setup] {step}: ok")
        return res


def main() -> int:
    s = load_env(os.environ["SSO_SECRETS"])
    c = Casdoor(os.environ["SSO_CASDOOR_LOCAL"])
    redirect_uri = os.environ["SSO_REDIRECT_URI"]

    c.ok("Admin-Anmeldung (built-in/admin)", "POST", "/api/login", {
        "application": "app-built-in", "organization": "built-in", "username": "admin",
        "password": s["SSO_CASDOOR_ADMIN_PW"], "type": "login", "signinMethod": "Password",
    })

    org = c.ok("Vorlage Organisation lesen", "GET", "/api/get-organization?id=admin/built-in")["data"]
    org.update({"name": ORG, "displayName": "Vakt SSO-Wege", "hasPrivilegeConsent": False})
    org.pop("createdTime", None)
    c.ok(f"Organisation {ORG} anlegen", "POST", "/api/add-organization", org)

    app = c.ok("Vorlage Anwendung lesen", "GET", "/api/get-application?id=admin/app-built-in")["data"]
    app.update({
        "owner": "admin", "name": APP, "displayName": "Vakt (SSO-Wege)", "organization": ORG,
        "clientId": s["SSO_CLIENT_ID"], "clientSecret": s["SSO_CLIENT_SECRET"],
        # Genau eine URI: Casdoor prueft die redirect_uri der Anfrage gegen diese Liste.
        "redirectUris": [redirect_uri],
        "grantTypes": ["authorization_code"], "enableSignUp": False,
    })
    app.pop("createdTime", None)
    c.ok(f"Anwendung {APP} anlegen (Redirect-URI {redirect_uri})", "POST", "/api/add-application", app)

    if not redirect_uri.endswith(OIDC_CALLBACK_PATH):
        sys.exit(f"[sso-idp-setup] SSO_REDIRECT_URI endet nicht auf {OIDC_CALLBACK_PATH}")
    entity_id = redirect_uri[: -len(OIDC_CALLBACK_PATH)] + SAML_ENTITY_PATH
    saml = c.ok("Vorlage Anwendung fuer SAML lesen", "GET", "/api/get-application?id=admin/app-built-in")["data"]
    saml.update({
        "owner": "admin", "name": SAML_APP, "displayName": "Vakt SAML (SSO-Wege)", "organization": ORG,
        # Genau eine URI, und zwar die SP Entity ID: sie wird zur einzigen Audience.
        "redirectUris": [entity_id],
        "enableSignUp": False, "samlReplyUrl": "", "disableSamlAttributes": False,
    })
    for key in ("createdTime", "clientId", "clientSecret"):
        saml.pop(key, None)
    if not saml.get("cert"):
        sys.exit("[sso-idp-setup] Vorlage app-built-in hat kein Zertifikat")
    c.ok(f"Anwendung {SAML_APP} anlegen (Redirect-URI {entity_id})", "POST", "/api/add-application", saml)

    for name, email, display, pw_key in (
        ("sso-admin", s["SSO_ADMIN_EMAIL"], ADMIN_USER_NAME, "SSO_USER_ADMIN_PW"),
        ("sso-neu", NEW_USER_EMAIL, NEW_USER_NAME, "SSO_USER_NEU_PW"),
        ("sso-saml", SAML_USER_EMAIL, SAML_USER_NAME, "SSO_USER_NEU_PW"),
        ("sso-eingeladen", INVITED_USER_EMAIL, INVITED_USER_NAME, "SSO_USER_NEU_PW"),
        ("sso-saml-eingeladen", SAML_INVITED_USER_EMAIL, SAML_INVITED_USER_NAME, "SSO_USER_NEU_PW"),
        ("sso-ui-neu", UI_NEW_USER_EMAIL, UI_NEW_USER_NAME, "SSO_USER_NEU_PW"),
    ):
        c.ok(f"Nutzer {name} anlegen", "POST", "/api/add-user", {
            "owner": ORG, "name": name, "displayName": display, "email": email,
            "emailVerified": True, "password": s[pw_key], "type": "normal-user",
            "signupApplication": APP, "isAdmin": False,
        })
        u = c.ok(f"Nutzer {name} pruefen", "GET", f"/api/get-user?id={ORG}/{name}")["data"]
        if not u or u.get("email") != email or u.get("emailVerified") is not True:
            sys.exit(f"[sso-idp-setup] Nutzer {name}: E-Mail oder emailVerified nicht wie angelegt")
    return 0


if __name__ == "__main__":
    sys.exit(main())
