package cost

import (
	"math"
	"sort"

	"server-cost-analyser/internal/config"
	"server-cost-analyser/internal/db"
)

const (
	BytesPerGB      = 1024.0 * 1024.0 * 1024.0
	SecondsPerHour  = 3600.0
	HoursPerMonth   = 720.0
	SecondsPerMonth = HoursPerMonth * SecondsPerHour
)

type ContainerCost struct {
	ContainerID               string          `json:"container_id"`
	Name                      string          `json:"name"`
	ShortID                   string          `json:"short_id"`
	Status                    string          `json:"status"`
	ContainerCount            int             `json:"container_count,omitempty"`
	RuntimeHours              float64         `json:"runtime_hours"`
	ContainerRuntimeHours     float64         `json:"container_runtime_hours,omitempty"`
	RequestedHours            float64         `json:"requested_hours,omitempty"`
	MonitoredSeconds          int64           `json:"monitored_seconds"`
	MonitoredHours            float64         `json:"monitored_hours"`
	GapHours                  float64         `json:"gap_hours"`
	GapCount                  int             `json:"gap_count"`
	DataCoveragePercent       float64         `json:"data_coverage_percent"`
	AvgCPUPercent             float64         `json:"avg_cpu_percent"`
	PeakCPUPercent            float64         `json:"peak_cpu_percent"`
	CPUCoreHours              float64         `json:"cpu_core_hours"`
	AvgRAMGB                  float64         `json:"avg_ram_gb"`
	RAMGBHours                float64         `json:"ram_gb_hours"`
	NetRXGB                   float64         `json:"net_rx_gb"`
	NetTXGB                   float64         `json:"net_tx_gb"`
	BlkReadGB                 float64         `json:"blk_read_gb"`
	BlkWriteGB                float64         `json:"blk_write_gb"`
	StorageGB                 float64         `json:"storage_gb"`
	StorageGBMonths           float64         `json:"storage_gb_months"`
	CPUExpense                float64         `json:"cpu_expense"`
	RAMExpense                float64         `json:"ram_expense"`
	NetworkExpense            float64         `json:"network_expense"`
	StorageExpense            float64         `json:"storage_expense"`
	DirectExpense             float64         `json:"direct_expense"`
	ElectricityAllocation     float64         `json:"electricity_allocation"`
	FixedInfraAllocation      float64         `json:"fixed_infra_allocation"`
	OverheadPercentAmount     float64         `json:"overhead_percent_amount"`
	InfrastructureOverhead    float64         `json:"infrastructure_overhead"`
	EstimatedAllocatedExpense float64         `json:"estimated_allocated_expense"`
	TotalExpense              float64         `json:"total_expense"`
	CPUExpenseRaw             float64         `json:"-"`
	RAMExpenseRaw             float64         `json:"-"`
	NetworkExpenseRaw         float64         `json:"-"`
	StorageExpenseRaw         float64         `json:"-"`
	ElectricityAllocationRaw  float64         `json:"-"`
	InfrastructureOverheadRaw float64         `json:"-"`
	TotalExpenseRaw           float64         `json:"total_expense_raw"`
	ResourceSharePercent      float64         `json:"resource_share_percent"`
	CounterResets             int             `json:"counter_resets"`
	SampleCount               int             `json:"sample_count"`
	RestartEventsInRange      int             `json:"restart_events_in_range"`
	StartTS                   int64           `json:"start_ts,omitempty"`
	EndTS                     int64           `json:"end_ts,omitempty"`
	PerContainer              []ContainerCost `json:"per_container,omitempty"`
}

type AllCostsResult struct {
	StartTS                 int64                    `json:"start_ts"`
	EndTS                   int64                    `json:"end_ts"`
	RequestedHours          float64                  `json:"requested_hours"`
	EffectiveMonitoredHours float64                  `json:"effective_monitored_hours"`
	TotalServerExpense      float64                  `json:"total_server_expense"`
	Containers              map[string]ContainerCost `json:"containers"`
}

type CostBucket struct {
	Timestamp              int64   `json:"timestamp"`
	DirectCost             float64 `json:"direct_cost"`
	TotalCostWithOverhead  float64 `json:"total_cost_with_overhead"`
	CPUCost                float64 `json:"cpu_cost"`
	RAMCost                float64 `json:"ram_cost"`
	NetworkCost            float64 `json:"network_cost"`
	StorageCost            float64 `json:"storage_cost"`
}

func roundTo(v float64, places int) float64 {
	pow := math.Pow(10, float64(places))
	return math.Round(v*pow) / pow
}

func BytesToGB(b int64) float64 {
	return roundTo(float64(b)/BytesPerGB, 2)
}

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
		if dt > maxGap {
			r.GapSeconds += dt
			r.GapCount++
			continue
		}
		r.MonitoredSeconds += dt
		if curr.Status != "deleted" {
			r.StorageByteSeconds += (float64(prev.StorageBytes+curr.StorageBytes) / 2.0) * float64(dt)
			r.StorageSeconds += dt
		}
		if curr.Status == "running" {
			r.RuntimeSeconds += dt
			sameBoot := prev.Status == "running" && prev.StartedAt != nil && curr.StartedAt != nil && *prev.StartedAt == *curr.StartedAt
			if curr.CPUTotalNS != nil {
				if sameBoot && prev.CPUTotalNS != nil && *curr.CPUTotalNS >= *prev.CPUTotalNS {
					r.CPUNSTotal += *curr.CPUTotalNS - *prev.CPUTotalNS
				} else {
					if sameBoot && prev.CPUTotalNS != nil && *curr.CPUTotalNS < *prev.CPUTotalNS {
						r.CounterResets++
					}
					r.CPUNSTotal += *curr.CPUTotalNS
				}
			}
			if curr.MemoryBytes != nil {
				avgM := float64(*curr.MemoryBytes)
				if prev.Status == "running" && prev.MemoryBytes != nil {
					avgM = (float64(*prev.MemoryBytes) + float64(*curr.MemoryBytes)) / 2.0
				}
				r.RAMByteSeconds += avgM * float64(dt)
			}
			delta := func(c, p int64) int64 {
				if sameBoot && c >= p {
					return c - p
				}
				return c
			}
			r.NetRXBytes += delta(curr.NetRXBytes, prev.NetRXBytes)
			r.NetTXBytes += delta(curr.NetTXBytes, prev.NetTXBytes)
			r.BlkReadBytes += delta(curr.BlkReadBytes, prev.BlkReadBytes)
			r.BlkWriteBytes += delta(curr.BlkWriteBytes, prev.BlkWriteBytes)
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
		if p.PeakCPUPercent > out.PeakCPUPercent {
			out.PeakCPUPercent = p.PeakCPUPercent
		}
		out.RAMByteSeconds += p.RAMByteSeconds
		out.NetRXBytes += p.NetRXBytes
		out.NetTXBytes += p.NetTXBytes
		out.BlkReadBytes += p.BlkReadBytes
		out.BlkWriteBytes += p.BlkWriteBytes
		out.StorageByteSeconds += p.StorageByteSeconds
		out.StorageSeconds += p.StorageSeconds
		out.CounterResets += p.CounterResets
	}
	return out
}

func computeShare(cpuCH, ramGBH float64, runtimeS int64, totalCPU, totalRAM float64, totalRun int64) float64 {
	if totalCPU > 0 && totalRAM > 0 {
		return 0.70*(cpuCH/totalCPU) + 0.30*(ramGBH/totalRAM)
	}
	if totalCPU > 0 {
		return cpuCH / totalCPU
	}
	if totalRAM > 0 {
		return ramGBH / totalRAM
	}
	if totalRun > 0 {
		return float64(runtimeS) / float64(totalRun)
	}
	return 0.0
}

func CalculateAllContainersCost(store *db.Store, startTS, endTS int64) (*AllCostsResult, error) {
	settings := store.GetSettings()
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
			leftMetrics, _ = store.GetMetricsInRangeByContainer(startTS, firstFullHour-1)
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

	var totalCPU, totalRAM float64
	var totalRun, hostMonS int64
	for _, u := range usageByCID {
		totalCPU += float64(u.CPUNSTotal) / (1e9 * SecondsPerHour)
		totalRAM += u.RAMByteSeconds / (BytesPerGB * SecondsPerHour)
		totalRun += u.RuntimeSeconds
		if u.MonitoredSeconds > hostMonS {
			hostMonS = u.MonitoredSeconds
		}
	}

	effHours := float64(hostMonS) / SecondsPerHour
	reqHours := math.Max(0, float64(endTS-startTS)/SecondsPerHour)

	serverElec := (settings["server_power_watts"] / 1000.0) * effHours * settings["electricity_cost_per_kwh"]
	serverInfra := (settings["monthly_internet_expense"] + settings["monthly_hardware_depreciation"]) * (effHours / HoursPerMonth)

	resMap := make(map[string]ContainerCost, len(containers))
	var totalServerExp float64

	for _, c := range containers {
		u := usageByCID[c.ID]
		cpuCH := float64(u.CPUNSTotal) / (1e9 * SecondsPerHour)
		avgCPU := 0.0
		if u.RuntimeSeconds > 0 {
			avgCPU = (float64(u.CPUNSTotal) / 1e9) / float64(u.RuntimeSeconds) * 100.0
		}
		ramGBH := u.RAMByteSeconds / (BytesPerGB * SecondsPerHour)
		avgRAM := 0.0
		if u.RuntimeSeconds > 0 {
			avgRAM = (u.RAMByteSeconds / float64(u.RuntimeSeconds)) / BytesPerGB
		}
		netRXGB := float64(u.NetRXBytes) / BytesPerGB
		netTXGB := float64(u.NetTXBytes) / BytesPerGB
		storageGBM := u.StorageByteSeconds / (BytesPerGB * SecondsPerMonth)
		avgStorageGB := 0.0
		if u.StorageSeconds > 0 {
			avgStorageGB = (u.StorageByteSeconds / float64(u.StorageSeconds)) / BytesPerGB
		}

		share := computeShare(cpuCH, ramGBH, u.RuntimeSeconds, totalCPU, totalRAM, totalRun)
		cpuExp := cpuCH * settings["cpu_cost_per_core_hour"]
		ramExp := ramGBH * settings["ram_cost_per_gb_hour"]
		netExp := (netRXGB + netTXGB) * settings["network_cost_per_gb"]
		stExp := storageGBM * settings["storage_cost_per_gb_month"]
		directExp := cpuExp + ramExp + netExp + stExp

		elecAlloc := serverElec * share
		fixedAlloc := serverInfra * share
		subtotal := directExp + elecAlloc + fixedAlloc
		overheadPct := subtotal * (settings["additional_overhead_percent"] / 100.0)
		infraOverhead := fixedAlloc + overheadPct
		totalExp := directExp + elecAlloc + infraOverhead

		covPct := 0.0
		if endTS > startTS {
			covPct = math.Min(100.0, (float64(u.MonitoredSeconds)/float64(endTS-startTS))*100.0)
		}

		cc := ContainerCost{
			ContainerID:               c.ID,
			Name:                      c.Name,
			ShortID:                   c.ShortID,
			Status:                    c.Status,
			RuntimeHours:              roundTo(float64(u.RuntimeSeconds)/SecondsPerHour, 3),
			MonitoredSeconds:          u.MonitoredSeconds,
			MonitoredHours:            roundTo(float64(u.MonitoredSeconds)/SecondsPerHour, 3),
			GapHours:                  roundTo(float64(u.GapSeconds)/SecondsPerHour, 3),
			GapCount:                  u.GapCount,
			DataCoveragePercent:       roundTo(covPct, 1),
			AvgCPUPercent:             roundTo(avgCPU, 2),
			PeakCPUPercent:            roundTo(u.PeakCPUPercent, 2),
			CPUCoreHours:              roundTo(cpuCH, 4),
			AvgRAMGB:                  roundTo(avgRAM, 4),
			RAMGBHours:                roundTo(ramGBH, 4),
			NetRXGB:                   roundTo(netRXGB, 4),
			NetTXGB:                   roundTo(netTXGB, 4),
			BlkReadGB:                 roundTo(float64(u.BlkReadBytes)/BytesPerGB, 4),
			BlkWriteGB:                roundTo(float64(u.BlkWriteBytes)/BytesPerGB, 4),
			StorageGB:                 roundTo(avgStorageGB, 4),
			StorageGBMonths:           roundTo(storageGBM, 5),
			CPUExpense:                roundTo(cpuExp, 2),
			RAMExpense:                roundTo(ramExp, 2),
			NetworkExpense:            roundTo(netExp, 2),
			StorageExpense:            roundTo(stExp, 2),
			DirectExpense:             roundTo(directExp, 2),
			ElectricityAllocation:     roundTo(elecAlloc, 2),
			FixedInfraAllocation:      roundTo(fixedAlloc, 2),
			OverheadPercentAmount:     roundTo(overheadPct, 2),
			InfrastructureOverhead:    roundTo(infraOverhead, 2),
			EstimatedAllocatedExpense: roundTo(elecAlloc+infraOverhead, 2),
			TotalExpense:              roundTo(totalExp, 2),
			CPUExpenseRaw:             cpuExp,
			RAMExpenseRaw:             ramExp,
			NetworkExpenseRaw:         netExp,
			StorageExpenseRaw:         stExp,
			ElectricityAllocationRaw:  elecAlloc,
			InfrastructureOverheadRaw: infraOverhead,
			TotalExpenseRaw:           totalExp,
			ResourceSharePercent:      roundTo(share*100.0, 2),
			CounterResets:             u.CounterResets,
			SampleCount:               u.SampleCount,
		}
		totalServerExp += cc.TotalExpense
		resMap[c.ID] = cc
	}

	return &AllCostsResult{
		StartTS:                 startTS,
		EndTS:                   endTS,
		RequestedHours:          roundTo(reqHours, 2),
		EffectiveMonitoredHours: roundTo(effHours, 2),
		TotalServerExpense:      roundTo(totalServerExp, 2),
		Containers:              resMap,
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

	settings := store.GetSettings()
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
				if samples[i].Status == "running" {
					runIVs = append(runIVs, ivPair{t0, t1})
				}
			}
		}
	}
	unionMonS := UnionIntervalSeconds(monIVs)
	unionRunS := UnionIntervalSeconds(runIVs)

	var totalCPUCH, totalContRunH, totalRAMGBH, netRX, netTX, cpuExp, ramExp, netExp, stExp, elecExp, infraExp, totalExp, shareSum, peakCPU float64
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
		elecExp += m.ElectricityAllocationRaw
		infraExp += m.InfrastructureOverheadRaw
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
	covPct := 0.0
	if endTS > startTS {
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

	return &ContainerCost{
		ContainerCount:         len(members),
		RuntimeHours:           roundTo(wallRunH, 3),
		ContainerRuntimeHours:  roundTo(totalContRunH, 3),
		RequestedHours:         roundTo(math.Max(0, float64(endTS-startTS)/SecondsPerHour), 2),
		MonitoredHours:         roundTo(unionMonH, 3),
		GapHours:               roundTo(gapH, 3),
		GapCount:               gapCount,
		DataCoveragePercent:    roundTo(covPct, 1),
		AvgCPUPercent:          roundTo(avgCPU, 2),
		PeakCPUPercent:         roundTo(peakCPU, 2),
		CPUCoreHours:           roundTo(totalCPUCH, 4),
		AvgRAMGB:               roundTo(avgRAM, 4),
		RAMGBHours:             roundTo(totalRAMGBH, 4),
		NetRXGB:                roundTo(netRX, 4),
		NetTXGB:                roundTo(netTX, 4),
		StorageGB:              roundTo(storageGB, 4),
		CPUExpense:             roundTo(cpuExp, 2),
		RAMExpense:             roundTo(ramExp, 2),
		NetworkExpense:         roundTo(netExp, 2),
		StorageExpense:         roundTo(stExp, 2),
		ElectricityAllocation:  roundTo(elecExp, 2),
		InfrastructureOverhead: roundTo(infraExp, 2),
		TotalExpense:           roundTo(totalExp, 2),
		ResourceSharePercent:   roundTo(shareSum, 2),
		RestartEventsInRange:   restarts,
		SampleCount:            maxSamples,
		StartTS:                startTS,
		EndTS:                  endTS,
		PerContainer:           members,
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
	settings := store.GetSettings()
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
		cpuC := (float64(u.CPUNSTotal) / (1e9 * SecondsPerHour)) * settings["cpu_cost_per_core_hour"]
		ramC := (u.RAMByteSeconds / (BytesPerGB * SecondsPerHour)) * settings["ram_cost_per_gb_hour"]
		netC := (float64(u.NetRXBytes+u.NetTXBytes) / BytesPerGB) * settings["network_cost_per_gb"]
		stC := (u.StorageByteSeconds / (BytesPerGB * SecondsPerMonth)) * settings["storage_cost_per_gb_month"]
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
