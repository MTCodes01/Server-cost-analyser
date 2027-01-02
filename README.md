# Docker Container Cost Tracker

A lightweight, self-hosted web application that monitors Docker containers on your Debian server, calculates time-weighted hosting expenses, and provides a secure, read-only `/api/v1` REST API for integrating with an external hosting platform.

## Stack & Architecture

- **Background Collector (`cost-agent`)**: Ultra-lightweight Python agent (`agent.py`, `mem_limit: 96m`, `cpus: 0.25`) with read-only Docker socket access (`/var/run/docker.sock:ro`). Uses Beszel-style `stream=0&one-shot=1` snapshots and writes metrics + incremental `hourly_rollups` to SQLite (WAL mode).
- **Web & External API (`cost-tracker`)**: Python + Flask + `bcrypt` (`START_MONITOR=false`, `mem_limit: 256m`). Has **no Docker socket access** and stays idle at ~0% CPU until you open the web UI or call `/api/v1/*`.
- **Database**: SQLite (WAL mode, shared `./data:/app/data` volume).
- **Frontend**: Vanilla HTML, CSS, JavaScript + Chart.js + Swagger UI.

## Quick Start on Debian

1. Copy `.env.example` to `.env` and set strong credentials:

```bash
cp .env.example .env
```

Generate a `SECRET_KEY`:

```bash
python3 -c "import secrets; print(secrets.token_hex(32))"
```

Edit `.env` to set `ADMIN_USERNAME`, `ADMIN_PASSWORD`, `SECRET_KEY`, and (if behind HTTPS) `COOKIE_SECURE=true`.

2. Start the stack:

```bash
docker compose up -d --build
```

Open `http://<your-server-ip>:5050` and sign in with your administrator credentials.

### Updating Administrator Credentials

Update `ADMIN_PASSWORD` (and/or `ADMIN_USERNAME`) in `.env` and restart the container:

```bash
docker compose up -d
```

On startup, `sync_admin_credentials` hashes the new password with `bcrypt` and updates SQLite without touching historical metrics. You can also sync manually inside the container:

```bash
docker compose exec cost-tracker python auth.py sync-admin
```

## External REST API (`/api/v1`)

1. Sign in as administrator and open **API Management** (`/api-management`).
2. Click **Generate Key** (optionally set expiration, per-minute rate limit, or a `customer_scope` to restrict the key to a single customer).
3. Copy the key immediately — only its SHA-256 hash is stored and the raw key is never shown again.
4. Browse interactive OpenAPI/Swagger documentation at `/api-docs` (`/api/v1/openapi.json`).

### Security Model

- Docker socket is mounted **read-only** (`/var/run/docker.sock:/var/run/docker.sock:ro`) and never exposed publicly.
- Admin sessions use `bcrypt` password hashes, `HttpOnly` + `SameSite=Lax` cookies (and `Secure` when `COOKIE_SECURE=true`), CSRF tokens, session fixation prevention, and IP-based login rate limiting.
- External `/api/v1/*` endpoints are strictly **read-only** (`GET` only), authenticated via `Authorization: Bearer <API_KEY>`, rate-limited per key, logged without secrets, and protected against IDOR via customer scoping.
