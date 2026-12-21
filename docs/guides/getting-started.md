# Getting Started with Vakt

This guide takes you from zero to a running Vakt instance with your first compliance control documented. Estimated time: **15 minutes**.

---

## Prerequisites

| Requirement | Version | Notes |
|---|---|---|
| Docker Engine | 24+ | [Install Docker](https://docs.docker.com/engine/install/) |
| Docker Compose | v2 (built-in) | `docker compose version` to verify |
| CPU | 4 cores | With the AI advisor (default), no GPU needed. Without AI: 2 cores minimum, 4 recommended |
| RAM | 8 GB | With the AI advisor (default, `qwen2.5:7b`). Without AI: 2 GB minimum, 4 GB recommended |
| Disk | 40 GB SSD | Plus ~5 GB for the AI model (downloaded on first start). Without AI: 20 GB minimum, 40 GB recommended |

Values as in the [README system requirements](../../README.md#system-requirements).

**No** Go, Node.js, or PostgreSQL installation required — everything runs in containers.

---

## Step 1 — Install and Start

```bash
git clone https://github.com/norvik-ops/vakt
cd vakt
cp .env.example .env

# Generate the three secrets (all required — .env.example ships them as the
# literal placeholder ERSETZEN_SIE_DIESEN_WERT, printed in the public repository):
sed -i "s/^VAKT_SECRET_KEY=.*/VAKT_SECRET_KEY=$(openssl rand -hex 32)/" .env
sed -i "s/^POSTGRES_PASSWORD=.*/POSTGRES_PASSWORD=$(openssl rand -hex 24)/" .env
sed -i "s/^REDIS_PASSWORD=.*/REDIS_PASSWORD=$(openssl rand -hex 24)/" .env

docker compose up -d
```

### Verify it started

```bash
docker compose ps
# -k: local certificate, -L: follow the redirect to HTTPS
curl -skL http://localhost/health
# Expected: {"status":"ok","version":"..."}
```

Open [http://localhost](http://localhost) in your browser. Caddy redirects to `https://localhost`
and the browser warns about the certificate: it comes from Caddy's internal CA, which lives in the
container and is unknown to your browser. For local testing you can accept the warning. A server
reachable by others needs `VAKT_DOMAIN` (see [installation](../wiki/installation.md#https)).

> **Note on AI Advisor:** The `ollama-init` container downloads the default AI model (`qwen2.5:7b`, ~4.5 GB, needs 8 GB RAM) on first start. Depending on your bandwidth this takes 3–30 minutes. On VMs with less than 8 GB RAM, set `VAKT_AI_MODEL=qwen2.5:3b` (~1.9 GB). The platform works without it — you can use all compliance features immediately.

---

## Step 2 — Create Your Organisation

On first visit, Vakt shows a setup wizard:

1. Enter organisation name (e.g. "Acme GmbH")
2. Create admin account with email and password (minimum 10 characters)

You choose and enable compliance frameworks afterwards in Vakt Comply (BSI-Grundschutz and further frameworks require Pro).

---

## Step 3 — Document Your First Control in Vakt Comply

Vakt Comply is the compliance hub. Controls are the building blocks of any compliance framework.

1. Navigate to **Vakt Comply** in the left sidebar
2. Select your framework (e.g. "NIS2")
3. Pick a control — start with something you know is already in place (e.g. "Access Control Policy exists")
4. Set status to **Implemented**
5. Add a short description of what you have in place

You now have your first documented control.

---

## Step 4 — Attach Evidence

Controls without evidence are not audit-ready. Evidence can be:
- A policy document (PDF)
- A screenshot of a configuration
- A description of a process

To attach evidence:
1. Open the control you just created
2. Click **Add Evidence**
3. Upload a file or write a text description
4. Save

---

## Step 5 — View Your Compliance Score

1. Navigate to **Vakt Comply → Overview** in the left sidebar
2. The compliance score shows the percentage of controls implemented per framework
3. Open a framework: the **Gaps** tab shows which controls still need attention

That's it — you have a running Vakt instance and have started documenting your controls.

---

## What's Not in This Guide

This is a quickstart, not a full reference. For deeper topics:

- Vakt Comply (the only module): see [`docs/wiki/modules/comply.md`](../wiki/modules/comply.md)
- Configuration reference: [`docs/wiki/configuration.md`](../wiki/configuration.md)
- HTTPS/TLS setup: [`docs/wiki/installation.md`](../wiki/installation.md)
- Backup setup: [`docs/backup-restore.md`](../backup-restore.md)
- Upgrade procedure: [`docs/UPGRADE.md`](../UPGRADE.md)

### Aufgabenorientierte ISMS-Workflows (ISB-Alltag)

Schritt-für-Schritt-Anleitungen für die eigentliche ISMS-Arbeit:

- [Schutzbedarfsfeststellung durchführen](schutzbedarfsfeststellung.md)
- [Vom Risiko zur Maßnahme](risiko-zu-massnahme.md)
- [Internes Audit vorbereiten](internes-audit-vorbereiten.md)
- [NIS2-Vorfall melden](nis2-vorfall-melden.md)

---

## Common First-Day Questions

**Q: Where are my data stored?**  
A: All data stays in the PostgreSQL container on your server. Exceptions are only what you configure yourself (e.g. an external AI endpoint, SMTP, webhooks) and, on Pro, the licence renewal: in the last quarter of the key's life (at most its last month) your instance asks `api.norvikops.de` for the next key and sends only the licence token (`VAKT_LICENSE_AUTORENEW=false` turns that off). The full list is in [`SECURITY.md`](../../SECURITY.md).

**Q: Can I disable the AI advisor?**  
A: Yes. Set `VAKT_AI_PROVIDER=disabled` in `.env` and run `docker compose up -d` (`restart` does not reread `.env`). To also free the RAM, start without the Ollama services: `docker compose up -d --scale ollama=0 --scale ollama-init=0` — on every `up`. Do not edit `docker-compose.yml`; `scripts/update.sh` replaces it on each update.

**Q: How do I add more users?**  
A: Settings → Team → invite by email (admin role).

**Q: Is there a demo I can try first?**  
A: Yes — run a local demo, no sign-up required. The setting is read from `.env`, so add it there and start the stack:
```bash
echo "VAKT_DEMO=true" >> .env
docker compose up -d
```
Open [http://localhost](http://localhost) — the login screen shows the buttons **Admin** and **Analyst**. Each click creates your own demo organisation with sample data and signs you in without a password; it is deleted after 4 hours. Never enable demo mode on an instance with real data. Details: [demo mode](../wiki/demo-mode.md).
