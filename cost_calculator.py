from typing import Any, Dict, List, Optional

from config import DB_PATH, GAP_MULTIPLIER
from database import (
    get_all_containers,
    get_all_metrics_tuples_in_range,
    get_container_events,
    get_container_metrics,
    get_hourly_rollups_summary,
    get_settings,
)

BYTES_PER_GB = 1024.0 ** 3
SECONDS_PER_HOUR = 3600.0
HOURS_PER_MONTH = 720.0  # 30 days * 24 hours
SECONDS_PER_MONTH = HOURS_PER_MONTH * SECONDS_PER_HOUR


def _integrate_container_samples(
    samples: List[Dict[str, Any]],
    max_gap_seconds: int,
) -> Dict[str, Any]:
    """
    Integrate a chronological list of metric samples for one container.
    Handles counter resets, container restarts, and monitoring gaps without assuming
    missing metrics are zero.
    """
    if not samples:
        return {
            "sample_count": 0,
            "monitored_seconds": 0,
            "gap_seconds": 0,
            "gap_count": 0,
            "runtime_seconds": 0,
            "cpu_core_hours": 0.0,
            "avg_cpu_percent": 0.0,
            "peak_cpu_percent": 0.0,
            "ram_gb_hours": 0.0,
            "avg_ram_gb": 0.0,
            "net_rx_gb": 0.0,
            "net_tx_gb": 0.0,
            "blk_read_gb": 0.0,
            "blk_write_gb": 0.0,
            "storage_gb_months": 0.0,
            "avg_storage_gb": 0.0,
            "counter_resets": 0,
        }

    monitored_seconds = 0
    gap_seconds = 0
    gap_count = 0
    runtime_seconds = 0
    cpu_ns_total = 0
    ram_byte_seconds = 0.0
    storage_byte_seconds = 0.0
    storage_seconds = 0
    net_rx_total = 0
    net_tx_total = 0
    blk_read_total = 0
    blk_write_total = 0
    counter_resets = 0

    peak_cpu_percent = 0.0
    for s in samples:
        if s.get("status") == "running" and s.get("cpu_percent") is not None:
            peak_cpu_percent = max(peak_cpu_percent, float(s["cpu_percent"]))

    for i in range(1, len(samples)):
        prev = samples[i - 1]
        curr = samples[i]
        dt = int(curr["timestamp"]) - int(prev["timestamp"])
        if dt <= 0:
            continue

        if dt > max_gap_seconds:
            gap_seconds += dt
            gap_count += 1
            continue

        monitored_seconds += dt

        # Storage is consumed even when stopped (as long as container exists)
        if curr.get("status") != "deleted":
            prev_st = float(prev.get("storage_bytes") or 0)
            curr_st = float(curr.get("storage_bytes") or 0)
            storage_byte_seconds += ((prev_st + curr_st) / 2.0) * dt
            storage_seconds += dt

        if curr.get("status") == "running":
            runtime_seconds += dt

            same_boot = (
                prev.get("status") == "running"
                and prev.get("started_at") is not None
                and prev.get("started_at") == curr.get("started_at")
            )

            # CPU accumulated nanoseconds -> core-hours
            if curr.get("cpu_total_ns") is not None:
                curr_cpu = int(curr["cpu_total_ns"])
                prev_cpu = int(prev["cpu_total_ns"]) if prev.get("cpu_total_ns") is not None else None
                if same_boot and prev_cpu is not None and curr_cpu >= prev_cpu:
                    cpu_ns_total += curr_cpu - prev_cpu
                else:
                    if same_boot and prev_cpu is not None and curr_cpu < prev_cpu:
                        counter_resets += 1
                    cpu_ns_total += curr_cpu

            # RAM working set integrated over time
            curr_mem = curr.get("memory_bytes")
            prev_mem = prev.get("memory_bytes")
            if curr_mem is not None:
                if prev.get("status") == "running" and prev_mem is not None:
                    avg_mem = (float(prev_mem) + float(curr_mem)) / 2.0
                else:
                    avg_mem = float(curr_mem)
                ram_byte_seconds += avg_mem * dt

            # Cumulative network & block I/O counters
            for col, acc_name in (
                ("net_rx_bytes", "net_rx"),
                ("net_tx_bytes", "net_tx"),
                ("blk_read_bytes", "blk_read"),
                ("blk_write_bytes", "blk_write"),
            ):
                curr_val = int(curr.get(col) or 0)
                prev_val = int(prev.get(col) or 0)
                if same_boot and curr_val >= prev_val:
                    delta = curr_val - prev_val
                else:
                    delta = curr_val
                if acc_name == "net_rx":
                    net_rx_total += delta
                elif acc_name == "net_tx":
                    net_tx_total += delta
                elif acc_name == "blk_read":
                    blk_read_total += delta
                elif acc_name == "blk_write":
                    blk_write_total += delta

    cpu_core_hours = cpu_ns_total / (1_000_000_000.0 * SECONDS_PER_HOUR)
    avg_cpu_percent = (
        (cpu_ns_total / 1_000_000_000.0) / float(runtime_seconds) * 100.0
        if runtime_seconds > 0
        else 0.0
    )
    ram_gb_hours = ram_byte_seconds / (BYTES_PER_GB * SECONDS_PER_HOUR)
    avg_ram_gb = (
        (ram_byte_seconds / float(runtime_seconds)) / BYTES_PER_GB
        if runtime_seconds > 0
        else 0.0
    )
    storage_gb_months = storage_byte_seconds / (BYTES_PER_GB * SECONDS_PER_MONTH)
    avg_storage_gb = (
        (storage_byte_seconds / float(storage_seconds)) / BYTES_PER_GB
        if storage_seconds > 0
        else float(samples[-1].get("storage_bytes") or 0) / BYTES_PER_GB
    )

    return {
        "sample_count": len(samples),
        "monitored_seconds": monitored_seconds,
        "gap_seconds": gap_seconds,
        "gap_count": gap_count,
        "runtime_seconds": runtime_seconds,
        "cpu_ns_total": cpu_ns_total,
        "cpu_core_hours": cpu_core_hours,
        "avg_cpu_percent": avg_cpu_percent,
        "peak_cpu_percent": peak_cpu_percent,
        "ram_byte_seconds": ram_byte_seconds,
        "ram_gb_hours": ram_gb_hours,
        "avg_ram_gb": avg_ram_gb,
        "net_rx_bytes": net_rx_total,
        "net_tx_bytes": net_tx_total,
        "net_rx_gb": net_rx_total / BYTES_PER_GB,
        "net_tx_gb": net_tx_total / BYTES_PER_GB,
        "blk_read_bytes": blk_read_total,
        "blk_write_bytes": blk_write_total,
        "blk_read_gb": blk_read_total / BYTES_PER_GB,
        "blk_write_gb": blk_write_total / BYTES_PER_GB,
        "storage_byte_seconds": storage_byte_seconds,
        "storage_seconds": storage_seconds,
        "storage_gb_months": storage_gb_months,
        "avg_storage_gb": avg_storage_gb,
        "counter_resets": counter_resets,
    }


def _integrate_container_tuples(
    samples: List[tuple],
    max_gap_seconds: int,
) -> Dict[str, Any]:
    """
    Fast tuple-based version of _integrate_container_samples.
    Tuple indices:
      1: timestamp, 2: status, 3: started_at, 4: cpu_percent, 5: cpu_total_ns,
      6: memory_bytes, 7: net_rx_bytes, 8: net_tx_bytes,
      9: blk_read_bytes, 10: blk_write_bytes, 11: storage_bytes
    """
    if not samples:
        return _integrate_container_samples([], max_gap_seconds)

    monitored_seconds = 0
    gap_seconds = 0
    gap_count = 0
    runtime_seconds = 0
    cpu_ns_total = 0
    ram_byte_seconds = 0.0
    storage_byte_seconds = 0.0
    storage_seconds = 0
    net_rx_total = 0
    net_tx_total = 0
    blk_read_total = 0
    blk_write_total = 0
    counter_resets = 0

    peak_cpu_percent = 0.0
    for s in samples:
        if s[2] == "running" and s[4] is not None:
            cp = float(s[4])
            if cp > peak_cpu_percent:
                peak_cpu_percent = cp

    for i in range(1, len(samples)):
        prev = samples[i - 1]
        curr = samples[i]
        dt = int(curr[1]) - int(prev[1])
        if dt <= 0:
            continue

        if dt > max_gap_seconds:
            gap_seconds += dt
            gap_count += 1
            continue

        monitored_seconds += dt

        if curr[2] != "deleted":
            prev_st = float(prev[11] or 0)
            curr_st = float(curr[11] or 0)
            storage_byte_seconds += ((prev_st + curr_st) / 2.0) * dt
            storage_seconds += dt

        if curr[2] == "running":
            runtime_seconds += dt

            same_boot = (
                prev[2] == "running"
                and prev[3] is not None
                and prev[3] == curr[3]
            )

            if curr[5] is not None:
                curr_cpu = int(curr[5])
                prev_cpu = int(prev[5]) if prev[5] is not None else None
                if same_boot and prev_cpu is not None and curr_cpu >= prev_cpu:
                    cpu_ns_total += curr_cpu - prev_cpu
                else:
                    if same_boot and prev_cpu is not None and curr_cpu < prev_cpu:
                        counter_resets += 1
                    cpu_ns_total += curr_cpu

            curr_mem = curr[6]
            prev_mem = prev[6]
            if curr_mem is not None:
                if prev[2] == "running" and prev_mem is not None:
                    avg_mem = (float(prev_mem) + float(curr_mem)) / 2.0
                else:
                    avg_mem = float(curr_mem)
                ram_byte_seconds += avg_mem * dt

            for idx, acc in ((7, 0), (8, 1), (9, 2), (10, 3)):
                curr_val = int(curr[idx] or 0)
                prev_val = int(prev[idx] or 0)
                delta = (curr_val - prev_val) if (same_boot and curr_val >= prev_val) else curr_val
                if acc == 0:
                    net_rx_total += delta
                elif acc == 1:
                    net_tx_total += delta
                elif acc == 2:
                    blk_read_total += delta
                else:
                    blk_write_total += delta

    cpu_core_hours = cpu_ns_total / (1_000_000_000.0 * SECONDS_PER_HOUR)
    avg_cpu_percent = (
        (cpu_ns_total / 1_000_000_000.0) / float(runtime_seconds) * 100.0
        if runtime_seconds > 0
        else 0.0
    )
    ram_gb_hours = ram_byte_seconds / (BYTES_PER_GB * SECONDS_PER_HOUR)
    avg_ram_gb = (
        (ram_byte_seconds / float(runtime_seconds)) / BYTES_PER_GB
        if runtime_seconds > 0
        else 0.0
    )
    storage_gb_months = storage_byte_seconds / (BYTES_PER_GB * SECONDS_PER_MONTH)
    avg_storage_gb = (
        (storage_byte_seconds / float(storage_seconds)) / BYTES_PER_GB
        if storage_seconds > 0
        else float(samples[-1][11] or 0) / BYTES_PER_GB
    )

    return {
        "sample_count": len(samples),
        "monitored_seconds": monitored_seconds,
        "gap_seconds": gap_seconds,
        "gap_count": gap_count,
        "runtime_seconds": runtime_seconds,
        "cpu_ns_total": cpu_ns_total,
        "cpu_core_hours": cpu_core_hours,
        "avg_cpu_percent": avg_cpu_percent,
        "peak_cpu_percent": peak_cpu_percent,
        "ram_byte_seconds": ram_byte_seconds,
        "ram_gb_hours": ram_gb_hours,
        "avg_ram_gb": avg_ram_gb,
        "net_rx_bytes": net_rx_total,
        "net_tx_bytes": net_tx_total,
        "net_rx_gb": net_rx_total / BYTES_PER_GB,
        "net_tx_gb": net_tx_total / BYTES_PER_GB,
        "blk_read_bytes": blk_read_total,
        "blk_write_bytes": blk_write_total,
        "blk_read_gb": blk_read_total / BYTES_PER_GB,
        "blk_write_gb": blk_write_total / BYTES_PER_GB,
        "storage_byte_seconds": storage_byte_seconds,
        "storage_seconds": storage_seconds,
        "storage_gb_months": storage_gb_months,
        "avg_storage_gb": avg_storage_gb,
        "counter_resets": counter_resets,
    }


def _compute_share(
    usage: Dict[str, Any],
    total_cpu_ch: float,
    total_ram_gbh: float,
    total_runtime_s: int,
) -> float:
    """Compute a container's non-overlapping share of server-level costs."""
    if total_cpu_ch > 0 and total_ram_gbh > 0:
        return 0.70 * (usage["cpu_core_hours"] / total_cpu_ch) + 0.30 * (
            usage["ram_gb_hours"] / total_ram_gbh
        )
    if total_cpu_ch > 0:
        return usage["cpu_core_hours"] / total_cpu_ch
    if total_ram_gbh > 0:
        return usage["ram_gb_hours"] / total_ram_gbh
    if total_runtime_s > 0:
        return usage["runtime_seconds"] / float(total_runtime_s)
    return 0.0


def _combine_usage_parts(parts: List[Dict[str, Any]]) -> Dict[str, Any]:
    """Combine pre-aggregated rollup stats and boundary-hour integrated stats."""
    sample_count = sum(p["sample_count"] for p in parts)
    monitored_seconds = sum(p["monitored_seconds"] for p in parts)
    gap_seconds = sum(p["gap_seconds"] for p in parts)
    gap_count = sum(p["gap_count"] for p in parts)
    runtime_seconds = sum(p["runtime_seconds"] for p in parts)
    cpu_ns_total = sum(p["cpu_ns_total"] for p in parts)
    peak_cpu_percent = max((p["peak_cpu_percent"] for p in parts), default=0.0)
    ram_byte_seconds = sum(p["ram_byte_seconds"] for p in parts)
    net_rx_bytes = sum(p["net_rx_bytes"] for p in parts)
    net_tx_bytes = sum(p["net_tx_bytes"] for p in parts)
    blk_read_bytes = sum(p["blk_read_bytes"] for p in parts)
    blk_write_bytes = sum(p["blk_write_bytes"] for p in parts)
    storage_byte_seconds = sum(p["storage_byte_seconds"] for p in parts)
    storage_seconds = sum(p["storage_seconds"] for p in parts)
    counter_resets = sum(p["counter_resets"] for p in parts)

    cpu_core_hours = cpu_ns_total / (1_000_000_000.0 * SECONDS_PER_HOUR)
    avg_cpu_percent = ((cpu_ns_total / 1_000_000_000.0) / float(runtime_seconds) * 100.0) if runtime_seconds > 0 else 0.0
    ram_gb_hours = ram_byte_seconds / (BYTES_PER_GB * SECONDS_PER_HOUR)
    avg_ram_gb = ((ram_byte_seconds / float(runtime_seconds)) / BYTES_PER_GB) if runtime_seconds > 0 else 0.0
    storage_gb_months = storage_byte_seconds / (BYTES_PER_GB * SECONDS_PER_MONTH)
    avg_storage_gb = ((storage_byte_seconds / float(storage_seconds)) / BYTES_PER_GB) if storage_seconds > 0 else 0.0

    return {
        "sample_count": sample_count,
        "monitored_seconds": monitored_seconds,
        "gap_seconds": gap_seconds,
        "gap_count": gap_count,
        "runtime_seconds": runtime_seconds,
        "cpu_core_hours": cpu_core_hours,
        "avg_cpu_percent": avg_cpu_percent,
        "peak_cpu_percent": peak_cpu_percent,
        "ram_gb_hours": ram_gb_hours,
        "avg_ram_gb": avg_ram_gb,
        "net_rx_gb": net_rx_bytes / BYTES_PER_GB,
        "net_tx_gb": net_tx_bytes / BYTES_PER_GB,
        "blk_read_gb": blk_read_bytes / BYTES_PER_GB,
        "blk_write_gb": blk_write_bytes / BYTES_PER_GB,
        "storage_gb_months": storage_gb_months,
        "avg_storage_gb": avg_storage_gb,
        "counter_resets": counter_resets,
    }


def calculate_all_containers_cost(
    start_ts: int,
    end_ts: int,
    db_path: str = DB_PATH,
    settings: Optional[Dict[str, float]] = None,
) -> Dict[str, Any]:
    """
    Calculate measured usage and allocated hosting costs for all containers
    in [start_ts, end_ts]. Uses hourly_rollups for interior hours and raw metrics
    only for partial boundary hours (with automatic raw fallback if rollups are absent).
    """
    if settings is None:
        settings = get_settings(db_path)

    poll_interval = float(settings.get("poll_interval_seconds", 30.0))
    max_gap = max(120, int(poll_interval * GAP_MULTIPLIER))

    containers = get_all_containers(db_path)
    usage_by_cid: Dict[str, Dict[str, Any]] = {}

    first_full_hour = ((start_ts + 3599) // 3600) * 3600
    last_full_hour = (end_ts // 3600) * 3600

    rollups_map: Dict[str, Dict[str, Any]] = {}
    if (end_ts - start_ts) > 7200 and first_full_hour < last_full_hour:
        rollups_map = get_hourly_rollups_summary(first_full_hour, last_full_hour, db_path)

    if rollups_map:
        left_metrics = (
            get_all_metrics_tuples_in_range(start_ts, first_full_hour - 1, db_path)
            if start_ts < first_full_hour
            else {}
        )
        right_start = max(start_ts, last_full_hour - max_gap)
        right_metrics = (
            get_all_metrics_tuples_in_range(right_start, end_ts, db_path)
            if last_full_hour <= end_ts
            else {}
        )
        for c in containers:
            cid = c["id"]
            parts: List[Dict[str, Any]] = []
            if cid in left_metrics:
                parts.append(_integrate_container_tuples(left_metrics[cid], max_gap))
            if cid in rollups_map:
                parts.append(rollups_map[cid])
            if cid in right_metrics:
                # Only count intervals whose end timestamp >= last_full_hour so we include
                # the boundary-crossing interval without double-counting interior rollups
                rm = right_metrics[cid]
                last_before = None
                right_slice: List[tuple] = []
                for s in rm:
                    if int(s[1]) < last_full_hour:
                        last_before = s
                    else:
                        if not right_slice and last_before is not None:
                            right_slice.append(last_before)
                        right_slice.append(s)
                if len(right_slice) >= 2:
                    parts.append(_integrate_container_tuples(right_slice, max_gap))
            usage_by_cid[cid] = _combine_usage_parts(parts) if parts else _integrate_container_tuples([], max_gap)
    else:
        metrics_by_cid = get_all_metrics_tuples_in_range(start_ts, end_ts, db_path)
        for c in containers:
            cid = c["id"]
            samples = metrics_by_cid.get(cid, [])
            usage_by_cid[cid] = _integrate_container_tuples(samples, max_gap)

    total_cpu_ch = sum(u["cpu_core_hours"] for u in usage_by_cid.values())
    total_ram_gbh = sum(u["ram_gb_hours"] for u in usage_by_cid.values())
    total_runtime_s = sum(u["runtime_seconds"] for u in usage_by_cid.values())
    host_monitored_seconds = max(
        (u["monitored_seconds"] for u in usage_by_cid.values()),
        default=0,
    )

    effective_hours = host_monitored_seconds / SECONDS_PER_HOUR
    requested_hours = max(0.0, (end_ts - start_ts) / SECONDS_PER_HOUR)

    # Server-level costs over the actually monitored span
    server_electricity_total = (
        (float(settings["server_power_watts"]) / 1000.0)
        * effective_hours
        * float(settings["electricity_cost_per_kwh"])
    )
    server_fixed_infra_total = (
        float(settings["monthly_internet_expense"])
        + float(settings["monthly_hardware_depreciation"])
    ) * (effective_hours / HOURS_PER_MONTH)

    results: Dict[str, Dict[str, Any]] = {}
    for c in containers:
        cid = c["id"]
        u = usage_by_cid[cid]
        share = _compute_share(u, total_cpu_ch, total_ram_gbh, total_runtime_s)

        # Direct resource expenses (actual measured usage * configured unit rates)
        cpu_expense = u["cpu_core_hours"] * float(settings["cpu_cost_per_core_hour"])
        ram_expense = u["ram_gb_hours"] * float(settings["ram_cost_per_gb_hour"])
        network_expense = (u["net_rx_gb"] + u["net_tx_gb"]) * float(settings["network_cost_per_gb"])
        storage_expense = u["storage_gb_months"] * float(settings["storage_cost_per_gb_month"])
        direct_expense = cpu_expense + ram_expense + network_expense + storage_expense

        # Allocated server-level expenses (estimated pro-rata share)
        electricity_allocation = server_electricity_total * share
        fixed_infra_allocation = server_fixed_infra_total * share

        subtotal = direct_expense + electricity_allocation + fixed_infra_allocation
        overhead_pct_amount = subtotal * (float(settings["additional_overhead_percent"]) / 100.0)
        infrastructure_overhead = fixed_infra_allocation + overhead_pct_amount

        total_expense = direct_expense + electricity_allocation + infrastructure_overhead
        coverage_pct = (
            min(100.0, (u["monitored_seconds"] / float(end_ts - start_ts)) * 100.0)
            if end_ts > start_ts
            else 0.0
        )

        results[cid] = {
            "container_id": cid,
            "name": c["name"],
            "short_id": c["short_id"],
            "status": c["status"],
            "runtime_hours": round(u["runtime_seconds"] / SECONDS_PER_HOUR, 3),
            "monitored_seconds": u["monitored_seconds"],
            "monitored_hours": round(u["monitored_seconds"] / SECONDS_PER_HOUR, 3),
            "gap_hours": round(u["gap_seconds"] / SECONDS_PER_HOUR, 3),
            "gap_count": u["gap_count"],
            "data_coverage_percent": round(coverage_pct, 1),
            "avg_cpu_percent": round(u["avg_cpu_percent"], 2),
            "peak_cpu_percent": round(u["peak_cpu_percent"], 2),
            "cpu_core_hours": round(u["cpu_core_hours"], 4),
            "avg_ram_gb": round(u["avg_ram_gb"], 4),
            "ram_gb_hours": round(u["ram_gb_hours"], 4),
            "net_rx_gb": round(u["net_rx_gb"], 4),
            "net_tx_gb": round(u["net_tx_gb"], 4),
            "blk_read_gb": round(u["blk_read_gb"], 4),
            "blk_write_gb": round(u["blk_write_gb"], 4),
            "storage_gb": round(u["avg_storage_gb"], 4),
            "storage_gb_months": round(u["storage_gb_months"], 5),
            "cpu_expense": round(cpu_expense, 2),
            "ram_expense": round(ram_expense, 2),
            "network_expense": round(network_expense, 2),
            "storage_expense": round(storage_expense, 2),
            "direct_expense": round(direct_expense, 2),
            "electricity_allocation": round(electricity_allocation, 2),
            "fixed_infra_allocation": round(fixed_infra_allocation, 2),
            "overhead_percent_amount": round(overhead_pct_amount, 2),
            "infrastructure_overhead": round(infrastructure_overhead, 2),
            "estimated_allocated_expense": round(electricity_allocation + infrastructure_overhead, 2),
            "total_expense": round(total_expense, 2),
            "cpu_expense_raw": cpu_expense,
            "ram_expense_raw": ram_expense,
            "network_expense_raw": network_expense,
            "storage_expense_raw": storage_expense,
            "electricity_allocation_raw": electricity_allocation,
            "infrastructure_overhead_raw": infrastructure_overhead,
            "total_expense_raw": total_expense,
            "resource_share_percent": round(share * 100.0, 2),
            "counter_resets": u["counter_resets"],
            "sample_count": u["sample_count"],
        }

    total_server_expense = round(sum(r["total_expense"] for r in results.values()), 2)
    return {
        "start_ts": start_ts,
        "end_ts": end_ts,
        "requested_hours": round(requested_hours, 2),
        "effective_monitored_hours": round(effective_hours, 2),
        "total_server_expense": total_server_expense,
        "containers": results,
    }


def calculate_container_cost(
    container_id: str,
    start_ts: int,
    end_ts: int,
    db_path: str = DB_PATH,
) -> Optional[Dict[str, Any]]:
    """Calculate detailed cost & usage breakdown for a single container in [start_ts, end_ts]."""
    all_res = calculate_all_containers_cost(start_ts, end_ts, db_path=db_path)
    c_res = all_res["containers"].get(container_id)
    if c_res is None:
        return None
    events = get_container_events(container_id, start_ts=start_ts, end_ts=end_ts, db_path=db_path)
    restart_events = sum(1 for e in events if e["event_type"] == "restarted")
    c_res["restart_events_in_range"] = restart_events
    c_res["start_ts"] = start_ts
    c_res["end_ts"] = end_ts
    return c_res


def _union_interval_seconds(intervals: List[tuple]) -> int:
    """Merge overlapping (start, end) intervals and return total covered seconds."""
    if not intervals:
        return 0
    sorted_iv = sorted(intervals)
    total = 0
    cur_start, cur_end = sorted_iv[0]
    for s, e in sorted_iv[1:]:
        if s <= cur_end:
            if e > cur_end:
                cur_end = e
        else:
            total += cur_end - cur_start
            cur_start, cur_end = s, e
    total += cur_end - cur_start
    return total


def calculate_group_containers_cost(
    container_ids: List[str],
    start_ts: int,
    end_ts: int,
    db_path: str = DB_PATH,
) -> Optional[Dict[str, Any]]:
    """
    Calculate aggregated cost & usage breakdown for a group of containers
    in [start_ts, end_ts] without double-counting shared server expenses.
    Uses interval-union for wall-clock runtime and coverage so redeployed containers
    (sequential old + new IDs) and concurrent containers both aggregate accurately.
    """
    unique_ids = list(dict.fromkeys(cid for cid in container_ids if cid))
    if not unique_ids:
        return None

    all_res = calculate_all_containers_cost(start_ts, end_ts, db_path=db_path)
    members: List[Dict[str, Any]] = []
    for cid in unique_ids:
        c_res = all_res["containers"].get(cid)
        if c_res is not None:
            events = get_container_events(cid, start_ts=start_ts, end_ts=db_ts_end(end_ts), db_path=db_path) if False else get_container_events(cid, start_ts=start_ts, end_ts=end_ts, db_path=db_path)
            c_res["restart_events_in_range"] = sum(1 for e in events if e["event_type"] == "restarted")
            members.append(c_res)

    if not members:
        return None
    if len(members) == 1:
        single = dict(members[0])
        single["start_ts"] = start_ts
        single["end_ts"] = end_ts
        single["per_container"] = members
        return single

    settings = get_settings(db_path)
    poll_interval = float(settings.get("poll_interval_seconds", 30.0))
    max_gap = max(120, int(poll_interval * GAP_MULTIPLIER))
    metrics_by_cid = get_all_metrics_tuples_in_range(start_ts, end_ts, db_path)

    monitored_intervals: List[tuple] = []
    running_intervals: List[tuple] = []
    for m in members:
        samples = metrics_by_cid.get(m["container_id"], [])
        for i in range(1, len(samples)):
            t0 = int(samples[i - 1][1])
            t1 = int(samples[i][1])
            dt = t1 - t0
            if 0 < dt <= max_gap:
                monitored_intervals.append((t0, t1))
                if samples[i][2] == "running":
                    running_intervals.append((t0, t1))

    union_monitored_s = _union_interval_seconds(monitored_intervals)
    union_running_s = _union_interval_seconds(running_intervals)

    total_cpu_ch = sum(m["cpu_core_hours"] for m in members)
    total_container_runtime_h = sum(m["runtime_hours"] for m in members)
    total_ram_gbh = sum(m["ram_gb_hours"] for m in members)

    wall_runtime_h = union_running_s / SECONDS_PER_HOUR
    union_monitored_h = union_monitored_s / SECONDS_PER_HOUR
    coverage_pct = (
        min(100.0, (union_monitored_s / float(end_ts - start_ts)) * 100.0)
        if end_ts > start_ts
        else 0.0
    )
    avg_cpu_pct = (total_cpu_ch / wall_runtime_h * 100.0) if wall_runtime_h > 0 else 0.0
    avg_ram_gb = (total_ram_gbh / wall_runtime_h) if wall_runtime_h > 0 else 0.0

    # Sum unrounded per-container costs to avoid rounding drift across group members
    cpu_expense = sum(m.get("cpu_expense_raw", m["cpu_expense"]) for m in members)
    ram_expense = sum(m.get("ram_expense_raw", m["ram_expense"]) for m in members)
    network_expense = sum(m.get("network_expense_raw", m["network_expense"]) for m in members)
    storage_expense = sum(m.get("storage_expense_raw", m["storage_expense"]) for m in members)
    electricity_allocation = sum(m.get("electricity_allocation_raw", m["electricity_allocation"]) for m in members)
    infrastructure_overhead = sum(m.get("infrastructure_overhead_raw", m["infrastructure_overhead"]) for m in members)
    total_expense = sum(m.get("total_expense_raw", m["total_expense"]) for m in members)

    return {
        "container_count": len(members),
        "runtime_hours": round(wall_runtime_h, 3),
        "container_runtime_hours": round(total_container_runtime_h, 3),
        "requested_hours": round(max(0.0, (end_ts - start_ts) / SECONDS_PER_HOUR), 2),
        "monitored_hours": round(union_monitored_h, 3),
        "gap_hours": round(max(0.0, (end_ts - start_ts - union_monitored_s) / SECONDS_PER_HOUR) if end_ts > start_ts and union_monitored_s > 0 else 0.0, 3),
        "gap_count": max(0, len(monitored_intervals) and sum(m["gap_count"] for m in members)),
        "data_coverage_percent": round(coverage_pct, 1),
        "avg_cpu_percent": round(avg_cpu_pct, 2),
        "peak_cpu_percent": round(max((m["peak_cpu_percent"] for m in members), default=0.0), 2),
        "cpu_core_hours": round(total_cpu_ch, 4),
        "avg_ram_gb": round(avg_ram_gb, 4),
        "ram_gb_hours": round(total_ram_gbh, 4),
        "net_rx_gb": round(sum(m["net_rx_gb"] for m in members), 4),
        "net_tx_gb": round(sum(m["net_tx_gb"] for m in members), 4),
        "storage_gb": round(sum(m["storage_gb"] for m in members) if len({m["name"] for m in members}) == len(members) else max((m["storage_gb"] for m in members), default=0.0), 4),
        "cpu_expense": round(cpu_expense, 2),
        "ram_expense": round(ram_expense, 2),
        "network_expense": round(network_expense, 2),
        "storage_expense": round(storage_expense, 2),
        "electricity_allocation": round(electricity_allocation, 2),
        "infrastructure_overhead": round(infrastructure_overhead, 2),
        "total_expense": round(total_expense, 2),
        "resource_share_percent": round(sum(m["resource_share_percent"] for m in members), 2),
        "restart_events_in_range": sum(m["restart_events_in_range"] for m in members),
        "sample_count": max((m["sample_count"] for m in members), default=0),
        "start_ts": start_ts,
        "end_ts": end_ts,
        "per_container": members,
    }


def calculate_cost_timeseries(
    container_id: str,
    start_ts: int,
    end_ts: int,
    db_path: str = DB_PATH,
) -> List[Dict[str, Any]]:
    """
    Break [start_ts, end_ts] into hourly (<=48h) or daily (>48h) buckets
    to plot hosting expense over time for a container.
    """
    span = max(1, end_ts - start_ts)
    bucket_size = 3600 if span <= 48 * 3600 else 86400
    settings = get_settings(db_path)
    poll_interval = float(settings.get("poll_interval_seconds", 30.0))
    max_gap = max(120, int(poll_interval * GAP_MULTIPLIER))

    samples = get_container_metrics(container_id, start_ts=start_ts, end_ts=end_ts, db_path=db_path)
    if not samples:
        return []

    buckets: Dict[int, List[Dict[str, Any]]] = {}
    for s in samples:
        b_start = (int(s["timestamp"]) // bucket_size) * bucket_size
        buckets.setdefault(b_start, []).append(s)

    series = []
    for b_start in sorted(buckets.keys()):
        b_samples = buckets[b_start]
        u = _integrate_container_samples(b_samples, max_gap)
        cpu_cost = u["cpu_core_hours"] * float(settings["cpu_cost_per_core_hour"])
        ram_cost = u["ram_gb_hours"] * float(settings["ram_cost_per_gb_hour"])
        net_cost = (u["net_rx_gb"] + u["net_tx_gb"]) * float(settings["network_cost_per_gb"])
        storage_cost = u["storage_gb_months"] * float(settings["storage_cost_per_gb_month"])
        direct = cpu_cost + ram_cost + net_cost + storage_cost
        overhead = direct * (float(settings["additional_overhead_percent"]) / 100.0)
        series.append(
            {
                "timestamp": b_start,
                "direct_cost": round(direct, 2),
                "total_cost_with_overhead": round(direct + overhead, 2),
                "cpu_cost": round(cpu_cost, 2),
                "ram_cost": round(ram_cost, 2),
                "network_cost": round(net_cost, 2),
                "storage_cost": round(storage_cost, 2),
            }
        )
    return series
