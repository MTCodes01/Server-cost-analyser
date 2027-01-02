package cost

import (
	"math"
	"path/filepath"
	"testing"

	"server-cost-analyser/internal/db"
)

func TestTimeWeightedCostAndRollups(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	store.UpdateSettings(map[string]float64{
		"electricity_cost_per_kwh":      10.0,
		"server_power_watts":            100.0,
		"cpu_cost_per_core_hour":        2.0,
		"ram_cost_per_gb_hour":          1.0,
		"storage_cost_per_gb_month":     30.0,
		"network_cost_per_gb":           5.0,
		"monthly_internet_expense":      720.0,
		"monthly_hardware_depreciation": 720.0,
		"additional_overhead_percent":   10.0,
		"poll_interval_seconds":         30.0,
	})

	cid := "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	_, err = store.DB.Exec(`INSERT INTO containers (id, short_id, name, image, status, first_seen, last_seen) VALUES (?, ?, 'web', 'nginx', 'running', 1700000000, 1700003600)`, cid, cid[:12])
	if err != nil {
		t.Fatalf("insert container: %v", err)
	}

	baseTS := int64(1700000000)
	for i := 0; i <= 60; i++ {
		ts := baseTS + int64(i*60)
		frac := float64(i) / 60.0
		cpuNS := int64(frac * 3600 * 1e9)
		memB := int64(2 * BytesPerGB)
		rx := int64(frac * BytesPerGB)
		tx := int64(frac * BytesPerGB)
		st := int64(10 * BytesPerGB)
		_, err = store.DB.Exec(`
			INSERT INTO metrics (container_id, timestamp, status, started_at, cpu_percent, cpu_total_ns, memory_bytes, net_rx_bytes, net_tx_bytes, storage_bytes)
			VALUES (?, ?, 'running', '2026-01-01T00:00:00Z', 100.0, ?, ?, ?, ?, ?)`,
			cid, ts, cpuNS, memB, rx, tx, st,
		)
		if err != nil {
			t.Fatalf("insert metric: %v", err)
		}
	}

	res, err := CalculateContainerCost(store, cid, baseTS, baseTS+3600)
	if err != nil || res == nil {
		t.Fatalf("calc cost: %v", err)
	}
	if math.Abs(res.RuntimeHours-1.0) > 0.001 {
		t.Fatalf("expected 1.0h runtime, got %v", res.RuntimeHours)
	}
	if math.Abs(res.CPUCoreHours-1.0) > 0.001 {
		t.Fatalf("expected 1.0 core-h, got %v", res.CPUCoreHours)
	}
	if math.Abs(res.TotalExpense-19.16) > 0.02 {
		t.Fatalf("expected 19.16 total, got %v", res.TotalExpense)
	}
}
