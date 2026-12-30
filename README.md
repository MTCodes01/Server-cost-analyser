# Docker Container Cost Tracker

A lightweight, self-hosted web application that monitors Docker containers on your Debian server and calculates how much each container costs to host over any selected date range.

## Stack

- **Backend**: Python + Flask
- **Docker Integration**: Docker SDK for Python (read-only socket mount)
- **Database**: SQLite (WAL mode, single background monitor thread)
- **Frontend**: Vanilla HTML, CSS, JavaScript + Chart.js
- **Deployment**: Docker Compose

## Quick Start on Debian

```bash
docker compose up -d --build
```

Open `http://<your-server-ip>:5050` in your browser.

### Security Notes

- The Docker socket is mounted **read-only** (`/var/run/docker.sock:/var/run/docker.sock:ro`).
- The monitor only calls read-only Docker APIs (`list`, `inspect`, `stats`, `df`) and never modifies, stops, or restarts any container.
- The Docker socket is never exposed over the network.

## Features

- **Date Range Cost Calculator**: Select any container (including stopped or deleted containers) and any date/time range (Last 24h, Last 7d, Last 30d, This month, Last month, or Custom) to get exact runtime, CPU, RAM, network, storage, electricity allocation, infrastructure overhead, and total hosting expense in ₹.
- **Dashboard**: Total/running containers, MTD server expense, estimated monthly expense, most/least expensive containers, and a clickable container table.
- **Container Details**: Historical CPU, RAM, Network, Storage, and Hosting Expense charts, lifetime hosting cost, and restart/lifecycle event log.
- **Reliability**: Handles counter resets, container restarts, container deletions (retaining all historical metrics), server reboots, and monitoring gaps without assuming missing metrics are zero.
