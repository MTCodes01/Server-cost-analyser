import logging
import os
import threading
import time
from datetime import datetime, timedelta, timezone
from typing import Any, Dict, List

from flask import Flask, jsonify, redirect, render_template, request, url_for

from api_v1 import api_v1, build_openapi_spec, generate_api_key
from auth import (
    authenticate_admin,
    check_login_rate_limit,
    get_client_ip,
    get_csrf_token,
    is_authenticated_session,
    login_admin_session,
    login_required,
    logout_admin_session,
    record_auth_attempt,
    sync_admin_credentials,
    validate_csrf_token,
)
from config import (
    COOKIE_SECURE,
    DB_PATH,
    DEFAULT_SETTINGS,
    HOST,
    MAX_CONTENT_LENGTH,
    PORT,
    SECRET_KEY,
    SESSION_TIMEOUT,
    SETTING_LABELS,
)
from cost_calculator import (
    SECONDS_PER_MONTH,
    calculate_all_containers_cost,
    calculate_container_cost,
    calculate_cost_timeseries,
    calculate_group_containers_cost,
)
from database import (
    create_api_key_record,
    delete_api_key_record,
    get_all_containers,
    get_api_logs,
    get_api_overview_stats,
    get_container,
    get_container_events,
    get_container_metrics_sampled,
    get_latest_heartbeat,
    get_latest_metrics_map,
    get_settings,
    init_db,
    list_api_keys,
    reset_settings,
    set_api_key_active,
    update_api_key_hash,
    update_container_mapping,
    update_settings,
)
from monitor import DockerMonitor

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] %(name)s: %(message)s",
)
# Suppress noisy per-request Werkzeug access logs in production
logging.getLogger("werkzeug").setLevel(logging.WARNING)


def _downsample_metrics(rows: List[Dict[str, Any]], max_points: int = 360) -> List[Dict[str, Any]]:
    """Uniformly downsample metric rows if there are too many for smooth Chart.js rendering."""
    n = len(rows)
    if n <= max_points:
        return rows
    step = n / float(max_points)
    sampled = []
    idx = 0.0
    while int(idx) < n:
        sampled.append(rows[int(idx)])
        idx += step
    if sampled[-1]["id"] != rows[-1]["id"]:
        sampled.append(rows[-1])
    return sampled


def create_app(
    db_path: str = DB_PATH,
    start_monitor: bool = True,
    admin_username: str | None = None,
    admin_password: str | None = None,
) -> Flask:
    app = Flask(__name__)
    app.config["DB_PATH"] = db_path
    app.config["SECRET_KEY"] = SECRET_KEY
    app.config["SESSION_TIMEOUT"] = SESSION_TIMEOUT
    app.config["MAX_CONTENT_LENGTH"] = MAX_CONTENT_LENGTH
    app.config["SESSION_COOKIE_HTTPONLY"] = True
    app.config["SESSION_COOKIE_SAMESITE"] = "Lax"
    app.config["SESSION_COOKIE_SECURE"] = COOKIE_SECURE
    app.config["PERMANENT_SESSION_LIFETIME"] = timedelta(seconds=SESSION_TIMEOUT)

    init_db(db_path)
    sync_admin_credentials(db_path=db_path, username=admin_username, password=admin_password)

    app.register_blueprint(api_v1)

    monitor = DockerMonitor(db_path=db_path)
    app.monitor = monitor  # type: ignore[attr-defined]
    if start_monitor:
        monitor.start()

    dashboard_cache: Dict[str, Any] = {"ts": 0.0, "payload": None}
    mtd_cache: Dict[str, Any] = {"ts": 0.0, "data": None}
    dashboard_lock = threading.Lock()

    def _compute_dashboard_payload() -> Dict[str, Any]:
        now_ts = int(time.time())
        now_dt = datetime.fromtimestamp(now_ts, tz=timezone.utc)
        month_start_ts = int(now_dt.replace(day=1, hour=0, minute=0, second=0, microsecond=0).timestamp())

        containers = get_all_containers(db_path=db_path)
        latest_metrics = get_latest_metrics_map(db_path=db_path)
        heartbeat = get_latest_heartbeat(db_path=db_path)

        lookback_start = now_ts - 86400
        recent_costs = calculate_all_containers_cost(lookback_start, now_ts, db_path=db_path)
        now_mono = time.monotonic()
        if month_start_ts == lookback_start:
            mtd_costs = recent_costs
        elif mtd_cache["data"] is not None and (now_mono - mtd_cache["ts"]) < 120.0:
            mtd_costs = mtd_cache["data"]
        else:
            mtd_costs = calculate_all_containers_cost(month_start_ts, now_ts, db_path=db_path)
            mtd_cache["ts"] = now_mono
            mtd_cache["data"] = mtd_costs

        rows = []
        total_est_monthly = 0.0
        for c in containers:
            cid = c["id"]
            latest = latest_metrics.get(cid) or {}
            rc = recent_costs["containers"].get(cid) or {}
            mtd = mtd_costs["containers"].get(cid) or {}

            monitored_s = int(rc.get("monitored_seconds", 0))
            if monitored_s > 0 and c["status"] != "deleted":
                est_monthly = round((float(rc.get("total_expense_raw", 0.0)) / monitored_s) * SECONDS_PER_MONTH, 2)
            else:
                est_monthly = 0.0

            total_est_monthly += est_monthly
            rows.append(
                {
                    "id": cid,
                    "short_id": c["short_id"],
                    "name": c["name"],
                    "image": c["image"],
                    "status": c["status"],
                    "cpu_percent": round(float(latest["cpu_percent"]), 2)
                    if latest.get("cpu_percent") is not None and c["status"] == "running"
                    else None,
                    "memory_gb": round(float(latest["memory_bytes"]) / (1024.0 ** 3), 3)
                    if latest.get("memory_bytes") is not None and c["status"] == "running"
                    else None,
                    "mtd_cost": round(float(mtd.get("total_expense", 0.0)), 2),
                    "estimated_monthly_cost": est_monthly,
                }
            )

        running_count = sum(1 for c in containers if c["status"] == "running")
        active_for_ranking = [r for r in rows if r["status"] != "deleted"]
        most_expensive = max(active_for_ranking, key=lambda x: x["estimated_monthly_cost"], default=None)
        least_expensive = min(active_for_ranking, key=lambda x: x["estimated_monthly_cost"], default=None)

        return {
            "total_containers": len(containers),
            "running_containers": running_count,
            "total_server_expense_mtd": mtd_costs["total_server_expense"],
            "estimated_monthly_expense": round(total_est_monthly, 2),
            "most_expensive": most_expensive,
            "least_expensive": least_expensive,
            "containers": rows,
            "heartbeat": heartbeat,
        }

    if start_monitor:
        def _warm_cache():
            try:
                with dashboard_lock:
                    dashboard_cache["payload"] = _compute_dashboard_payload()
                    dashboard_cache["ts"] = time.monotonic()
            except Exception:
                pass
        threading.Thread(target=_warm_cache, name="dashboard-warmup", daemon=True).start()

    @app.context_processor
    def inject_security_context():
        return {"csrf_token": get_csrf_token() if is_authenticated_session() else ""}

    @app.before_request
    def enforce_csrf_on_admin_mutations():
        if request.path.startswith("/api/v1/") or request.path in ("/login",):
            return None
        if request.method in ("POST", "PUT", "PATCH", "DELETE"):
            if not is_authenticated_session():
                return jsonify({"error": "Authentication required"}), 401
            if not validate_csrf_token():
                return jsonify({"error": "Invalid or missing CSRF token"}), 403
        return None

    @app.after_request
    def add_security_headers(response):
        response.headers.setdefault("X-Content-Type-Options", "nosniff")
        response.headers.setdefault("X-Frame-Options", "DENY")
        response.headers.setdefault("Referrer-Policy", "same-origin")
        return response

    # -------------------- Auth Routes --------------------

    @app.route("/login", methods=["GET", "POST"])
    def page_login():
        if is_authenticated_session():
            return redirect(url_for("page_dashboard"))

        if request.method == "GET":
            return render_template("login.html", error=None)

        ip = get_client_ip()
        allowed, retry_after = check_login_rate_limit(ip, db_path=db_path)
        if not allowed:
            if request.is_json:
                return jsonify({"error": f"Too many failed login attempts. Try again in {retry_after}s."}), 429
            return render_template("login.html", error=f"Too many failed attempts. Try again in {retry_after} seconds."), 429

        payload = request.get_json(silent=True) or request.form
        username = (payload.get("username") or "").strip()
        password = payload.get("password") or ""

        if authenticate_admin(username, password, db_path=db_path):
            record_auth_attempt(ip, True, db_path=db_path)
            login_admin_session(username)
            if request.is_json:
                return jsonify({"success": True, "redirect": "/"})
            return redirect(url_for("page_dashboard"))

        record_auth_attempt(ip, False, db_path=db_path)
        if request.is_json:
            return jsonify({"error": "Invalid username or password."}), 401
        return render_template("login.html", error="Invalid username or password."), 401

    @app.route("/logout", methods=["POST"])
    @login_required
    def page_logout():
        logout_admin_session()
        if request.is_json:
            return jsonify({"success": True, "redirect": "/login"})
        return redirect(url_for("page_login"))

    # -------------------- HTML Pages --------------------

    @app.route("/")
    @login_required
    def page_dashboard():
        return render_template("dashboard.html", active_page="dashboard")

    @app.route("/calculator")
    @login_required
    def page_calculator():
        return render_template("calculator.html", active_page="calculator")

    @app.route("/container/<container_id>")
    @login_required
    def page_container_details(container_id: str):
        container = get_container(container_id, db_path=db_path)
        if not container:
            return render_template("container.html", active_page="dashboard", container=None), 404
        return render_template("container.html", active_page="dashboard", container=container)

    @app.route("/settings")
    @login_required
    def page_settings():
        return render_template("settings.html", active_page="settings")

    @app.route("/api-management")
    @login_required
    def page_api_management():
        return render_template("api_management.html", active_page="api_management")

    @app.route("/api-docs")
    @login_required
    def page_api_docs():
        return render_template("api_docs.html", active_page="api_docs")

    @app.route("/api/v1/openapi.json")
    @login_required
    def api_v1_openapi_spec():
        return jsonify(build_openapi_spec())

    # -------------------- JSON APIs --------------------

    @app.route("/api/health")
    def api_health():
        if not is_authenticated_session():
            return jsonify({"status": "ok"})
        hb = get_latest_heartbeat(db_path=db_path)
        return jsonify({"status": "ok", "heartbeat": hb})

    @app.route("/api/containers")
    @login_required
    def api_containers():
        containers = get_all_containers(db_path=db_path)
        return jsonify({"containers": containers})

    @app.route("/api/dashboard")
    @login_required
    def api_dashboard():
        now_mono = time.monotonic()
        if dashboard_cache["payload"] is not None and (now_mono - dashboard_cache["ts"]) < 30.0:
            return jsonify(dashboard_cache["payload"])

        with dashboard_lock:
            now_mono = time.monotonic()
            if dashboard_cache["payload"] is not None and (now_mono - dashboard_cache["ts"]) < 30.0:
                return jsonify(dashboard_cache["payload"])
            payload = _compute_dashboard_payload()
            dashboard_cache["ts"] = time.monotonic()
            dashboard_cache["payload"] = payload
            return jsonify(payload)

    @app.route("/api/calculate")
    @login_required
    def api_calculate():
        raw_ids = request.args.get("container_ids", "").strip()
        single_id = request.args.get("container_id", "").strip()
        start_raw = request.args.get("start")
        end_raw = request.args.get("end")

        requested_ids = [s.strip() for s in raw_ids.split(",") if s.strip()] if raw_ids else []
        if single_id and single_id not in requested_ids:
            requested_ids.append(single_id)

        if not requested_ids:
            return jsonify({"error": "At least one container_id is required"}), 400

        resolved_containers = []
        for cid in requested_ids:
            c = get_container(cid, db_path=db_path)
            if c:
                resolved_containers.append(c)

        if not resolved_containers:
            return jsonify({"error": "No matching containers found"}), 404

        now_ts = int(time.time())
        try:
            start_ts = int(start_raw) if start_raw else (now_ts - 86400)
            end_ts = int(end_raw) if end_raw else now_ts
        except ValueError:
            return jsonify({"error": "Invalid start or end timestamp"}), 400

        if end_ts <= start_ts:
            return jsonify({"error": "End date must be after start date"}), 400

        resolved_ids = [c["id"] for c in resolved_containers]
        result = calculate_group_containers_cost(resolved_ids, start_ts, end_ts, db_path=db_path)
        if result is None:
            return jsonify({"error": "Unable to calculate cost"}), 404

        return jsonify({
            "container": resolved_containers[0],
            "containers": resolved_containers,
            "result": result,
        })

    @app.route("/api/container/<container_id>/details")
    @login_required
    def api_container_details(container_id: str):
        container = get_container(container_id, db_path=db_path)
        if not container:
            return jsonify({"error": "Container not found"}), 404

        cid = container["id"]
        now_ts = int(time.time())
        try:
            start_ts = int(request.args.get("start") or (now_ts - 86400))
            end_ts = int(request.args.get("end") or now_ts)
        except ValueError:
            return jsonify({"error": "Invalid start or end timestamp"}), 400

        if end_ts <= start_ts:
            return jsonify({"error": "End date must be after start date"}), 400

        range_cost = calculate_container_cost(cid, start_ts, end_ts, db_path=db_path)
        lifetime_start = int(container.get("first_seen") or 0)
        lifetime_cost = calculate_container_cost(cid, lifetime_start, now_ts, db_path=db_path)

        chart_metrics = get_container_metrics_sampled(cid, start_ts=start_ts, end_ts=end_ts, max_points=300, db_path=db_path)
        latest = get_latest_metrics_map(db_path=db_path).get(cid)
        events = get_container_events(cid, start_ts=start_ts, end_ts=end_ts, limit=50, db_path=db_path)
        cost_series = calculate_cost_timeseries(cid, start_ts, end_ts, db_path=db_path)

        # Compute network rates (KB/s) between sampled tuple points for the network chart
        timeseries = []
        for idx, m in enumerate(chart_metrics):
            # 0: timestamp, 1: status, 2: started_at, 3: cpu_percent,
            # 4: memory_bytes, 5: net_rx_bytes, 6: net_tx_bytes, 7: storage_bytes
            net_rx_kbps = 0.0
            net_tx_kbps = 0.0
            if idx > 0:
                prev = chart_metrics[idx - 1]
                dt = int(m[0]) - int(prev[0])
                if dt > 0 and m[2] == prev[2]:
                    drx = max(0, int(m[5] or 0) - int(prev[5] or 0))
                    dtx = max(0, int(m[6] or 0) - int(prev[6] or 0))
                    net_rx_kbps = round((drx / 1024.0) / dt, 2)
                    net_tx_kbps = round((dtx / 1024.0) / dt, 2)
            timeseries.append(
                {
                    "timestamp": m[0],
                    "status": m[1],
                    "cpu_percent": round(float(m[3]), 2) if m[3] is not None else 0.0,
                    "ram_mb": round(float(m[4]) / (1024.0 ** 2), 2) if m[4] is not None else 0.0,
                    "net_rx_kbps": net_rx_kbps,
                    "net_tx_kbps": net_tx_kbps,
                    "storage_gb": round(float(m[7]) / (1024.0 ** 3), 4) if m[7] is not None else 0.0,
                }
            )

        return jsonify(
            {
                "container": container,
                "latest": latest,
                "range_cost": range_cost,
                "lifetime_cost": lifetime_cost,
                "timeseries": timeseries,
                "cost_series": cost_series,
                "events": events,
            }
        )

    @app.route("/api/settings", methods=["GET", "POST"])
    @login_required
    def api_settings():
        if request.method == "GET":
            return jsonify(
                {
                    "settings": get_settings(db_path=db_path),
                    "labels": SETTING_LABELS,
                    "defaults": DEFAULT_SETTINGS,
                }
            )

        payload = request.get_json(silent=True) or {}
        cleaned: Dict[str, float] = {}
        for key in DEFAULT_SETTINGS:
            if key in payload:
                try:
                    val = float(payload[key])
                except (TypeError, ValueError):
                    return jsonify({"error": f"Invalid numeric value for {key}"}), 400
                if val < 0:
                    return jsonify({"error": f"{key} cannot be negative"}), 400
                if key == "poll_interval_seconds" and not (10 <= val <= 300):
                    return jsonify({"error": "poll_interval_seconds must be between 10 and 300"}), 400
                cleaned[key] = val

        updated = update_settings(cleaned, db_path=db_path)
        dashboard_cache["payload"] = None
        mtd_cache["data"] = None
        return jsonify({"settings": updated, "message": "Settings saved"})

    @app.route("/api/settings/reset", methods=["POST"])
    @login_required
    def api_settings_reset():
        updated = reset_settings(db_path=db_path)
        dashboard_cache["payload"] = None
        mtd_cache["data"] = None
        return jsonify({"settings": updated, "message": "Settings reset to defaults"})

    # -------------------- Admin API Management Routes --------------------

    @app.route("/api/admin/api-overview")
    @login_required
    def api_admin_overview():
        return jsonify(get_api_overview_stats(db_path=db_path))

    @app.route("/api/admin/api-keys", methods=["GET", "POST"])
    @login_required
    def api_admin_keys():
        if request.method == "GET":
            return jsonify({"keys": list_api_keys(db_path=db_path)})

        payload = request.get_json(silent=True) or {}
        name = (payload.get("name") or "").strip()
        if not name:
            return jsonify({"error": "API key name is required"}), 400

        description = payload.get("description")
        permissions = (payload.get("permissions") or "read").strip()
        customer_scope = payload.get("customer_scope")
        try:
            rate_limit = max(1, min(10000, int(payload.get("rate_limit_per_min", 60))))
        except (TypeError, ValueError):
            return jsonify({"error": "Invalid rate_limit_per_min"}), 400

        expires_at = None
        exp_days = payload.get("expires_in_days")
        if exp_days not in (None, "", 0, "0"):
            try:
                days = int(exp_days)
                if days > 0:
                    expires_at = int(time.time()) + days * 86400
            except (TypeError, ValueError):
                return jsonify({"error": "Invalid expires_in_days"}), 400

        raw_key, key_id, key_hash = generate_api_key()
        record = create_api_key_record(
            key_id=key_id,
            key_hash=key_hash,
            name=name,
            description=description,
            permissions=permissions,
            customer_scope=customer_scope,
            rate_limit_per_min=rate_limit,
            expires_at=expires_at,
            db_path=db_path,
        )
        # Raw key is returned ONCE here and never stored or exposed again
        return jsonify({"key": record, "raw_key": raw_key}), 201

    @app.route("/api/admin/api-keys/<key_id>/toggle", methods=["POST"])
    @login_required
    def api_admin_key_toggle(key_id: str):
        payload = request.get_json(silent=True) or {}
        is_active = bool(payload.get("is_active", True))
        if not set_api_key_active(key_id, is_active, db_path=db_path):
            return jsonify({"error": "API key not found"}), 404
        return jsonify({"success": True, "key_id": key_id, "is_active": is_active})

    @app.route("/api/admin/api-keys/<key_id>/regenerate", methods=["POST"])
    @login_required
    def api_admin_key_regenerate(key_id: str):
        raw_key, _, new_hash = generate_api_key()
        if not update_api_key_hash(key_id, new_hash, db_path=db_path):
            return jsonify({"error": "API key not found"}), 404
        return jsonify({"success": True, "key_id": key_id, "raw_key": raw_key})

    @app.route("/api/admin/api-keys/<key_id>", methods=["DELETE"])
    @login_required
    def api_admin_key_delete(key_id: str):
        if not delete_api_key_record(key_id, db_path=db_path):
            return jsonify({"error": "API key not found"}), 404
        return jsonify({"success": True, "key_id": key_id})

    @app.route("/api/admin/api-logs")
    @login_required
    def api_admin_logs():
        limit = min(500, max(1, int(request.args.get("limit", 100))))
        return jsonify({"logs": get_api_logs(limit=limit, db_path=db_path)})

    @app.route("/api/admin/containers/<container_id>/mapping", methods=["POST"])
    @login_required
    def api_admin_container_mapping(container_id: str):
        payload = request.get_json(silent=True) or {}
        updated = update_container_mapping(
            container_id=container_id,
            customer_id=payload.get("customer_id"),
            hosting_account_id=payload.get("hosting_account_id"),
            application_name=payload.get("application_name"),
            service_identifier=payload.get("service_identifier"),
            db_path=db_path,
        )
        if not updated:
            return jsonify({"error": "Container not found"}), 404
        return jsonify({"success": True, "container": updated})

    return app


if __name__ == "__main__":
    start_mon = os.environ.get("START_MONITOR", "true").lower() in ("1", "true", "yes")
    application = create_app(start_monitor=start_mon)
    application.run(host=HOST, port=PORT, debug=False, use_reloader=False)
