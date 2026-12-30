import logging
import os
import time
from datetime import datetime, timezone
from typing import Any, Dict, List

from flask import Flask, jsonify, render_template, request

from config import DB_PATH, DEFAULT_SETTINGS, HOST, PORT, SETTING_LABELS
from cost_calculator import (
    SECONDS_PER_MONTH,
    calculate_all_containers_cost,
    calculate_container_cost,
    calculate_cost_timeseries,
    calculate_group_containers_cost,
)
from database import (
    get_all_containers,
    get_container,
    get_container_events,
    get_container_metrics,
    get_latest_heartbeat,
    get_latest_metrics_map,
    get_settings,
    init_db,
    reset_settings,
    update_settings,
)
from monitor import DockerMonitor

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] %(name)s: %(message)s",
)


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


def create_app(db_path: str = DB_PATH, start_monitor: bool = True) -> Flask:
    app = Flask(__name__)
    app.config["DB_PATH"] = db_path
    init_db(db_path)

    monitor = DockerMonitor(db_path=db_path)
    app.monitor = monitor  # type: ignore[attr-defined]
    if start_monitor:
        monitor.start()

    # -------------------- HTML Pages --------------------

    @app.route("/")
    def page_dashboard():
        return render_template("dashboard.html", active_page="dashboard")

    @app.route("/calculator")
    def page_calculator():
        return render_template("calculator.html", active_page="calculator")

    @app.route("/container/<container_id>")
    def page_container_details(container_id: str):
        container = get_container(container_id, db_path=db_path)
        if not container:
            return render_template("container.html", active_page="dashboard", container=None), 404
        return render_template("container.html", active_page="dashboard", container=container)

    @app.route("/settings")
    def page_settings():
        return render_template("settings.html", active_page="settings")

    # -------------------- JSON APIs --------------------

    @app.route("/api/health")
    def api_health():
        hb = get_latest_heartbeat(db_path=db_path)
        return jsonify({"status": "ok", "heartbeat": hb})

    @app.route("/api/containers")
    def api_containers():
        containers = get_all_containers(db_path=db_path)
        return jsonify({"containers": containers})

    @app.route("/api/dashboard")
    def api_dashboard():
        now_ts = int(time.time())
        now_dt = datetime.fromtimestamp(now_ts, tz=timezone.utc)
        month_start_ts = int(now_dt.replace(day=1, hour=0, minute=0, second=0, microsecond=0).timestamp())

        containers = get_all_containers(db_path=db_path)
        latest_metrics = get_latest_metrics_map(db_path=db_path)
        heartbeat = get_latest_heartbeat(db_path=db_path)

        # Month-to-date actual server & container expenses
        mtd_costs = calculate_all_containers_cost(month_start_ts, now_ts, db_path=db_path)

        # Recent 24h window for estimating monthly run-rate
        lookback_start = now_ts - 86400
        recent_costs = calculate_all_containers_cost(lookback_start, now_ts, db_path=db_path)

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

        return jsonify(
            {
                "total_containers": len(containers),
                "running_containers": running_count,
                "total_server_expense_mtd": mtd_costs["total_server_expense"],
                "estimated_monthly_expense": round(total_est_monthly, 2),
                "most_expensive": most_expensive,
                "least_expensive": least_expensive,
                "containers": rows,
                "heartbeat": heartbeat,
            }
        )

    @app.route("/api/calculate")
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

        raw_metrics = get_container_metrics(cid, start_ts=start_ts, end_ts=end_ts, db_path=db_path)
        latest = get_latest_metrics_map(db_path=db_path).get(cid)
        events = get_container_events(cid, start_ts=start_ts, end_ts=end_ts, limit=50, db_path=db_path)
        cost_series = calculate_cost_timeseries(cid, start_ts, end_ts, db_path=db_path)

        # Compute network rates (KB/s) between samples for the network chart
        chart_metrics = _downsample_metrics(raw_metrics, max_points=300)
        timeseries = []
        for idx, m in enumerate(chart_metrics):
            net_rx_kbps = 0.0
            net_tx_kbps = 0.0
            if idx > 0:
                prev = chart_metrics[idx - 1]
                dt = int(m["timestamp"]) - int(prev["timestamp"])
                if dt > 0 and m.get("started_at") == prev.get("started_at"):
                    drx = max(0, int(m.get("net_rx_bytes") or 0) - int(prev.get("net_rx_bytes") or 0))
                    dtx = max(0, int(m.get("net_tx_bytes") or 0) - int(prev.get("net_tx_bytes") or 0))
                    net_rx_kbps = round((drx / 1024.0) / dt, 2)
                    net_tx_kbps = round((dtx / 1024.0) / dt, 2)
            timeseries.append(
                {
                    "timestamp": m["timestamp"],
                    "status": m["status"],
                    "cpu_percent": round(float(m["cpu_percent"]), 2) if m.get("cpu_percent") is not None else 0.0,
                    "ram_mb": round(float(m["memory_bytes"]) / (1024.0 ** 2), 2)
                    if m.get("memory_bytes") is not None
                    else 0.0,
                    "net_rx_kbps": net_rx_kbps,
                    "net_tx_kbps": net_tx_kbps,
                    "storage_gb": round(float(m["storage_bytes"]) / (1024.0 ** 3), 4)
                    if m.get("storage_bytes") is not None
                    else 0.0,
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
        return jsonify({"settings": updated, "message": "Settings saved"})

    @app.route("/api/settings/reset", methods=["POST"])
    def api_settings_reset():
        updated = reset_settings(db_path=db_path)
        return jsonify({"settings": updated, "message": "Settings reset to defaults"})

    return app


if __name__ == "__main__":
    application = create_app(start_monitor=True)
    application.run(host=HOST, port=PORT, debug=False, use_reloader=False)
