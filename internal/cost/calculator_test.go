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

// Test 1: Financial reconciliation: sum(actual) == TotalActual, sum(infra) + unalloc == TotalInfra, sum(total) + unalloc == TotalServer
func TestRelativeAllocationAndReconciliation(t *testing.T) {
	store := openTestStore(t)
	store.UpdateSettings(map[string]float64{
		"monthly_hardware_depreciation": 1500.0,
		"monthly_internet_expense":      1000.0,
		"monthly_other_expense":         500.0,
		"server_power_watts":            100.0,
		"electricity_cost_per_kwh":      10.0,
		"cpu_cost_per_core_hour":        2.0,
		"ram_cost_per_gb_hour":          1.0,
		"storage_cost_per_gb_month":     0.0,
		"network_cost_per_gb":           0.0,
		"additional_overhead_percent":   10.0,
		"weight_cpu":                    0.40,
		"weight_ram":                    0.40,
		"weight_disk":                   0.20,
		"poll_interval_seconds":         3600.0,
	})

	start := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC).Unix()
	end := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC).Unix() // 720h

	c1 := "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	c2 := "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	insertContainer(t, store, c1, "app-1", "running", start)
	insertContainer(t, store, c2, "app-2", "running", start)

	for h := 0; h <= 720; h++ {
		ts := start + int64(h*3600)
		// app-1: 1 core, 2 GiB, 20 GiB; app-2: 0 core (idle CPU!), 2 GiB, 20 GiB
		insertMetric(t, store, c1, ts, "running", "b1", int64(h*3600*1e9), int64(2*BytesPerGB), 0, 0, int64(20*BytesPerGB))
		insertMetric(t, store, c2, ts, "running", "b2", 0, int64(2*BytesPerGB), 0, 0, int64(20*BytesPerGB))
	}

	res, err := CalculateAllContainersCost(store, start, end)
	if err != nil {
		t.Fatalf("calc: %v", err)
	}

	r1 := res.Containers[c1]
	r2 := res.Containers[c2]

	// app-2 has 0 CPU, but still gets its 40% RAM (0.5*0.4=20%) + 20% Disk (0.5*0.2=10%) = 30% share!
	if math.Abs(r2.ResourceSharePercent-30.0) > 0.1 {
		t.Fatalf("expected idle-CPU app-2 share 30%%, got %v%%", r2.ResourceSharePercent)
	}
	if math.Abs(r1.ResourceSharePercent-70.0) > 0.1 {
		t.Fatalf("expected app-1 share 70%%, got %v%%", r1.ResourceSharePercent)
	}

	// Reconciliation checks
	sumActual := roundTo(r1.ActualUsageCost+r2.ActualUsageCost, 2)
	if sumActual != res.TotalActualUsageExpense {
		t.Fatalf("actual mismatch: %v != %v", sumActual, res.TotalActualUsageExpense)
	}
	sumInfra := roundTo(r1.InfrastructureAllocation+r2.InfrastructureAllocation+res.UnallocatedExpense, 2)
	if sumInfra != res.TotalInfrastructureExpense {
		t.Fatalf("infra mismatch: %v != %v", sumInfra, res.TotalInfrastructureExpense)
	}
	sumTotal := roundTo(r1.TotalExpense+r2.TotalExpense+res.UnallocatedExpense, 2)
	if sumTotal != res.TotalServerExpense {
		t.Fatalf("total mismatch: %v != %v", sumTotal, res.TotalServerExpense)
	}
	if res.UnallocatedExpense != 0 {
		t.Fatalf("expected 0 unallocated when containers are running, got %v", res.UnallocatedExpense)
	}
}

// Test 2: Zero-CPU & zero-resource fallback allocates across running containers
func TestZeroResourceFallbackAllocation(t *testing.T) {
	store := openTestStore(t)
	store.UpdateSettings(map[string]float64{
		"monthly_hardware_depreciation": 1000.0,
		"monthly_internet_expense":      500.0,
		"server_power_watts":            0.0,
		"electricity_cost_per_kwh":      0.0,
		"cpu_cost_per_core_hour":        0.0,
		"ram_cost_per_gb_hour":          0.0,
	})
	now := time.Now().Unix()
	c1 := "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1"
	c2 := "f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2"
	insertContainer(t, store, c1, "idle-1", "running", now-120)
	insertContainer(t, store, c2, "idle-2", "running", now-120)
	insertMetric(t, store, c1, now-60, "running", "b1", 0, 0, 0, 0, 0)
	insertMetric(t, store, c1, now, "running", "b1", 0, 0, 0, 0, 0)
	insertMetric(t, store, c2, now-60, "running", "b2", 0, 0, 0, 0, 0)
	insertMetric(t, store, c2, now, "running", "b2", 0, 0, 0, 0, 0)

	// Sub-1h forecast must still distribute 100% of monthly infra across idle running containers (₹750 each!)
	fc, err := CalculateForecast(store, now)
	if err != nil {
		t.Fatalf("forecast: %v", err)
	}
	if math.Abs(fc.ContainerMonthly[c1]-750.0) > 0.01 || math.Abs(fc.ContainerMonthly[c2]-750.0) > 0.01 {
		t.Fatalf("expected 750.00 each, got c1=%v c2=%v", fc.ContainerMonthly[c1], fc.ContainerMonthly[c2])
	}
	if fc.EstimatedUnallocated != 0 {
		t.Fatalf("expected 0 unallocated, got %v", fc.EstimatedUnallocated)
	}
}

// Test 3: Two 12h replacement containers equal one 24h container
func TestTwo12hReplacementsEqualOne24h(t *testing.T) {
	s1 := openTestStore(t)
	s2 := openTestStore(t)
	for _, s := range []*db.Store{s1, s2} {
		s.UpdateSettings(map[string]float64{
			"monthly_hardware_depreciation": 300.0,
			"server_power_watts":            100.0,
			"electricity_cost_per_kwh":      10.0,
			"poll_interval_seconds":         3600.0,
		})
	}
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC).Unix()
	end := base + 24*3600

	c24 := "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	insertContainer(t, s1, c24, "app", "running", base)
	for h := 0; h <= 24; h++ {
		insertMetric(t, s1, c24, base+int64(h*3600), "running", "b1", int64(h*3600*1e9), int64(2*BytesPerGB), 0, 0, int64(10*BytesPerGB))
	}
	r1, _ := CalculateAllContainersCost(s1, base, end)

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

// Test 4: Pause/unpause within same boot does not duplicate counters, and negative delta flags anomaly
func TestPauseUnpauseAndCounterAnomaly(t *testing.T) {
	samples := []db.Metric{
		{Timestamp: 100, Status: "running", StartedAt: strPtr("b1"), CPUTotalNS: int64Ptr(1000), NetRXBytes: 500},
		{Timestamp: 130, Status: "paused", StartedAt: strPtr("b1"), CPUTotalNS: int64Ptr(1000), NetRXBytes: 500},
		{Timestamp: 160, Status: "running", StartedAt: strPtr("b1"), CPUTotalNS: int64Ptr(1500), NetRXBytes: 700},
		{Timestamp: 190, Status: "running", StartedAt: strPtr("b1"), CPUTotalNS: int64Ptr(900), NetRXBytes: 700},
	}
	u := IntegrateSamples(samples, 120)
	if u.CPUNSTotal != 500 || u.NetRXBytes != 200 || u.CounterResets != 1 {
		t.Fatalf("unexpected integration result: %+v", u)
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
	if math.Abs(janRes.TotalServerExpense-1600.0) > 0.01 || math.Abs(febRes.TotalServerExpense-1600.0) > 0.01 {
		t.Fatalf("expected Jan=1600 & Feb=1600, got Jan=%v Feb=%v", janRes.TotalServerExpense, febRes.TotalServerExpense)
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
	if math.Abs(rolled.Containers[cid].TotalExpense-raw.Containers[cid].TotalExpense) > 0.01 {
		t.Fatalf("Expense mismatch: %v vs %v", rolled.Containers[cid].TotalExpense, raw.Containers[cid].TotalExpense)
	}
}

func strPtr(s string) *string  { return &s }
func int64Ptr(v int64) *int64 { return &v }
