import os
import sqlite3
import time
from contextlib import contextmanager
from typing import Any, Dict, List, Optional

from config import DB_PATH, DEFAULT_SETTINGS


def _ensure_db_dir(db_path: str) -> None:
    parent = os.path.dirname(os.path.abspath(db_path))
    if parent:
        os.makedirs(parent, exist_ok=True)


@contextmanager
def get_connection(db_path: str = DB_PATH):
    """Yield a SQLite connection configured with WAL mode and Row factory."""
    _ensure_db_dir(db_path)
    conn = sqlite3.connect(db_path, timeout=30.0, check_same_thread=False)
    conn.row_factory = sqlite3.Row
    try:
        conn.execute("PRAGMA journal_mode=WAL;")
        conn.execute("PRAGMA synchronous=NORMAL;")
        conn.execute("PRAGMA busy_timeout=10000;")
        conn.execute("PRAGMA temp_store=MEMORY;")
        conn.execute("PRAGMA cache_size=-8000;")
        yield conn
        conn.commit()
    except Exception:
        conn.rollback()
        raise
    finally:
        conn.close()


def init_db(db_path: str = DB_PATH) -> None:
    """Initialize SQLite schema and seed default settings if missing."""
    with get_connection(db_path) as conn:
        conn.executescript(
            """
            CREATE TABLE IF NOT EXISTS settings (
                key TEXT PRIMARY KEY,
                value REAL NOT NULL,
                updated_at INTEGER NOT NULL
            );

            CREATE TABLE IF NOT EXISTS containers (
                id TEXT PRIMARY KEY,
                short_id TEXT NOT NULL,
                name TEXT NOT NULL,
                image TEXT,
                status TEXT NOT NULL,
                created_at INTEGER,
                started_at TEXT,
                restart_count INTEGER NOT NULL DEFAULT 0,
                first_seen INTEGER NOT NULL,
                last_seen INTEGER NOT NULL,
                deleted_at INTEGER
            );

            CREATE TABLE IF NOT EXISTS metrics (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                container_id TEXT NOT NULL,
                timestamp INTEGER NOT NULL,
                status TEXT NOT NULL,
                started_at TEXT,
                restart_count INTEGER NOT NULL DEFAULT 0,
                cpu_percent REAL,
                cpu_total_ns INTEGER,
                memory_bytes INTEGER,
                memory_limit_bytes INTEGER,
                net_rx_bytes INTEGER,
                net_tx_bytes INTEGER,
                blk_read_bytes INTEGER,
                blk_write_bytes INTEGER,
                storage_bytes INTEGER,
                writable_bytes INTEGER,
                volume_bytes INTEGER,
                uptime_seconds INTEGER NOT NULL DEFAULT 0
            );

            CREATE INDEX IF NOT EXISTS idx_metrics_container_ts
                ON metrics (container_id, timestamp);
            CREATE INDEX IF NOT EXISTS idx_metrics_ts
                ON metrics (timestamp);

            CREATE TABLE IF NOT EXISTS container_events (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                container_id TEXT NOT NULL,
                timestamp INTEGER NOT NULL,
                event_type TEXT NOT NULL,
                details TEXT
            );

            CREATE INDEX IF NOT EXISTS idx_events_container_ts
                ON container_events (container_id, timestamp);

            CREATE TABLE IF NOT EXISTS monitor_heartbeats (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                timestamp INTEGER NOT NULL,
                containers_polled INTEGER NOT NULL DEFAULT 0,
                status TEXT NOT NULL DEFAULT 'ok',
                message TEXT
            );

            CREATE INDEX IF NOT EXISTS idx_heartbeats_ts
                ON monitor_heartbeats (timestamp);

            CREATE TABLE IF NOT EXISTS admin_users (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                username TEXT UNIQUE NOT NULL,
                password_hash TEXT NOT NULL,
                updated_at INTEGER NOT NULL
            );

            CREATE TABLE IF NOT EXISTS auth_attempts (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                ip_address TEXT NOT NULL,
                timestamp INTEGER NOT NULL,
                success INTEGER NOT NULL DEFAULT 0
            );

            CREATE INDEX IF NOT EXISTS idx_auth_attempts_ip_ts
                ON auth_attempts (ip_address, timestamp);

            CREATE TABLE IF NOT EXISTS api_keys (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                key_id TEXT UNIQUE NOT NULL,
                key_hash TEXT UNIQUE NOT NULL,
                name TEXT NOT NULL,
                description TEXT,
                permissions TEXT NOT NULL DEFAULT 'read',
                customer_scope TEXT,
                rate_limit_per_min INTEGER NOT NULL DEFAULT 60,
                is_active INTEGER NOT NULL DEFAULT 1,
                expires_at INTEGER,
                created_at INTEGER NOT NULL,
                last_used_at INTEGER
            );

            CREATE INDEX IF NOT EXISTS idx_api_keys_hash ON api_keys (key_hash);

            CREATE TABLE IF NOT EXISTS api_logs (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                timestamp INTEGER NOT NULL,
                key_id TEXT,
                method TEXT NOT NULL,
                endpoint TEXT NOT NULL,
                status_code INTEGER NOT NULL,
                response_time_ms REAL NOT NULL,
                ip_address TEXT,
                error_message TEXT
            );

            CREATE INDEX IF NOT EXISTS idx_api_logs_ts ON api_logs (timestamp);
            CREATE INDEX IF NOT EXISTS idx_api_logs_key ON api_logs (key_id, timestamp);

            CREATE TABLE IF NOT EXISTS hourly_rollups (
                container_id TEXT NOT NULL,
                hour_ts INTEGER NOT NULL,
                sample_count INTEGER NOT NULL DEFAULT 0,
                monitored_seconds INTEGER NOT NULL DEFAULT 0,
                gap_seconds INTEGER NOT NULL DEFAULT 0,
                gap_count INTEGER NOT NULL DEFAULT 0,
                runtime_seconds INTEGER NOT NULL DEFAULT 0,
                cpu_ns_total INTEGER NOT NULL DEFAULT 0,
                peak_cpu_percent REAL NOT NULL DEFAULT 0.0,
                ram_byte_seconds REAL NOT NULL DEFAULT 0.0,
                net_rx_bytes INTEGER NOT NULL DEFAULT 0,
                net_tx_bytes INTEGER NOT NULL DEFAULT 0,
                blk_read_bytes INTEGER NOT NULL DEFAULT 0,
                blk_write_bytes INTEGER NOT NULL DEFAULT 0,
                storage_byte_seconds REAL NOT NULL DEFAULT 0.0,
                storage_seconds INTEGER NOT NULL DEFAULT 0,
                counter_resets INTEGER NOT NULL DEFAULT 0,
                PRIMARY KEY (container_id, hour_ts)
            );

            CREATE INDEX IF NOT EXISTS idx_rollups_hour ON hourly_rollups (hour_ts);
            """
        )

        # Safe non-destructive column migrations on existing containers table
        existing_cols = {
            row["name"]
            for row in conn.execute("PRAGMA table_info(containers)").fetchall()
        }
        for col_name, col_type in (
            ("customer_id", "TEXT"),
            ("hosting_account_id", "TEXT"),
            ("application_name", "TEXT"),
            ("service_identifier", "TEXT"),
        ):
            if col_name not in existing_cols:
                conn.execute(f"ALTER TABLE containers ADD COLUMN {col_name} {col_type};")

        conn.execute("CREATE INDEX IF NOT EXISTS idx_containers_customer ON containers (customer_id);")
        conn.execute("CREATE INDEX IF NOT EXISTS idx_containers_app ON containers (application_name);")

        now = int(time.time())
        for key, default_val in DEFAULT_SETTINGS.items():
            conn.execute(
                "INSERT OR IGNORE INTO settings (key, value, updated_at) VALUES (?, ?, ?)",
                (key, float(default_val), now),
            )

    consolidate_duplicate_names(db_path)
    backfill_hourly_rollups_if_empty(db_path)


def backfill_hourly_rollups_if_empty(db_path: str = DB_PATH) -> int:
    """
    If hourly_rollups is empty but metrics has historical rows, stream-backfill
    hourly_rollups one container at a time (constant low RAM).
    """
    from config import GAP_MULTIPLIER

    with get_connection(db_path) as conn:
        has_rollups = conn.execute("SELECT 1 FROM hourly_rollups LIMIT 1").fetchone()
        if has_rollups:
            return 0
        has_metrics = conn.execute("SELECT 1 FROM metrics LIMIT 1").fetchone()
        if not has_metrics:
            return 0

        poll_row = conn.execute(
            "SELECT value FROM settings WHERE key = 'poll_interval_seconds'"
        ).fetchone()
        poll_interval = float(poll_row["value"]) if poll_row else 30.0
        max_gap = max(120, int(poll_interval * GAP_MULTIPLIER))

        cids = [r[0] for r in conn.execute("SELECT DISTINCT container_id FROM metrics").fetchall()]
        conn.row_factory = None
        total_hours = 0

        for cid in cids:
            rows = conn.execute(
                """
                SELECT timestamp, status, started_at, cpu_percent, cpu_total_ns,
                       memory_bytes, net_rx_bytes, net_tx_bytes,
                       blk_read_bytes, blk_write_bytes, storage_bytes
                FROM metrics
                WHERE container_id = ?
                ORDER BY timestamp ASC
                """,
                (cid,),
            ).fetchall()
            if not rows:
                continue

            buckets: Dict[int, List[Any]] = {}
            for idx, r in enumerate(rows):
                h_ts = (int(r[0]) // 3600) * 3600
                b = buckets.get(h_ts)
                if b is None:
                    # [samples, mon_s, gap_s, gap_c, run_s, cpu_ns, peak_cpu, ram_bs, rx, tx, br, bw, st_bs, st_s, resets]
                    b = [0, 0, 0, 0, 0, 0, 0.0, 0.0, 0, 0, 0, 0, 0.0, 0, 0]
                    buckets[h_ts] = b
                b[0] += 1
                if r[1] == "running" and r[3] is not None and float(r[3]) > b[6]:
                    b[6] = float(r[3])
                if idx == 0:
                    continue
                prev = rows[idx - 1]
                dt = int(r[0]) - int(prev[0])
                if dt <= 0:
                    continue
                if dt > max_gap:
                    b[2] += dt
                    b[3] += 1
                    continue
                b[1] += dt
                if r[1] != "deleted":
                    b[12] += ((float(prev[10] or 0) + float(r[10] or 0)) / 2.0) * dt
                    b[13] += dt
                if r[1] == "running":
                    b[4] += dt
                    same_boot = prev[1] == "running" and prev[2] is not None and prev[2] == r[2]
                    if r[4] is not None:
                        c_cpu = int(r[4])
                        p_cpu = int(prev[4]) if prev[4] is not None else None
                        if same_boot and p_cpu is not None and c_cpu >= p_cpu:
                            b[5] += c_cpu - p_cpu
                        else:
                            if same_boot and p_cpu is not None and c_cpu < p_cpu:
                                b[14] += 1
                            b[5] += c_cpu
                    if r[5] is not None:
                        avg_m = (float(prev[5]) + float(r[5])) / 2.0 if (prev[1] == "running" and prev[5] is not None) else float(r[5])
                        b[7] += avg_m * dt
                    for col_i, b_i in ((6, 8), (7, 9), (8, 10), (9, 11)):
                        cv = int(r[col_i] or 0)
                        pv = int(prev[col_i] or 0)
                        b[b_i] += (cv - pv) if (same_boot and cv >= pv) else cv

            conn.executemany(
                """
                INSERT OR REPLACE INTO hourly_rollups (
                    container_id, hour_ts, sample_count, monitored_seconds, gap_seconds, gap_count,
                    runtime_seconds, cpu_ns_total, peak_cpu_percent, ram_byte_seconds,
                    net_rx_bytes, net_tx_bytes, blk_read_bytes, blk_write_bytes,
                    storage_byte_seconds, storage_seconds, counter_resets
                ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                """,
                [(cid, h_ts, *vals) for h_ts, vals in buckets.items()],
            )
            total_hours += len(buckets)
        return total_hours


def consolidate_duplicate_names(db_path: str = DB_PATH) -> int:
    """
    Merge historical DELETED container rows into the single active (or latest) container
    with the same name, preserving all metrics, events, and customer mappings.
    Only merges when fewer than 2 non-deleted containers share that name.
    Returns number of duplicate container rows merged.
    """
    merged_count = 0
    with get_connection(db_path) as conn:
        rows = conn.execute(
            "SELECT * FROM containers ORDER BY last_seen DESC, first_seen ASC"
        ).fetchall()
        by_name: Dict[str, List[Dict[str, Any]]] = {}
        for r in rows:
            d = dict(r)
            by_name.setdefault(d["name"], []).append(d)

        for name, group in by_name.items():
            if len(group) <= 1:
                continue
            live = [c for c in group if c["status"] != "deleted"]
            if len(live) >= 2:
                # 2 or more live containers share this name -> keep tracked by container ID
                continue

            primary = live[0] if live else group[0]
            primary_id = primary["id"]
            min_first_seen = min(int(c["first_seen"]) for c in group if c.get("first_seen") is not None)
            cust_id = next((c["customer_id"] for c in group if c.get("customer_id")), None)
            acct_id = next((c["hosting_account_id"] for c in group if c.get("hosting_account_id")), None)
            app_name = next((c["application_name"] for c in group if c.get("application_name")), None)
            svc_id = next((c["service_identifier"] for c in group if c.get("service_identifier")), None)

            for other in group:
                oid = other["id"]
                if oid == primary_id:
                    continue
                if other["status"] != "deleted":
                    continue
                conn.execute("UPDATE metrics SET container_id = ? WHERE container_id = ?", (primary_id, oid))
                conn.execute("UPDATE container_events SET container_id = ? WHERE container_id = ?", (primary_id, oid))
                # Merge hourly_rollups safely on (container_id, hour_ts)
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
                    (primary_id, oid),
                )
                conn.execute("DELETE FROM hourly_rollups WHERE container_id = ?", (oid,))
                conn.execute("DELETE FROM containers WHERE id = ?", (oid,))
                merged_count += 1

            conn.execute(
                """
                UPDATE containers
                SET first_seen = ?,
                    customer_id = COALESCE(customer_id, ?),
                    hosting_account_id = COALESCE(hosting_account_id, ?),
                    application_name = COALESCE(application_name, ?),
                    service_identifier = COALESCE(service_identifier, ?)
                WHERE id = ?
                """,
                (min_first_seen, cust_id, acct_id, app_name, svc_id, primary_id),
            )
    return merged_count


def get_settings(db_path: str = DB_PATH) -> Dict[str, float]:
    """Return all cost & monitoring settings as a dictionary."""
    result = dict(DEFAULT_SETTINGS)
    with get_connection(db_path) as conn:
        rows = conn.execute("SELECT key, value FROM settings").fetchall()
        for row in rows:
            result[row["key"]] = float(row["value"])
    return result


def update_settings(updates: Dict[str, float], db_path: str = DB_PATH) -> Dict[str, float]:
    """Update settings in SQLite and return the full updated settings dict."""
    now = int(time.time())
    with get_connection(db_path) as conn:
        for key, val in updates.items():
            if key in DEFAULT_SETTINGS:
                conn.execute(
                    """
                    INSERT INTO settings (key, value, updated_at)
                    VALUES (?, ?, ?)
                    ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
                    """,
                    (key, float(val), now),
                )
    return get_settings(db_path)


def reset_settings(db_path: str = DB_PATH) -> Dict[str, float]:
    """Reset all settings back to defaults."""
    return update_settings(DEFAULT_SETTINGS, db_path=db_path)


def get_all_containers(db_path: str = DB_PATH) -> List[Dict[str, Any]]:
    """Return all known containers (including stopped and deleted), ordered by status then name."""
    with get_connection(db_path) as conn:
        rows = conn.execute(
            """
            SELECT * FROM containers
            ORDER BY
                CASE status
                    WHEN 'running' THEN 0
                    WHEN 'restarting' THEN 1
                    WHEN 'paused' THEN 2
                    WHEN 'exited' THEN 3
                    WHEN 'created' THEN 4
                    WHEN 'dead' THEN 5
                    WHEN 'deleted' THEN 6
                    ELSE 7
                END,
                name ASC
            """
        ).fetchall()
        return [dict(r) for r in rows]


def get_container(container_id: str, db_path: str = DB_PATH) -> Optional[Dict[str, Any]]:
    """Return a single container record by ID (full or unique prefix)."""
    with get_connection(db_path) as conn:
        row = conn.execute("SELECT * FROM containers WHERE id = ?", (container_id,)).fetchone()
        if row:
            return dict(row)
        row = conn.execute("SELECT * FROM containers WHERE short_id = ?", (container_id,)).fetchone()
        return dict(row) if row else None


def get_latest_metrics_map(db_path: str = DB_PATH) -> Dict[str, Dict[str, Any]]:
    """Return the most recent metric row for every container using primary-key MAX(id) lookup."""
    with get_connection(db_path) as conn:
        rows = conn.execute(
            """
            SELECT m.*
            FROM metrics m
            INNER JOIN (
                SELECT MAX(id) AS max_id
                FROM metrics
                GROUP BY container_id
            ) latest ON m.id = latest.max_id
            """
        ).fetchall()
        return {r["container_id"]: dict(r) for r in rows}


def get_container_metrics(
    container_id: str,
    start_ts: Optional[int] = None,
    end_ts: Optional[int] = None,
    db_path: str = DB_PATH,
) -> List[Dict[str, Any]]:
    """Return historical metrics for a container within [start_ts, end_ts], ordered chronologically."""
    clauses = ["container_id = ?"]
    params: List[Any] = [container_id]
    if start_ts is not None:
        clauses.append("timestamp >= ?")
        params.append(int(start_ts))
    if end_ts is not None:
        clauses.append("timestamp <= ?")
        params.append(int(end_ts))

    sql = f"SELECT * FROM metrics WHERE {' AND '.join(clauses)} ORDER BY timestamp ASC"
    with get_connection(db_path) as conn:
        rows = conn.execute(sql, params).fetchall()
        return [dict(r) for r in rows]


def get_container_metrics_sampled(
    container_id: str,
    start_ts: int,
    end_ts: int,
    max_points: int = 300,
    db_path: str = DB_PATH,
) -> List[tuple]:
    """
    Return at most max_points downsampled metric tuples for charting without
    allocating thousands of intermediate dicts in RAM.
    Tuple layout:
      0: timestamp, 1: status, 2: started_at, 3: cpu_percent,
      4: memory_bytes, 5: net_rx_bytes, 6: net_tx_bytes, 7: storage_bytes
    """
    with get_connection(db_path) as conn:
        conn.row_factory = None
        total = conn.execute(
            "SELECT COUNT(*) FROM metrics WHERE container_id = ? AND timestamp >= ? AND timestamp <= ?",
            (container_id, int(start_ts), int(end_ts)),
        ).fetchone()[0]
        if total == 0:
            return []
        stride = max(1, total // max_points)
        rows = conn.execute(
            """
            SELECT timestamp, status, started_at, cpu_percent,
                   memory_bytes, net_rx_bytes, net_tx_bytes, storage_bytes
            FROM metrics
            WHERE container_id = ? AND timestamp >= ? AND timestamp <= ?
            ORDER BY timestamp ASC
            """,
            (container_id, int(start_ts), int(end_ts)),
        ).fetchall()
        if stride <= 1:
            return rows
        sampled = rows[::stride]
        if sampled[-1][0] != rows[-1][0]:
            sampled.append(rows[-1])
        return sampled


def get_all_metrics_in_range(
    start_ts: int,
    end_ts: int,
    db_path: str = DB_PATH,
) -> Dict[str, List[Dict[str, Any]]]:
    """Return metrics for all containers in [start_ts, end_ts], grouped by container_id."""
    with get_connection(db_path) as conn:
        rows = conn.execute(
            """
            SELECT * FROM metrics
            WHERE timestamp >= ? AND timestamp <= ?
            ORDER BY container_id ASC, timestamp ASC
            """,
            (int(start_ts), int(end_ts)),
        ).fetchall()
    grouped: Dict[str, List[Dict[str, Any]]] = {}
    for row in rows:
        d = dict(row)
        grouped.setdefault(d["container_id"], []).append(d)
    return grouped


def get_all_metrics_tuples_in_range(
    start_ts: int,
    end_ts: int,
    db_path: str = DB_PATH,
) -> Dict[str, List[tuple]]:
    """
    Fast tuple-based range query avoiding dict() allocation overhead for large metric scans.
    Tuple layout:
      0: container_id, 1: timestamp, 2: status, 3: started_at, 4: cpu_percent,
      5: cpu_total_ns, 6: memory_bytes, 7: net_rx_bytes, 8: net_tx_bytes,
      9: blk_read_bytes, 10: blk_write_bytes, 11: storage_bytes
    """
    with get_connection(db_path) as conn:
        conn.row_factory = None
        rows = conn.execute(
            """
            SELECT container_id, timestamp, status, started_at, cpu_percent,
                   cpu_total_ns, memory_bytes, net_rx_bytes, net_tx_bytes,
                   blk_read_bytes, blk_write_bytes, storage_bytes
            FROM metrics
            WHERE timestamp >= ? AND timestamp <= ?
            ORDER BY container_id ASC, timestamp ASC
            """,
            (int(start_ts), int(end_ts)),
        ).fetchall()
    grouped: Dict[str, List[tuple]] = {}
    for row in rows:
        grouped.setdefault(row[0], []).append(row)
    return grouped


def get_hourly_rollups_summary(
    start_hour_ts: int,
    end_hour_ts_excl: int,
    db_path: str = DB_PATH,
) -> Dict[str, Dict[str, Any]]:
    """
    Aggregate pre-computed hourly_rollups in [start_hour_ts, end_hour_ts_excl)
    using SQLite SUM/MAX (returns <= 1 row per container in <1ms).
    """
    if end_hour_ts_excl <= start_hour_ts:
        return {}
    with get_connection(db_path) as conn:
        conn.row_factory = None
        rows = conn.execute(
            """
            SELECT container_id,
                   SUM(sample_count),
                   SUM(monitored_seconds),
                   SUM(gap_seconds),
                   SUM(gap_count),
                   SUM(runtime_seconds),
                   SUM(cpu_ns_total),
                   MAX(peak_cpu_percent),
                   SUM(ram_byte_seconds),
                   SUM(net_rx_bytes),
                   SUM(net_tx_bytes),
                   SUM(blk_read_bytes),
                   SUM(blk_write_bytes),
                   SUM(storage_byte_seconds),
                   SUM(storage_seconds),
                   SUM(counter_resets)
            FROM hourly_rollups
            WHERE hour_ts >= ? AND hour_ts < ?
            GROUP BY container_id
            """,
            (int(start_hour_ts), int(end_hour_ts_excl)),
        ).fetchall()
    out: Dict[str, Dict[str, Any]] = {}
    for r in rows:
        out[r[0]] = {
            "sample_count": int(r[1] or 0),
            "monitored_seconds": int(r[2] or 0),
            "gap_seconds": int(r[3] or 0),
            "gap_count": int(r[4] or 0),
            "runtime_seconds": int(r[5] or 0),
            "cpu_ns_total": int(r[6] or 0),
            "peak_cpu_percent": float(r[7] or 0.0),
            "ram_byte_seconds": float(r[8] or 0.0),
            "net_rx_bytes": int(r[9] or 0),
            "net_tx_bytes": int(r[10] or 0),
            "blk_read_bytes": int(r[11] or 0),
            "blk_write_bytes": int(r[12] or 0),
            "storage_byte_seconds": float(r[13] or 0.0),
            "storage_seconds": int(r[14] or 0),
            "counter_resets": int(r[15] or 0),
        }
    return out


def get_container_events(
    container_id: str,
    start_ts: Optional[int] = None,
    end_ts: Optional[int] = None,
    limit: int = 100,
    db_path: str = DB_PATH,
) -> List[Dict[str, Any]]:
    """Return lifecycle events for a container, newest first."""
    clauses = ["container_id = ?"]
    params: List[Any] = [container_id]
    if start_ts is not None:
        clauses.append("timestamp >= ?")
        params.append(int(start_ts))
    if end_ts is not None:
        clauses.append("timestamp <= ?")
        params.append(int(end_ts))
    params.append(int(limit))

    sql = f"SELECT * FROM container_events WHERE {' AND '.join(clauses)} ORDER BY timestamp DESC LIMIT ?"
    with get_connection(db_path) as conn:
        rows = conn.execute(sql, params).fetchall()
        return [dict(r) for r in rows]


def get_latest_heartbeat(db_path: str = DB_PATH) -> Optional[Dict[str, Any]]:
    """Return the most recent monitor heartbeat."""
    with get_connection(db_path) as conn:
        row = conn.execute(
            "SELECT * FROM monitor_heartbeats ORDER BY timestamp DESC LIMIT 1"
        ).fetchone()
        return dict(row) if row else None


# -------------------- Customer Mapping Helpers --------------------

def update_container_mapping(
    container_id: str,
    customer_id: Optional[str],
    hosting_account_id: Optional[str],
    application_name: Optional[str],
    service_identifier: Optional[str],
    db_path: str = DB_PATH,
) -> Optional[Dict[str, Any]]:
    """Associate or unassociate a container with customer/application metadata without touching metrics."""
    container = get_container(container_id, db_path=db_path)
    if not container:
        return None
    with get_connection(db_path) as conn:
        conn.execute(
            """
            UPDATE containers
            SET customer_id = ?, hosting_account_id = ?, application_name = ?, service_identifier = ?
            WHERE id = ?
            """,
            (
                customer_id.strip() if customer_id and customer_id.strip() else None,
                hosting_account_id.strip() if hosting_account_id and hosting_account_id.strip() else None,
                application_name.strip() if application_name and application_name.strip() else None,
                service_identifier.strip() if service_identifier and service_identifier.strip() else None,
                container["id"],
            ),
        )
    return get_container(container["id"], db_path=db_path)


def get_containers_by_customer(customer_id: str, db_path: str = DB_PATH) -> List[Dict[str, Any]]:
    """Return all containers mapped to a specific customer_id."""
    with get_connection(db_path) as conn:
        rows = conn.execute(
            "SELECT * FROM containers WHERE customer_id = ? ORDER BY name ASC",
            (customer_id,),
        ).fetchall()
        return [dict(r) for r in rows]


# -------------------- API Key Helpers --------------------

def create_api_key_record(
    key_id: str,
    key_hash: str,
    name: str,
    description: Optional[str] = None,
    permissions: str = "read",
    customer_scope: Optional[str] = None,
    rate_limit_per_min: int = 60,
    expires_at: Optional[int] = None,
    db_path: str = DB_PATH,
) -> Dict[str, Any]:
    now = int(time.time())
    with get_connection(db_path) as conn:
        conn.execute(
            """
            INSERT INTO api_keys (
                key_id, key_hash, name, description, permissions,
                customer_scope, rate_limit_per_min, is_active, expires_at, created_at, last_used_at
            ) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?, NULL)
            """,
            (
                key_id,
                key_hash,
                name.strip(),
                description.strip() if description else None,
                permissions,
                customer_scope.strip() if customer_scope and customer_scope.strip() else None,
                int(rate_limit_per_min),
                expires_at,
                now,
            ),
        )
        row = conn.execute(
            "SELECT id, key_id, name, description, permissions, customer_scope, rate_limit_per_min, is_active, expires_at, created_at, last_used_at FROM api_keys WHERE key_id = ?",
            (key_id,),
        ).fetchone()
        return dict(row)


def list_api_keys(db_path: str = DB_PATH) -> List[Dict[str, Any]]:
    """Return all API keys (metadata only, never key_hash)."""
    with get_connection(db_path) as conn:
        rows = conn.execute(
            """
            SELECT id, key_id, name, description, permissions, customer_scope,
                   rate_limit_per_min, is_active, expires_at, created_at, last_used_at
            FROM api_keys
            ORDER BY created_at DESC
            """
        ).fetchall()
        return [dict(r) for r in rows]


def get_api_key_by_hash(key_hash: str, db_path: str = DB_PATH) -> Optional[Dict[str, Any]]:
    with get_connection(db_path) as conn:
        row = conn.execute(
            "SELECT * FROM api_keys WHERE key_hash = ?",
            (key_hash,),
        ).fetchone()
        return dict(row) if row else None


def get_api_key_by_key_id(key_id: str, db_path: str = DB_PATH) -> Optional[Dict[str, Any]]:
    with get_connection(db_path) as conn:
        row = conn.execute(
            "SELECT id, key_id, name, description, permissions, customer_scope, rate_limit_per_min, is_active, expires_at, created_at, last_used_at FROM api_keys WHERE key_id = ?",
            (key_id,),
        ).fetchone()
        return dict(row) if row else None


def set_api_key_active(key_id: str, is_active: bool, db_path: str = DB_PATH) -> bool:
    with get_connection(db_path) as conn:
        cur = conn.execute(
            "UPDATE api_keys SET is_active = ? WHERE key_id = ?",
            (1 if is_active else 0, key_id),
        )
        return cur.rowcount > 0


def update_api_key_hash(key_id: str, new_key_hash: str, db_path: str = DB_PATH) -> bool:
    with get_connection(db_path) as conn:
        cur = conn.execute(
            "UPDATE api_keys SET key_hash = ?, is_active = 1 WHERE key_id = ?",
            (new_key_hash, key_id),
        )
        return cur.rowcount > 0


def delete_api_key_record(key_id: str, db_path: str = DB_PATH) -> bool:
    with get_connection(db_path) as conn:
        cur = conn.execute("DELETE FROM api_keys WHERE key_id = ?", (key_id,))
        return cur.rowcount > 0


def touch_api_key_last_used(key_id: str, db_path: str = DB_PATH) -> None:
    with get_connection(db_path) as conn:
        conn.execute(
            "UPDATE api_keys SET last_used_at = ? WHERE key_id = ?",
            (int(time.time()), key_id),
        )


# -------------------- API Access Logs --------------------

def insert_api_log(
    key_id: Optional[str],
    method: str,
    endpoint: str,
    status_code: int,
    response_time_ms: float,
    ip_address: Optional[str],
    error_message: Optional[str] = None,
    db_path: str = DB_PATH,
) -> None:
    with get_connection(db_path) as conn:
        conn.execute(
            """
            INSERT INTO api_logs (timestamp, key_id, method, endpoint, status_code, response_time_ms, ip_address, error_message)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?)
            """,
            (
                int(time.time()),
                key_id,
                method,
                endpoint[:255],
                int(status_code),
                round(float(response_time_ms), 2),
                ip_address[:64] if ip_address else None,
                error_message[:255] if error_message else None,
            ),
        )


def get_api_logs(limit: int = 100, db_path: str = DB_PATH) -> List[Dict[str, Any]]:
    with get_connection(db_path) as conn:
        rows = conn.execute(
            "SELECT * FROM api_logs ORDER BY timestamp DESC, id DESC LIMIT ?",
            (int(limit),),
        ).fetchall()
        return [dict(r) for r in rows]


def get_api_overview_stats(db_path: str = DB_PATH) -> Dict[str, Any]:
    now = int(time.time())
    day_ago = now - 86400
    with get_connection(db_path) as conn:
        totals = conn.execute(
            """
            SELECT
                COUNT(*) AS total_requests,
                SUM(CASE WHEN status_code >= 200 AND status_code < 400 THEN 1 ELSE 0 END) AS successful_requests,
                SUM(CASE WHEN status_code >= 400 THEN 1 ELSE 0 END) AS failed_requests,
                SUM(CASE WHEN timestamp >= ? THEN 1 ELSE 0 END) AS requests_24h
            FROM api_logs
            """,
            (day_ago,),
        ).fetchone()
        top_endpoints = conn.execute(
            """
            SELECT endpoint, COUNT(*) AS hits
            FROM api_logs
            GROUP BY endpoint
            ORDER BY hits DESC
            LIMIT 5
            """
        ).fetchall()
        active_keys = conn.execute(
            "SELECT COUNT(*) AS cnt FROM api_keys WHERE is_active = 1"
        ).fetchone()

    return {
        "api_status": "online",
        "active_keys": int(active_keys["cnt"] or 0),
        "total_requests": int(totals["total_requests"] or 0),
        "successful_requests": int(totals["successful_requests"] or 0),
        "failed_requests": int(totals["failed_requests"] or 0),
        "requests_24h": int(totals["requests_24h"] or 0),
        "top_endpoints": [dict(r) for r in top_endpoints],
    }
