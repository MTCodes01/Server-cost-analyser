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
            """
        )

        now = int(time.time())
        for key, default_val in DEFAULT_SETTINGS.items():
            conn.execute(
                "INSERT OR IGNORE INTO settings (key, value, updated_at) VALUES (?, ?, ?)",
                (key, float(default_val), now),
            )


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
    """Return the most recent metric row for every container."""
    with get_connection(db_path) as conn:
        rows = conn.execute(
            """
            SELECT m.*
            FROM metrics m
            INNER JOIN (
                SELECT container_id, MAX(timestamp) AS max_ts
                FROM metrics
                GROUP BY container_id
            ) latest
            ON m.container_id = latest.container_id AND m.timestamp = latest.max_ts
            GROUP BY m.container_id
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
