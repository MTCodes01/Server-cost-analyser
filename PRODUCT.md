# Product

<!-- impeccable:product-schema 1 -->

## Platform

web

## Users

- **Primary User:** Self-hosted Debian server administrator and future hosting platform operator monitoring Docker containers, diagnosing resource spikes, and tracking exact INR (₹) hosting costs across time ranges on both desktop and mobile devices.
- **Secondary Consumer (API):** External hosting management platform consuming the read-only `/api/v1/*` REST API with Bearer token authentication for customer-level usage and cost analytics.

## Product Purpose

Answer *"How much did it cost me to host this particular container (or project group) between these two dates?"* with reproducible, time-weighted resource measurements (CPU, RAM, network, storage) and transparent separation between actual usage costs and shared infrastructure allocations (electricity, hardware depreciation, internet, overhead).

## Positioning

A lightweight, two-container pure-Go (`cost-agent` + `cost-tracker`) monitoring and cost-attribution system backed by SQLite, built specifically for self-hosted infrastructure cost reconciliation rather than generic telemetry alone.

## Operating Context

- **Environment:** Self-hosted Debian Linux server running Docker Engine with read-only `/var/run/docker.sock` access for `cost-agent`, and a separate `cost-tracker` web/API server.
- **Workflows:**
  - Live triage on the **Dashboard** (`/`) to spot high-cost or high-CPU containers, sorted by cost or resource usage, with a responsive card-stack on mobile (`375px`–`430px`) and full table on desktop.
  - Historical & multi-container group billing queries on the **Date Range Cost Calculator** (`/calculator`).
  - Per-container deep dives with Chart.js resource graphs and cost breakdowns on **Container Details** (`/container/{id}`).
  - Rate-card, infrastructure weight, and overhead configuration on **Settings** (`/settings`).
  - Bearer API key lifecycle, request logs, and customer/application container mapping on **API Management** (`/api-management`) plus OpenAPI docs (`/api-docs`).

## Capabilities and Constraints

- **Stack:** Go (`html/template`), SQLite, vanilla HTML/CSS/JavaScript, Chart.js, Swagger UI.
- **Preservation Constraints:**
  - Must preserve all existing Go template bindings (`{{ .CSRFToken }}`, `{{ .ActivePage }}`, `{{ .Container }}`, `{{ .Error }}`), routes, and DOM IDs/classes consumed by `static/js/*.js`.
  - Read-only Docker monitoring; never modify, stop, or restart monitored production containers.
  - Retain historical metrics across container rebuilds/deletions and name-based tracking.
  - Authenticated admin sessions (Argon2/bcrypt + CSRF + rate limiting) for all UI routes; Bearer token read-only access for `/api/v1/*`.

## Product Principles

1. **Reproducible Financial Clarity:** Always distinguish measured usage costs from estimated shared infrastructure allocations, and surface monitoring coverage gaps honestly.
2. **Low-Overhead Operation:** Keep the UI fast, lightweight, and dependency-minimal so the tracker never becomes a heavy consumer on the host it monitors.
3. **Mobile-Ready Triage:** Every operational view—navigation, KPI summaries, container lists (card-stack on mobile), calculators, and forms—must work cleanly on small viewports without horizontal page overflow.
4. **Operational Density without Clutter:** Prioritize scannable numbers (`tabular-nums`), clear status badges, and direct drill-down into container analytics.
