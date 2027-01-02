package cost

import (
	"math"
	"sort"
	"strings"
	"time"

	"server-cost-analyser/internal/config"
	"server-cost-analyser/internal/db"
)

const (
	BytesPerGB             = 1024.0 * 1024.0 * 1024.0 // GiB for RAM and storage
	BytesPerNetworkGB      = 1_000_000_000.0          // Decimal GB for network billing
	SecondsPerHour         = 3600.0
	HoursPerAverageMonth   = 730.0 // 8760 / 12, used for forecasts
	SecondsPerAverageMonth = HoursPerAverageMonth * SecondsPerHour
	HoursPerYear           = 8760.0
)

type ContainerCost struct {
	ContainerID                    string          `json:"container_id"`
	Name                           string          `json:"name"`
	ShortID                        string          `json:"short_id"`
	Status                         string          `json:"status"`
	ContainerCount                 int             `json:"container_count,omitempty"`
	RuntimeHours                   float64         `json:"runtime_hours"`
	ContainerRuntimeHours          float64         `json:"container_runtime_hours,omitempty"`
	RequestedHours                 float64         `json:"requested_hours,omitempty"`
	MonitoredSeconds               int64           `json:"monitored_seconds"`
	MonitoredHours                 float64         `json:"monitored_hours"`
	GapHours                       float64         `json:"gap_hours"`
	GapCount                       int             `json:"gap_count"`
	DataCoveragePercent            float64         `json:"data_coverage_percent"`
	AvgCPUPercent                  float64         `json:"avg_cpu_percent"`
	PeakCPUPercent                 float64         `json:"peak_cpu_percent"`
	CPUCoreHours                   float64         `json:"cpu_core_hours"`
	AvgRAMGB                       float64         `json:"avg_ram_gb"`
	RAMGBHours                     float64         `json:"ram_gb_hours"`
	NetRXGB                        float64         `json:"net_rx_gb"`
	NetTXGB                        float64         `json:"net_tx_gb"`
	BlkReadGB                      float64         `json:"blk_read_gb"`
	BlkWriteGB                     float64         `json:"blk_write_gb"`
	StorageGB                      float64         `json:"storage_gb"`
	StorageGBHours                 float64         `json:"storage_gb_hours"`
	StorageGBMonths                float64         `json:"storage_gb_months"`
	CPUExpense                     float64         `json:"cpu_expense"`
	RAMExpense                     float64         `json:"ram_expense"`
	NetworkExpense                 float64         `json:"network_expense"`
	StorageExpense                 float64         `json:"storage_expense"`
	DirectExpense                  float64         `json:"direct_expense"`
	ActualUsageCost                float64         `json:"actual_usage_cost"`
	ElectricityAllocation          float64         `json:"electricity_allocation"`
	HardwareDepreciationAllocation float64         `json:"hardware_depreciation_allocation"`
	InternetExpenseAllocation      float64         `json:"internet_expense_allocation"`
	OtherInfraAllocation           float64         `json:"other_infrastructure_allocation"`
	FixedInfraAllocation           float64         `json:"fixed_infra_allocation"`
	OverheadPercentAmount          float64         `json:"overhead_percent_amount"`
	InfrastructureOverhead         float64         `json:"infrastructure_overhead"`
	InfrastructureAllocation       float64         `json:"infrastructure_allocation"`
	EstimatedAllocatedExpense      float64         `json:"estimated_allocated_expense"`
	TotalExpense                   float64         `json:"total_expense"`
	FullyLoadedExpense             float64         `json:"fully_loaded"`
	ListPrice                      float64         `json:"list_price"`
	CPUExpenseRaw                  float64         `json:"-"`
	RAMExpenseRaw                  float64         `json:"-"`
	NetworkExpenseRaw              float64         `json:"-"`
	StorageExpenseRaw              float64         `json:"-"`
	ActualUsageCostRaw             float64         `json:"-"`
	ElectricityAllocationRaw       float64         `json:"-"`
	HardwareDepAllocationRaw       float64         `json:"-"`
	InternetAllocationRaw          float64         `json:"-"`
	OtherInfraAllocationRaw        float64         `json:"-"`
	OverheadAmountRaw              float64         `json:"-"`
	InfrastructureAllocationRaw    float64         `json:"-"`
	TotalExpenseRaw                float64         `json:"total_expense_raw"`
	ResourceSharePercent           float64         `json:"resource_share_percent"`
	CounterResets                  int             `json:"counter_resets"`
	SampleCount                    int             `json:"sample_count"`
	RestartEventsInRange           int             `json:"restart_events_in_range"`
	UsingHistoricalSettings        bool            `json:"using_historical_settings"`
	StartTS                        int64           `json:"start_ts,omitempty"`
	EndTS                          int64           `json:"end_ts,omitempty"`
	PerContainer                   []ContainerCost `json:"per_container,omitempty"`
}

type AllCostsResult struct {
	StartTS                      int64                    `json:"start_ts"`
	EndTS                        int64                    `json:"end_ts"`
	RequestedHours               float64                  `json:"requested_hours"`
	EffectiveMonitoredHours      float64                  `json:"effective_monitored_hours"`
	TotalActualUsageExpense      float64                  `json:"total_actual_usage_expense"`
	TotalInfrastructureExpense   float64                  `json:"total_infrastructure_expense"`
	AllocatedInfrastructure      float64                  `json:"allocated_infrastructure_expense"`
	UnallocatedExpense           float64                  `json:"unallocated_expense"`
	TotalServerExpense           float64                  `json:"total_server_expense"`
	UsingHistoricalSettings      bool                     `json:"using_historical_settings"`
	Containers                   map[string]ContainerCost `json:"containers"`
}

type MonthlyForecastItem struct {
	ActualUsageCost          float64 `json:"actual_usage_cost"`
	InfrastructureAllocation float64 `json:"infrastructure_allocation"`
	TotalMonthlyCost         float64 `json:"total_monthly_cost"`
	ResourceSharePercent     float64 `json:"resource_share_percent"`
}

type ForecastResult struct {
	EstimatedActualUsage    float64                        `json:"estimated_actual_usage"`
	EstimatedInfrastructure float64                        `json:"estimated_infrastructure"`
	EstimatedAllocated      float64                        `json:"estimated_allocated"`
	EstimatedMonthlyExpense float64                        `json:"estimated_monthly_expense"`
	EstimatedUnallocated    float64                        `json:"estimated_unallocated"`
	WindowMonitoredHours    float64                        `json:"window_monitored_hours"`
	Provisional             bool                           `json:"provisional"`
	Containers              map[string]MonthlyForecastItem `json:"containers"`
	ContainerMonthly        map[string]float64             `json:"container_monthly"`
}

type CostBucket struct {
	Timestamp             int64   `json:"timestamp"`
	DirectCost            float64 `json:"direct_cost"`
	TotalCostWithOverhead float64 `json:"total_cost_with_overhead"`
	CPUCost               float64 `json:"cpu_cost"`
	RAMCost               float64 `json:"ram_cost"`
	NetworkCost           float64 `json:"network_cost"`
	StorageCost           float64 `json:"storage_cost"`
}

func roundTo(v float64, places int) float64 {
	pow := math.Pow(10, float64(places))
	return math.Round(v*pow) / pow
}

func BytesToGB(b int64) float64 {
	return roundTo(float64(b)/BytesPerGB, 2)
}

func isAlive(status string) bool {
	return status == "running" || status == "paused"
}

func parseTS(ts *string) *int64 {
	if ts == nil || *ts == "" || strings.HasPrefix(*ts, "0001-01-01") {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(*ts))
	if err != nil {
		return nil
	}
	v := t.Unix()
	return &v
}

// IntegrateSamples integrates a chronological list of metrics for one container.
func IntegrateSamples(samples []db.Metric, maxGap int64) db.RollupSummary {
	var r db.RollupSummary
	r.SampleCount = len(samples)
	if len(samples) == 0 {
		return r
	}
	for _, s := range samples {
		if s.Status == "running" && s.CPUPercent != nil && *s.CPUPercent > r.PeakCPUPercent {
			r.PeakCPUPercent = *s.CPUPercent
		}
	}
	for i := 1; i < len(samples); i++ {
		prev := samples[i-1]
		curr := samples[i]
		dt := curr.Timestamp - prev.Timestamp
		if dt <= 0 {
			continue
		}

		sameBoot := prev.StartedAt != nil && curr.StartedAt != nil && *curr.StartedAt != "" && *prev.StartedAt == *curr.StartedAt

		var cCPU, cRX, cTX, cBR, cBW int64
		if curr.CPUTotalNS != nil {
			if sameBoot && prev.CPUTotalNS != nil {
				if *curr.CPUTotalNS >= *prev.CPUTotalNS {
					cCPU = *curr.CPUTotalNS - *prev.CPUTotalNS
				} else {
					r.CounterResets++
				}
			} else if !sameBoot {
				cCPU = *curr.CPUTotalNS
			}
		}
		counterDelta := func(c, p int64) int64 {
			if sameBoot {
				if c >= p {
					return c - p
				}
				r.CounterResets++
				return 0
			}
			return c
		}
		cRX = counterDelta(curr.NetRXBytes, prev.NetRXBytes)
		cTX = counterDelta(curr.NetTXBytes, prev.NetTXBytes)
		cBR = counterDelta(curr.BlkReadBytes, prev.BlkReadBytes)
		cBW = counterDelta(curr.BlkWriteBytes, prev.BlkWriteBytes)

		if dt > maxGap {
			r.GapSeconds += dt
			r.GapCount++
			r.CPUNSRecovered += cCPU
			r.NetRXRecovered += cRX
			r.NetTXRecovered += cTX
			continue
		}

		r.MonitoredSeconds += dt
		r.CPUNSTotal += cCPU
		r.NetRXBytes += cRX
		r.NetTXBytes += cTX
		r.BlkReadBytes += cBR
		r.BlkWriteBytes += cBW

		if curr.Status != "deleted" && prev.Status != "deleted" && curr.StorageUnknown == 0 && prev.StorageUnknown == 0 {
			r.StorageByteSeconds += (float64(prev.StorageBytes+curr.StorageBytes) / 2.0) * float64(dt)
			r.StorageSeconds += dt
		}

		endT := curr.Timestamp
		if !isAlive(curr.Status) {
			if fin := parseTS(curr.FinishedAt); fin != nil {
				endT = *fin
			} else {
				endT = prev.Timestamp
			}
		}
		startT := prev.Timestamp
		if st := parseTS(curr.StartedAt); st != nil && *st > startT {
			startT = *st
		}
		if endT > curr.Timestamp {
			endT = curr.Timestamp
		}
		if endT > startT {
			aliveDT := endT - startT
			r.RuntimeSeconds += aliveDT
			var avgM float64
			pAlive := isAlive(prev.Status) && prev.MemoryBytes != nil
			cAlive := isAlive(curr.Status) && curr.MemoryBytes != nil
			if pAlive && cAlive && sameBoot {
				avgM = (float64(*prev.MemoryBytes) + float64(*curr.MemoryBytes)) / 2.0
			} else if cAlive {
				avgM = float64(*curr.MemoryBytes)
			} else if pAlive {
				avgM = float64(*prev.MemoryBytes)
			}
			r.RAMByteSeconds += avgM * float64(aliveDT)
		}
	}
	return r
}

func combineRollups(parts []db.RollupSummary) db.RollupSummary {
	var out db.RollupSummary
	for _, p := range parts {
		out.SampleCount += p.SampleCount
		out.MonitoredSeconds += p.MonitoredSeconds
		out.GapSeconds += p.GapSeconds
		out.GapCount += p.GapCount
		out.RuntimeSeconds += p.RuntimeSeconds
		out.CPUNSTotal += p.CPUNSTotal
		out.CPUNSRecovered += p.CPUNSRecovered
		if p.PeakCPUPercent > out.PeakCPUPercent {
			out.PeakCPUPercent = p.PeakCPUPercent
		}
		out.RAMByteSeconds += p.RAMByteSeconds
		out.NetRXBytes += p.NetRXBytes
		out.NetTXBytes += p.NetTXBytes
		out.NetRXRecovered += p.NetRXRecovered
		out.NetTXRecovered += p.NetTXRecovered
		out.BlkReadBytes += p.BlkReadBytes
		out.BlkWriteBytes += p.BlkWriteBytes
		out.StorageByteSeconds += p.StorageByteSeconds
		out.StorageSeconds += p.StorageSeconds
		out.CounterResets += p.CounterResets
	}
	return out
}

func getUsageByCID(store *db.Store, startTS, endTS, maxGap int64, containers []db.Container) (map[string]db.RollupSummary, error) {
	usageByCID := make(map[string]db.RollupSummary, len(containers))
	firstFullHour := ((startTS + 3599) / 3600) * 3600
	lastFullHour := (endTS / 3600) * 3600

	var rollupsMap map[string]db.RollupSummary
	if (endTS-startTS) > 7200 && firstFullHour < lastFullHour {
		rollupsMap, _ = store.GetHourlyRollupsSummary(firstFullHour, lastFullHour)
	}

	if len(rollupsMap) > 0 {
		var leftMetrics, rightMetrics map[string][]db.Metric
		if startTS < firstFullHour {
			leftMetrics, _ = store.GetMetricsInRangeByContainer(startTS, firstFullHour)
		}
		if lastFullHour <= endTS {
			rightStart := lastFullHour - maxGap
			if rightStart < startTS {
				rightStart = startTS
			}
			rightMetrics, _ = store.GetMetricsInRangeByContainer(rightStart, endTS)
		}
		for _, c := range containers {
			var parts []db.RollupSummary
			if lm, ok := leftMetrics[c.ID]; ok {
				parts = append(parts, IntegrateSamples(lm, maxGap))
			}
			if rm, ok := rollupsMap[c.ID]; ok {
				parts = append(parts, rm)
			}
			if rm, ok := rightMetrics[c.ID]; ok {
				var lastBefore *db.Metric
				var slice []db.Metric
				for idx := range rm {
					if rm[idx].Timestamp < lastFullHour {
						lastBefore = &rm[idx]
					} else {
						if len(slice) == 0 && lastBefore != nil {
							slice = append(slice, *lastBefore)
						}
						slice = append(slice, rm[idx])
					}
				}
				if len(slice) >= 2 {
					parts = append(parts, IntegrateSamples(slice, maxGap))
				}
			}
			if len(parts) > 0 {
				usageByCID[c.ID] = combineRollups(parts)
			} else {
				usageByCID[c.ID] = db.RollupSummary{}
			}
		}
	} else {
		metricsByCID, err := store.GetMetricsInRangeByContainer(startTS, endTS)
		if err != nil {
			return nil, err
		}
		for _, c := range containers {
			usageByCID[c.ID] = IntegrateSamples(metricsByCID[c.ID], maxGap)
		}
	}
	return usageByCID, nil
}

type monthSegment struct {
	startTS    int64
	endTS      int64
	monthStart int64
	monthEnd   int64
}

func splitByCalendarMonth(startTS, endTS int64, tzName string) []monthSegment {
	loc, err := time.LoadLocation(tzName)
	if err != nil || loc == nil {
		loc = time.UTC
	}
	var segs []monthSegment
	cur := startTS
	for cur < endTS {
		t := time.Unix(cur, 0).In(loc)
		mStart := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, loc)
		mEnd := mStart.AddDate(0, 1, 0)
		segEnd := mEnd.Unix()
		if segEnd > endTS {
			segEnd = endTS
		}
		segs = append(segs, monthSegment{
			startTS:    cur,
			endTS:      segEnd,
			monthStart: mStart.Unix(),
			monthEnd:   mEnd.Unix(),
		})
		cur = segEnd
	}
	return segs
}

func resolveWeights(settings map[string]float64) (wCPU, wRAM, wDisk float64) {
	wCPU = settings["weight_cpu"]
	wRAM = settings["weight_ram"]
	wDisk = settings["weight_disk"]
	sum := wCPU + wRAM + wDisk
	if sum <= 0 {
		return 0.40, 0.40, 0.20
	}
	return wCPU / sum, wRAM / sum, wDisk / sum
}

// computeRelativeShares distributes 100% of eligible server infrastructure across containers
// using (CPU share * wCPU) + (RAM share * wRAM) + (Disk share * wDisk), redistributing
// any zero-total resource's weight proportionally, and falling back to runtime or equal running split.
func computeRelativeShares(
	containers []db.Container,
	usageByCID map[string]db.RollupSummary,
	wCPU, wRAM, wDisk float64,
	includeDeleted bool,
) map[string]float64 {
	shares := make(map[string]float64, len(containers))

	var sumCPU, sumRAM, sumDisk float64
	var sumRun int64
	var runningIDs []string

	for _, c := range containers {
		if !includeDeleted && c.Status == "deleted" {
			continue
		}
		u := usageByCID[c.ID]
		sumCPU += float64(u.CPUNSTotal+u.CPUNSRecovered) / (1e9 * SecondsPerHour)
		sumRAM += u.RAMByteSeconds / (BytesPerGB * SecondsPerHour)
		sumDisk += u.StorageByteSeconds / (BytesPerGB * SecondsPerHour)
		sumRun += u.RuntimeSeconds
		if c.Status == "running" {
			runningIDs = append(runningIDs, c.ID)
		}
	}

	var awCPU, awRAM, awDisk float64
	if sumCPU > 0 {
		awCPU = wCPU
	}
	if sumRAM > 0 {
		awRAM = wRAM
	}
	if sumDisk > 0 {
		awDisk = wDisk
	}
	wSum := awCPU + awRAM + awDisk

	if wSum > 0 {
		ewCPU := awCPU / wSum
		ewRAM := awRAM / wSum
		ewDisk := awDisk / wSum
		for _, c := range containers {
			if !includeDeleted && c.Status == "deleted" {
				continue
			}
			u := usageByCID[c.ID]
			var s float64
			if sumCPU > 0 {
				s += ewCPU * (float64(u.CPUNSTotal+u.CPUNSRecovered) / (1e9 * SecondsPerHour) / sumCPU)
			}
			if sumRAM > 0 {
				s += ewRAM * (u.RAMByteSeconds / (BytesPerGB * SecondsPerHour) / sumRAM)
			}
			if sumDisk > 0 {
				s += ewDisk * (u.StorageByteSeconds / (BytesPerGB * SecondsPerHour) / sumDisk)
			}
			shares[c.ID] = s
		}
		return shares
	}

	// Fallback 1: running container-hours
	if sumRun > 0 {
		for _, c := range containers {
			if !includeDeleted && c.Status == "deleted" {
				continue
			}
			shares[c.ID] = float64(usageByCID[c.ID].RuntimeSeconds) / float64(sumRun)
		}
		return shares
	}

	// Fallback 2: equal split across currently running containers
	if len(runningIDs) > 0 {
		eq := 1.0 / float64(len(runningIDs))
		for _, id := range runningIDs {
			shares[id] = eq
		}
	}
	return shares
}

func computeHeartbeatCoverage(store *db.Store, startTS, endTS int64, maxGap int64) (monS int64, covPct float64) {
	if endTS <= startTS {
		return 0, 0
	}
	hbs, err := store.GetHeartbeatsInRange(startTS, endTS)
	if err == nil && len(hbs) >= 2 {
		for i := 1; i < len(hbs); i++ {
			dt := hbs[i].Timestamp - hbs[i-1].Timestamp
			if dt > 0 && dt <= maxGap {
				monS += dt
			}
		}
		covPct = math.Min(100.0, (float64(monS)/float64(endTS-startTS))*100.0)
	}
	return
}

// largestRemainderRound distributes minor units so containers + unallocated == targetTotal exactly.
func largestRemainderRound(targetTotal float64, vals []float64) (roundedTarget float64, roundedVals []float64, roundedUnalloc float64) {
	roundedTarget = roundTo(targetTotal, 2)
	targetCents := int64(math.Round(roundedTarget * 100))

	var sumRaw float64
	for _, v := range vals {
		sumRaw += v
	}
	unallocRaw := math.Max(0, targetTotal-sumRaw)

	all := make([]float64, len(vals)+1)
	copy(all, vals)
	all[len(vals)] = unallocRaw

	type remItem struct {
		idx int
		rem float64
	}
	cents := make([]int64, len(all))
	rems := make([]remItem, len(all))
	var sumCents int64
	for i, v := range all {
		scaled := v * 100.0
		fl := math.Floor(scaled)
		cents[i] = int64(fl)
		sumCents += cents[i]
		rems[i] = remItem{idx: i, rem: scaled - fl}
	}
	diff := targetCents - sumCents
	if diff > 0 {
		sort.Slice(rems, func(i, j int) bool { return rems[i].rem > rems[j].rem })
		for k := int64(0); k < diff && int(k) < len(rems); k++ {
			cents[rems[k].idx]++
		}
	}
	roundedVals = make([]float64, len(vals))
	for i := range vals {
		roundedVals[i] = float64(cents[i]) / 100.0
	}
	roundedUnalloc = float64(cents[len(vals)]) / 100.0
	return
}

// CalculateAllContainersCost computes Actual Usage Cost + Infrastructure Allocation = Total Hosting Cost.
func CalculateAllContainersCost(store *db.Store, startTS, endTS int64) (*AllCostsResult, error) {
	settings, textSettings, hasHist := store.GetSettingsAt(endTS)
	pollInt := settings["poll_interval_seconds"]
	if pollInt <= 0 {
		pollInt = float64(config.DefaultPollInterval)
	}
	maxGap := int64(pollInt * config.GapMultiplier)
	if maxGap < 120 {
		maxGap = 120
	}

	containers, err := store.GetAllContainers()
	if err != nil {
		return nil, err
	}

	wCPU, wRAM, wDisk := resolveWeights(settings)
	overheadRate := settings["additional_overhead_percent"] / 100.0
	netMode := strings.ToLower(textSettings["network_billing_mode"])
	netDir := strings.ToLower(textSettings["network_billed_direction"])
	tzName := textSettings["billing_timezone"]

	type acc struct {
		usage        db.RollupSummary
		cpuCost      float64
		ramCost      float64
		netCost      float64
		stCost       float64
		actualUsage  float64
		elecAlloc    float64
		depAlloc     float64
		netInfra     float64
		otherInfra   float64
		overheadAmt  float64
		infraAlloc   float64
		totalCost    float64
		shareSum     float64
		shareSegs    int
	}
	accMap := make(map[string]*acc, len(containers))
	for _, c := range containers {
		accMap[c.ID] = &acc{}
	}

	var totalServerActualRaw, totalServerInfraRaw float64
	var hostMonS int64

	segs := splitByCalendarMonth(startTS, endTS, tzName)
	for _, seg := range segs {
		segUsage, err := getUsageByCID(store, seg.startTS, seg.endTS, maxGap, containers)
		if err != nil {
			return nil, err
		}
		D := float64(seg.endTS - seg.startTS)
		DM := float64(seg.monthEnd - seg.monthStart)
		H := D / SecondsPerHour

		segDep := settings["monthly_hardware_depreciation"] * (D / DM)
		segNet := settings["monthly_internet_expense"] * (D / DM)
		segOther := settings["monthly_other_expense"] * (D / DM)

		var segElec float64
		if settings["measured_kwh"] > 0 && endTS > startTS {
			segElec = settings["measured_kwh"] * (D / float64(endTS-startTS)) * settings["electricity_cost_per_kwh"]
		} else {
			segElec = (settings["server_power_watts"] / 1000.0) * H * settings["electricity_cost_per_kwh"]
		}

		// Relative shares across all containers with activity in this segment
		shares := computeRelativeShares(containers, segUsage, wCPU, wRAM, wDisk, true)

		billableGB := func(u db.RollupSummary) float64 {
			tx := float64(u.NetTXBytes+u.NetTXRecovered) / BytesPerNetworkGB
			if netDir == "rx_tx" {
				rx := float64(u.NetRXBytes+u.NetRXRecovered) / BytesPerNetworkGB
				return rx + tx
			}
			return tx
		}

		var pEff float64
		if netMode == "metered" && settings["network_cost_per_gb"] > 0 {
			monthEndClipped := seg.monthEnd
			if endTS < monthEndClipped {
				monthEndClipped = endTS
			}
			mtdUsage, _ := getUsageByCID(store, seg.monthStart, monthEndClipped, maxGap, containers)
			var BM float64
			for _, u := range mtdUsage {
				BM += billableGB(u)
			}
			if BM > 0 {
				overage := math.Max(0, BM-settings["network_allowance_gb"])
				pEff = settings["network_cost_per_gb"] * (overage / BM)
			}
		} else if settings["network_cost_per_gb"] > 0 && netMode != "flat" {
			pEff = settings["network_cost_per_gb"]
		}

		var segActualSum float64
		for _, c := range containers {
			u := segUsage[c.ID]
			a := accMap[c.ID]
			a.usage = combineRollups([]db.RollupSummary{a.usage, u})

			cpuCH := float64(u.CPUNSTotal+u.CPUNSRecovered) / (1e9 * SecondsPerHour)
			ramGBH := u.RAMByteSeconds / (BytesPerGB * SecondsPerHour)
			stGBM := u.StorageByteSeconds / (BytesPerGB * SecondsPerAverageMonth)
			bc := billableGB(u)

			// A. Actual Usage Cost (rate card)
			cCPU := cpuCH * settings["cpu_cost_per_core_hour"]
			cRAM := ramGBH * settings["ram_cost_per_gb_hour"]
			cNet := bc * pEff
			cSt := stGBM * settings["storage_cost_per_gb_month"]
			cActual := cCPU + cRAM + cNet + cSt
			segActualSum += cActual

			// B. Infrastructure Allocation (shared server expenses)
			sh := shares[c.ID]
			cElec := segElec * sh
			cDep := segDep * sh
			cInternet := segNet * sh
			cOther := segOther * sh
			cOverhead := (cActual + cElec + cDep + cInternet + cOther) * overheadRate
			cInfra := cElec + cDep + cInternet + cOther + cOverhead

			a.cpuCost += cCPU
			a.ramCost += cRAM
			a.netCost += cNet
			a.stCost += cSt
			a.actualUsage += cActual
			a.elecAlloc += cElec
			a.depAlloc += cDep
			a.netInfra += cInternet
			a.otherInfra += cOther
			a.overheadAmt += cOverhead
			a.infraAlloc += cInfra
			a.totalCost += cActual + cInfra
			a.shareSum += sh
			a.shareSegs++
		}

		segInfraBase := segElec + segDep + segNet + segOther
		totalServerActualRaw += segActualSum
		totalServerInfraRaw += segInfraBase + (segActualSum+segInfraBase)*overheadRate
	}

	hbMonS, hbCovPct := computeHeartbeatCoverage(store, startTS, endTS, maxGap)
	if hbMonS > 0 {
		hostMonS = hbMonS
	} else {
		for _, a := range accMap {
			if a.usage.MonitoredSeconds > hostMonS {
				hostMonS = a.usage.MonitoredSeconds
			}
		}
	}

	// Reconcile Infrastructure Allocations against TotalInfrastructureExpense using largest-remainder
	rawInfras := make([]float64, len(containers))
	var sumAllocInfraRaw float64
	for i, c := range containers {
		rawInfras[i] = accMap[c.ID].infraAlloc
		sumAllocInfraRaw += rawInfras[i]
	}
	roundedTotalInfra, roundedInfras, roundedUnalloc := largestRemainderRound(totalServerInfraRaw, rawInfras)

	var sumActualRounded, sumAllocInfraRounded float64
	resMap := make(map[string]ContainerCost, len(containers))
	for i, c := range containers {
		a := accMap[c.ID]
		u := a.usage

		cpuCH := float64(u.CPUNSTotal+u.CPUNSRecovered) / (1e9 * SecondsPerHour)
		avgCPU := 0.0
		if u.RuntimeSeconds > 0 {
			avgCPU = (float64(u.CPUNSTotal) / 1e9) / float64(u.RuntimeSeconds) * 100.0
		}
		ramGBH := u.RAMByteSeconds / (BytesPerGB * SecondsPerHour)
		avgRAM := 0.0
		if u.RuntimeSeconds > 0 {
			avgRAM = (u.RAMByteSeconds / float64(u.RuntimeSeconds)) / BytesPerGB
		}
		storageGBH := u.StorageByteSeconds / (BytesPerGB * SecondsPerHour)
		storageGBM := u.StorageByteSeconds / (BytesPerGB * SecondsPerAverageMonth)
		avgStorageGB := 0.0
		if u.StorageSeconds > 0 {
			avgStorageGB = (u.StorageByteSeconds / float64(u.StorageSeconds)) / BytesPerGB
		}
		netRXGB := float64(u.NetRXBytes+u.NetRXRecovered) / BytesPerNetworkGB
		netTXGB := float64(u.NetTXBytes+u.NetTXRecovered) / BytesPerNetworkGB

		covPct := hbCovPct
		if covPct == 0 && endTS > startTS {
			covPct = math.Min(100.0, (float64(u.MonitoredSeconds)/float64(endTS-startTS))*100.0)
		}

		var avgSharePct float64
		if a.shareSegs > 0 {
			avgSharePct = (a.shareSum / float64(a.shareSegs)) * 100.0
		}

		actualRounded := roundTo(a.actualUsage, 2)
		infraRounded := roundedInfras[i]
		totalRounded := roundTo(actualRounded+infraRounded, 2)
		sumActualRounded += actualRounded
		sumAllocInfraRounded += infraRounded

		resMap[c.ID] = ContainerCost{
			ContainerID:                    c.ID,
			Name:                           c.Name,
			ShortID:                        c.ShortID,
			Status:                         c.Status,
			RuntimeHours:                   roundTo(float64(u.RuntimeSeconds)/SecondsPerHour, 3),
			MonitoredSeconds:               u.MonitoredSeconds,
			MonitoredHours:                 roundTo(float64(u.MonitoredSeconds)/SecondsPerHour, 3),
			GapHours:                       roundTo(float64(u.GapSeconds)/SecondsPerHour, 3),
			GapCount:                       u.GapCount,
			DataCoveragePercent:            roundTo(covPct, 1),
			AvgCPUPercent:                  roundTo(avgCPU, 2),
			PeakCPUPercent:                 roundTo(u.PeakCPUPercent, 2),
			CPUCoreHours:                   roundTo(cpuCH, 4),
			AvgRAMGB:                       roundTo(avgRAM, 4),
			RAMGBHours:                     roundTo(ramGBH, 4),
			NetRXGB:                        roundTo(netRXGB, 4),
			NetTXGB:                        roundTo(netTXGB, 4),
			BlkReadGB:                      roundTo(float64(u.BlkReadBytes)/BytesPerGB, 4),
			BlkWriteGB:                     roundTo(float64(u.BlkWriteBytes)/BytesPerGB, 4),
			StorageGB:                      roundTo(avgStorageGB, 4),
			StorageGBHours:                 roundTo(storageGBH, 4),
			StorageGBMonths:                roundTo(storageGBM, 5),
			CPUExpense:                     roundTo(a.cpuCost, 2),
			RAMExpense:                     roundTo(a.ramCost, 2),
			NetworkExpense:                 roundTo(a.netCost, 2),
			StorageExpense:                 roundTo(a.stCost, 2),
			DirectExpense:                  actualRounded,
			ActualUsageCost:                actualRounded,
			ElectricityAllocation:          roundTo(a.elecAlloc, 2),
			HardwareDepreciationAllocation: roundTo(a.depAlloc, 2),
			InternetExpenseAllocation:      roundTo(a.netInfra, 2),
			OtherInfraAllocation:           roundTo(a.otherInfra, 2),
			FixedInfraAllocation:           roundTo(a.depAlloc+a.netInfra+a.otherInfra, 2),
			OverheadPercentAmount:          roundTo(a.overheadAmt, 2),
			InfrastructureOverhead:         infraRounded,
			InfrastructureAllocation:       infraRounded,
			EstimatedAllocatedExpense:      infraRounded,
			TotalExpense:                   totalRounded,
			FullyLoadedExpense:             totalRounded,
			ListPrice:                      actualRounded,
			CPUExpenseRaw:                  a.cpuCost,
			RAMExpenseRaw:                  a.ramCost,
			NetworkExpenseRaw:              a.netCost,
			StorageExpenseRaw:              a.stCost,
			ActualUsageCostRaw:             a.actualUsage,
			ElectricityAllocationRaw:       a.elecAlloc,
			HardwareDepAllocationRaw:       a.depAlloc,
			InternetAllocationRaw:          a.netInfra,
			OtherInfraAllocationRaw:        a.otherInfra,
			OverheadAmountRaw:              a.overheadAmt,
			InfrastructureAllocationRaw:    a.infraAlloc,
			TotalExpenseRaw:                a.totalCost,
			ResourceSharePercent:           roundTo(avgSharePct, 2),
			CounterResets:                  u.CounterResets,
			SampleCount:                    u.SampleCount,
			UsingHistoricalSettings:        hasHist,
		}
	}

	effHours := float64(hostMonS) / SecondsPerHour
	reqHours := math.Max(0, float64(endTS-startTS)/SecondsPerHour)
	totalServerRounded := roundTo(sumActualRounded+roundedTotalInfra, 2)

	return &AllCostsResult{
		StartTS:                    startTS,
		EndTS:                      endTS,
		RequestedHours:             roundTo(reqHours, 2),
		EffectiveMonitoredHours:    roundTo(effHours, 2),
		TotalActualUsageExpense:    roundTo(sumActualRounded, 2),
		TotalInfrastructureExpense: roundedTotalInfra,
		AllocatedInfrastructure:    roundTo(sumAllocInfraRounded, 2),
		UnallocatedExpense:         roundedUnalloc,
		TotalServerExpense:         totalServerRounded,
		UsingHistoricalSettings:    hasHist,
		Containers:                 resMap,
	}, nil
}

// CalculateForecast projects monthly Actual Usage Cost + Infrastructure Allocation across all running/active containers.
func CalculateForecast(store *db.Store, nowTS int64) (*ForecastResult, error) {
	settings := store.GetSettings()
	textSettings := store.GetTextSettings()
	winDays := settings["forecast_window_days"]
	if winDays <= 0 {
		winDays = 7
	}
	pollInt := settings["poll_interval_seconds"]
	if pollInt <= 0 {
		pollInt = float64(config.DefaultPollInterval)
	}
	maxGap := int64(pollInt * config.GapMultiplier)
	if maxGap < 120 {
		maxGap = 120
	}

	winStart := nowTS - int64(winDays*86400)
	containers, err := store.GetAllContainers()
	if err != nil {
		return nil, err
	}

	wCPU, wRAM, wDisk := resolveWeights(settings)
	overheadRate := settings["additional_overhead_percent"] / 100.0
	netMode := strings.ToLower(textSettings["network_billing_mode"])
	netDir := strings.ToLower(textSettings["network_billed_direction"])

	hbMonS, _ := computeHeartbeatCoverage(store, winStart, nowTS, maxGap)
	usageByCID, err := getUsageByCID(store, winStart, nowTS, maxGap, containers)
	if err != nil {
		return nil, err
	}
	if hbMonS == 0 {
		for _, u := range usageByCID {
			if u.MonitoredSeconds > hbMonS {
				hbMonS = u.MonitoredSeconds
			}
		}
	}
	hW := float64(hbMonS) / SecondsPerHour
	provisional := hW < 24.0

	// Monthly infrastructure expenses (730h average month)
	Fm := settings["monthly_hardware_depreciation"] + settings["monthly_internet_expense"] + settings["monthly_other_expense"]
	Em := (settings["server_power_watts"] / 1000.0) * HoursPerAverageMonth * settings["electricity_cost_per_kwh"]
	monthlyInfraBase := Fm + Em

	// Relative shares across active (non-deleted) containers — works immediately even if h_c < 1h
	shares := computeRelativeShares(containers, usageByCID, wCPU, wRAM, wDisk, false)

	billableMonGB := func(u db.RollupSummary) float64 {
		tx := float64(u.NetTXBytes) / BytesPerNetworkGB
		if netDir == "rx_tx" {
			return (float64(u.NetRXBytes) / BytesPerNetworkGB) + tx
		}
		return tx
	}

	var GW float64
	for _, c := range containers {
		if c.Status != "deleted" {
			GW += billableMonGB(usageByCID[c.ID])
		}
	}
	var pEff float64
	if netMode == "metered" && hW > 0 && settings["network_cost_per_gb"] > 0 {
		projGB := (GW / hW) * HoursPerAverageMonth
		if projGB > 0 {
			overage := math.Max(0, projGB-settings["network_allowance_gb"])
			pEff = settings["network_cost_per_gb"] * (overage / projGB)
		}
	}

	actualRawByCID := make(map[string]float64, len(containers))
	infraRawByCID := make([]float64, len(containers))
	var sumActualRaw float64

	for i, c := range containers {
		if c.Status == "deleted" {
			continue
		}
		u := usageByCID[c.ID]
		var actualMo float64
		if u.MonitoredSeconds > 0 {
			scale := SecondsPerAverageMonth / float64(u.MonitoredSeconds)
			cpuCH := (float64(u.CPUNSTotal) / (1e9 * SecondsPerHour)) * scale
			ramGBH := (u.RAMByteSeconds / (BytesPerGB * SecondsPerHour)) * scale
			stGBM := (u.StorageByteSeconds / (BytesPerGB * SecondsPerAverageMonth)) * scale
			bc := billableMonGB(u) * scale
			actualMo = cpuCH*settings["cpu_cost_per_core_hour"] +
				ramGBH*settings["ram_cost_per_gb_hour"] +
				stGBM*settings["storage_cost_per_gb_month"] +
				bc*pEff
		}
		sh := shares[c.ID]
		infraBase := monthlyInfraBase * sh
		infraMo := infraBase + (actualMo+infraBase)*overheadRate

		actualRawByCID[c.ID] = actualMo
		infraRawByCID[i] = infraMo
		sumActualRaw += actualMo
	}

	totalServerInfraRaw := monthlyInfraBase + (sumActualRaw+monthlyInfraBase)*overheadRate
	roundedInfraTotal, roundedInfras, roundedUnalloc := largestRemainderRound(totalServerInfraRaw, infraRawByCID)

	items := make(map[string]MonthlyForecastItem, len(containers))
	monthlyMap := make(map[string]float64, len(containers))
	var sumActualRounded, sumAllocInfraRounded float64

	for i, c := range containers {
		if c.Status == "deleted" {
			continue
		}
		actR := roundTo(actualRawByCID[c.ID], 2)
		infR := roundedInfras[i]
		totR := roundTo(actR+infR, 2)
		sumActualRounded += actR
		sumAllocInfraRounded += infR

		items[c.ID] = MonthlyForecastItem{
			ActualUsageCost:          actR,
			InfrastructureAllocation: infR,
			TotalMonthlyCost:         totR,
			ResourceSharePercent:     roundTo(shares[c.ID]*100.0, 2),
		}
		monthlyMap[c.ID] = totR
	}

	return &ForecastResult{
		EstimatedActualUsage:    roundTo(sumActualRounded, 2),
		EstimatedInfrastructure: roundedInfraTotal,
		EstimatedAllocated:      roundTo(sumAllocInfraRounded, 2),
		EstimatedMonthlyExpense: roundTo(sumActualRounded+roundedInfraTotal, 2),
		EstimatedUnallocated:    roundedUnalloc,
		WindowMonitoredHours:    roundTo(hW, 2),
		Provisional:             provisional,
		Containers:              items,
		ContainerMonthly:        monthlyMap,
	}, nil
}

func CalculateContainerCost(store *db.Store, cid string, startTS, endTS int64) (*ContainerCost, error) {
	allRes, err := CalculateAllContainersCost(store, startTS, endTS)
	if err != nil {
		return nil, err
	}
	cc, ok := allRes.Containers[cid]
	if !ok {
		return nil, nil
	}
	events, _ := store.GetContainerEvents(cid, &startTS, &endTS, 100)
	restarts := 0
	for _, e := range events {
		if e.EventType == "restarted" {
			restarts++
		}
	}
	cc.RestartEventsInRange = restarts
	cc.StartTS = startTS
	cc.EndTS = endTS
	return &cc, nil
}

type ivPair struct{ s, e int64 }

func UnionIntervalSeconds(ivs []ivPair) int64 {
	if len(ivs) == 0 {
		return 0
	}
	sort.Slice(ivs, func(i, j int) bool {
		if ivs[i].s == ivs[j].s {
			return ivs[i].e < ivs[j].e
		}
		return ivs[i].s < ivs[j].s
	})
	var total int64
	curS, curE := ivs[0].s, ivs[0].e
	for _, iv := range ivs[1:] {
		if iv.s <= curE {
			if iv.e > curE {
				curE = iv.e
			}
		} else {
			total += curE - curS
			curS, curE = iv.s, iv.e
		}
	}
	total += curE - curS
	return total
}

func CalculateGroupContainersCost(store *db.Store, cids []string, startTS, endTS int64) (*ContainerCost, error) {
	seen := map[string]bool{}
	var uniq []string
	for _, id := range cids {
		if id != "" && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	if len(uniq) == 0 {
		return nil, nil
	}

	allRes, err := CalculateAllContainersCost(store, startTS, endTS)
	if err != nil {
		return nil, err
	}
	var members []ContainerCost
	for _, id := range uniq {
		if c, ok := allRes.Containers[id]; ok {
			events, _ := store.GetContainerEvents(id, &startTS, &endTS, 100)
			for _, e := range events {
				if e.EventType == "restarted" {
					c.RestartEventsInRange++
				}
			}
			members = append(members, c)
		}
	}
	if len(members) == 0 {
		return nil, nil
	}
	if len(members) == 1 {
		single := members[0]
		single.StartTS = startTS
		single.EndTS = endTS
		single.PerContainer = members
		return &single, nil
	}

	settings, _, _ := store.GetSettingsAt(endTS)
	maxGap := int64(settings["poll_interval_seconds"] * config.GapMultiplier)
	if maxGap < 120 {
		maxGap = 120
	}
	metricsByCID, _ := store.GetMetricsInRangeByContainer(startTS, endTS)

	var monIVs, runIVs []ivPair
	for _, m := range members {
		samples := metricsByCID[m.ContainerID]
		for i := 1; i < len(samples); i++ {
			t0, t1 := samples[i-1].Timestamp, samples[i].Timestamp
			dt := t1 - t0
			if dt > 0 && dt <= maxGap {
				monIVs = append(monIVs, ivPair{t0, t1})
				if isAlive(samples[i].Status) {
					runIVs = append(runIVs, ivPair{t0, t1})
				}
			}
		}
	}
	unionMonS := UnionIntervalSeconds(monIVs)
	unionRunS := UnionIntervalSeconds(runIVs)

	var totalCPUCH, totalContRunH, totalRAMGBH, netRX, netTX float64
	var cpuExp, ramExp, netExp, stExp, actualExp float64
	var elecExp, depExp, netInfExp, otherInfExp, overheadExp, infraExp, totalExp, shareSum, peakCPU float64
	var gapCount, restarts, maxSamples int
	uniqueNames := map[string]bool{}
	var sumStorage, maxStorage float64

	for _, m := range members {
		totalCPUCH += m.CPUCoreHours
		totalContRunH += m.RuntimeHours
		totalRAMGBH += m.RAMGBHours
		netRX += m.NetRXGB
		netTX += m.NetTXGB
		cpuExp += m.CPUExpenseRaw
		ramExp += m.RAMExpenseRaw
		netExp += m.NetworkExpenseRaw
		stExp += m.StorageExpenseRaw
		actualExp += m.ActualUsageCostRaw
		elecExp += m.ElectricityAllocationRaw
		depExp += m.HardwareDepAllocationRaw
		netInfExp += m.InternetAllocationRaw
		otherInfExp += m.OtherInfraAllocationRaw
		overheadExp += m.OverheadAmountRaw
		infraExp += m.InfrastructureAllocationRaw
		totalExp += m.TotalExpenseRaw
		shareSum += m.ResourceSharePercent
		if m.PeakCPUPercent > peakCPU {
			peakCPU = m.PeakCPUPercent
		}
		gapCount += m.GapCount
		restarts += m.RestartEventsInRange
		if m.SampleCount > maxSamples {
			maxSamples = m.SampleCount
		}
		uniqueNames[m.Name] = true
		sumStorage += m.StorageGB
		if m.StorageGB > maxStorage {
			maxStorage = m.StorageGB
		}
	}

	wallRunH := float64(unionRunS) / SecondsPerHour
	unionMonH := float64(unionMonS) / SecondsPerHour
	_, hbCov := computeHeartbeatCoverage(store, startTS, endTS, maxGap)
	covPct := hbCov
	if covPct == 0 && endTS > startTS {
		covPct = math.Min(100.0, (float64(unionMonS)/float64(endTS-startTS))*100.0)
	}
	avgCPU := 0.0
	avgRAM := 0.0
	if wallRunH > 0 {
		avgCPU = (totalCPUCH / wallRunH) * 100.0
		avgRAM = totalRAMGBH / wallRunH
	}
	storageGB := sumStorage
	if len(uniqueNames) < len(members) {
		storageGB = maxStorage
	}
	gapH := 0.0
	if endTS > startTS && unionMonS > 0 {
		gapH = math.Max(0, float64(endTS-startTS-unionMonS)/SecondsPerHour)
	}

	actualRounded := roundTo(actualExp, 2)
	infraRounded := roundTo(infraExp, 2)

	return &ContainerCost{
		ContainerCount:                 len(members),
		RuntimeHours:                   roundTo(wallRunH, 3),
		ContainerRuntimeHours:          roundTo(totalContRunH, 3),
		RequestedHours:                 roundTo(math.Max(0, float64(endTS-startTS)/SecondsPerHour), 2),
		MonitoredHours:                 roundTo(unionMonH, 3),
		GapHours:                       roundTo(gapH, 3),
		GapCount:                       gapCount,
		DataCoveragePercent:            roundTo(covPct, 1),
		AvgCPUPercent:                  roundTo(avgCPU, 2),
		PeakCPUPercent:                 roundTo(peakCPU, 2),
		CPUCoreHours:                   roundTo(totalCPUCH, 4),
		AvgRAMGB:                       roundTo(avgRAM, 4),
		RAMGBHours:                     roundTo(totalRAMGBH, 4),
		NetRXGB:                        roundTo(netRX, 4),
		NetTXGB:                        roundTo(netTX, 4),
		StorageGB:                      roundTo(storageGB, 4),
		CPUExpense:                     roundTo(cpuExp, 2),
		RAMExpense:                     roundTo(ramExp, 2),
		NetworkExpense:                 roundTo(netExp, 2),
		StorageExpense:                 roundTo(stExp, 2),
		DirectExpense:                  actualRounded,
		ActualUsageCost:                actualRounded,
		ElectricityAllocation:          roundTo(elecExp, 2),
		HardwareDepreciationAllocation: roundTo(depExp, 2),
		InternetExpenseAllocation:      roundTo(netInfExp, 2),
		OtherInfraAllocation:           roundTo(otherInfExp, 2),
		FixedInfraAllocation:           roundTo(depExp+netInfExp+otherInfExp, 2),
		OverheadPercentAmount:          roundTo(overheadExp, 2),
		InfrastructureOverhead:         infraRounded,
		InfrastructureAllocation:       infraRounded,
		EstimatedAllocatedExpense:      infraRounded,
		TotalExpense:                   roundTo(actualRounded+infraRounded, 2),
		ResourceSharePercent:           roundTo(shareSum, 2),
		RestartEventsInRange:           restarts,
		SampleCount:                    maxSamples,
		UsingHistoricalSettings:        allRes.UsingHistoricalSettings,
		StartTS:                        startTS,
		EndTS:                          endTS,
		PerContainer:                   members,
	}, nil
}

func CalculateCostTimeseries(store *db.Store, cid string, startTS, endTS int64) []CostBucket {
	span := endTS - startTS
	if span < 1 {
		span = 1
	}
	var bucketSize int64 = 86400
	if span <= 48*3600 {
		bucketSize = 3600
	}
	settings, _, _ := store.GetSettingsAt(endTS)
	maxGap := int64(settings["poll_interval_seconds"] * config.GapMultiplier)
	if maxGap < 120 {
		maxGap = 120
	}
	samples, err := store.GetContainerMetrics(cid, startTS, endTS)
	if err != nil || len(samples) == 0 {
		return []CostBucket{}
	}
	buckets := map[int64][]db.Metric{}
	var keys []int64
	for _, s := range samples {
		bStart := (s.Timestamp / bucketSize) * bucketSize
		if _, ok := buckets[bStart]; !ok {
			keys = append(keys, bStart)
		}
		buckets[bStart] = append(buckets[bStart], s)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })

	series := make([]CostBucket, 0, len(keys))
	for _, bStart := range keys {
		u := IntegrateSamples(buckets[bStart], maxGap)
		cpuC := (float64(u.CPUNSTotal+u.CPUNSRecovered) / (1e9 * SecondsPerHour)) * settings["cpu_cost_per_core_hour"]
		ramC := (u.RAMByteSeconds / (BytesPerGB * SecondsPerHour)) * settings["ram_cost_per_gb_hour"]
		netC := (float64(u.NetRXBytes+u.NetTXBytes) / BytesPerNetworkGB) * settings["network_cost_per_gb"]
		stC := (u.StorageByteSeconds / (BytesPerGB * SecondsPerAverageMonth)) * settings["storage_cost_per_gb_month"]
		direct := cpuC + ramC + netC + stC
		overhead := direct * (settings["additional_overhead_percent"] / 100.0)
		series = append(series, CostBucket{
			Timestamp:             bStart,
			DirectCost:            roundTo(direct, 2),
			TotalCostWithOverhead: roundTo(direct+overhead, 2),
			CPUCost:               roundTo(cpuC, 2),
			RAMCost:               roundTo(ramC, 2),
			NetworkCost:           roundTo(netC, 2),
			StorageCost:           roundTo(stC, 2),
		})
	}
	return series
}
