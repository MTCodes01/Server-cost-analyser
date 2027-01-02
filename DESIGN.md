# Design System: Precision Telemetry Ledger

<!-- impeccable:design-schema 1 -->

## Direction & Mode

- **Mode:** Operate (dark-mode financial operations and container telemetry ledger)
- **Visual World:** Precision Telemetry Ledger — deep obsidian slate canvas (`#0b1117`), elevated slate-graphite cards (`#111923`), recessed wells (`#080d12`), hairline `1px` structural borders (`rgba(148, 163, 184, 0.14)`), electric cyan-teal (`#22d3ee`) primary accent, emerald (`#34d399`) running status, and strict `tabular-nums` monospace for all INR (`₹`) currency and resource figures.
- **Generated with:** Stitch (`projects/7911080878580290063` — Desktop `985e43c0790b44d69eb96dbbd989d90a` & Mobile `bd172797aed54ca8920029d23f30f996`).

## Color Tokens

- `--bg`: `#0b1117` (Obsidian canvas)
- `--surface`: `#111923` (Elevated card / panel)
- `--surface-hover`: `#17212e` (Interactive row / control hover)
- `--surface-recessed`: `#080d12` (Inputs, table headers, recessed wells)
- `--border`: `rgba(148, 163, 184, 0.14)` (Hairline structural border)
- `--border-strong`: `rgba(148, 163, 184, 0.26)` (Interactive / focus border)
- `--text`: `#f1f5f9` (Primary ink)
- `--text-secondary`: `#cbd5e1` (Body copy)
- `--text-muted`: `#94a3b8` (Secondary metadata & headers)
- `--accent`: `#22d3ee` (Electric cyan-teal primary CTA & active indicator)
- `--accent-hover`: `#06b6d4`
- `--accent-ink`: `#041318` (Dark ink on cyan buttons)
- `--green`: `#34d399` (Running / healthy)
- `--amber`: `#fbbf24` (Coverage warnings / paused)
- `--red`: `#f87171` (Exited / deleted / errors)

## Typography

- **UI & Headings:** `IBM Plex Sans`, system sans fallback (`-apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif`)
- **Metrics, IDs & Currency:** `JetBrains Mono`, `ui-monospace`, `SFMono-Regular`, `Menlo`, `Consolas`, monospace with `font-variant-numeric: tabular-nums`

## Responsive Rules

- **Desktop (`>= 960px`):** Full horizontal topbar navigation, fluid KPI grid, sortable ledger table with `.container-meta` truncated at `max-width: 20vw`.
- **Mobile (`< 768px`):**
  - Collapsible hamburger navigation drawer (`#nav-toggle`) with 44px+ touch targets.
  - 2-column KPI summary grid.
  - Dashboard `#containers-table` transforms into a vertical **card-stack** paired with a mobile sort bar (`#mobile-sort-select`, `#mobile-sort-dir`).
  - Stacked form controls and touch-friendly filter/preset buttons with zero horizontal page overflow.
