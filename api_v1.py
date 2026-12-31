import functools
import hashlib
import os
import platform
import secrets
import shutil
import socket
import threading
import time
from collections import defaultdict, deque
from datetime import datetime, timezone
from typing import Any, Dict, List, Optional, Tuple

from flask import Blueprint, current_app, g, jsonify, make_response, request

from auth import get_client_ip
from config import CORS_ALLOWED_ORIGINS, DB_PATH
from cost_calculator import (
    BYTES_PER_GB,
    HOURS_PER_MONTH,
    SECONDS_PER_HOUR,
    SECONDS_PER_MONTH,
    _integrate_container_samples,
    calculate_all_containers_cost,
    calculate_container_cost,
    calculate_group_containers_cost,
)
from database import (
    get_all_containers,
    get_api_key_by_hash,
    get_container,
    get_container_events,
    get_container_metrics,
    get_containers_by_customer,
    get_latest_metrics_map,
    get_settings,
    insert_api_log,
    touch_api_key_last_used,
)

api_v1 = Blueprint("api_v1", __name__, url_prefix="/api/v1")

# In-memory sliding window rate limiter: key_id -> deque[timestamps]
_RATE_LOCK = threading.Lock()
_RATE_WINDOWS: Dict[str, deque] = defaultdict(deque)

INTERVAL_MAP = {
    "1m": 60,
    "5m": 300,
    "15m": 900,
    "1h": 3600,
    "1d": 86400,
}


def hash_api_key(raw_key: str) -> str:
    return hashlib.sha256(raw_key.encode("utf-8")).hexdigest()


def generate_api_key() -> Tuple[str, str, str]:
    """
    Generate a cryptographically secure API key.
    Returns (raw_secret_key, public_key_id, sha256_key_hash).
    """
    key_id = "dct_" + secrets.token_hex(4)
    secret_part = secrets.token_urlsafe(32)
    raw_key = f"{key_id}.{secret_part}"
    return raw_key, key_id, hash_api_key(raw_key)


def _iso_utc(epoch_ts: Optional[int]) -> Optional[str]:
    if epoch_ts is None:
        return None
    return datetime.fromtimestamp(int(epoch_ts), tz=timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def _parse_date_param(raw: Optional[str]) -> Optional[int]:
    """Parse ISO-8601 date/datetime or Unix epoch seconds into UTC epoch int."""
    if not raw:
        return None
    s = raw.strip()
    if s.isdigit():
        return int(s)
    try:
        if s.endswith("Z"):
            s = s[:-1] + "+00:00"
        dt = datetime.fromisoformat(s)
        if dt.tzinfo is None:
            dt = dt.replace(tzinfo=timezone.utc)
        return int(dt.timestamp())
    except ValueError:
        return None


def _api_ok(data: Any, status: int = 200):
    return jsonify({"success": True, "data": data}), status


def _api_err(code: str, message: str, status: int):
    g.api_error_message = f"{code}: {message}"
    return jsonify({"success": False, "error": {"code": code, "message": message}}), status


def _check_key_rate_limit(key_id: str, limit_per_min: int) -> Tuple[bool, int, int]:
    """Sliding 60s window rate limiter. Returns (allowed, remaining, retry_after)."""
    now = time.time()
    cutoff = now - 60.0
    limit = max(1, int(limit_per_min))
    with _RATE_LOCK:
        dq = _RATE_WINDOWS[key_id]
        while dq and dq[0] < cutoff:
            dq.popleft()
        if len(dq) >= limit:
            retry_after = max(1, int(60.0 - (now - dq[0])))
            return False, 0, retry_after
        dq.append(now)
        return True, max(0, limit - len(dq)), 0


def _authorize_container_access(container: Dict[str, Any], key_record: Dict[str, Any]) -> bool:
    """Prevent IDOR: if key has customer_scope, container must belong to that customer."""
    scope = key_record.get("customer_scope")
    if not scope:
        return True
    return container.get("customer_id") == scope


def _get_host_system_info() -> Dict[str, Any]:
    """Collect read-only Linux/OS CPU, RAM, storage, and uptime info without leaking paths/secrets."""
    cpu_count = os.cpu_count() or 1
    cpu_model = platform.processor() or platform.machine() or "unknown"
    total_ram_gb = 0.0
    avail_ram_gb = 0.0
    uptime_seconds = 0

    try:
        if os.path.exists("/proc/meminfo"):
            mem = {}
            with open("/proc/meminfo", "r", encoding="utf-8") as f:
                for line in f:
                    parts = line.split(":")
                    if len(parts) == 2:
                        val_kb = int(parts[1].strip().split()[0])
                        mem[parts[0].strip()] = val_kb * 1024
            total_ram_gb = round(mem.get("MemTotal", 0) / BYTES_PER_GB, 2)
            avail_ram_gb = round(mem.get("MemAvailable", mem.get("MemFree", 0)) / BYTES_PER_GB, 2)
        if os.path.exists("/proc/uptime"):
            with open("/proc/uptime", "r", encoding="utf-8") as f:
                uptime_seconds = int(float(f.read().split()[0]))
    except Exception:
        pass

    disk = shutil.disk_usage("/")
    return {
        "server_id": socket.gethostname(),
        "status": "online",
        "cpu": {"cores": cpu_count, "architecture": platform.machine(), "model": cpu_model},
        "ram": {"total_gb": total_ram_gb, "available_gb": avail_ram_gb},
        "storage": {
            "total_gb": round(disk.total / BYTES_PER_GB, 2),
            "used_gb": round(disk.used / BYTES_PER_GB, 2),
            "available_gb": round(disk.free / BYTES_PER_GB, 2),
        },
        "uptime_seconds": uptime_seconds,
    }


@api_v1.before_request
def _v1_before_request():
    g.v1_start_time = time.monotonic()
    g.v1_key_id = None
    g.api_error_message = None

    if request.method == "OPTIONS":
        return make_response("", 204)

    # Strictly read-only external API
    if request.method not in ("GET", "HEAD", "OPTIONS"):
        return _api_err("METHOD_NOT_ALLOWED", "External API is strictly read-only.", 405)


@api_v1.after_request
def _v1_after_request(response):
    # Apply strict CORS if configured
    origin = request.headers.get("Origin")
    if origin and origin in CORS_ALLOWED_ORIGINS:
        response.headers["Access-Control-Allow-Origin"] = origin
        response.headers["Vary"] = "Origin"
        response.headers["Access-Control-Allow-Methods"] = "GET, OPTIONS"
        response.headers["Access-Control-Allow-Headers"] = "Authorization, Content-Type"

    # Rate limit headers if authenticated
    if hasattr(g, "v1_rate_limit"):
        response.headers["X-RateLimit-Limit"] = str(g.v1_rate_limit)
        response.headers["X-RateLimit-Remaining"] = str(getattr(g, "v1_rate_remaining", 0))

    # Log every /api/v1/* request (never logging raw token or Authorization header)
    if request.method != "OPTIONS":
        elapsed_ms = (time.monotonic() - getattr(g, "v1_start_time", time.monotonic())) * 1000.0
        db_path = current_app.config.get("DB_PATH", DB_PATH)
        try:
            insert_api_log(
                key_id=getattr(g, "v1_key_id", None),
                method=request.method,
                endpoint=request.path,
                status_code=response.status_code,
                response_time_ms=elapsed_ms,
                ip_address=get_client_ip(),
                error_message=getattr(g, "api_error_message", None),
                db_path=db_path,
            )
        except Exception:
            pass
    return response


def require_api_key(fn):
    @functools.wraps(fn)
    def wrapper(*args, **kwargs):
        auth_header = request.headers.get("Authorization", "")
        if not auth_header.startswith("Bearer "):
            return _api_err("UNAUTHORIZED", "Missing or invalid Authorization Bearer token.", 401)
        raw_token = auth_header[7:].strip()
        if not raw_token:
            return _api_err("UNAUTHORIZED", "Empty Bearer token.", 401)

        db_path = current_app.config.get("DB_PATH", DB_PATH)
        key_record = get_api_key_by_hash(hash_api_key(raw_token), db_path=db_path)
        if not key_record:
            return _api_err("UNAUTHORIZED", "Invalid API key.", 401)

        g.v1_key_id = key_record["key_id"]

        if not key_record["is_active"]:
            return _api_err("FORBIDDEN", "API key has been disabled or revoked.", 403)
        if key_record["expires_at"] is not None and int(key_record["expires_at"]) < int(time.time()):
            return _api_err("UNAUTHORIZED", "API key has expired.", 401)

        perms = {p.strip().lower() for p in (key_record.get("permissions") or "read").split(",")}
        if "read" not in perms and "*" not in perms:
            return _api_err("FORBIDDEN", "API key lacks read permission.", 403)

        allowed, remaining, retry_after = _check_key_rate_limit(
            key_record["key_id"], key_record["rate_limit_per_min"]
        )
        g.v1_rate_limit = key_record["rate_limit_per_min"]
        g.v1_rate_remaining = remaining
        if not allowed:
            resp, code = _api_err("RATE_LIMITED", "API key rate limit exceeded.", 429)
            resp.headers["Retry-After"] = str(retry_after)
            return resp, code

        g.v1_key_record = key_record
        touch_api_key_last_used(key_record["key_id"], db_path=db_path)
        return fn(*args, **kwargs)

    return wrapper


# -------------------- A. Server Overview --------------------

@api_v1.route("/server/overview", methods=["GET"])
@require_api_key
def v1_server_overview():
    if g.v1_key_record.get("customer_scope"):
        return _api_err("FORBIDDEN", "Customer-scoped keys cannot access host-wide server overview.", 403)

    db_path = current_app.config.get("DB_PATH", DB_PATH)
    now_ts = int(time.time())
    containers = get_all_containers(db_path=db_path)
    recent_costs = calculate_all_containers_cost(now_ts - 86400, now_ts, db_path=db_path)

    est_monthly = 0.0
    for c in containers:
        if c["status"] == "deleted":
            continue
        rc = recent_costs["containers"].get(c["id"]) or {}
        ms = int(rc.get("monitored_seconds", 0))
        if ms > 0:
            est_monthly += (float(rc.get("total_expense_raw", 0.0)) / ms) * SECONDS_PER_MONTH

    sys_info = _get_host_system_info()
    sys_info["containers"] = {
        "total": len(containers),
        "running": sum(1 for c in containers if c["status"] == "running"),
        "stopped": sum(1 for c in containers if c["status"] in ("exited", "stopped")),
        "deleted": sum(1 for c in containers if c["status"] == "deleted"),
    }
    sys_info["estimated_monthly_expense"] = round(est_monthly, 2)
    sys_info["currency"] = "INR"
    return _api_ok(sys_info)


# -------------------- B. Container Listing --------------------

@api_v1.route("/containers", methods=["GET"])
@require_api_key
def v1_list_containers():
    db_path = current_app.config.get("DB_PATH", DB_PATH)
    scope = g.v1_key_record.get("customer_scope")

    status_filter = (request.args.get("status") or "").strip().lower()
    customer_filter = (request.args.get("customer_id") or "").strip()
    app_filter = (request.args.get("application_id") or "").strip().lower()
    search = (request.args.get("search") or "").strip().lower()

    if scope:
        if customer_filter and customer_filter != scope:
            return _api_err("FORBIDDEN", "Access to requested customer_id is not permitted.", 403)
        customer_filter = scope

    try:
        page = max(1, int(request.args.get("page", 1)))
        limit = max(1, min(100, int(request.args.get("limit", 50))))
    except ValueError:
        return _api_err("BAD_REQUEST", "Invalid page or limit parameter.", 400)

    all_containers = get_all_containers(db_path=db_path)
    filtered = []
    for c in all_containers:
        if status_filter and (c.get("status") or "").lower() != status_filter:
            continue
        if customer_filter and c.get("customer_id") != customer_filter:
            continue
        if app_filter:
            app_name = (c.get("application_name") or "").lower()
            svc_id = (c.get("service_identifier") or "").lower()
            if app_filter != app_name and app_filter != svc_id:
                continue
        if search:
            haystack = f"{c.get('name', '')} {c.get('short_id', '')} {c.get('image', '')}".lower()
            if search not in haystack:
                continue
        filtered.append(c)

    total = len(filtered)
    start_idx = (page - 1) * limit
    page_items = filtered[start_idx : start_idx + limit]

    now_ts = int(time.time())
    latest_map = get_latest_metrics_map(db_path=db_path)
    recent_costs = calculate_all_containers_cost(now_ts - 86400, now_ts, db_path=db_path)
    min_first_seen = min((int(c.get("first_seen") or 0) for c in page_items), default=now_ts)
    lifetime_costs = calculate_all_containers_cost(min_first_seen, now_ts, db_path=db_path) if page_items else {"containers": {}}

    items = []
    for c in page_items:
        cid = c["id"]
        latest = latest_map.get(cid) or {}
        rc = recent_costs["containers"].get(cid) or {}
        ms = int(rc.get("monitored_seconds", 0))
        est_monthly = (
            round((float(rc.get("total_expense_raw", 0.0)) / ms) * SECONDS_PER_MONTH, 2)
            if ms > 0 and c["status"] != "deleted"
            else 0.0
        )
        lifetime = lifetime_costs["containers"].get(cid) or {}
        items.append(
            {
                "container_id": cid,
                "short_id": c["short_id"],
                "name": c["name"],
                "status": c["status"],
                "image": c["image"],
                "customer_id": c.get("customer_id"),
                "hosting_account_id": c.get("hosting_account_id"),
                "application_name": c.get("application_name"),
                "service_identifier": c.get("service_identifier"),
                "current": {
                    "cpu_percent": round(float(latest["cpu_percent"]), 2)
                    if latest.get("cpu_percent") is not None and c["status"] == "running"
                    else 0.0,
                    "ram_gb": round(float(latest["memory_bytes"]) / BYTES_PER_GB, 4)
                    if latest.get("memory_bytes") is not None and c["status"] == "running"
                    else 0.0,
                    "network_rx_bytes": int(latest.get("net_rx_bytes") or 0),
                    "network_tx_bytes": int(latest.get("net_tx_bytes") or 0),
                    "storage_gb": round(float(latest["storage_bytes"]) / BYTES_PER_GB, 4)
                    if latest.get("storage_bytes") is not None
                    else 0.0,
                },
                "total_runtime_hours": lifetime.get("runtime_hours", 0.0),
                "lifetime_cost": lifetime.get("total_expense", 0.0),
                "estimated_monthly_cost": est_monthly,
                "currency": "INR",
            }
        )

    return _api_ok(
        {
            "containers": items,
            "pagination": {"page": page, "limit": limit, "total": total},
        }
    )


# -------------------- C. Individual Container Info --------------------

@api_v1.route("/containers/<container_id>", methods=["GET"])
@require_api_key
def v1_container_detail(container_id: str):
    db_path = current_app.config.get("DB_PATH", DB_PATH)
    container = get_container(container_id, db_path=db_path)
    if not container:
        return _api_err("NOT_FOUND", "Container not found.", 404)
    if not _authorize_container_access(container, g.v1_key_record):
        return _api_err("FORBIDDEN", "Access to this container is not permitted.", 403)

    cid = container["id"]
    now_ts = int(time.time())
    latest = get_latest_metrics_map(db_path=db_path).get(cid) or {}
    lifetime = calculate_container_cost(cid, int(container.get("first_seen") or 0), now_ts, db_path=db_path) or {}
    events = get_container_events(cid, limit=50, db_path=db_path)
    restarts = [
        {"timestamp": _iso_utc(e["timestamp"]), "event_type": e["event_type"], "details": e["details"]}
        for e in events
        if e["event_type"] == "restarted"
    ]

    return _api_ok(
        {
            "container_id": cid,
            "short_id": container["short_id"],
            "name": container["name"],
            "status": container["status"],
            "image": container["image"],
            "customer_id": container.get("customer_id"),
            "hosting_account_id": container.get("hosting_account_id"),
            "application_name": container.get("application_name"),
            "service_identifier": container.get("service_identifier"),
            "first_seen": _iso_utc(container.get("first_seen")),
            "last_seen": _iso_utc(container.get("last_seen")),
            "deleted_at": _iso_utc(container.get("deleted_at")),
            "restart_count": container.get("restart_count", 0),
            "restart_history": restarts,
            "current": {
                "cpu_percent": round(float(latest["cpu_percent"]), 2)
                if latest.get("cpu_percent") is not None and container["status"] == "running"
                else 0.0,
                "ram_gb": round(float(latest["memory_bytes"]) / BYTES_PER_GB, 4)
                if latest.get("memory_bytes") is not None and container["status"] == "running"
                else 0.0,
                "storage_gb": round(float(latest["storage_bytes"]) / BYTES_PER_GB, 4)
                if latest.get("storage_bytes") is not None
                else 0.0,
                "uptime_seconds": int(latest.get("uptime_seconds") or 0),
            },
            "runtime_hours": lifetime.get("runtime_hours", 0.0),
            "lifetime_cost": {
                "total": lifetime.get("total_expense", 0.0),
                "currency": "INR",
            },
        }
    )


# -------------------- D. Historical Container Usage --------------------

@api_v1.route("/containers/<container_id>/usage", methods=["GET"])
@require_api_key
def v1_container_usage(container_id: str):
    db_path = current_app.config.get("DB_PATH", DB_PATH)
    container = get_container(container_id, db_path=db_path)
    if not container:
        return _api_err("NOT_FOUND", "Container not found.", 404)
    if not _authorize_container_access(container, g.v1_key_record):
        return _api_err("FORBIDDEN", "Access to this container is not permitted.", 403)

    now_ts = int(time.time())
    start_ts = _parse_date_param(request.args.get("start_date")) or (now_ts - 86400)
    end_ts = _parse_date_param(request.args.get("end_date")) or now_ts
    if end_ts <= start_ts:
        return _api_err("BAD_REQUEST", "end_date must be after start_date.", 400)

    interval_str = (request.args.get("interval") or "5m").strip().lower()
    if interval_str not in INTERVAL_MAP:
        return _api_err("BAD_REQUEST", f"Invalid interval. Allowed: {', '.join(INTERVAL_MAP.keys())}", 400)
    bucket_sec = INTERVAL_MAP[interval_str]

    settings = get_settings(db_path=db_path)
    max_gap = max(120, int(float(settings.get("poll_interval_seconds", 30.0)) * 3.5))
    samples = get_container_metrics(container["id"], start_ts=start_ts, end_ts=end_ts, db_path=db_path)

    buckets: Dict[int, List[Dict[str, Any]]] = {}
    for s in samples:
        b_ts = (int(s["timestamp"]) // bucket_sec) * bucket_sec
        buckets.setdefault(b_ts, []).append(s)

    series = []
    for b_ts in sorted(buckets.keys()):
        b_samples = buckets[b_ts]
        if len(b_samples) >= 2:
            u = _integrate_container_samples(b_samples, max_gap)
            series.append(
                {
                    "timestamp": _iso_utc(b_ts),
                    "cpu_percent": round(u["avg_cpu_percent"], 2),
                    "ram_gb": round(u["avg_ram_gb"], 4),
                    "network_received_gb": round(u["net_rx_gb"], 6),
                    "network_transmitted_gb": round(u["net_tx_gb"], 6),
                    "storage_gb": round(u["avg_storage_gb"], 4),
                    "runtime_hours": round(u["runtime_seconds"] / SECONDS_PER_HOUR, 4),
                }
            )
        else:
            s = b_samples[0]
            series.append(
                {
                    "timestamp": _iso_utc(b_ts),
                    "cpu_percent": round(float(s.get("cpu_percent") or 0.0), 2),
                    "ram_gb": round(float(s.get("memory_bytes") or 0) / BYTES_PER_GB, 4),
                    "network_received_gb": 0.0,
                    "network_transmitted_gb": 0.0,
                    "storage_gb": round(float(s.get("storage_bytes") or 0) / BYTES_PER_GB, 4),
                    "runtime_hours": 0.0,
                }
            )

    return _api_ok(
        {
            "container_id": container["id"],
            "container_name": container["name"],
            "period": {"start": _iso_utc(start_ts), "end": _iso_utc(end_ts)},
            "interval": interval_str,
            "points": series,
        }
    )


# -------------------- E. Container Cost Calculation --------------------

def _format_cost_payload(
    cid: str,
    name: str,
    start_ts: int,
    end_ts: int,
    res: Dict[str, Any],
    include_metrics: bool = True,
    breakdown: bool = True,
) -> Dict[str, Any]:
    payload: Dict[str, Any] = {
        "container_id": cid,
        "container_name": name,
        "period": {"start": _iso_utc(start_ts), "end": _iso_utc(end_ts)},
    }
    if include_metrics:
        payload["metrics"] = {
            "runtime_hours": res["runtime_hours"],
            "average_cpu_percent": res["avg_cpu_percent"],
            "peak_cpu_percent": res["peak_cpu_percent"],
            "cpu_core_hours": res["cpu_core_hours"],
            "average_ram_gb": res["avg_ram_gb"],
            "ram_gb_hours": res["ram_gb_hours"],
            "network_received_gb": res["net_rx_gb"],
            "network_transmitted_gb": res["net_tx_gb"],
            "storage_gb": res["storage_gb"],
        }
    if breakdown:
        payload["cost"] = {
            "cpu": res["cpu_expense"],
            "ram": res["ram_expense"],
            "network": res["network_expense"],
            "storage": res["storage_expense"],
            "electricity": res["electricity_allocation"],
            "infrastructure": res["infrastructure_overhead"],
            "total": res["total_expense"],
            "currency": "INR",
        }
    else:
        payload["cost"] = {"total": res["total_expense"], "currency": "INR"}

    payload["monitoring"] = {
        "coverage_percent": res["data_coverage_percent"],
        "gap_count": res["gap_count"],
        "gap_hours": res["gap_hours"],
        "data_complete": res["gap_count"] == 0 and res["data_coverage_percent"] >= 99.0,
    }
    return payload


@api_v1.route("/containers/<container_id>/cost", methods=["GET"])
@require_api_key
def v1_container_cost(container_id: str):
    db_path = current_app.config.get("DB_PATH", DB_PATH)
    container = get_container(container_id, db_path=db_path)
    if not container:
        return _api_err("NOT_FOUND", "Container not found.", 404)
    if not _authorize_container_access(container, g.v1_key_record):
        return _api_err("FORBIDDEN", "Access to this container is not permitted.", 403)

    start_ts = _parse_date_param(request.args.get("start_date"))
    end_ts = _parse_date_param(request.args.get("end_date"))
    if start_ts is None or end_ts is None:
        return _api_err("BAD_REQUEST", "start_date and end_date are required (ISO-8601 or epoch).", 400)
    if end_ts <= start_ts:
        return _api_err("BAD_REQUEST", "end_date must be after start_date.", 400)

    breakdown = request.args.get("breakdown", "true").lower() != "false"
    include_metrics = request.args.get("include_metrics", "true").lower() != "false"

    res = calculate_container_cost(container["id"], start_ts, end_ts, db_path=db_path)
    if res is None:
        return _api_err("NOT_FOUND", "Unable to calculate container cost.", 404)

    return _api_ok(
        _format_cost_payload(
            container["id"],
            container["name"],
            start_ts,
            end_ts,
            res,
            include_metrics=include_metrics,
            breakdown=breakdown,
        )
    )


# -------------------- F. Multiple Container Cost Calculation --------------------

@api_v1.route("/costs", methods=["GET"])
@require_api_key
def v1_multi_container_costs():
    db_path = current_app.config.get("DB_PATH", DB_PATH)
    raw_ids = (request.args.get("container_ids") or "").strip()
    start_ts = _parse_date_param(request.args.get("start_date"))
    end_ts = _parse_date_param(request.args.get("end_date"))

    if not raw_ids:
        return _api_err("BAD_REQUEST", "container_ids query parameter is required.", 400)
    if start_ts is None or end_ts is None:
        return _api_err("BAD_REQUEST", "start_date and end_date are required.", 400)
    if end_ts <= start_ts:
        return _api_err("BAD_REQUEST", "end_date must be after start_date.", 400)

    req_ids = [s.strip() for s in raw_ids.split(",") if s.strip()]
    resolved = []
    for cid in req_ids:
        c = get_container(cid, db_path=db_path)
        if not c:
            return _api_err("NOT_FOUND", f"Container '{cid}' not found.", 404)
        if not _authorize_container_access(c, g.v1_key_record):
            return _api_err("FORBIDDEN", "Access to one or more requested containers is not permitted.", 403)
        resolved.append(c)

    grp = calculate_group_containers_cost([c["id"] for c in resolved], start_ts, end_ts, db_path=db_path)
    if not grp:
        return _api_err("NOT_FOUND", "No cost data found.", 404)

    members = [
        _format_cost_payload(m["container_id"], m["name"], start_ts, end_ts, m, True, True)
        for m in grp.get("per_container", [])
    ]

    return _api_ok(
        {
            "period": {"start": _iso_utc(start_ts), "end": _iso_utc(end_ts)},
            "combined": {
                "container_count": grp.get("container_count", len(members)),
                "runtime_hours": grp["runtime_hours"],
                "container_runtime_hours": grp.get("container_runtime_hours", grp["runtime_hours"]),
                "metrics": {
                    "average_cpu_percent": grp["avg_cpu_percent"],
                    "peak_cpu_percent": grp["peak_cpu_percent"],
                    "cpu_core_hours": grp["cpu_core_hours"],
                    "average_ram_gb": grp["avg_ram_gb"],
                    "ram_gb_hours": grp["ram_gb_hours"],
                    "network_received_gb": grp["net_rx_gb"],
                    "network_transmitted_gb": grp["net_tx_gb"],
                    "storage_gb": grp["storage_gb"],
                },
                "cost": {
                    "cpu": grp["cpu_expense"],
                    "ram": grp["ram_expense"],
                    "network": grp["network_expense"],
                    "storage": grp["storage_expense"],
                    "electricity": grp["electricity_allocation"],
                    "infrastructure": grp["infrastructure_overhead"],
                    "total": grp["total_expense"],
                    "currency": "INR",
                },
                "monitoring": {
                    "coverage_percent": grp["data_coverage_percent"],
                    "gap_count": grp["gap_count"],
                    "gap_hours": grp["gap_hours"],
                },
            },
            "containers": members,
        }
    )


# -------------------- G. Customer-Level Analytics --------------------

@api_v1.route("/customers/<customer_id>/overview", methods=["GET"])
@require_api_key
def v1_customer_overview(customer_id: str):
    scope = g.v1_key_record.get("customer_scope")
    if scope and scope != customer_id:
        return _api_err("FORBIDDEN", "Access to another customer's data is not permitted.", 403)

    db_path = current_app.config.get("DB_PATH", DB_PATH)
    containers = get_containers_by_customer(customer_id, db_path=db_path)
    if not containers:
        return _api_ok(
            {
                "customer_id": customer_id,
                "total_containers": 0,
                "running_containers": 0,
                "estimated_monthly_expense": 0.0,
                "lifetime_expense": 0.0,
                "currency": "INR",
                "applications": [],
            }
        )

    now_ts = int(time.time())
    recent_costs = calculate_all_containers_cost(now_ts - 86400, now_ts, db_path=db_path)
    min_first_seen = min((int(c.get("first_seen") or 0) for c in containers), default=now_ts)
    lifetime_costs = calculate_all_containers_cost(min_first_seen, now_ts, db_path=db_path)

    est_monthly_total = 0.0
    lifetime_total = 0.0
    apps = []
    for c in containers:
        cid = c["id"]
        rc = recent_costs["containers"].get(cid) or {}
        ms = int(rc.get("monitored_seconds", 0))
        est_mo = (
            (float(rc.get("total_expense_raw", 0.0)) / ms) * SECONDS_PER_MONTH
            if ms > 0 and c["status"] != "deleted"
            else 0.0
        )
        est_monthly_total += est_mo
        lt = lifetime_costs["containers"].get(cid) or {}
        lt_cost = float(lt.get("total_expense_raw", lt.get("total_expense", 0.0)))
        lifetime_total += lt_cost
        apps.append(
            {
                "container_id": cid,
                "container_name": c["name"],
                "status": c["status"],
                "application_name": c.get("application_name"),
                "service_identifier": c.get("service_identifier"),
                "hosting_account_id": c.get("hosting_account_id"),
                "estimated_monthly_cost": round(est_mo, 2),
                "lifetime_cost": round(lt_cost, 2),
            }
        )

    return _api_ok(
        {
            "customer_id": customer_id,
            "total_containers": len(containers),
            "running_containers": sum(1 for c in containers if c["status"] == "running"),
            "estimated_monthly_expense": round(est_monthly_total, 2),
            "lifetime_expense": round(lifetime_total, 2),
            "currency": "INR",
            "applications": apps,
        }
    )


@api_v1.route("/customers/<customer_id>/cost", methods=["GET"])
@require_api_key
def v1_customer_cost(customer_id: str):
    scope = g.v1_key_record.get("customer_scope")
    if scope and scope != customer_id:
        return _api_err("FORBIDDEN", "Access to another customer's data is not permitted.", 403)

    start_ts = _parse_date_param(request.args.get("start_date"))
    end_ts = _parse_date_param(request.args.get("end_date"))
    if start_ts is None or end_ts is None:
        return _api_err("BAD_REQUEST", "start_date and end_date are required.", 400)
    if end_ts <= start_ts:
        return _api_err("BAD_REQUEST", "end_date must be after start_date.", 400)

    breakdown = request.args.get("breakdown", "true").lower() != "false"
    db_path = current_app.config.get("DB_PATH", DB_PATH)
    containers = get_containers_by_customer(customer_id, db_path=db_path)
    if not containers:
        return _api_err("NOT_FOUND", "No containers associated with this customer_id.", 404)

    grp = calculate_group_containers_cost([c["id"] for c in containers], start_ts, end_ts, db_path=db_path)
    if not grp:
        return _api_err("NOT_FOUND", "No cost data available for this customer.", 404)

    data: Dict[str, Any] = {
        "customer_id": customer_id,
        "period": {"start": _iso_utc(start_ts), "end": _iso_utc(end_ts)},
        "container_count": grp.get("container_count", len(containers)),
        "cost": {
            "total": grp["total_expense"],
            "currency": "INR",
        },
        "monitoring": {
            "coverage_percent": grp["data_coverage_percent"],
            "gap_count": grp["gap_count"],
        },
    }
    if breakdown:
        data["cost"].update(
            {
                "cpu": grp["cpu_expense"],
                "ram": grp["ram_expense"],
                "network": grp["network_expense"],
                "storage": grp["storage_expense"],
                "electricity": grp["electricity_allocation"],
                "infrastructure": grp["infrastructure_overhead"],
            }
        )
        data["containers"] = [
            _format_cost_payload(m["container_id"], m["name"], start_ts, end_ts, m, True, True)
            for m in grp.get("per_container", [])
        ]

    return _api_ok(data)


def build_openapi_spec() -> Dict[str, Any]:
    """Return OpenAPI 3.0.3 specification for the read-only /api/v1 external API."""
    bearer_sec = [{"BearerAuth": []}]
    date_params = [
        {"name": "start_date", "in": "query", "required": True, "schema": {"type": "string"}, "description": "ISO-8601 UTC timestamp or Unix epoch seconds"},
        {"name": "end_date", "in": "query", "required": True, "schema": {"type": "string"}, "description": "ISO-8601 UTC timestamp or Unix epoch seconds"},
    ]
    return {
        "openapi": "3.0.3",
        "info": {
            "title": "Docker Cost Tracker External API",
            "version": "1.0.0",
            "description": "Read-only REST API for retrieving Docker container resource usage, historical analytics, and hosting costs (in INR).",
        },
        "servers": [{"url": "/api/v1"}],
        "components": {
            "securitySchemes": {
                "BearerAuth": {
                    "type": "http",
                    "scheme": "bearer",
                    "description": "API Key generated in the Administrator API Management dashboard.",
                }
            }
        },
        "paths": {
            "/server/overview": {
                "get": {
                    "summary": "Get server hardware, container counts, and estimated monthly hosting expense",
                    "security": bearer_sec,
                    "responses": {"200": {"description": "Server overview"}, "401": {"description": "Unauthorized"}, "403": {"description": "Forbidden for customer-scoped keys"}},
                }
            },
            "/containers": {
                "get": {
                    "summary": "List containers with optional status, customer_id, application_id, search, and pagination",
                    "security": bearer_sec,
                    "parameters": [
                        {"name": "status", "in": "query", "schema": {"type": "string"}},
                        {"name": "customer_id", "in": "query", "schema": {"type": "string"}},
                        {"name": "application_id", "in": "query", "schema": {"type": "string"}},
                        {"name": "search", "in": "query", "schema": {"type": "string"}},
                        {"name": "page", "in": "query", "schema": {"type": "integer", "default": 1}},
                        {"name": "limit", "in": "query", "schema": {"type": "integer", "default": 50}},
                    ],
                    "responses": {"200": {"description": "Paginated container list"}},
                }
            },
            "/containers/{container_id}": {
                "get": {
                    "summary": "Get detailed info, current metrics, restart history, and lifetime cost for one container",
                    "security": bearer_sec,
                    "parameters": [{"name": "container_id", "in": "path", "required": True, "schema": {"type": "string"}}],
                    "responses": {"200": {"description": "Container detail"}, "404": {"description": "Not found"}},
                }
            },
            "/containers/{container_id}/usage": {
                "get": {
                    "summary": "Get bucketed historical CPU, RAM, network, storage, and runtime",
                    "security": bearer_sec,
                    "parameters": [
                        {"name": "container_id", "in": "path", "required": True, "schema": {"type": "string"}},
                        {"name": "start_date", "in": "query", "schema": {"type": "string"}},
                        {"name": "end_date", "in": "query", "schema": {"type": "string"}},
                        {"name": "interval", "in": "query", "schema": {"type": "string", "enum": ["1m", "5m", "15m", "1h", "1d"], "default": "5m"}},
                    ],
                    "responses": {"200": {"description": "Historical usage series"}},
                }
            },
            "/containers/{container_id}/cost": {
                "get": {
                    "summary": "Calculate hosting expense for one container over a date range",
                    "security": bearer_sec,
                    "parameters": [
                        {"name": "container_id", "in": "path", "required": True, "schema": {"type": "string"}},
                        *date_params,
                        {"name": "breakdown", "in": "query", "schema": {"type": "boolean", "default": True}},
                        {"name": "include_metrics", "in": "query", "schema": {"type": "boolean", "default": True}},
                    ],
                    "responses": {"200": {"description": "Container cost breakdown"}},
                }
            },
            "/costs": {
                "get": {
                    "summary": "Calculate combined hosting expense for multiple containers",
                    "security": bearer_sec,
                    "parameters": [
                        {"name": "container_ids", "in": "query", "required": True, "schema": {"type": "string"}, "description": "Comma-separated container IDs"},
                        *date_params,
                    ],
                    "responses": {"200": {"description": "Combined and per-container costs"}},
                }
            },
            "/customers/{customer_id}/overview": {
                "get": {
                    "summary": "Get aggregated overview and per-application costs for a customer",
                    "security": bearer_sec,
                    "parameters": [{"name": "customer_id", "in": "path", "required": True, "schema": {"type": "string"}}],
                    "responses": {"200": {"description": "Customer overview"}},
                }
            },
            "/customers/{customer_id}/cost": {
                "get": {
                    "summary": "Calculate combined hosting expense for all containers belonging to a customer",
                    "security": bearer_sec,
                    "parameters": [
                        {"name": "customer_id", "in": "path", "required": True, "schema": {"type": "string"}},
                        *date_params,
                        {"name": "breakdown", "in": "query", "schema": {"type": "boolean", "default": True}},
                    ],
                    "responses": {"200": {"description": "Customer cost breakdown"}},
                }
            },
        },
    }
