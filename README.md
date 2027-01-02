# Docker Container Cost Tracker (Go Edition)

A lightweight, self-hosted Go web application & agent that monitors Docker containers on your Debian server, calculates time-weighted hosting expenses, and provides a secure, read-only `/api/v1` REST API.

## Stack & Architecture

- **Language & Runtime**: Pure Go (`1.23`, `CGO_ENABLED=0`, static binary in Alpine)
- **Background Collector (`cost-agent`)**: Ultra-lightweight Go agent (`--mode=agent`, `mem_limit: 48m`, `cpus: 0.25`) talking directly to `/var/run/docker.sock:ro` using Beszel-style `stream=0&one-shot=1` snapshots and writing metrics + incremental `hourly_rollups` to SQLite (WAL mode).
- **Web & External API (`cost-tracker`)**: Go `net/http` server (`--mode=server`, `mem_limit: 64m`, `cpus: 0.50`) with **no Docker socket access**—stays idle at ~0% CPU until you open the web UI or call `/api/v1/*`.
- **Database**: Pure-Go SQLite (`modernc.org/sqlite`, WAL mode, shared `./data:/app/data` volume — 100% compatible with existing Python-created SQLite databases).
- **Frontend**: Vanilla HTML (`html/template`), CSS, JavaScript + Chart.js + Swagger UI.

## Quick Start on Debian

1. Copy `.env.example` to `.env` and set strong credentials (`ADMIN_USERNAME`, `ADMIN_PASSWORD`, `SECRET_KEY`).
2. Build and start both services:

```bash
docker compose up -d --build
```

Open `http://<your-server-ip>:5050` and sign in.

### Updating Administrator Credentials

Update `ADMIN_PASSWORD` in `.env` and restart:

```bash
docker compose up -d
```

Or sync manually:

```bash
docker compose exec cost-tracker /app/cost-tracker --sync-admin
```
