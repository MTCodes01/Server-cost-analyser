import os
import tempfile
import unittest
from unittest.mock import MagicMock

from app import create_app
from cost_calculator import (
    BYTES_PER_GB,
    calculate_all_containers_cost,
    calculate_container_cost,
    calculate_group_containers_cost,
)
from database import get_all_containers, get_connection, init_db, update_settings
from monitor import DockerMonitor, extract_blkio_metrics, extract_cpu_metrics, extract_memory_metrics, extract_network_metrics


class CostTrackerTests(unittest.TestCase):
    def setUp(self):
        self.tmp_dir = tempfile.TemporaryDirectory()
        self.db_path = os.path.join(self.tmp_dir.name, "test.db")
        init_db(self.db_path)

    def tearDown(self):
        self.tmp_dir.cleanup()

    def _insert_container(self, cid, name, status="running", first_seen=1000, deleted_at=None):
        with get_connection(self.db_path) as conn:
            conn.execute(
                """
                INSERT INTO containers
                (id, short_id, name, image, status, created_at, started_at, restart_count, first_seen, last_seen, deleted_at)
                VALUES (?, ?, ?, 'nginx:latest', ?, ?, '2026-01-01T00:00:00Z', 0, ?, ?, ?)
                """,
                (cid, cid[:12], name, status, first_seen, first_seen, first_seen + 3600, deleted_at),
            )

    def _insert_metric(
        self,
        cid,
        ts,
        status="running",
        started_at="2026-01-01T00:00:00Z",
        cpu_percent=50.0,
        cpu_total_ns=0,
        memory_bytes=0,
        net_rx=0,
        net_tx=0,
        storage_bytes=0,
    ):
        with get_connection(self.db_path) as conn:
            conn.execute(
                """
                INSERT INTO metrics (
                    container_id, timestamp, status, started_at, restart_count,
                    cpu_percent, cpu_total_ns, memory_bytes, memory_limit_bytes,
                    net_rx_bytes, net_tx_bytes, blk_read_bytes, blk_write_bytes,
                    storage_bytes, writable_bytes, volume_bytes, uptime_seconds
                ) VALUES (?, ?, ?, ?, 0, ?, ?, ?, 0, ?, ?, 0, 0, ?, ?, 0, 100)
                """,
                (
                    cid,
                    ts,
                    status,
                    started_at,
                    cpu_percent,
                    cpu_total_ns,
                    memory_bytes,
                    net_rx,
                    net_tx,
                    storage_bytes,
                    storage_bytes,
                ),
            )

    def test_time_weighted_cost_calculation(self):
        update_settings(
            {
                "electricity_cost_per_kwh": 10.0,
                "server_power_watts": 100.0,
                "cpu_cost_per_core_hour": 2.0,
                "ram_cost_per_gb_hour": 1.0,
                "storage_cost_per_gb_month": 30.0,
                "network_cost_per_gb": 5.0,
                "monthly_internet_expense": 720.0,
                "monthly_hardware_depreciation": 720.0,
                "additional_overhead_percent": 10.0,
                "poll_interval_seconds": 30.0,
            },
            self.db_path,
        )

        self._insert_container("c1" * 32, "web")
        # 1 hour = 3600s in 60s steps (61 samples) -> 1.0 core-hour, 2 GB RAM, 1 GB RX, 1 GB TX, 10 GB storage
        base_ts = 1_700_000_000
        for i in range(61):
            ts = base_ts + i * 60
            frac = i / 60.0
            self._insert_metric(
                "c1" * 32,
                ts,
                cpu_percent=100.0,
                cpu_total_ns=int(frac * 3600 * 1_000_000_000),
                memory_bytes=int(2 * BYTES_PER_GB),
                net_rx=int(frac * 1 * BYTES_PER_GB),
                net_tx=int(frac * 1 * BYTES_PER_GB),
                storage_bytes=int(10 * BYTES_PER_GB),
            )

        res = calculate_container_cost("c1" * 32, base_ts, base_ts + 3600, db_path=self.db_path)
        self.assertIsNotNone(res)
        self.assertAlmostEqual(res["runtime_hours"], 1.0, places=3)
        self.assertAlmostEqual(res["cpu_core_hours"], 1.0, places=3)
        self.assertAlmostEqual(res["avg_cpu_percent"], 100.0, places=1)
        self.assertAlmostEqual(res["avg_ram_gb"], 2.0, places=3)
        self.assertAlmostEqual(res["net_rx_gb"], 1.0, places=3)
        self.assertAlmostEqual(res["net_tx_gb"], 1.0, places=3)
        self.assertAlmostEqual(res["cpu_expense"], 2.0, places=2)
        self.assertAlmostEqual(res["ram_expense"], 2.0, places=2)
        self.assertAlmostEqual(res["network_expense"], 10.0, places=2)
        # 10 GB for 1/720 month * 30 = 0.4167 -> 0.42
        self.assertAlmostEqual(res["storage_expense"], 0.42, places=2)
        # 100W * 1h = 0.1 kWh * 10 = 1.0
        self.assertAlmostEqual(res["electricity_allocation"], 1.0, places=2)
        # Fixed infra = (720 + 720) / 720 * 1h = 2.0; subtotal = 14.4167 + 1.0 + 2.0 = 17.4167; +10% = 1.7417
        # Total = 17.4167 + 1.7417 = 19.16
        self.assertAlmostEqual(res["total_expense"], 19.16, places=2)

    def test_counter_reset_and_restart(self):
        self._insert_container("c2" * 32, "worker")
        base_ts = 1_700_000_000
        # First boot: 0 -> 0.5 core-hours over 30s
        self._insert_metric("c2" * 32, base_ts, started_at="2026-01-01T00:00:00Z", cpu_total_ns=0, net_rx=0)
        self._insert_metric(
            "c2" * 32,
            base_ts + 30,
            started_at="2026-01-01T00:00:00Z",
            cpu_total_ns=1800 * 1_000_000_000,
            net_rx=int(0.5 * BYTES_PER_GB),
        )
        # Restarted: new started_at, counters reset and accumulated 0.25 core-hours
        self._insert_metric(
            "c2" * 32,
            base_ts + 60,
            started_at="2026-01-01T00:00:45Z",
            cpu_total_ns=900 * 1_000_000_000,
            net_rx=int(0.25 * BYTES_PER_GB),
        )

        res = calculate_container_cost("c2" * 32, base_ts, base_ts + 60, db_path=self.db_path)
        self.assertAlmostEqual(res["cpu_core_hours"], 0.75, places=4)
        self.assertAlmostEqual(res["net_rx_gb"], 0.75, places=4)

    def test_monitoring_gap_not_assumed_zero(self):
        self._insert_container("c3" * 32, "db")
        base_ts = 1_700_000_000
        self._insert_metric("c3" * 32, base_ts, cpu_total_ns=0)
        self._insert_metric("c3" * 32, base_ts + 30, cpu_total_ns=30 * 1_000_000_000)
        # 10 minute gap (600s > max_gap)
        self._insert_metric("c3" * 32, base_ts + 630, cpu_total_ns=60 * 1_000_000_000)
        self._insert_metric("c3" * 32, base_ts + 660, cpu_total_ns=90 * 1_000_000_000)

        res = calculate_container_cost("c3" * 32, base_ts, base_ts + 660, db_path=self.db_path)
        self.assertEqual(res["gap_count"], 1)
        self.assertAlmostEqual(res["monitored_hours"], 60.0 / 3600.0, places=3)
        self.assertLess(res["data_coverage_percent"], 20.0)

    def test_no_double_counting_electricity_across_containers(self):
        update_settings(
            {
                "electricity_cost_per_kwh": 10.0,
                "server_power_watts": 1000.0,  # 1 kW -> ₹10/hr
                "poll_interval_seconds": 30.0,
            },
            self.db_path,
        )
        self._insert_container("a1" * 32, "alpha")
        self._insert_container("b1" * 32, "beta")
        base_ts = 1_700_000_000
        for i in range(61):
            ts = base_ts + i * 60
            self._insert_metric("a1" * 32, ts, cpu_total_ns=i * 60 * 1_000_000_000, memory_bytes=int(BYTES_PER_GB))
            self._insert_metric("b1" * 32, ts, cpu_total_ns=i * 60 * 1_000_000_000, memory_bytes=int(BYTES_PER_GB))

        all_res = calculate_all_containers_cost(base_ts, base_ts + 3600, db_path=self.db_path)
        e1 = all_res["containers"]["a1" * 32]["electricity_allocation"]
        e2 = all_res["containers"]["b1" * 32]["electricity_allocation"]
        self.assertAlmostEqual(e1 + e2, 10.0, places=2)

    def test_deleted_container_retains_history(self):
        self._insert_container("d1" * 32, "old-app", status="deleted", deleted_at=1_700_001_000)
        self._insert_metric("d1" * 32, 1_700_000_000, cpu_total_ns=0, memory_bytes=int(BYTES_PER_GB))
        self._insert_metric("d1" * 32, 1_700_000_060, cpu_total_ns=60 * 1_000_000_000, memory_bytes=int(BYTES_PER_GB))

        res = calculate_container_cost("d1" * 32, 1_700_000_000, 1_700_000_060, db_path=self.db_path)
        self.assertIsNotNone(res)
        self.assertEqual(res["status"], "deleted")
        self.assertGreater(res["cpu_core_hours"], 0)

    def test_docker_stats_extractors(self):
        sample_stats = {
            "cpu_stats": {
                "cpu_usage": {"total_usage": 2_000_000_000, "percpu_usage": [1_000_000_000, 1_000_000_000]},
                "system_cpu_usage": 20_000_000_000,
                "online_cpus": 2,
            },
            "precpu_stats": {
                "cpu_usage": {"total_usage": 1_000_000_000},
                "system_cpu_usage": 10_000_000_000,
            },
            "memory_stats": {
                "usage": 500_000_000,
                "limit": 2_000_000_000,
                "stats": {"inactive_file": 100_000_000},
            },
            "networks": {
                "eth0": {"rx_bytes": 1234, "tx_bytes": 5678},
            },
            "blkio_stats": {
                "io_service_bytes_recursive": [
                    {"op": "Read", "value": 1000},
                    {"op": "Write", "value": 2000},
                ]
            },
        }
        cpu_pct, cpu_ns = extract_cpu_metrics(sample_stats)
        self.assertAlmostEqual(cpu_pct, 20.0, places=2)
        self.assertEqual(cpu_ns, 2_000_000_000)
        mem, lim = extract_memory_metrics(sample_stats)
        self.assertEqual(mem, 400_000_000)
        self.assertEqual(lim, 2_000_000_000)
        self.assertEqual(extract_network_metrics(sample_stats), (1234, 5678))
        self.assertEqual(extract_blkio_metrics(sample_stats), (1000, 2000))

    def test_flask_routes_and_api(self):
        self._insert_container("f1" * 32, "api-service")
        self._insert_metric("f1" * 32, 1_700_000_000, cpu_total_ns=0)
        self._insert_metric("f1" * 32, 1_700_000_060, cpu_total_ns=60 * 1_000_000_000)

        app = create_app(
            db_path=self.db_path,
            start_monitor=False,
            admin_username="admin",
            admin_password="test-password-123",
        )
        client = app.test_client()

        # Unauthenticated requests must be rejected
        self.assertEqual(client.get("/").status_code, 302)
        self.assertEqual(client.get("/api/dashboard").status_code, 401)
        self.assertEqual(client.get("/api/health").get_json(), {"status": "ok"})

        # Login with wrong password fails
        bad_login = client.post("/login", json={"username": "admin", "password": "wrong"})
        self.assertEqual(bad_login.status_code, 401)

        # Login with valid password succeeds
        ok_login = client.post("/login", json={"username": "admin", "password": "test-password-123"})
        self.assertEqual(ok_login.status_code, 200)

        for path in ("/", "/calculator", "/settings", "/api-management", "/api-docs", "/container/" + "f1" * 32):
            resp = client.get(path)
            self.assertEqual(resp.status_code, 200, f"GET {path} failed")

        resp = client.get("/api/dashboard")
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(resp.get_json()["total_containers"], 1)

        resp = client.get(f"/api/calculate?container_id={'f1' * 32}&start=1700000000&end=1700000060")
        self.assertEqual(resp.status_code, 200)
        self.assertIn("total_expense", resp.get_json()["result"])

        # Group calculation across multiple containers via container_ids
        self._insert_container("f2" * 32, "api-worker")
        self._insert_metric("f2" * 32, 1_700_000_000, cpu_total_ns=0, memory_bytes=int(BYTES_PER_GB))
        self._insert_metric("f2" * 32, 1_700_000_060, cpu_total_ns=60 * 1_000_000_000, memory_bytes=int(BYTES_PER_GB))
        resp_grp = client.get(f"/api/calculate?container_ids={'f1' * 32},{'f2' * 32}&start=1700000000&end=1700000060")
        self.assertEqual(resp_grp.status_code, 200)
        grp_data = resp_grp.get_json()["result"]
        self.assertEqual(grp_data["container_count"], 2)
        self.assertEqual(len(grp_data["per_container"]), 2)

        # Mutating admin route without CSRF token must return 403
        no_csrf = client.post("/api/settings", json={"electricity_cost_per_kwh": 9.5})
        self.assertEqual(no_csrf.status_code, 403)

        # Fetch CSRF token from session and perform valid mutation
        with client.session_transaction() as sess:
            csrf = sess["csrf_token"]
        resp = client.post(
            "/api/settings",
            json={"electricity_cost_per_kwh": 9.5},
            headers={"X-CSRF-Token": csrf},
        )
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(resp.get_json()["settings"]["electricity_cost_per_kwh"], 9.5)

    def test_login_rate_limiting_and_logout(self):
        app = create_app(
            db_path=self.db_path,
            start_monitor=False,
            admin_username="admin",
            admin_password="secret-password",
        )
        client = app.test_client()

        for _ in range(5):
            r = client.post("/login", json={"username": "admin", "password": "bad"})
            self.assertEqual(r.status_code, 401)

        # 6th attempt should be rate-limited (429)
        r6 = client.post("/login", json={"username": "admin", "password": "secret-password"})
        self.assertEqual(r6.status_code, 429)

    def test_external_api_v1_auth_idor_rate_limit_and_endpoints(self):
        cid_a = "a1" * 32
        cid_b = "b2" * 32
        self._insert_container(cid_a, "cust-a-web")
        self._insert_container(cid_b, "cust-b-web")
        base_ts = 1_700_000_000
        for i in range(3):
            ts = base_ts + i * 60
            self._insert_metric(cid_a, ts, cpu_total_ns=i * 30 * 1_000_000_000, memory_bytes=int(BYTES_PER_GB))
            self._insert_metric(cid_b, ts, cpu_total_ns=i * 30 * 1_000_000_000, memory_bytes=int(BYTES_PER_GB))

        app = create_app(
            db_path=self.db_path,
            start_monitor=False,
            admin_username="admin",
            admin_password="secret-password",
        )
        admin_client = app.test_client()
        self.assertEqual(admin_client.post("/login", json={"username": "admin", "password": "secret-password"}).status_code, 200)
        with admin_client.session_transaction() as sess:
            csrf = sess["csrf_token"]

        # Map containers to different customers
        self.assertEqual(
            admin_client.post(
                f"/api/admin/containers/{cid_a}/mapping",
                json={"customer_id": "cust_A", "application_name": "site-a", "service_identifier": "web"},
                headers={"X-CSRF-Token": csrf},
            ).status_code,
            200,
        )
        self.assertEqual(
            admin_client.post(
                f"/api/admin/containers/{cid_b}/mapping",
                json={"customer_id": "cust_B", "application_name": "site-b", "service_identifier": "web"},
                headers={"X-CSRF-Token": csrf},
            ).status_code,
            200,
        )

        # Create a platform-wide key and a customer_A-scoped key
        k_plat = admin_client.post(
            "/api/admin/api-keys",
            json={"name": "Platform", "rate_limit_per_min": 50},
            headers={"X-CSRF-Token": csrf},
        ).get_json()
        plat_token = k_plat["raw_key"]

        k_cust_a = admin_client.post(
            "/api/admin/api-keys",
            json={"name": "CustA", "customer_scope": "cust_A", "rate_limit_per_min": 3},
            headers={"X-CSRF-Token": csrf},
        ).get_json()
        cust_a_token = k_cust_a["raw_key"]

        api_client = app.test_client()
        # Missing / invalid bearer rejected
        self.assertEqual(api_client.get("/api/v1/server/overview").status_code, 401)
        self.assertEqual(api_client.get("/api/v1/server/overview", headers={"Authorization": "Bearer bad"}).status_code, 401)

        # Read-only enforcement
        self.assertEqual(
            api_client.post("/api/v1/containers", headers={"Authorization": f"Bearer {plat_token}"}).status_code,
            405,
        )

        # Platform key can access server overview, containers, usage, cost, multi-cost, customer overview & cost
        plat_hdr = {"Authorization": f"Bearer {plat_token}"}
        self.assertEqual(api_client.get("/api/v1/server/overview", headers=plat_hdr).status_code, 200)
        self.assertEqual(len(api_client.get("/api/v1/containers", headers=plat_hdr).get_json()["data"]["containers"]), 2)
        self.assertEqual(api_client.get(f"/api/v1/containers/{cid_a}", headers=plat_hdr).status_code, 200)
        self.assertEqual(api_client.get(f"/api/v1/containers/{cid_a}/usage?start_date={base_ts}&end_date={base_ts + 120}&interval=1m", headers=plat_hdr).status_code, 200)

        cost_resp = api_client.get(f"/api/v1/containers/{cid_a}/cost?start_date={base_ts}&end_date={base_ts + 120}", headers=plat_hdr)
        self.assertEqual(cost_resp.status_code, 200)
        self.assertEqual(cost_resp.get_json()["data"]["cost"]["currency"], "INR")

        multi_resp = api_client.get(f"/api/v1/costs?container_ids={cid_a},{cid_b}&start_date={base_ts}&end_date={base_ts + 120}", headers=plat_hdr)
        self.assertEqual(multi_resp.status_code, 200)
        self.assertEqual(multi_resp.get_json()["data"]["combined"]["container_count"], 2)

        self.assertEqual(api_client.get("/api/v1/customers/cust_A/overview", headers=plat_hdr).status_code, 200)
        self.assertEqual(api_client.get(f"/api/v1/customers/cust_A/cost?start_date={base_ts}&end_date={base_ts + 120}", headers=plat_hdr).status_code, 200)

        # IDOR protection: cust_A key cannot access cust_B container, cust_B endpoint, or host overview
        cust_hdr = {"Authorization": f"Bearer {cust_a_token}"}
        self.assertEqual(api_client.get("/api/v1/server/overview", headers=cust_hdr).status_code, 403)
        self.assertEqual(api_client.get(f"/api/v1/containers/{cid_b}", headers=cust_hdr).status_code, 403)
        self.assertEqual(api_client.get("/api/v1/customers/cust_B/overview", headers=cust_hdr).status_code, 403)
        # 4th call within 60s hits rate limit (limit=3)
        self.assertEqual(api_client.get(f"/api/v1/containers/{cid_a}", headers=cust_hdr).status_code, 429)

        # Disable key -> 403
        admin_client.post(
            f"/api/admin/api-keys/{k_plat['key']['key_id']}/toggle",
            json={"is_active": False},
            headers={"X-CSRF-Token": csrf},
        )
        self.assertEqual(api_client.get("/api/v1/server/overview", headers=plat_hdr).status_code, 403)

        # Verify logs recorded without exposing raw token
        logs = admin_client.get("/api/admin/api-logs").get_json()["logs"]
        self.assertGreater(len(logs), 0)
        for log_entry in logs:
            self.assertNotIn(plat_token, str(log_entry))
            self.assertNotIn(cust_a_token, str(log_entry))

    def test_redeployed_container_sequential_union_runtime_and_coverage(self):
        old_id = "11" * 32
        new_id = "22" * 32
        self._insert_container(old_id, "web-app", status="deleted", deleted_at=1_700_001_800)
        self._insert_container(new_id, "web-app", status="running")

        base_ts = 1_700_000_000
        # Old container ran 0..1800s (0.5h), new container ran 1800..3600s (0.5h)
        for i in range(31):
            self._insert_metric(old_id, base_ts + i * 60, cpu_total_ns=i * 60 * 1_000_000_000, memory_bytes=int(BYTES_PER_GB))
        for i in range(31):
            self._insert_metric(new_id, base_ts + 1800 + i * 60, cpu_total_ns=i * 60 * 1_000_000_000, memory_bytes=int(BYTES_PER_GB))

        grp = calculate_group_containers_cost([old_id, new_id], base_ts, base_ts + 3600, db_path=self.db_path)
        self.assertAlmostEqual(grp["runtime_hours"], 1.0, places=3)
        self.assertAlmostEqual(grp["data_coverage_percent"], 100.0, places=1)
        self.assertAlmostEqual(grp["avg_ram_gb"], 1.0, places=3)

    def test_redeployed_container_inherits_customer_mapping(self):
        old_id = "33" * 32
        self._insert_container(old_id, "redeploy-svc", status="deleted", deleted_at=1_700_000_500)
        with get_connection(self.db_path) as conn:
            conn.execute(
                """
                UPDATE containers
                SET customer_id = 'cust_redeploy', hosting_account_id = 'acct_1',
                    application_name = 'portal', service_identifier = 'web'
                WHERE id = ?
                """,
                (old_id,),
            )

        new_id = "44" * 32
        fake_c = MagicMock()
        fake_c.id = new_id
        fake_c.short_id = new_id[:12]
        fake_c.name = "redeploy-svc"
        fake_c.status = "running"
        fake_c.attrs = {"Id": new_id, "Names": ["/redeploy-svc"], "Image": "nginx:alpine", "State": "running", "Created": 1700000600}
        fake_c.stats.return_value = {
            "cpu_stats": {"cpu_usage": {"total_usage": 1_000_000_000}, "system_cpu_usage": 10_000_000_000, "online_cpus": 1},
            "precpu_stats": {"cpu_usage": {"total_usage": 500_000_000}, "system_cpu_usage": 5_000_000_000},
            "memory_stats": {"usage": 100_000_000, "limit": 1_000_000_000, "stats": {"inactive_file": 0}},
            "networks": {},
            "blkio_stats": {"io_service_bytes_recursive": []},
        }

        fake_client = MagicMock()
        fake_client.containers.list.return_value = [fake_c]
        fake_client.api.containers.return_value = [{"Id": new_id, "SizeRw": 1024}]
        fake_client.df.return_value = {"Volumes": []}
        fake_client.api.inspect_container.return_value = {
            "State": {"Status": "running", "StartedAt": "2026-12-31T10:00:00Z"},
            "RestartCount": 0,
            "Config": {"Image": "nginx:alpine"},
            "Mounts": [],
        }

        mon = DockerMonitor(db_path=self.db_path)
        mon._client = fake_client
        mon.poll_once()

        all_c = {c["id"]: c for c in get_all_containers(self.db_path)}
        # Old deleted container was consolidated into new_id (single continuous record)
        self.assertNotIn(old_id, all_c)
        self.assertIn(new_id, all_c)
        self.assertEqual(all_c[new_id]["customer_id"], "cust_redeploy")
        self.assertEqual(all_c[new_id]["hosting_account_id"], "acct_1")
        self.assertEqual(all_c[new_id]["application_name"], "portal")
        self.assertEqual(all_c[new_id]["service_identifier"], "web")

    def test_duplicate_live_names_tracked_by_container_id(self):
        id_1 = "55" * 32
        id_2 = "66" * 32

        def _make_fake(cid):
            fc = MagicMock()
            fc.id = cid
            fc.short_id = cid[:12]
            fc.name = "dup-app"
            fc.status = "running"
            fc.attrs = {"Id": cid, "Names": ["/dup-app"], "Image": "nginx:alpine", "State": "running", "Created": 1700000600}
            fc.stats.return_value = {
                "cpu_stats": {"cpu_usage": {"total_usage": 1_000_000_000}, "system_cpu_usage": 10_000_000_000, "online_cpus": 1},
                "precpu_stats": {"cpu_usage": {"total_usage": 500_000_000}, "system_cpu_usage": 5_000_000_000},
                "memory_stats": {"usage": 100_000_000, "limit": 1_000_000_000, "stats": {"inactive_file": 0}},
                "networks": {},
                "blkio_stats": {"io_service_bytes_recursive": []},
            }
            return fc

        fake_client = MagicMock()
        fake_client.containers.list.return_value = [_make_fake(id_1), _make_fake(id_2)]
        fake_client.api.containers.return_value = [{"Id": id_1, "SizeRw": 1024}, {"Id": id_2, "SizeRw": 1024}]
        fake_client.df.return_value = {"Volumes": []}
        fake_client.api.inspect_container.side_effect = lambda cid: {
            "State": {"Status": "running", "StartedAt": "2026-12-31T10:00:00Z"},
            "RestartCount": 0,
            "Config": {"Image": "nginx:alpine"},
            "Mounts": [],
        }

        mon = DockerMonitor(db_path=self.db_path)
        mon._client = fake_client
        polled = mon.poll_once()
        self.assertEqual(polled, 2)
        all_c = {c["id"]: c for c in get_all_containers(self.db_path)}
        self.assertIn(id_1, all_c)
        self.assertIn(id_2, all_c)

    def test_consolidate_existing_deleted_duplicates_on_init(self):
        from database import consolidate_duplicate_names

        old1 = "77" * 32
        old2 = "88" * 32
        live = "99" * 32
        self._insert_container(old1, "ceal-frontend", status="deleted", first_seen=1000, deleted_at=1500)
        self._insert_container(old2, "ceal-frontend", status="deleted", first_seen=1500, deleted_at=2000)
        self._insert_container(live, "ceal-frontend", status="running", first_seen=2000)
        self._insert_metric(old1, 1200, cpu_total_ns=100)
        self._insert_metric(old2, 1700, cpu_total_ns=200)
        self._insert_metric(live, 2200, cpu_total_ns=300)

        merged = consolidate_duplicate_names(self.db_path)
        self.assertEqual(merged, 2)

        all_c = get_all_containers(self.db_path)
        self.assertEqual(len(all_c), 1)
        self.assertEqual(all_c[0]["id"], live)
        self.assertEqual(all_c[0]["first_seen"], 1000)

        with get_connection(self.db_path) as conn:
            cnt = conn.execute("SELECT COUNT(*) FROM metrics WHERE container_id = ?", (live,)).fetchone()[0]
            self.assertEqual(cnt, 3)

    def test_hourly_rollups_match_raw_integration_exactly(self):
        from database import backfill_hourly_rollups_if_empty

        cid = "aa" * 32
        self._insert_container(cid, "rollup-test")
        # 5 hours aligned cleanly + partial boundary: 1700000000 .. 1700018000 (301 samples, 60s apart)
        base_ts = 1_700_000_000
        for i in range(301):
            ts = base_ts + i * 60
            self._insert_metric(
                cid,
                ts,
                cpu_percent=25.0,
                cpu_total_ns=i * 15 * 1_000_000_000,
                memory_bytes=int(0.5 * BYTES_PER_GB),
                net_rx=i * 1_000_000,
                net_tx=i * 500_000,
                storage_bytes=int(2 * BYTES_PER_GB),
            )

        # Raw calculation (before rollups exist)
        raw_res = calculate_all_containers_cost(base_ts, base_ts + 18000, db_path=self.db_path)["containers"][cid]

        # Backfill hourly_rollups and recalculate
        hours_added = backfill_hourly_rollups_if_empty(self.db_path)
        self.assertGreater(hours_added, 0)
        rollup_res = calculate_all_containers_cost(base_ts, base_ts + 18000, db_path=self.db_path)["containers"][cid]

        self.assertAlmostEqual(rollup_res["cpu_core_hours"], raw_res["cpu_core_hours"], places=4)
        self.assertAlmostEqual(rollup_res["ram_gb_hours"], raw_res["ram_gb_hours"], places=4)
        self.assertAlmostEqual(rollup_res["net_rx_gb"], raw_res["net_rx_gb"], places=4)
        self.assertAlmostEqual(rollup_res["storage_gb_months"], raw_res["storage_gb_months"], places=5)
        self.assertAlmostEqual(rollup_res["total_expense"], raw_res["total_expense"], places=2)

    def test_one_shot_stats_cpu_fallback_delta(self):
        # With one_shot=True, Docker returns precpu_stats with 0s; extract_cpu_metrics
        # must use prev_cpu_ns and (now_ts - prev_ts) instead of lifetime CPU average.
        one_shot_stats = {
            "cpu_stats": {
                "cpu_usage": {"total_usage": 15_000_000_000},
                "system_cpu_usage": 100_000_000_000,
                "online_cpus": 2,
            },
            "precpu_stats": {
                "cpu_usage": {"total_usage": 0},
                "system_cpu_usage": 0,
            },
        }
        # 15s - 12s = 3s CPU over 30s wall time = 10.0% of 1 core
        cpu_pct, cpu_ns = extract_cpu_metrics(
            one_shot_stats,
            prev_cpu_ns=12_000_000_000,
            prev_ts=1_700_000_000,
            now_ts=1_700_000_030,
        )
        self.assertAlmostEqual(cpu_pct, 10.0, places=2)
        self.assertEqual(cpu_ns, 15_000_000_000)

    def test_monitor_poll_once_handles_list_attrs_shape(self):
        fake_container = MagicMock()
        fake_container.id = "e1" * 32
        fake_container.short_id = "e1e1e1e1e1e1"
        fake_container.name = "my-app"
        fake_container.status = "running"
        # /containers/json returns State as a string and Created as an int
        fake_container.attrs = {
            "Id": "e1" * 32,
            "Names": ["/my-app"],
            "Image": "nginx:alpine",
            "State": "running",
            "Created": 1700000000,
        }
        fake_container.stats.return_value = {
            "cpu_stats": {"cpu_usage": {"total_usage": 1_000_000_000}, "system_cpu_usage": 10_000_000_000, "online_cpus": 1},
            "precpu_stats": {"cpu_usage": {"total_usage": 500_000_000}, "system_cpu_usage": 5_000_000_000},
            "memory_stats": {"usage": 100_000_000, "limit": 1_000_000_000, "stats": {"inactive_file": 20_000_000}},
            "networks": {"eth0": {"rx_bytes": 1000, "tx_bytes": 2000}},
            "blkio_stats": {"io_service_bytes_recursive": []},
        }

        fake_client = MagicMock()
        fake_client.containers.list.return_value = [fake_container]
        fake_client.api.containers.return_value = [{"Id": "e1" * 32, "SizeRw": 4096}]
        fake_client.df.return_value = {"Volumes": []}

        def _inspect(cid):
            return {
                "State": {"Status": "running", "StartedAt": "2026-12-30T10:00:00.000000Z"},
                "RestartCount": 1,
                "Config": {"Image": "nginx:alpine"},
                "Mounts": [],
            }

        fake_client.api.inspect_container.side_effect = _inspect

        mon = DockerMonitor(db_path=self.db_path)
        mon._client = fake_client
        polled = mon.poll_once()
        self.assertEqual(polled, 1)
        containers = get_all_containers(self.db_path)
        self.assertEqual(len(containers), 1)
        self.assertEqual(containers[0]["name"], "my-app")
        self.assertEqual(containers[0]["restart_count"], 1)

    def test_group_ram_cpu_runtime_consistency(self):
        self._insert_container("g1" * 32, "svc-a")
        self._insert_container("g2" * 32, "svc-b")
        base_ts = 1_700_000_000
        # Both run concurrently for 1 hour (3600s)
        for i in range(61):
            ts = base_ts + i * 60
            frac = i / 60.0
            # svc-a: 0.30 GB RAM, 0.05 core-hours; svc-b: 0.20 GB RAM, 0.15 core-hours
            self._insert_metric(
                "g1" * 32, ts,
                cpu_percent=5.0,
                cpu_total_ns=int(frac * 0.05 * 3600 * 1_000_000_000),
                memory_bytes=int(0.30 * BYTES_PER_GB),
            )
            self._insert_metric(
                "g2" * 32, ts,
                cpu_percent=15.0,
                cpu_total_ns=int(frac * 0.15 * 3600 * 1_000_000_000),
                memory_bytes=int(0.20 * BYTES_PER_GB),
            )

        grp = calculate_group_containers_cost(["g1" * 32, "g2" * 32], base_ts, base_ts + 3600, db_path=self.db_path)
        self.assertAlmostEqual(grp["runtime_hours"], 1.0, places=3)
        self.assertAlmostEqual(grp["container_runtime_hours"], 2.0, places=3)
        self.assertAlmostEqual(grp["avg_ram_gb"], 0.50, places=3)
        self.assertAlmostEqual(grp["ram_gb_hours"], 0.50, places=3)
        # Identity: avg_ram_gb * runtime_hours == ram_gb_hours
        self.assertAlmostEqual(grp["avg_ram_gb"] * grp["runtime_hours"], grp["ram_gb_hours"], places=3)
        # Identity: (avg_cpu_percent / 100) * runtime_hours == cpu_core_hours
        self.assertAlmostEqual((grp["avg_cpu_percent"] / 100.0) * grp["runtime_hours"], grp["cpu_core_hours"], places=3)

    def test_group_raw_summation_no_rounding_drift_and_no_double_counting(self):
        update_settings(
            {
                "electricity_cost_per_kwh": 8.0,
                "server_power_watts": 65.0,
                "monthly_internet_expense": 720.0,
                "monthly_hardware_depreciation": 720.0,
                "cpu_cost_per_core_hour": 0.0,
                "ram_cost_per_gb_hour": 0.0,
                "storage_cost_per_gb_month": 0.0,
                "network_cost_per_gb": 0.0,
                "additional_overhead_percent": 0.0,
                "poll_interval_seconds": 30.0,
            },
            self.db_path,
        )
        base_ts = 1_700_000_000
        # 10 containers running for 30s -> total server electricity = 0.065 * (30/3600) * 8 = 0.004333 -> 0.000433 each (rounds to 0.00 individually!)
        # Use 120s -> 0.065 * (120/3600) * 8 = 0.01733 -> 0.001733 each (rounds to 0.00 individually, sums to 0.02!)
        cids = []
        for idx in range(10):
            cid = f"r{idx}" * 32
            cids.append(cid)
            self._insert_container(cid, f"svc-{idx}")
            self._insert_metric(cid, base_ts, cpu_total_ns=0, memory_bytes=int(BYTES_PER_GB))
            self._insert_metric(cid, base_ts + 30, cpu_total_ns=30 * 1_000_000_000, memory_bytes=int(BYTES_PER_GB))
            self._insert_metric(cid, base_ts + 60, cpu_total_ns=60 * 1_000_000_000, memory_bytes=int(BYTES_PER_GB))
            self._insert_metric(cid, base_ts + 90, cpu_total_ns=90 * 1_000_000_000, memory_bytes=int(BYTES_PER_GB))
            self._insert_metric(cid, base_ts + 120, cpu_total_ns=120 * 1_000_000_000, memory_bytes=int(BYTES_PER_GB))

        grp = calculate_group_containers_cost(cids, base_ts, base_ts + 120, db_path=self.db_path)
        expected_elec = round(0.065 * (120.0 / 3600.0) * 8.0, 2)  # 0.02
        expected_infra = round((720.0 + 720.0) * (120.0 / 3600.0 / 720.0), 2)  # 0.07
        self.assertEqual(grp["electricity_allocation"], expected_elec)
        self.assertEqual(grp["infrastructure_overhead"], expected_infra)
        self.assertAlmostEqual(grp["resource_share_percent"], 100.0, places=1)

    def test_overlapping_duplicate_timestamps_ignored(self):
        self._insert_container("o1" * 32, "dup-ts")
        base_ts = 1_700_000_000
        self._insert_metric("o1" * 32, base_ts, cpu_total_ns=0, memory_bytes=int(BYTES_PER_GB))
        # Duplicate timestamp
        self._insert_metric("o1" * 32, base_ts, cpu_total_ns=100, memory_bytes=int(BYTES_PER_GB))
        self._insert_metric("o1" * 32, base_ts + 30, cpu_total_ns=30 * 1_000_000_000, memory_bytes=int(BYTES_PER_GB))

        res = calculate_container_cost("o1" * 32, base_ts, base_ts + 30, db_path=self.db_path)
        self.assertAlmostEqual(res["runtime_hours"], 30.0 / 3600.0, places=3)
        self.assertAlmostEqual(res["cpu_core_hours"], 30.0 / 3600.0, places=4)


if __name__ == "__main__":
    unittest.main()
