# Docker Container Cost Calculation Logic

How `cost-agent` turns container metrics into server costs, container allocations and forecasts. Affected code: [internal/monitor/monitor.go](internal/monitor/monitor.go), [internal/cost/calculator.go](internal/cost/calculator.go), [internal/server/server.go](internal/server/server.go).

> **Status:** this is the **target specification**. It was corrected from the previous document, not from a review of the Go source. Until the changes in Section 14 are implemented and tested, the running code may not match it.

---

## 1. Principles

1. **Only real expenses are costs.** Actual cost = hardware depreciation + electricity + internet bill + other bills. Per-core or per-GB "prices" are not additional expenses on a server you own.
2. **Conservation.** For every period and every forecast:

$$\sum_c \text{total\_expense}_c + \text{unallocated\_expense} = \text{server\_total\_expense}, \qquad \text{unallocated\_expense} \ge 0$$

3. **Unused capacity is shown, not hidden.** A container pays for the capacity it uses. The rest is reported as `unallocated_expense`.
4. **Every number has a quality level:**

| Level | Meaning | Examples |
|---|---|---|
| Measured | Read from a counter or meter | CPU ns, network bytes, wall-meter kWh, bills |
| Sampled | Reconstructed from periodic readings | RAM GiB-hours, storage, runtime |
| Estimated | Depends on an assumption | Electricity from average watts, depreciation, forecasts |
| Policy | A chosen rule, with no physically correct answer | CPU/RAM/disk weights, per-container shares |

Per-container cost is always a **policy-based allocation**. Electricity and hardware cannot be physically metered per container.

---

## 2. Constants & Units

| Constant | Value | Meaning |
|---|---|---|
| `BytesPerGB` | $1024^3 = 1,073,741,824$ | Used for RAM and storage. This is a **GiB**; existing `*_gb` field names are kept |
| `BytesPerNetworkGB` | $10^9$ | Decimal GB, as normally used for ISP caps and bandwidth billing |
| `SecondsPerHour` | $3,600$ | |
| `HoursPerAverageMonth` | $730$ | $8760 / 12$, used **only for forecasts** |
| `SecondsPerAverageMonth` | $2,628,000$ | $730 \times 3600$ |
| `HoursPerYear` | $8,760$ | 365 days (use 8,784 for a specific leap year) |
| `GapMultiplier` | $3.5$ | Multiplier on `poll_interval_seconds` to detect gaps |

Actual (historical) fixed costs are pro-rated by the **real length of each calendar month**, so a full January or February is charged exactly one monthly fee. Months are defined in one configured billing time zone.

---

## 3. Inputs

### Server expenses

| Setting | Default | Meaning |
|---|---|---|
| `monthly_hardware_depreciation` | required | $(\text{purchase price} - \text{resale value}) / \text{useful life in months}$. Set to 0 after the useful life ends |
| `monthly_internet_expense` | 0 | Fixed internet fee. Enter only the portion attributable to the server |
| `monthly_other_expense` | 0 | **New.** Off-site backup, domain, static IP, licences, UPS battery, spare parts, repairs, cooling |
| `electricity_cost_per_kwh` | required | Effective price of the units the server adds, including per-unit taxes. With slab tariffs, use the marginal slab rate |
| `server_power_watts` | required without a meter | **Average measured** draw at the wall. Not the PSU or nameplate rating |
| `measured_kwh` | optional | **New.** Smart plug or UPS reading for a stated time range. Preferred over `server_power_watts` |
| `additional_overhead_percent` | 0 | Optional contingency or markup, applied once. Do not use it for bills already listed |

### Network billing

| Setting | Default | Meaning |
|---|---|---|
| `network_billing_mode` | `flat` | **New.** `flat`: traffic has no extra cost. `metered`: overage is billed per GB |
| `network_allowance_gb` | 0 | **New.** Included monthly traffic (`metered` only) |
| `network_billed_direction` | `tx` | **New.** `tx` (egress) or `rx_tx`. Match the provider's bill |
| `network_cost_per_gb` | 0 | Price per billable GB over the allowance |

### Capacity and allocation

| Setting | Default | Meaning |
|---|---|---|
| `cpu_capacity` ($K_{cpu}$) | Docker `/info` `NCPU` | Logical CPUs. A "core-hour" here is one logical-CPU-hour |
| `ram_capacity_gb` ($K_{ram}$) | Docker `/info` `MemTotal` | GiB |
| `disk_capacity_gb` ($K_{disk}$) | required, or detected | **New.** Usable GiB of all disks that hold container data |
| `weight_cpu`, `weight_ram`, `weight_disk` | 0.60, 0.30, 0.10 | **New.** Policy weights; must sum to 1. Adjust to what your hardware cost |
| `poll_interval_seconds` | 30 | |

---

## 4. Metric Collection

On each poll, `cost-agent` reads container stats (`/containers/{id}/stats?stream=0&one-shot=1`) and inspect data, and records:

- **Identity and state:** `status`, `started_at`, `finished_at`, and a **workload key** (Compose project + service + replica number; otherwise container name), so that redeployments keep their history.
- **CPU (`cpu_total_ns`):** cumulative counter. This is what costs are based on.
- **CPU percent (display only):** 100% = one logical CPU. With `one-shot=1`, use the previous sample of the **same boot**:

$$\text{cpu\_percent} = \frac{\text{cpu\_total\_ns}(t) - \text{cpu\_total\_ns}(t_{prev})}{(t - t_{prev}) \times 10^9} \times 100$$

- **RAM working set (`memory_bytes`):** `usage − inactive_file` on cgroup v2, `usage − total_inactive_file` on cgroup v1. If the subtracted value is not smaller than `usage`, use `usage`. Swap is not included.
- **Network (`net_rx_bytes`, `net_tx_bytes`):** store counters **per interface**. These include traffic between containers, and may be missing for `network_mode: host`.
- **Host WAN traffic (optional, recommended for metered plans):** bytes on the server's uplink interface.
- **Storage (`storage_bytes`):** writable layer plus a share of each local volume:

$$\text{storage\_bytes} = \text{SizeRw} + \sum_{v} \frac{\text{Size}(v)}{\text{RefCount}(v)}$$

  `SizeRw` and volume sizes come from size-enabled listing or `/system/df`, not from the stats call. These are expensive, so they may be polled less often, holding the last value. A `Size` or `RefCount` of `-1` means **unknown**: flag it, do not use it in arithmetic. A volume with `RefCount = 0` stays unallocated. Image layers, build cache, bind mounts and container log files are not attributed.
- **Agent heartbeat:** one record per successful poll, even when no containers exist.

---

## 5. Time Integration

For consecutive samples $S_{i-1}$, $S_i$, let $\Delta t = t_i - t_{i-1}$. If $\Delta t \le 0$, skip. Let $\text{max\_gap} = \max(120,\ \lfloor \text{poll\_interval\_seconds} \times 3.5 \rfloor)$.

A state is **alive** when it is `running` or `paused`. A paused container uses no CPU but still holds RAM.

### Cumulative counters (CPU, network, block I/O)

Apply per counter, and per interface for network:

$$\Delta = \begin{cases} \text{curr} & \text{if } \text{started\_at}_i \ne \text{started\_at}_{i-1} \text{ (new boot)} \\ \max(0,\ \text{curr} - \text{prev}) & \text{if same boot} \end{cases}$$

- The boot test uses `started_at` only, **not** status. This stops a pause/unpause from re-adding the container's lifetime usage.
- A counter that goes down within one boot is an anomaly: add 0 and flag it.
- If a stopped container returns no counters, add 0. The unobserved tail is an undercount.

A container seen for the first time that started after the previous heartbeat uses that heartbeat as $t_{i-1}$, with previous counters of 0.

### Runtime and RAM (when $\Delta t \le \text{max\_gap}$)

Let $\text{end} = \text{finished\_at}_i$ if $S_i$ is not alive, else $t_i$:

$$\text{alive\_dt} = \max\big(0,\ \min(\text{end}, t_i) - \max(\text{started\_at}_i, t_{i-1})\big)$$

- `runtime_seconds += alive_dt`
- `ram_byte_seconds += avg_mem × alive_dt`, where `avg_mem` is the mean of both samples if both are alive in the same boot, and otherwise the value of whichever sample is alive (0 if neither is).

### Storage (running, paused or stopped)

If $\Delta t \le \text{max\_gap}$ and the container is not `deleted` at either sample:

$$\text{storage\_byte\_seconds} \mathrel{+}= \frac{\text{storage}_{i-1} + \text{storage}_i}{2} \times \Delta t, \qquad \text{storage\_seconds} \mathrel{+}= \Delta t$$

### Gaps ($\Delta t > \text{max\_gap}$)

- Add `gap_seconds` and increment `gap_count`.
- RAM, storage and runtime are unknown and are **not** estimated.
- CPU and network counters are cumulative, so apply the counter rule and store the result separately as `*_recovered`. It is included in costs but excluded from averages.
- Server expenses still accrue. Usage that cannot be observed ends up in `unallocated_expense`.

### Derived usage

$$\text{runtime\_hours} = \frac{\text{runtime\_seconds}}{3600}$$

$$\text{cpu\_core\_hours} = \frac{\text{cpu\_ns\_monitored} + \text{cpu\_ns\_recovered}}{10^9 \times 3600}, \qquad \text{avg\_cpu\_percent} = \frac{\text{cpu\_ns\_monitored} / 10^9}{\text{runtime\_seconds}} \times 100$$

$$\text{ram\_gb\_hours} = \frac{\text{ram\_byte\_seconds}}{1024^3 \times 3600}, \qquad \text{avg\_ram\_gb} = \frac{\text{ram\_byte\_seconds}}{\text{runtime\_seconds} \times 1024^3}$$

$$\text{storage\_gb\_hours} = \frac{\text{storage\_byte\_seconds}}{1024^3 \times 3600}, \qquad \text{avg\_storage\_gb} = \frac{\text{storage\_byte\_seconds}}{\text{storage\_seconds} \times 1024^3}$$

$$\text{storage\_gb\_months} = \frac{\text{storage\_byte\_seconds}}{1024^3 \times 2,628,000}$$

$$\text{net\_rx\_gb} = \frac{\text{net\_rx\_bytes}}{10^9}, \qquad \text{net\_tx\_gb} = \frac{\text{net\_tx\_bytes}}{10^9}$$

If a denominator is 0, the average is 0.

### Hourly rollups

Split every interval (including recovered counters) at hour boundaries **in proportion to time** before adding it to `hourly_rollups`. A query using rollups for full hours plus raw data for partial hours must give the same result as raw data alone. No interval may be lost or counted twice at a boundary.

---

## 6. Server Expense (what you actually pay)

Split the requested period at calendar-month boundaries, compute each segment, and add the results. Clip to [service start date, now].

For one segment inside month $M$:

- $D$ = segment seconds, $D_M$ = seconds in month $M$
- $H$ = **powered-on hours** = $(D - \text{recorded powered-off seconds}) / 3600$

$H$ does **not** depend on whether any container existed or the agent was running.

### Fixed costs (accrue even when powered off)

$$F = (\text{hardware\_depreciation} + \text{internet} + \text{other}) \times \frac{D}{D_M}$$

### Electricity

$$E = \begin{cases} \text{measured\_kwh} \times \text{electricity\_cost\_per\_kwh} & \text{if metered} \\[4pt] \dfrac{\text{server\_power\_watts}}{1000} \times H \times \text{electricity\_cost\_per\_kwh} & \text{otherwise (estimate)} \end{cases}$$

A meter reading covering a longer time range is pro-rated by powered-on time.

### Metered network

In `flat` mode, $N = 0$ (the fee is already in $F$). In `metered` mode, take the billing month to date:

- $b_c$ = container's billable bytes in GB (`tx` or `rx_tx`)
- $B_M$ = $\max(\text{host WAN GB},\ \sum_c b_c)$ for the month; without a host measurement, $\sum_c b_c$

$$p_{eff} = \begin{cases} \text{network\_cost\_per\_gb} \times \dfrac{\max(0,\ B_M - \text{allowance})}{B_M} & B_M > 0 \\[6pt] 0 & \text{otherwise} \end{cases}$$

Traffic not attributed to containers, $X_M = B_M - \sum_c b_{c,month}$, is spread evenly over the elapsed month:

$$N = p_{eff} \times \Big( \sum_c b_c + X_M \times \frac{D}{\text{elapsed seconds of month } M} \Big)$$

Segments of a month therefore add up to the month-to-date charge. Month-to-date network costs can rise retroactively once the allowance is exceeded; they are final at month end.

### Server total

$$m = 1 + \frac{\text{additional\_overhead\_percent}}{100}$$

$$\text{server\_total\_expense} = m \times (F + E + N)$$

---

## 7. Container Cost Allocation

### A. Resource pools

The shared cost $F + E$ is divided into three pools by the policy weights. For each resource $r \in \{cpu, ram, disk\}$, let $u_{r,c}$ be the container's usage in the segment (`cpu_core_hours`, `ram_gb_hours`, `storage_gb_hours`) and:

$$A_r = \max\Big(K_r \times H,\ \sum_j u_{r,j}\Big), \qquad f_{r,c} = \frac{u_{r,c}}{A_r} \quad (0 \text{ if } A_r = 0)$$

The sum runs over **all** containers on the host, including deleted ones with usage in the segment. The `max` guarantees $\sum_c f_{r,c} \le 1$, even with sampling noise.

### B. Container expense

$$\text{cpu\_expense}_c = m \cdot w_{cpu} \cdot f_{cpu,c} \cdot (F+E)$$

$$\text{ram\_expense}_c = m \cdot w_{ram} \cdot f_{ram,c} \cdot (F+E)$$

$$\text{storage\_expense}_c = m \cdot w_{disk} \cdot f_{disk,c} \cdot (F+E)$$

$$\text{network\_expense}_c = m \cdot p_{eff} \cdot b_c$$

$$\text{total\_expense}_c = \text{cpu\_expense}_c + \text{ram\_expense}_c + \text{storage\_expense}_c + \text{network\_expense}_c$$

This is still "usage × unit rate", but the rate comes from your real expenses, for example:

$$\text{effective\_cpu\_rate} = \frac{m \cdot w_{cpu} \cdot (F+E)}{A_{cpu}} \quad \text{per core-hour}$$

A container's compute and storage cost does not change when another container is added (unless usage exceeds capacity).

### C. Breakdown by source (existing API fields)

With $\phi_c = w_{cpu} f_{cpu,c} + w_{ram} f_{ram,c} + w_{disk} f_{disk,c}$:

$$\text{electricity\_allocation}_c = \phi_c \cdot E$$

$$\text{direct\_expense}_c = p_{eff} \cdot b_c \quad \text{(directly billed usage only)}$$

$$\text{overhead\_pct\_amount}_c = (m - 1) \times (\phi_c (F+E) + p_{eff}\, b_c)$$

$$\text{infrastructure\_overhead}_c = \phi_c \cdot F + \text{overhead\_pct\_amount}_c$$

The existing identity still holds:

$$\text{total\_expense}_c = \text{direct\_expense}_c + \text{electricity\_allocation}_c + \text{infrastructure\_overhead}_c$$

The resource breakdown (B) and the source breakdown (C) are two views of the same total. **Never add them together.** `direct_expense` no longer equals CPU + RAM + network + storage.

### D. Unallocated expense

$$\text{unallocated\_expense} = \text{server\_total\_expense} - \sum_c \text{total\_expense}_c$$

It covers idle capacity, the host OS and Docker daemon, non-container processes, images, build cache, logs, unreferenced volumes, host-only traffic and monitoring gaps.

### E. Fully loaded view (optional)

If containers must recover the whole bill (for example, customer recharging):

$$\text{fully\_loaded}_c = \text{total\_expense}_c + \text{unallocated\_expense} \times \frac{\text{total\_expense}_c}{\sum_j \text{total\_expense}_j}$$

These sum to `server_total_expense`. If all totals are 0, leave everything unallocated. Label this view clearly: a single idle container would carry the entire server, and its value changes when other containers change.

### F. Rounding

Calculate with unrounded values. For display, round the server total, then distribute minor units across containers and `unallocated_expense` by the largest-remainder method so that rows add up exactly.

---

## 8. Rate Card (optional chargeback, not actual cost)

The configured unit rates remain available as a **list price** for billing customers or comparing with cloud pricing:

$$\text{list\_price} = \text{cpu\_core\_hours} \times \text{cpu\_cost\_per\_core\_hour} + \text{ram\_gb\_hours} \times \text{ram\_cost\_per\_gb\_hour}$$

$$\quad +\ \text{storage\_gb\_months} \times \text{storage\_cost\_per\_gb\_month} + b_c \times \text{network\_cost\_per\_gb}$$

Report it in its own field. It is **never added** to `total_expense`, electricity or depreciation, and it need not equal the server bill.

---

## 9. Groups (projects, customers)

1. Compute each container once against all host containers (Section 7), then sum unrounded values over $c \in G$.
2. `runtime_hours` and `monitored_hours` are **interval unions** (`UnionIntervalSeconds`). `container_runtime_hours` is the plain sum.
3. Group averages use union runtime, so they describe the group's combined footprint while any member is alive:

$$\text{avg\_ram\_gb} \times \text{runtime\_hours} = \text{ram\_gb\_hours}, \qquad \frac{\text{avg\_cpu\_percent}}{100} \times \text{runtime\_hours} = \text{cpu\_core\_hours}_{monitored}$$

4. Data coverage comes from agent heartbeats, independent of container lifetimes:

$$\text{data\_coverage\_percent} = \frac{\text{monitored powered-on seconds}}{\text{powered-on seconds}} \times 100$$

---

## 10. Forecasts

Used on the Dashboard (`/`), `/api/v1/server/overview`, `/api/v1/containers` and `/api/v1/customers/{id}/overview`. Forecasts are **estimates**.

**Window:** the last 7 days (configurable), from heartbeat data. Forecast usage ($u$, $b$) comes from monitored intervals only, without recovered counters, to match the monitored hours it is divided by. With less than 24 h of monitored time, label the forecast `provisional`; with none, show only the fixed costs and configured-watts electricity.

### A. Server forecast first (average month, 730 h)

Fixed costs are known, so they are **not extrapolated**:

$$F_m = \text{hardware\_depreciation} + \text{internet} + \text{other}$$

$$E_m = \frac{P_{avg}}{1000} \times 730 \times \text{electricity\_cost\_per\_kwh}$$

$P_{avg}$ is the window's metered kWh × 1000 / powered-on hours, or `server_power_watts`. This assumes 24/7 operation; scale 730 for a planned schedule.

For metered network, with $G_W$ billable GB observed in monitored intervals during the window and $h_W$ monitored hours:

$$N_m = \text{network\_cost\_per\_gb} \times \max\Big(0,\ \frac{G_W}{h_W} \times 730 - \text{allowance}\Big)$$

($N_m = 0$ in `flat` mode or when $h_W = 0$.)

$$\text{estimated\_monthly\_expense} = m \times (F_m + E_m + N_m)$$

### B. Allocate the forecast to workloads

For each **non-deleted** workload, let $h_c$ be the monitored hours in the window since it was first seen (including time it was stopped). Require $h_c \ge 1$; flag $h_c < 24$ as `provisional`.

$$q_{r,c} = \frac{u_{r,c}}{K_r \times h_c}, \qquad f_{r,c} = \frac{q_{r,c}}{\max(1,\ \sum_j q_{r,j})}$$

Let $g_c = b_c / h_c$ and $g = G_W / h_W$:

$$n_c = N_m \times \frac{g_c}{\max(g,\ \sum_j g_j)} \quad (0 \text{ if the denominator is } 0)$$

$$\text{estimated\_monthly\_cost}_c = m \times \Big( (w_{cpu} f_{cpu,c} + w_{ram} f_{ram,c} + w_{disk} f_{disk,c})(F_m + E_m) + n_c \Big)$$

The remainder is `estimated_unallocated`. The server estimate is **not** the sum of container estimates; containers plus unallocated equal it.

### C. Other horizons

| Horizon | Formula |
|---|---|
| Daily, in month $M$ | $m \times (F_m / \text{days}_M + E_{24h} + N_m / \text{days}_M)$ |
| Specific calendar month | actual month-to-date + forecast rate × remaining time, with fixed costs totalling exactly $F_m$ and the network allowance applied to the whole month |
| Yearly | $m \times (12 F_m + \frac{P_{avg}}{1000} \times 8760 \times \text{tariff} + 12 N_m)$ |

If depreciation ends during the year, include only the remaining months. Without tariff or usage changes, average month × 12 = yearly.

---

## 11. Edge Cases

| Case | Treatment |
|---|---|
| Idle container | Pays for the RAM and disk it holds, and its small CPU use |
| Paused | RAM and storage; no CPU |
| Stopped | Storage only |
| Runs part of the month | Only its measured usage is charged; no extrapolation of actual costs |
| Periodic batch job | The 7-day window captures daily and weekly cycles, not monthly ones |
| Traffic or CPU spike | Fully counted in actual cost; may distort the forecast |
| Restart between polls | Usage after the last sample of the old boot is lost (undercount) |
| Starts and stops between polls | Runtime recovered if still inspectable; usage lost. Invisible if also deleted |
| Redeployed | History joined by workload key; deleted instances keep their past actual costs |
| Shared volume | Split equally by `RefCount` (policy) |
| Volume left after deletion | Unallocated until referenced again |
| No containers | Whole server expense is unallocated |
| Agent down | Fixed costs and electricity still accrue; CPU and network partly recovered |
| Server powered off | Fixed costs accrue; no estimated electricity |

---

## 12. Worked Example

30-day month (720 h), 8 logical CPUs, 32 GiB RAM, 1000 GiB disk. Depreciation 25, internet 40 (`flat`), other 5, average 50 W, 0.20 per kWh, 0% overhead. Any currency.

$$F = 70, \qquad E = 0.05 \times 720 \times 0.20 = 7.20, \qquad \text{server total} = 77.20$$

Containers: **web** (720 h, 0.5 CPU, 4 GiB, 50 GiB disk), **db** (720 h, 0.01 CPU, 2 GiB, 100 GiB disk), **batch** (runs 72 h at 4 CPUs and 8 GiB; keeps 20 GiB disk all month).

| Row | CPU | RAM | Disk | Total | Fully loaded |
|---|---:|---:|---:|---:|---:|
| web | 2.8950 | 2.8950 | 0.3860 | 6.1760 | 41.45 |
| db | 0.0579 | 1.4475 | 0.7720 | 2.2774 | 15.28 |
| batch | 2.3160 | 0.5790 | 0.1544 | 3.0494 | 20.47 |
| unallocated | | | | 65.6972 | 0.00 |
| **server** | | | | **77.2000** | **77.20** |

The large unallocated amount means the server is mostly idle.

At the same usage rates, an average month (730 h) is $70 + 7.30 = 77.30$ and a year is $927.60$. A day in a 30-day month is $70/30 + 0.24 = 2.57$.

---

## 13. Accuracy Limits

- **Electricity** from average watts is an estimate. Power varies with load, disks and temperature. Only a meter captures the total, and no meter can split it by container.
- **Depreciation** is an accounting estimate of useful life and resale value, not a monthly bill.
- **Weights** are a policy. CPU, RAM and disk are bought together.
- **RAM working set** is sampled; short peaks between polls are missed. Reserved but unused memory is not charged.
- **Storage** omits logs, bind mounts, images and build cache.
- **Network** counters include internal traffic. Container shares of a metered bill are approximate.
- **Not measured:** GPU, disk IOPS and wear (block I/O is recorded but not priced), swap, your own labour time, financing cost.
- **Check against reality:** compare `server_total_expense` inputs with actual bills and meter readings periodically.

---

## 14. Changes From the Previous Logic

| # | Previous problem | Correction | Where |
|---|---|---|---|
| 1 | Unit rates for CPU/RAM/storage added on top of electricity and depreciation (double counting) | Rates derived from real expenses; configured rates only in the rate card | calculator |
| 2 | Per-GB network charge added on top of the internet fee | `flat` / `metered` modes | calculator |
| 3 | Idle server cost forced onto whatever ran | Capacity-based shares plus unallocated | calculator |
| 4 | Server hours = longest single container; redeploys or agent downtime lost cost | Calendar powered-on time | calculator |
| 5 | Projection divided each cost by that container's monitored time (could total 192%) | Server forecast first, then allocation | server |
| 6 | Deleted instances dropped from the server estimate (a redeploy could show 50%) | Same as above, plus workload keys | monitor, server |
| 7 | Fixed fees pro-rated by 720 h (12.17 fees a year); 720 h × 12 misses 120 h of a year | Calendar months; 730 h; 8,760 h | calculator |
| 8 | Pause/unpause re-added lifetime CPU and network | Boot test uses `started_at` only | monitor |
| 9 | Removing a network interface could re-count traffic | Per-interface counters, never negative, no reset within a boot | monitor |
| 10 | Starts and stops mis-timed by up to one poll; paused RAM ignored | Clip with `started_at` / `finished_at` | monitor |
| 11 | Exact counter totals discarded across gaps | Recovered separately | monitor |
| 12 | `storage_seconds` used but never defined; unknown volume sizes unhandled | Defined; `-1` treated as unknown | monitor |
| 13 | cgroup v1 memory subtracted all `cache` | `total_inactive_file` | monitor |

### Migration notes

- Add the settings marked **New**, and store `finished_at`, workload key, per-interface counters, recovered counters, `storage_seconds` and heartbeats.
- Historical rollups cannot be fully repaired (pause double counts, missing fields). Mark the cut-over date.
- `direct_expense` changes meaning. Add `unallocated_expense`, `list_price` and `estimated_unallocated` to the API and UI.

### Required tests

1. Containers + unallocated = server total, for actual and forecast, before and after rounding.
2. Two 12 h replacement containers cost the same as one 24 h container with equal usage.
3. A container added one hour ago cannot raise the server forecast above the server formula.
4. Pause/unpause, restart, interface removal and agent outage never duplicate counters.
5. Every full calendar month charges exactly one monthly fee.
6. Rollup + raw queries equal raw-only queries.
7. Section 12 reproduces exactly.