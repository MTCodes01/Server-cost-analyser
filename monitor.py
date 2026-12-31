from collections import Counter
import concurrent.futures
import logging
import re
import threading
import time
from datetime import datetime, timezone
from typing import Any, Dict, List, Optional, Tuple

import docker
from docker.errors import APIError, DockerException, NotFound

from config import DB_PATH, DEFAULT_POLL_INTERVAL, GAP_MULTIPLIER
from database import get_connection, get_settings

logger = logging.getLogger("cost_tracker.monitor")

_ISO_FRAC_RE = re.compile(r"\.(\d+)(Z|[+-]\d{2}:\d{2})?$")


def parse_docker_timestamp(ts_str: Optional[str]) -> Optional[int]:
    """Parse Docker RFC3339Nano timestamp into Unix epoch seconds."""
    if not ts_str or ts_str.startswith("0001-01-01"):
        return None
    try:
        # Python 3.11+ handles up to 6 fractional digits; Docker can emit 9 (nanoseconds)
        def _clamp_frac(match: re.Match) -> str:
            frac = match.group(1)[:6].ljust(6, "0")
            tz = match.group(2) or ""
            return f".{frac}{tz}"

        cleaned = _ISO_FRAC_RE.sub(_clamp_frac, ts_str.strip())
        if cleaned.endswith("Z"):
            cleaned = cleaned[:-1] + "+00:00"
        dt = datetime.fromisoformat(cleaned)
        if dt.tzinfo is None:
            dt = dt.replace(tzinfo=timezone.utc)
        return int(dt.timestamp())
    except Exception:
        return None


def extract_cpu_metrics(
    stats: Dict[str, Any],
    prev_cpu_ns: Optional[int] = None,
    prev_ts: Optional[int] = None,
    now_ts: Optional[int] = None,
) -> Tuple[Optional[float], Optional[int]]:
    """
    Extract (cpu_percent, cpu_total_ns) from Docker stats.
    cpu_percent is scaled so 100.0% = 1 full CPU core (matching core-hours).
    """
    cpu_stats = stats.get("cpu_stats") or {}
    precpu_stats = stats.get("precpu_stats") or {}

    cpu_usage = cpu_stats.get("cpu_usage") or {}
    total_usage = cpu_usage.get("total_usage")
    if total_usage is None:
        return None, None
    total_usage = int(total_usage)

    # Determine online CPUs
    online_cpus = cpu_stats.get("online_cpus")
    if not online_cpus:
        percpu = cpu_usage.get("percpu_usage")
        online_cpus = len(percpu) if percpu else 1

    # Primary calculation using Docker's precpu_stats
    pre_total = (precpu_stats.get("cpu_usage") or {}).get("total_usage")
    sys_usage = cpu_stats.get("system_cpu_usage")
    pre_sys_usage = precpu_stats.get("system_cpu_usage")

    if (
        pre_total is not None
        and sys_usage is not None
        and pre_sys_usage is not None
        and int(pre_total) > 0
        and int(pre_sys_usage) > 0
        and int(sys_usage) > int(pre_sys_usage)
        and total_usage >= int(pre_total)
    ):
        cpu_delta = total_usage - int(pre_total)
        sys_delta = int(sys_usage) - int(pre_sys_usage)
        cpu_percent = (cpu_delta / sys_delta) * float(online_cpus) * 100.0
        return round(cpu_percent, 4), total_usage

    # Fallback using our previous sample if precpu_stats is unavailable
    if (
        prev_cpu_ns is not None
        and prev_ts is not None
        and now_ts is not None
        and now_ts > prev_ts
        and total_usage >= prev_cpu_ns
    ):
        dt_ns = (now_ts - prev_ts) * 1_000_000_000
        cpu_percent = ((total_usage - prev_cpu_ns) / dt_ns) * 100.0
        return round(cpu_percent, 4), total_usage

    return 0.0, total_usage


def extract_memory_metrics(stats: Dict[str, Any]) -> Tuple[Optional[int], Optional[int]]:
    """Extract (working_set_bytes, limit_bytes) from Docker stats."""
    mem = stats.get("memory_stats") or {}
    usage = mem.get("usage")
    if usage is None:
        return None, None
    usage = int(usage)
    mem_details = mem.get("stats") or {}
    # cgroups v2 uses inactive_file; cgroups v1 uses cache
    cache = int(mem_details.get("inactive_file", mem_details.get("cache", 0)) or 0)
    working_set = max(0, usage - cache)
    limit = mem.get("limit")
    return working_set, int(limit) if limit is not None else None


def extract_network_metrics(stats: Dict[str, Any]) -> Tuple[int, int]:
    """Sum cumulative (rx_bytes, tx_bytes) across all container network interfaces."""
    networks = stats.get("networks") or {}
    rx_total = 0
    tx_total = 0
    for iface in networks.values():
        if isinstance(iface, dict):
            rx_total += int(iface.get("rx_bytes", 0) or 0)
            tx_total += int(iface.get("tx_bytes", 0) or 0)
    return rx_total, tx_total


def extract_blkio_metrics(stats: Dict[str, Any]) -> Tuple[int, int]:
    """Sum cumulative (read_bytes, write_bytes) from blkio_stats."""
    blkio = stats.get("blkio_stats") or {}
    entries = blkio.get("io_service_bytes_recursive") or []
    read_bytes = 0
    write_bytes = 0
    for entry in entries:
        op = str(entry.get("op", "")).lower()
        val = int(entry.get("value", 0) or 0)
        if op == "read":
            read_bytes += val
        elif op == "write":
            write_bytes += val
    return read_bytes, write_bytes


class DockerMonitor:
    """Single background monitor that polls Docker read-only and writes to SQLite."""

    def __init__(self, db_path: str = DB_PATH):
        self.db_path = db_path
        self._stop_event = threading.Event()
        self._thread: Optional[threading.Thread] = None
        self._client: Optional[docker.DockerClient] = None
        self._volume_sizes_cache: Dict[str, int] = {}
        self._last_df_at: float = 0.0
        self._size_rw_cache: Dict[str, int] = {}
        self._last_size_at: float = 0.0
        self._last_metric_cache: Dict[str, Dict[str, Any]] = {}
        self._last_prune_at: float = 0.0
        self._inspect_cache: Dict[str, Dict[str, Any]] = {}
        self._last_inspect_refresh: float = 0.0

    def _get_client(self) -> docker.DockerClient:
        if self._client is None:
            self._client = docker.from_env(timeout=10)
        return self._client

    def _refresh_volume_sizes(self, client: docker.DockerClient, now_mono: float) -> Dict[str, int]:
        """
        Fetch volume sizes via docker.df() every 10 minutes, pro-rated by RefCount
        to avoid double-counting shared volumes.
        """
        if now_mono - self._last_df_at < 600.0 and self._volume_sizes_cache:
            return self._volume_sizes_cache
        try:
            df_data = client.df()
            volumes = df_data.get("Volumes") or []
            new_cache: Dict[str, int] = {}
            for vol in volumes:
                name = vol.get("Name")
                usage = vol.get("UsageData") or {}
                size = int(usage.get("Size", 0) or 0)
                ref_count = int(usage.get("RefCount", 1) or 1)
                if name and size > 0:
                    new_cache[name] = size // max(ref_count, 1)
            self._volume_sizes_cache = new_cache
            self._last_df_at = now_mono
        except Exception as exc:
            logger.debug("Unable to refresh volume df() sizes: %s", exc)
        return self._volume_sizes_cache

    def _refresh_size_rw(self, client: docker.DockerClient, now_mono: float) -> Dict[str, int]:
        """
        Fetch container writable-layer sizes (SizeRw) every 10 minutes.
        Calling containers(size=True) every 30s hammers dockerd overlay2 I/O.
        """
        if now_mono - self._last_size_at < 600.0 and self._size_rw_cache:
            return self._size_rw_cache
        try:
            new_cache: Dict[str, int] = {}
            for item in client.api.containers(all=True, size=True) or []:
                if isinstance(item, dict) and item.get("Id"):
                    new_cache[item["Id"]] = int(item.get("SizeRw", 0) or 0)
            self._size_rw_cache = new_cache
            self._last_size_at = now_mono
        except Exception as exc:
            logger.debug("api.containers(all=True, size=True) failed: %s", exc)
        return self._size_rw_cache

    def poll_once(self) -> int:
        """Perform a single read-only poll of all Docker containers and persist metrics."""
        now_ts = int(time.time())
        now_mono = time.monotonic()

        try:
            client = self._get_client()
            containers = client.containers.list(all=True)
        except DockerException as exc:
            self._client = None
            logger.warning("Docker daemon unreachable: %s", exc)
            with get_connection(self.db_path) as conn:
                conn.execute(
                    """
                    INSERT INTO monitor_heartbeats (timestamp, containers_polled, status, message)
                    VALUES (?, 0, 'docker_unavailable', ?)
                    """,
                    (now_ts, str(exc)[:500]),
                )
            return 0

        vol_sizes = self._refresh_volume_sizes(client, now_mono)
        size_rw_map = self._refresh_size_rw(client, now_mono)
        refresh_all_inspect = (now_mono - self._last_inspect_refresh) >= 300.0
        if refresh_all_inspect:
            self._last_inspect_refresh = now_mono

        def _collect_container_data(container: Any) -> Dict[str, Any]:
            cid = container.id
            short_id = container.short_id
            name = (container.name or short_id).lstrip("/")
            list_attrs = container.attrs or {}
            list_state_str = list_attrs.get("State") if isinstance(list_attrs.get("State"), str) else None

            writable_bytes = size_rw_map.get(cid, 0)
            volume_bytes = 0
            cached_insp = self._inspect_cache.get(cid)
            inspect_attrs: Dict[str, Any] = cached_insp or {}

            # Beszel-style optimization: only inspect when new, status changed, or every 5 minutes
            if list_state_str in (None, "running", "restarting"):
                if cached_insp is None or refresh_all_inspect or (
                    isinstance(cached_insp.get("State"), dict)
                    and cached_insp["State"].get("Status") != list_state_str
                ):
                    try:
                        inspect_attrs = client.api.inspect_container(cid) or {}
                        self._inspect_cache[cid] = inspect_attrs
                    except Exception as exc:
                        logger.debug("inspect_container failed for %s: %s", short_id, exc)

                if not writable_bytes:
                    writable_bytes = int(inspect_attrs.get("SizeRw", 0) or 0)
                for m in inspect_attrs.get("Mounts") or []:
                    if m.get("Type") == "volume":
                        vname = m.get("Name")
                        if vname and vname in vol_sizes:
                            volume_bytes += vol_sizes[vname]

            # inspect_attrs has State as a dict; list_attrs has State as a string
            raw_state = inspect_attrs.get("State") if isinstance(inspect_attrs.get("State"), dict) else {}
            status = (raw_state.get("Status") or list_state_str or container.status or "unknown").lower()
            started_at_str = raw_state.get("StartedAt")
            started_epoch = parse_docker_timestamp(started_at_str)
            created_raw = inspect_attrs.get("Created") or list_attrs.get("Created")
            created_epoch = (
                int(created_raw)
                if isinstance(created_raw, (int, float))
                else parse_docker_timestamp(created_raw)
            )
            restart_count = int(inspect_attrs.get("RestartCount", 0) or 0)
            image_name = (
                (inspect_attrs.get("Config") or {}).get("Image")
                or list_attrs.get("Image")
                or "unknown"
            )

            stats = None
            if status == "running":
                try:
                    # Beszel-style non-blocking snapshot: stream=False & one_shot=True (no 1s dockerd wait)
                    stats = client.api.stats(cid, stream=False, one_shot=True)
                except Exception:
                    try:
                        stats = container.stats(stream=False)
                    except (NotFound, APIError, DockerException) as exc:
                        logger.debug("stats() failed for %s: %s", short_id, exc)

            return {
                "cid": cid,
                "short_id": short_id,
                "name": name,
                "image_name": image_name,
                "status": status,
                "started_at_str": started_at_str,
                "started_epoch": started_epoch,
                "created_epoch": created_epoch,
                "restart_count": restart_count,
                "writable_bytes": writable_bytes,
                "volume_bytes": volume_bytes,
                "storage_bytes": writable_bytes + volume_bytes,
                "stats": stats,
            }

        collected: List[Dict[str, Any]] = []
        with concurrent.futures.ThreadPoolExecutor(max_workers=4) as pool:
            futures = [pool.submit(_collect_container_data, c) for c in containers]
            for fut in concurrent.futures.as_completed(futures):
                try:
                    collected.append(fut.result())
                except Exception as exc:
                    logger.warning("Failed collecting metrics for a container: %s", exc)

        seen_ids = set()
        polled_count = 0
        name_counts = Counter(item["name"] for item in collected)

        with get_connection(self.db_path) as conn:
            # Load existing known containers for event/restart/deletion detection
            existing_rows = conn.execute(
                "SELECT id, name, status, started_at, restart_count, deleted_at FROM containers"
            ).fetchall()
            existing_map = {r["id"]: dict(r) for r in existing_rows}

            # Use in-memory last-metric cache (populated once from DB) to avoid scanning metrics every poll
            if not self._last_metric_cache:
                last_metric_rows = conn.execute(
                    """
                    SELECT m.container_id, m.timestamp, m.status, m.started_at,
                           m.cpu_total_ns, m.memory_bytes, m.net_rx_bytes, m.net_tx_bytes,
                           m.blk_read_bytes, m.blk_write_bytes, m.storage_bytes
                    FROM metrics m
                    INNER JOIN (
                        SELECT MAX(id) AS max_id
                        FROM metrics
                        GROUP BY container_id
                    ) latest ON m.id = latest.max_id
                    """
                ).fetchall()
                self._last_metric_cache = {r["container_id"]: dict(r) for r in last_metric_rows}
            last_metric_map = self._last_metric_cache

            poll_row = conn.execute(
                "SELECT value FROM settings WHERE key = 'poll_interval_seconds'"
            ).fetchone()
            poll_interval = float(poll_row["value"]) if poll_row else float(DEFAULT_POLL_INTERVAL)
            max_gap = max(120, int(poll_interval * GAP_MULTIPLIER))

            live_ids = {item["cid"] for item in collected}
            metrics_batch: List[tuple] = []
            events_batch: List[tuple] = []
            rollup_batch: List[tuple] = []
            hour_ts = (now_ts // 3600) * 3600

            for item in collected:
                cid = item["cid"]
                seen_ids.add(cid)
                short_id = item["short_id"]
                name = item["name"]
                image_name = item["image_name"]
                status = item["status"]
                started_at_str = item["started_at_str"]
                started_epoch = item["started_epoch"]
                created_epoch = item["created_epoch"]
                restart_count = item["restart_count"]
                writable_bytes = item["writable_bytes"]
                volume_bytes = item["volume_bytes"]
                storage_bytes = item["storage_bytes"]
                stats = item["stats"]

                prev = existing_map.get(cid)
                if prev is None and name_counts[name] == 1:
                    # Track by container name when only 1 live container has this name:
                    # re-point the previous (replaced/deleted) container with the same name to this new ID.
                    old_candidates = [
                        r for r in existing_map.values()
                        if r["name"] == name and r["id"] not in live_ids
                    ]
                    if old_candidates:
                        old_candidates.sort(key=lambda r: r["id"])
                        primary_old = old_candidates[-1]
                        old_id = primary_old["id"]

                        # Merge any older deleted duplicates of the same name into cid
                        for old_row in old_candidates:
                            oid = old_row["id"]
                            conn.execute("UPDATE metrics SET container_id = ? WHERE container_id = ?", (cid, oid))
                            conn.execute("UPDATE container_events SET container_id = ? WHERE container_id = ?", (cid, oid))
                            conn.execute(
                                """
                                INSERT INTO hourly_rollups (
                                    container_id, hour_ts, sample_count, monitored_seconds, gap_seconds, gap_count,
                                    runtime_seconds, cpu_ns_total, peak_cpu_percent, ram_byte_seconds,
                                    net_rx_bytes, net_tx_bytes, blk_read_bytes, blk_write_bytes,
                                    storage_byte_seconds, storage_seconds, counter_resets
                                )
                                SELECT ?, hour_ts, sample_count, monitored_seconds, gap_seconds, gap_count,
                                       runtime_seconds, cpu_ns_total, peak_cpu_percent, ram_byte_seconds,
                                       net_rx_bytes, net_tx_bytes, blk_read_bytes, blk_write_bytes,
                                       storage_byte_seconds, storage_seconds, counter_resets
                                FROM hourly_rollups WHERE container_id = ?
                                ON CONFLICT(container_id, hour_ts) DO UPDATE SET
                                    sample_count = hourly_rollups.sample_count + excluded.sample_count,
                                    monitored_seconds = hourly_rollups.monitored_seconds + excluded.monitored_seconds,
                                    gap_seconds = hourly_rollups.gap_seconds + excluded.gap_seconds,
                                    gap_count = hourly_rollups.gap_count + excluded.gap_count,
                                    runtime_seconds = hourly_rollups.runtime_seconds + excluded.runtime_seconds,
                                    cpu_ns_total = hourly_rollups.cpu_ns_total + excluded.cpu_ns_total,
                                    peak_cpu_percent = MAX(hourly_rollups.peak_cpu_percent, excluded.peak_cpu_percent),
                                    ram_byte_seconds = hourly_rollups.ram_byte_seconds + excluded.ram_byte_seconds,
                                    net_rx_bytes = hourly_rollups.net_rx_bytes + excluded.net_rx_bytes,
                                    net_tx_bytes = hourly_rollups.net_tx_bytes + excluded.net_tx_bytes,
                                    blk_read_bytes = hourly_rollups.blk_read_bytes + excluded.blk_read_bytes,
                                    blk_write_bytes = hourly_rollups.blk_write_bytes + excluded.blk_write_bytes,
                                    storage_byte_seconds = hourly_rollups.storage_byte_seconds + excluded.storage_byte_seconds,
                                    storage_seconds = hourly_rollups.storage_seconds + excluded.storage_seconds,
                                    counter_resets = hourly_rollups.counter_resets + excluded.counter_resets
                                """,
                                (cid, oid),
                            )
                            conn.execute("DELETE FROM hourly_rollups WHERE container_id = ?", (oid,))
                            if oid != old_id:
                                conn.execute("DELETE FROM containers WHERE id = ?", (oid,))

                        conn.execute(
                            """
                            UPDATE containers
                            SET id = ?, short_id = ?, image = ?, status = ?, started_at = ?,
                                restart_count = ?, last_seen = ?, deleted_at = NULL
                            WHERE id = ?
                            """,
                            (cid, short_id, image_name, status, started_at_str, restart_count, now_ts, old_id),
                        )
                        conn.execute(
                            """
                            INSERT INTO container_events (container_id, timestamp, event_type, details)
                            VALUES (?, ?, 'redeployed', ?)
                            """,
                            (cid, now_ts, f"Container '{name}' redeployed ({old_id[:12]} -> {short_id}); history preserved"),
                        )
                        if old_id in last_metric_map:
                            last_metric_map[cid] = last_metric_map.pop(old_id)
                        existing_map.pop(old_id, None)
                        prev = {
                            "id": cid,
                            "name": name,
                            "status": status,
                            "started_at": started_at_str,
                            "restart_count": restart_count,
                            "deleted_at": None,
                        }
                        existing_map[cid] = prev

                if prev is None:
                    # Brand-new container (or 2+ live containers share the same name -> track by ID)
                    conn.execute(
                        """
                        INSERT INTO containers
                        (id, short_id, name, image, status, created_at, started_at, restart_count, first_seen, last_seen, deleted_at)
                        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)
                        """,
                        (
                            cid,
                            short_id,
                            name,
                            image_name,
                            status,
                            created_epoch,
                            started_at_str,
                            restart_count,
                            now_ts,
                            now_ts,
                        ),
                    )
                    conn.execute(
                        """
                        INSERT INTO container_events (container_id, timestamp, event_type, details)
                        VALUES (?, ?, 'created', ?)
                        """,
                        (cid, now_ts, f"Container '{name}' discovered ({status})"),
                    )
                else:
                    # Detect restarts & status transitions
                    if prev["restart_count"] is not None and restart_count > int(prev["restart_count"]):
                        conn.execute(
                            """
                            INSERT INTO container_events (container_id, timestamp, event_type, details)
                            VALUES (?, ?, 'restarted', ?)
                            """,
                            (cid, now_ts, f"Restart count increased {prev['restart_count']} -> {restart_count}"),
                        )
                    elif (
                        status == "running"
                        and prev["started_at"]
                        and started_at_str
                        and started_at_str != prev["started_at"]
                    ):
                        conn.execute(
                            """
                            INSERT INTO container_events (container_id, timestamp, event_type, details)
                            VALUES (?, ?, 'restarted', ?)
                            """,
                            (cid, now_ts, f"Container StartedAt changed ({prev['started_at']} -> {started_at_str})"),
                        )
                    elif status != prev["status"]:
                        ev_type = "started" if status == "running" else ("stopped" if prev["status"] == "running" else status)
                        conn.execute(
                            """
                            INSERT INTO container_events (container_id, timestamp, event_type, details)
                            VALUES (?, ?, ?, ?)
                            """,
                            (cid, now_ts, ev_type, f"Status changed {prev['status']} -> {status}"),
                        )

                    conn.execute(
                        """
                        UPDATE containers
                        SET short_id = ?, name = ?, image = ?, status = ?, started_at = ?,
                            restart_count = ?, last_seen = ?, deleted_at = NULL
                        WHERE id = ?
                        """,
                        (short_id, name, image_name, status, started_at_str, restart_count, now_ts, cid),
                    )

                cpu_percent = None
                cpu_total_ns = None
                mem_bytes = None
                mem_limit = None
                net_rx = 0
                net_tx = 0
                blk_read = 0
                blk_write = 0
                uptime_seconds = 0

                if status == "running":
                    if started_epoch is not None and now_ts >= started_epoch:
                        uptime_seconds = now_ts - started_epoch
                    if stats is not None:
                        prev_m = last_metric_map.get(cid)
                        cpu_percent, cpu_total_ns = extract_cpu_metrics(
                            stats,
                            prev_cpu_ns=prev_m["cpu_total_ns"] if prev_m else None,
                            prev_ts=prev_m["timestamp"] if prev_m else None,
                            now_ts=now_ts,
                        )
                        mem_bytes, mem_limit = extract_memory_metrics(stats)
                        net_rx, net_tx = extract_network_metrics(stats)
                        blk_read, blk_write = extract_blkio_metrics(stats)

                        # Detect counter reset
                        if prev_m and prev_m.get("cpu_total_ns") is not None and cpu_total_ns is not None:
                            if cpu_total_ns < int(prev_m["cpu_total_ns"]):
                                events_batch.append(
                                    (cid, now_ts, "counter_reset", "Cumulative CPU counter reset detected")
                                )

                metrics_batch.append(
                    (
                        cid,
                        now_ts,
                        status,
                        started_at_str,
                        restart_count,
                        cpu_percent,
                        cpu_total_ns,
                        mem_bytes,
                        mem_limit,
                        net_rx,
                        net_tx,
                        blk_read,
                        blk_write,
                        storage_bytes,
                        writable_bytes,
                        volume_bytes,
                        uptime_seconds,
                    )
                )
                # Compute incremental O(1) hourly rollup delta against previous sample
                prev_m = last_metric_map.get(cid)
                r_mon_s = 0
                r_gap_s = 0
                r_gap_c = 0
                r_run_s = 0
                r_cpu_ns = 0
                r_peak_cpu = float(cpu_percent) if (status == "running" and cpu_percent is not None) else 0.0
                r_ram_bs = 0.0
                r_rx = 0
                r_tx = 0
                r_br = 0
                r_bw = 0
                r_st_bs = 0.0
                r_st_s = 0
                r_resets = 0

                if prev_m is not None:
                    dt = now_ts - int(prev_m["timestamp"])
                    if dt > max_gap:
                        r_gap_s = dt
                        r_gap_c = 1
                    elif dt > 0:
                        r_mon_s = dt
                        if status != "deleted":
                            r_st_bs = ((float(prev_m.get("storage_bytes") or 0) + float(storage_bytes or 0)) / 2.0) * dt
                            r_st_s = dt
                        if status == "running":
                            r_run_s = dt
                            same_boot = (
                                prev_m.get("status") == "running"
                                and prev_m.get("started_at") is not None
                                and prev_m.get("started_at") == started_at_str
                            )
                            if cpu_total_ns is not None:
                                p_cpu = int(prev_m["cpu_total_ns"]) if prev_m.get("cpu_total_ns") is not None else None
                                if same_boot and p_cpu is not None and cpu_total_ns >= p_cpu:
                                    r_cpu_ns = cpu_total_ns - p_cpu
                                else:
                                    if same_boot and p_cpu is not None and cpu_total_ns < p_cpu:
                                        r_resets = 1
                                    r_cpu_ns = cpu_total_ns
                            if mem_bytes is not None:
                                avg_m = (
                                    (float(prev_m["memory_bytes"]) + float(mem_bytes)) / 2.0
                                    if (prev_m.get("status") == "running" and prev_m.get("memory_bytes") is not None)
                                    else float(mem_bytes)
                                )
                                r_ram_bs = avg_m * dt
                            r_rx = (net_rx - int(prev_m.get("net_rx_bytes") or 0)) if (same_boot and net_rx >= int(prev_m.get("net_rx_bytes") or 0)) else net_rx
                            r_tx = (net_tx - int(prev_m.get("net_tx_bytes") or 0)) if (same_boot and net_tx >= int(prev_m.get("net_tx_bytes") or 0)) else net_tx
                            r_br = (blk_read - int(prev_m.get("blk_read_bytes") or 0)) if (same_boot and blk_read >= int(prev_m.get("blk_read_bytes") or 0)) else blk_read
                            r_bw = (blk_write - int(prev_m.get("blk_write_bytes") or 0)) if (same_boot and blk_write >= int(prev_m.get("blk_write_bytes") or 0)) else blk_write

                rollup_batch.append(
                    (
                        cid, hour_ts, 1, r_mon_s, r_gap_s, r_gap_c, r_run_s, r_cpu_ns, r_peak_cpu,
                        r_ram_bs, r_rx, r_tx, r_br, r_bw, r_st_bs, r_st_s, r_resets,
                    )
                )

                last_metric_map[cid] = {
                    "container_id": cid,
                    "timestamp": now_ts,
                    "status": status,
                    "started_at": started_at_str,
                    "cpu_total_ns": cpu_total_ns,
                    "memory_bytes": mem_bytes,
                    "net_rx_bytes": net_rx,
                    "net_tx_bytes": net_tx,
                    "blk_read_bytes": blk_read,
                    "blk_write_bytes": blk_write,
                    "storage_bytes": storage_bytes,
                }
                polled_count += 1

            if metrics_batch:
                conn.executemany(
                    """
                    INSERT INTO metrics (
                        container_id, timestamp, status, started_at, restart_count,
                        cpu_percent, cpu_total_ns, memory_bytes, memory_limit_bytes,
                        net_rx_bytes, net_tx_bytes, blk_read_bytes, blk_write_bytes,
                        storage_bytes, writable_bytes, volume_bytes, uptime_seconds
                    ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                    """,
                    metrics_batch,
                )
            if rollup_batch:
                conn.executemany(
                    """
                    INSERT INTO hourly_rollups (
                        container_id, hour_ts, sample_count, monitored_seconds, gap_seconds, gap_count,
                        runtime_seconds, cpu_ns_total, peak_cpu_percent, ram_byte_seconds,
                        net_rx_bytes, net_tx_bytes, blk_read_bytes, blk_write_bytes,
                        storage_byte_seconds, storage_seconds, counter_resets
                    ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                    ON CONFLICT(container_id, hour_ts) DO UPDATE SET
                        sample_count = hourly_rollups.sample_count + excluded.sample_count,
                        monitored_seconds = hourly_rollups.monitored_seconds + excluded.monitored_seconds,
                        gap_seconds = hourly_rollups.gap_seconds + excluded.gap_seconds,
                        gap_count = hourly_rollups.gap_count + excluded.gap_count,
                        runtime_seconds = hourly_rollups.runtime_seconds + excluded.runtime_seconds,
                        cpu_ns_total = hourly_rollups.cpu_ns_total + excluded.cpu_ns_total,
                        peak_cpu_percent = MAX(hourly_rollups.peak_cpu_percent, excluded.peak_cpu_percent),
                        ram_byte_seconds = hourly_rollups.ram_byte_seconds + excluded.ram_byte_seconds,
                        net_rx_bytes = hourly_rollups.net_rx_bytes + excluded.net_rx_bytes,
                        net_tx_bytes = hourly_rollups.net_tx_bytes + excluded.net_tx_bytes,
                        blk_read_bytes = hourly_rollups.blk_read_bytes + excluded.blk_read_bytes,
                        blk_write_bytes = hourly_rollups.blk_write_bytes + excluded.blk_write_bytes,
                        storage_byte_seconds = hourly_rollups.storage_byte_seconds + excluded.storage_byte_seconds,
                        storage_seconds = hourly_rollups.storage_seconds + excluded.storage_seconds,
                        counter_resets = hourly_rollups.counter_resets + excluded.counter_resets
                    """,
                    rollup_batch,
                )
            if events_batch:
                conn.executemany(
                    """
                    INSERT INTO container_events (container_id, timestamp, event_type, details)
                    VALUES (?, ?, ?, ?)
                    """,
                    events_batch,
                )

            # Mark containers that disappeared as deleted (never delete historical metrics!)
            deleted_events: List[tuple] = []
            for cid, prev in existing_map.items():
                if cid not in seen_ids and prev["deleted_at"] is None:
                    conn.execute(
                        "UPDATE containers SET status = 'deleted', deleted_at = ? WHERE id = ?",
                        (now_ts, cid),
                    )
                    deleted_events.append(
                        (cid, now_ts, "deleted", "Container no longer present on Docker host; historical data retained")
                    )
            if deleted_events:
                conn.executemany(
                    """
                    INSERT INTO container_events (container_id, timestamp, event_type, details)
                    VALUES (?, ?, ?, ?)
                    """,
                    deleted_events,
                )

            conn.execute(
                """
                INSERT INTO monitor_heartbeats (timestamp, containers_polled, status, message)
                VALUES (?, ?, 'ok', NULL)
                """,
                (now_ts, polled_count),
            )

            # Periodically prune operational logs (heartbeats > 7d, API logs > 30d) without touching metrics
            if now_mono - self._last_prune_at >= 3600.0:
                conn.execute("DELETE FROM monitor_heartbeats WHERE timestamp < ?", (now_ts - 7 * 86400,))
                conn.execute("DELETE FROM api_logs WHERE timestamp < ?", (now_ts - 30 * 86400,))
                self._last_prune_at = now_mono

        return polled_count

    def _run_loop(self) -> None:
        logger.info("Docker background monitor started.")
        with get_connection(self.db_path) as conn:
            conn.execute(
                """
                INSERT INTO monitor_heartbeats (timestamp, containers_polled, status, message)
                VALUES (?, 0, 'started', 'Monitor process started')
                """,
                (int(time.time()),),
            )

        while not self._stop_event.is_set():
            try:
                self.poll_once()
            except Exception as exc:
                logger.exception("Unexpected error in monitor loop: %s", exc)
                try:
                    with get_connection(self.db_path) as conn:
                        conn.execute(
                            """
                            INSERT INTO monitor_heartbeats (timestamp, containers_polled, status, message)
                            VALUES (?, 0, 'error', ?)
                            """,
                            (int(time.time()), str(exc)[:500]),
                        )
                except Exception:
                    pass

            try:
                settings = get_settings(self.db_path)
                interval = max(10.0, min(300.0, float(settings.get("poll_interval_seconds", DEFAULT_POLL_INTERVAL))))
            except Exception:
                interval = float(DEFAULT_POLL_INTERVAL)

            self._stop_event.wait(interval)

    def start(self) -> None:
        if self._thread is not None and self._thread.is_alive():
            return
        self._stop_event.clear()
        self._thread = threading.Thread(target=self._run_loop, name="docker-monitor", daemon=True)
        self._thread.start()

    def stop(self) -> None:
        self._stop_event.set()
        if self._thread is not None:
            self._thread.join(timeout=5.0)
