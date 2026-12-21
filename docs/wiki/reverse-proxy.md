# Reverse-Proxy-Konfiguration (nginx)

Vakt nutzt Server-Sent Events (SSE) für Realtime-Updates und KI-Antworten. Damit
SSE-Streams sauber durch nginx kommen, müssen drei Punkte beachtet werden — sonst
werden Frames gepuffert und der User sieht erst nach Sekunden/Minuten die Live-Updates.

> **Standard-Stack:** Die mitgelieferte `docker-compose.yml` bringt Caddy als Frontdoor
> auf Port 80/443 mit; Caddy reicht SSE ohne Zusatzkonfiguration durch. Diese Seite
> gilt, wenn Sie Caddy durch einen eigenen nginx ersetzen. Der nginx muss dann im
> Docker-Netz des Stacks hängen (`<projekt>_app-net`), damit er die Dienste `api`
> und `frontend` über ihre Namen erreicht. Ein `./scripts/update.sh` aktualisiert nur
> die mitgelieferten Dateien — Ihre eigene Proxy-Konfiguration pflegen Sie selbst.

## Minimal-Konfig für nginx

```nginx
upstream vakt_api {
    server api:8080;
    keepalive 16;
}

server {
    listen 443 ssl http2;
    server_name vakt.example.com;

    # ...TLS, security headers etc. ...

    # SSE-Streams: nginx-Puffer DEAKTIVIEREN für alle SSE-Endpoints (Liste unten).
    location ~ ^/api/v1/(dashboard/notifications/stream|vaktcomply/ai/(chat/stream|agent/run|controls/[^/]+/explain))$ {
        proxy_pass http://vakt_api;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;

        # SSE-Pflicht-Settings:
        proxy_buffering off;            # WICHTIG: keine Pufferung
        proxy_cache off;                # kein nginx-Cache
        proxy_read_timeout 1h;          # SSE-Streams leben lange
        chunked_transfer_encoding on;   # Chunked muss erlaubt sein
    }

    # Default-Block für alle anderen API-Endpoints und /health.
    location ~ ^/(api/|health) {
        proxy_pass http://vakt_api;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        # Standard-Buffering ist hier OK; SSE-Pfade matchen den Block oben.
    }

    # Frontend (Container "frontend", liefert das statische Build selbst aus).
    location / {
        proxy_pass http://frontend:80;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
```

## Warum diese Settings?

| Setting | Default | Pflicht für SSE | Begründung |
|---|---|---|---|
| `proxy_buffering` | on | **off** | nginx puffert sonst die Response, der Browser sieht erste Frames erst, wenn der Buffer voll ist. Mit `proxy_buffering off` werden Frames byte-by-byte durchgereicht. |
| `proxy_cache` | off (Default) | off | SSE darf nicht gecached werden. Standardmäßig OK, aber explizit klargestellt. |
| `proxy_read_timeout` | 60s | **1h** | Default reicht nicht. KI-Antworten und Notifications können viele Minuten lebende Connections sein. |
| `chunked_transfer_encoding` | on | on (default) | SSE läuft über chunked-transfer-encoding. Default in nginx, aber bei Custom-Config nicht vergessen. |

Vakt setzt auf den Notification- und KI-Chat-Streams zusätzlich den Response-Header
`X-Accel-Buffering: no` — eine zweite Sicherung gegen nginx-Buffering. Bei korrektem
`location`-Block oben ist es redundant, aber stört nicht.

Außerdem muss die API die echte Client-IP sehen (Rate-Limits, Login-Sperren): Steht
Ihr nginx in einem anderen Netz als `172.16.0.0/12`, dessen Adresse in
`VAKT_TRUSTED_PROXIES` eintragen.

## Test: läuft SSE durch?

Nach Deploy gegen den Live-Stack testen:

```bash
# Klassischer Endpoint: dashboard-Notifications. Erfordert ein gültiges Sitzungs-Cookie
# (Cookie "access_token", aus den Entwicklerwerkzeugen des Browsers nach dem Login).
curl -N -i -b "access_token=$YOUR_SESSION_TOKEN" \
     https://vakt.example.com/api/v1/dashboard/notifications/stream
```

Erwartetes Verhalten:
- HTTP-Status `200 OK` mit `Content-Type: text/event-stream`.
- Alle 30 Sekunden kommt `event: ping\ndata: {}\n\n`.
- Bei einer neuen Notification kommt `data: {"id":...,"title":...}\n\n` sofort.
- Connection bleibt offen, kein nginx-Timeout vor 1 h.

Wenn die Ping-Frames erst gebündelt nach Sekunden ankommen: `proxy_buffering off` fehlt im `location`-Block.

## Andere Reverse-Proxies

- **Caddy:** SSE läuft out-of-the-box, kein Config-Aufwand. Caddy puffert nicht standardmäßig.
- **Traefik:** läuft standardmäßig SSE-fähig, achten auf `RequestTimeout` und `IdleTimeout` (Default 0 = unlimited, was OK ist).
- **HAProxy:** `option http-server-close` + `timeout server 1h` setzen. Buffering ist per Default off.
- **Cloudflare:** bricht Verbindungen ab, auf denen rund 100 Sekunden lang nichts ankommt. Die Ping-Frames alle 30 Sekunden halten den Notification-Stream offen; reißt er trotzdem ab, verbindet der Browser nach 1 Sekunde neu.

## Liste aller SSE-Endpoints in Vakt

Alle diese Pfade matcht der SSE-`location`-Block im nginx-Beispiel oben. Ein einfaches
Muster wie `/stream$` reicht **nicht** — zwei Endpunkte enden nicht auf `/stream`.

| Endpoint | Bereich |
|---|---|
| `GET /api/v1/dashboard/notifications/stream` | Benachrichtigungen |
| `POST /api/v1/vaktcomply/ai/chat/stream` | KI-Berater (Chat) |
| `POST /api/v1/vaktcomply/ai/agent/run` | KI-Agent (Pro) |
| `POST /api/v1/vaktcomply/ai/controls/:id/explain` | KI-Erklärung zu einem Control |

## Referenzen

- nginx-Doku: <https://nginx.org/en/docs/http/ngx_http_proxy_module.html>
- HTML5-Spec SSE: <https://html.spec.whatwg.org/multipage/server-sent-events.html>
