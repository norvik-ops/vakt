#!/usr/bin/env python3
"""Richtet Casdoor als Test-IdP fuer die SSO-Wege ein (Story sso-lauffaehig 5.11, X-1).

Aufruf nur ueber scripts/ssowege/ssowege.sh. Legt ueber die Casdoor-API an:

  * Organisation `vakt-sso` (Kopie der eingebauten, ohne Zustimmungsseite),
  * Anwendung `vakt-oidc` mit genau EINER Redirect-URI (Vakt-Rueckweg
    <VAKT_FRONTEND_URL>/api/v1/auth/oidc/callback) und der Client-ID / dem
    Client-Secret aus secrets.env,
  * zwei Testnutzer, beide mit bestaetigter E-Mail:
      sso-admin  E-Mail = E-Mail des Vakt-Admins  -> verknuepft ein bestehendes Konto
      sso-neu    unbekannte E-Mail                -> JIT aus: abgelehnt; JIT an: Viewer

Die SAML-Anwendung kommt mit Schritt 4 (Teil C) dazu.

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
NEW_USER_EMAIL = "neu@ssowege.test"
NEW_USER_NAME = "Nora Neu (SSO)"
ADMIN_USER_NAME = "Sabine Admin (SSO)"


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

    for name, email, display, pw_key in (
        ("sso-admin", s["SSO_ADMIN_EMAIL"], ADMIN_USER_NAME, "SSO_USER_ADMIN_PW"),
        ("sso-neu", NEW_USER_EMAIL, NEW_USER_NAME, "SSO_USER_NEU_PW"),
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
