package cost

import (
	"math"
	"path/filepath"
	"testing"
	"time"

	"server-cost-analyser/internal/db"
)

func openTestStore(t *testing.T) *db.Store {
	t.Helper()
	store, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func insertContainer(t *testing.T, store *db.Store, cid, name, status string, firstSeen int64) {
	t.Helper()
	_, err := store.DB.Exec(
		`INSERT INTO containers (id, short_id, name, image, status, first_seen, last_seen) VALUES (?, ?, ?, 'img', ?, ?, ?)`,
		cid, cid[:12], name, status, firstSeen, firstSeen+3600,
	)
	if err != nil {
		t.Fatalf("insert container: %v", err)
	}
}

func insertMetric(t *testing.T, store *db.Store, cid string, ts int64, status, startedAt string, cpuNS, memB, rx, tx, st int64) {
	t.Helper()
	_, err := store.DB.Exec(`
		INSERT INTO metrics (container_id, timestamp, status, started_at, cpu_percent, cpu_total_ns, memory_bytes, net_rx_bytes, net_tx_bytes, storage_bytes)
		VALUES (?, ?, ?, ?, 50.0, ?, ?, ?, ?, ?)`,
		cid, ts, status, startedAt, cpuNS, memB, rx, tx, st,
	)
	if err != nil {
		t.Fatalf("insert metric: %v", err)
	}
}

// Test 1 & 7: Section 12 Worked Example & Conservation (containers + unallocated == server_total)
func TestSection12WorkedExampleAndConservation(t *testing.T) {
	store := openTestStore(t)
	store.UpdateSettings(map[string]float64{
		"monthly_hardware_depreciation": 25.0,
		"monthly_internet_expense":      40.0,
		"monthly_other_expense":         5.0,
		"server_power_watts":            50.0,
		"electricity_cost_per_kwh":      0.20,
		"additional_overhead_percent":   0.0,
		"cpu_capacity":                  8.0,
		"ram_capacity_gb":               32.0,
		"disk_capacity_gb":              1000.0,
		"weight_cpu":                    0.60,
		"weight_ram":                    0.30,
		"weight_disk":                   0.10,
		"poll_interval_seconds":         3600.0, // allow 3600s steps without gaps
	})
	store.UpdateTextSettings(map[string]string{
		"network_billing_mode": "flat",
		"billing_timezone":     "UTC",
	})

	// 30-day month: June 2026 (2026-06-01 to 2026-07-01, 720h)
	start := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC).Unix()
	end := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC).Unix()

	webID := "w1w1w1w1w1w1w1w1w1w1w1w1w1w1w1w1"
	dbID := "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
	batchID := "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
	insertContainer(t, store, webID, "web", "running", start)
	insertContainer(t, store, dbID, "db", "running", start)
	insertContainer(t, store, batchID, "batch", "exited", start)

	// Insert hourly samples over 720h
	for h := 0; h <= 720; h++ {
		ts := start + int64(h*3600)
		// web: 0.5 CPU, 4 GiB, 50 GiB disk
		insertMetric(t, store, webID, ts, "running", "boot-web", int64(float64(h)*0.5*3600*1e9), int64(4*BytesPerGB), 0, 0, int64(50*BytesPerGB))
		// db: 0.01 CPU, 2 GiB, 100 GiB disk
		insertMetric(t, store, dbID, ts, "running", "boot-db", int64(float64(h)*0.01*3600*1e9), int64(2*BytesPerGB), 0, 0, int64(100*BytesPerGB))
		// batch: runs first 72h at 4 CPUs and 8 GiB, keeps 20 GiB disk all month
		if h <= 72 {
			insertMetric(t, store, batchID, ts, "running", "boot-batch", int64(h*4*3600*1e9), int64(8*BytesPerGB), 0, 0, int64(20*BytesPerGB))
		} else {
			insertMetric(t, store, batchID, ts, "exited", "boot-batch", int64(72*4*3600*1e9), 0, 0, 0, int64(20*BytesPerGB))
		}
	}

	res, err := CalculateAllContainersCost(store, start, end)
	if err != nil {
		t.Fatalf("calc: %v", err)
	}
	if math.Abs(res.TotalServerExpense-77.20) > 0.001 {
		t.Fatalf("expected server total 77.20, got %v", res.TotalServerExpense)
	}
	web := res.Containers[webID]
	dbC := res.Containers[dbID]
	batch := res.Containers[batchID]
	if math.Abs(web.TotalExpenseRaw-6.1760) > 0.01 {
		t.Fatalf("expected web ~6.176, got %v", web.TotalExpenseRaw)
	}
	if math.Abs(dbC.TotalExpenseRaw-2.2774) > 0.01 {
		t.Fatalf("expected db ~2.2774, got %v", dbC.TotalExpenseRaw)
	}
	if math.Abs(batch.TotalExpenseRaw-3.0494) > 0.01 {
		t.Fatalf("expected batch ~3.0494, got %v", batch.TotalExpenseRaw)
	}
	// Exact conservation after largest-remainder rounding
	sumRounded := roundTo(web.TotalExpense+dbC.TotalExpense+batch.TotalExpense+res.UnallocatedExpense, 2)
	if sumRounded != res.TotalServerExpense {
		t.Fatalf("conservation violated: %v != %v", sumRounded, res.TotalServerExpense)
	}
}

// Test 2: Two 12h replacement containers cost the same as one 24h container with equal usage
func TestTwo12hReplacementsEqualOne24h(t *testing.T) {
	s1 := openTestStore(t)
	s2 := openTestStore(t)
	for _, s := range []*db.Store{s1, s2} {
		s.UpdateSettings(map[string]float64{
			"monthly_hardware_depreciation": 300.0,
			"server_power_watts":            100.0,
			"electricity_cost_per_kwh":      10.0,
			"cpu_capacity":                  4.0,
			"ram_capacity_gb":               16.0,
			"disk_capacity_gb":              100.0,
			"poll_interval_seconds":         3600.0,
		})
	}
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC).Unix()
	end := base + 24*3600

	// Store 1: single 24h container
	c24 := "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	insertContainer(t, s1, c24, "app", "running", base)
	for h := 0; h <= 24; h++ {
		insertMetric(t, s1, c24, base+int64(h*3600), "running", "b1", int64(h*3600*1e9), int64(2*BytesPerGB), 0, 0, int64(10*BytesPerGB))
	}
	r1, _ := CalculateAllContainersCost(s1, base, end)

	// Store 2: two 12h sequential replacements
	c12a := "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
	c12b := "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	insertContainer(t, s2, c12a, "app", "deleted", base)
	insertContainer(t, s2, c12b, "app", "running", base+12*3600)
	for h := 0; h <= 12; h++ {
		insertMetric(t, s2, c12a, base+int64(h*3600), "running", "b1", int64(h*3600*1e9), int64(2*BytesPerGB), 0, 0, int64(10*BytesPerGB))
	}
	for h := 0; h <= 12; h++ {
		insertMetric(t, s2, c12b, base+int64((12+h)*3600), "running", "b2", int64(h*3600*1e9), int64(2*BytesPerGB), 0, 0, int64(10*BytesPerGB))
	}
	grp, _ := CalculateGroupContainersCost(s2, []string{c12a, c12b}, base, end)

	if math.Abs(r1.Containers[c24].TotalExpense-grp.TotalExpense) > 0.01 {
		t.Fatalf("24h (%v) != two 12h (%v)", r1.Containers[c24].TotalExpense, grp.TotalExpense)
	}
}

// Test 3: Container added 1h ago cannot raise server forecast above server formula
func TestNewContainerCannotInflateServerForecast(t *testing.T) {
	store := openTestStore(t)
	store.UpdateSettings(map[string]float64{
		"monthly_hardware_depreciation": 1000.0,
		"monthly_internet_expense":      500.0,
		"server_power_watts":            100.0,
		"electricity_cost_per_kwh":      10.0,
		"cpu_capacity":                  4.0,
		"ram_capacity_gb":               16.0,
		"disk_capacity_gb":              100.0,
		"poll_interval_seconds":         60.0,
	})
	now := time.Now().Unix()
	cid := "n1n1n1n1n1n1n1n1n1n1n1n1n1n1n1n1"
	insertContainer(t, store, cid, "burst", "running", now-3600)
	for i := 0; i <= 60; i++ {
		insertMetric(t, store, cid, now-3600+int64(i*60), "running", "b1", int64(i*60*1e9), int64(4*BytesPerGB), 0, 0, int64(10*BytesPerGB))
	}
	fc, err := CalculateForecast(store, now)
	if err != nil {
		t.Fatalf("forecast: %v", err)
	}
	expectedServer := roundTo(1500.0+(0.1*730.0*10.0), 2) // 1500 + 730 = 2230.00
	if math.Abs(fc.EstimatedMonthlyExpense-expectedServer) > 0.01 {
		t.Fatalf("expected server forecast %v, got %v", expectedServer, fc.EstimatedMonthlyExpense)
	}
	if fc.ContainerMonthly[cid] > fc.EstimatedMonthlyExpense {
		t.Fatalf("container forecast %v exceeded server forecast %v", fc.ContainerMonthly[cid], fc.EstimatedMonthlyExpense)
	}
}

// Test 4: Pause/unpause within same boot does not duplicate counters, and negative delta flags anomaly
func TestPauseUnpauseAndCounterAnomaly(t *testing.T) {
	samples := []db.Metric{
		{Timestamp: 100, Status: "running", StartedAt: strPtr("b1"), CPUTotalNS: int64Ptr(1000), NetRXBytes: 500},
		{Timestamp: 130, Status: "paused", StartedAt: strPtr("b1"), CPUTotalNS: int64Ptr(1000), NetRXBytes: 500},
		{Timestamp: 160, Status: "running", StartedAt: strPtr("b1"), CPUTotalNS: int64Ptr(1500), NetRXBytes: 700},
		{Timestamp: 190, Status: "running", StartedAt: strPtr("b1"), CPUTotalNS: int64Ptr(900), NetRXBytes: 700}, // anomaly decrease
	}
	u := IntegrateSamples(samples, 120)
	if u.CPUNSTotal != 500 {
		t.Fatalf("expected 500ns total (no pause double-count, anomaly=0), got %d", u.CPUNSTotal)
	}
	if u.NetRXBytes != 200 {
		t.Fatalf("expected 200 rx bytes, got %d", u.NetRXBytes)
	}
	if u.CounterResets != 1 {
		t.Fatalf("expected 1 anomaly reset flag, got %d", u.CounterResets)
	}
}

// Test 5: Full calendar month charges exactly one monthly fee (Jan 31d vs Feb 28d)
func TestFullCalendarMonthChargesOneMonthlyFee(t *testing.T) {
	store := openTestStore(t)
	store.UpdateSettings(map[string]float64{
		"monthly_hardware_depreciation": 1000.0,
		"monthly_internet_expense":      500.0,
		"monthly_other_expense":         100.0,
		"server_power_watts":            0.0,
		"electricity_cost_per_kwh":      0.0,
	})
	janStart := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	febStart := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC).Unix()
	marStart := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC).Unix()

	janRes, _ := CalculateAllContainersCost(store, janStart, febStart)
	febRes, _ := CalculateAllContainersCost(store, febStart, marStart)
	if math.Abs(janRes.TotalServerExpense-1600.0) > 0.01 {
		t.Fatalf("expected Jan=1600.00, got %v", janRes.TotalServerExpense)
	}
	if math.Abs(febRes.TotalServerExpense-1600.0) > 0.01 {
		t.Fatalf("expected Feb=1600.00, got %v", febRes.TotalServerExpense)
	}
}

// Test 6: Rollup + raw queries equal raw-only queries
func TestRollupsMatchRawIntegration(t *testing.T) {
	store := openTestStore(t)
	cid := "r1r1r1r1r1r1r1r1r1r1r1r1r1r1r1r1"
	base := int64(1700000000)
	insertContainer(t, store, cid, "rollup-svc", "running", base)
	for i := 0; i <= 300; i++ {
		insertMetric(t, store, cid, base+int64(i*60), "running", "b1", int64(i*15*1e9), int64(BytesPerGB/2), int64(i*1000000), int64(i*500000), int64(2*BytesPerGB))
	}
	raw, _ := CalculateAllContainersCost(store, base, base+18000)
	if err := store.BackfillHourlyRollupsIfEmpty(); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	rolled, _ := CalculateAllContainersCost(store, base, base+18000)

	if math.Abs(rolled.Containers[cid].CPUCoreHours-raw.Containers[cid].CPUCoreHours) > 0.0001 {
		t.Fatalf("CPU mismatch: %v vs %v", rolled.Containers[cid].CPUCoreHours, raw.Containers[cid].CPUCoreHours)
	}
	if math.Abs(rolled.Containers[cid].TotalExpense-raw.Containers[cid].TotalExpense) > 0.01 {
		t.Fatalf("Expense mismatch: %v vs %v", rolled.Containers[cid].TotalExpense, raw.Containers[cid].TotalExpense)
	}
}

func strPtr(s string) *string  { return &s }
func int64Ptr(v int64) *int64 { return &v }
