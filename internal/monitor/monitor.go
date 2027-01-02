package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"server-cost-analyser/internal/config"
	"server-cost-analyser/internal/db"
)

type DockerMonitor struct {
	store              *db.Store
	httpClient         *http.Client
	socketPath         string
	volSizesCache      map[string]int64
	volUnknownCache    map[string]bool
	lastDFAt           time.Time
	sizeRwCache        map[string]int64
	lastSizeAt         time.Time
	inspectMu          sync.RWMutex
	inspectCache       map[string]dockerInspect
	lastInspectRefresh time.Time
	lastCapacityAt     time.Time
	lastMetricCache    map[string]db.Metric
	lastPruneAt        time.Time
}

type dockerListItem struct {
	ID      string            `json:"Id"`
	Names   []string          `json:"Names"`
	Image   string            `json:"Image"`
	State   string            `json:"State"`
	Status  string            `json:"Status"`
	Created int64             `json:"Created"`
	SizeRw  int64             `json:"SizeRw"`
	Labels  map[string]string `json:"Labels"`
}

type dockerInspect struct {
	State struct {
		Status     string `json:"Status"`
		StartedAt  string `json:"StartedAt"`
		FinishedAt string `json:"FinishedAt"`
	} `json:"State"`
	RestartCount int `json:"RestartCount"`
	Config       struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	Mounts []struct {
		Type string `json:"Type"`
		Name string `json:"Name"`
	} `json:"Mounts"`
}

type dockerStats struct {
	CPUStats struct {
		CPUUsage struct {
			TotalUsage  uint64   `json:"total_usage"`
			PercpuUsage []uint64 `json:"percpu_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
		OnlineCPUs     int    `json:"online_cpus"`
	} `json:"cpu_stats"`
	PreCPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
	} `json:"precpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		RXBytes uint64 `json:"rx_bytes"`
		TXBytes uint64 `json:"tx_bytes"`
	} `json:"networks"`
	BlkioStats struct {
		IOServiceBytesRecursive []struct {
			Op    string `json:"op"`
			Value uint64 `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
}

type collectedItem struct {
	CID            string
	ShortID        string
	Name           string
	WorkloadKey    string
	ImageName      string
	Status         string
	StartedAtStr   string
	FinishedAtStr  string
	StartedEpoch   *int64
	CreatedEpoch   *int64
	RestartCount   int
	WritableBytes  int64
	VolumeBytes    int64
	StorageBytes   int64
	StorageUnknown int
	Stats          *dockerStats
}

func New(store *db.Store) *DockerMonitor {
	sock := os.Getenv("DOCKER_SOCKET")
	if sock == "" {
		sock = "/var/run/docker.sock"
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", sock)
		},
		MaxIdleConns:    8,
		IdleConnTimeout: 30 * time.Second,
	}
	return &DockerMonitor{
		store:           store,
		socketPath:      sock,
		httpClient:      &http.Client{Transport: tr, Timeout: 10 * time.Second},
		volSizesCache:   make(map[string]int64),
		volUnknownCache: make(map[string]bool),
		sizeRwCache:     make(map[string]int64),
		inspectCache:    make(map[string]dockerInspect),
		lastMetricCache: make(map[string]db.Metric),
	}
}

func (m *DockerMonitor) dockerGet(path string, target any) error {
	resp, err := m.httpClient.Get("http://docker" + path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("docker API %s returned %d: %s", path, resp.StatusCode, string(body))
	}
	return json.NewDecoder(resp.Body).Decode(target)
}

func parseDockerTimestamp(ts string) *int64 {
	ts = strings.TrimSpace(ts)
	if ts == "" || strings.HasPrefix(ts, "0001-01-01") {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return nil
	}
	v := t.Unix()
	return &v
}

func isAliveStatus(status string) bool {
	return status == "running" || status == "paused"
}

func buildWorkloadKey(name string, labels map[string]string) string {
	proj := labels["com.docker.compose.project"]
	svc := labels["com.docker.compose.service"]
	num := labels["com.docker.compose.container-number"]
	if proj != "" && svc != "" {
		if num == "" {
			num = "1"
		}
		return proj + ":" + svc + ":" + num
	}
	return name
}

func (m *DockerMonitor) refreshHostCapacity() {
	if time.Since(m.lastCapacityAt) < 10*time.Minute {
		return
	}
	var info struct {
		NCPU     int    `json:"NCPU"`
		MemTotal uint64 `json:"MemTotal"`
	}
	if err := m.dockerGet("/info", &info); err == nil {
		cpu := float64(info.NCPU)
		ram := float64(info.MemTotal) / (1024.0 * 1024.0 * 1024.0)
		disk := getRootDiskGiB()
		m.store.SetHostCapacity(cpu, ram, disk)
		m.lastCapacityAt = time.Now()
	}
}

func (m *DockerMonitor) refreshVolumeSizes() (map[string]int64, map[string]bool) {
	if time.Since(m.lastDFAt) < 10*time.Minute && len(m.volSizesCache) > 0 {
		return m.volSizesCache, m.volUnknownCache
	}
	var df struct {
		Volumes []struct {
			Name      string `json:"Name"`
			UsageData struct {
				Size     int64 `json:"Size"`
				RefCount int64 `json:"RefCount"`
			} `json:"UsageData"`
		} `json:"Volumes"`
	}
	if err := m.dockerGet("/system/df", &df); err == nil {
		cache := make(map[string]int64, len(df.Volumes))
		unk := make(map[string]bool)
		for _, v := range df.Volumes {
			if v.Name == "" {
				continue
			}
			if v.UsageData.Size < 0 || v.UsageData.RefCount < 0 {
				unk[v.Name] = true
				continue
			}
			if v.UsageData.RefCount == 0 {
				// RefCount == 0 stays unallocated per LOGIC.md Section 4
				continue
			}
			if v.UsageData.Size > 0 {
				cache[v.Name] = v.UsageData.Size / v.UsageData.RefCount
			}
		}
		m.volSizesCache = cache
		m.volUnknownCache = unk
		m.lastDFAt = time.Now()
	}
	return m.volSizesCache, m.volUnknownCache
}

func (m *DockerMonitor) refreshSizeRw() map[string]int64 {
	if time.Since(m.lastSizeAt) < 10*time.Minute && len(m.sizeRwCache) > 0 {
		return m.sizeRwCache
	}
	var items []dockerListItem
	if err := m.dockerGet("/containers/json?all=1&size=1", &items); err == nil {
		cache := make(map[string]int64, len(items))
		for _, it := range items {
			if it.ID != "" {
				cache[it.ID] = it.SizeRw
			}
		}
		m.sizeRwCache = cache
		m.lastSizeAt = time.Now()
	}
	return m.sizeRwCache
}

func extractCPU(st *dockerStats, prevCPU *int64, prevTS *int64, nowTS int64, sameBoot bool) (float64, int64) {
	total := int64(st.CPUStats.CPUUsage.TotalUsage)
	online := st.CPUStats.OnlineCPUs
	if online <= 0 {
		online = len(st.CPUStats.CPUUsage.PercpuUsage)
	}
	if online <= 0 {
		online = 1
	}
	preTotal := st.PreCPUStats.CPUUsage.TotalUsage
	sys := st.CPUStats.SystemCPUUsage
	preSys := st.PreCPUStats.SystemCPUUsage
	if preTotal > 0 && preSys > 0 && sys > preSys && st.CPUStats.CPUUsage.TotalUsage >= preTotal {
		cpuDelta := float64(st.CPUStats.CPUUsage.TotalUsage - preTotal)
		sysDelta := float64(sys - preSys)
		return (cpuDelta / sysDelta) * float64(online) * 100.0, total
	}
	if sameBoot && prevCPU != nil && prevTS != nil && nowTS > *prevTS && total >= *prevCPU {
		dtNS := float64(nowTS-*prevTS) * 1e9
		return (float64(total-*prevCPU) / dtNS) * 100.0, total
	}
	return 0.0, total
}

func extractMemory(st *dockerStats) (int64, int64) {
	usage := st.MemoryStats.Usage
	// LOGIC.md Section 4: inactive_file on cgroup v2, total_inactive_file on cgroup v1
	var inactive uint64
	if v, ok := st.MemoryStats.Stats["inactive_file"]; ok {
		inactive = v
	} else if v, ok := st.MemoryStats.Stats["total_inactive_file"]; ok {
		inactive = v
	}
	ws := usage
	if inactive < usage {
		ws = usage - inactive
	}
	return int64(ws), int64(st.MemoryStats.Limit)
}

func extractNetwork(st *dockerStats) (int64, int64, string) {
	var rx, tx uint64
	ifMap := make(map[string][2]uint64, len(st.Networks))
	for name, iface := range st.Networks {
		rx += iface.RXBytes
		tx += iface.TXBytes
		ifMap[name] = [2]uint64{iface.RXBytes, iface.TXBytes}
	}
	b, _ := json.Marshal(ifMap)
	return int64(rx), int64(tx), string(b)
}

func extractBlkio(st *dockerStats) (int64, int64) {
	var r, w uint64
	for _, e := range st.BlkioStats.IOServiceBytesRecursive {
		switch strings.ToLower(e.Op) {
		case "read":
			r += e.Value
		case "write":
			w += e.Value
		}
	}
	return int64(r), int64(w)
}

// Compute per-interface delta without resets across missing interfaces
func deltaInterfaces(currJSON, prevJSON *string, currTotalRX, currTotalTX, prevTotalRX, prevTotalTX int64, sameBoot bool) (int64, int64, bool) {
	if !sameBoot {
		return currTotalRX, currTotalTX, false
	}
	if currJSON == nil || prevJSON == nil || *currJSON == "" || *prevJSON == "" {
		var drx, dtx int64
		anomaly := false
		if currTotalRX >= prevTotalRX {
			drx = currTotalRX - prevTotalRX
		} else {
			anomaly = true
		}
		if currTotalTX >= prevTotalTX {
			dtx = currTotalTX - prevTotalTX
		} else {
			anomaly = true
		}
		return drx, dtx, anomaly
	}
	var currM, prevM map[string][2]uint64
	if json.Unmarshal([]byte(*currJSON), &currM) != nil || json.Unmarshal([]byte(*prevJSON), &prevM) != nil {
		return 0, 0, false
	}
	var drx, dtx int64
	anomaly := false
	for ifName, cv := range currM {
		pv, existed := prevM[ifName]
		if !existed {
			drx += int64(cv[0])
			dtx += int64(cv[1])
			continue
		}
		if cv[0] >= pv[0] {
			drx += int64(cv[0] - pv[0])
		} else {
			anomaly = true
		}
		if cv[1] >= pv[1] {
			dtx += int64(cv[1] - pv[1])
		} else {
			anomaly = true
		}
	}
	return drx, dtx, anomaly
}

func (m *DockerMonitor) PollOnce() int {
	nowTS := time.Now().Unix()
	m.refreshHostCapacity()

	var containers []dockerListItem
	if err := m.dockerGet("/containers/json?all=1", &containers); err != nil {
		log.Printf("[WARN] Docker daemon unreachable: %v", err)
		_, _ = m.store.DB.Exec(
			"INSERT INTO monitor_heartbeats (timestamp, containers_polled, status, message) VALUES (?, 0, 'docker_unavailable', ?)",
			nowTS, err.Error(),
		)
		return 0
	}

	volSizes, volUnknown := m.refreshVolumeSizes()
	sizeRwMap := m.refreshSizeRw()
	refreshAllInspect := time.Since(m.lastInspectRefresh) >= 5*time.Minute
	if refreshAllInspect {
		m.lastInspectRefresh = time.Now()
	}

	jobs := make(chan dockerListItem, len(containers))
	results := make(chan collectedItem, len(containers))
	var wg sync.WaitGroup
	workers := 4
	if len(containers) < workers {
		workers = len(containers)
	}
	if workers < 1 {
		workers = 1
	}

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range jobs {
				cid := c.ID
				shortID := cid
				if len(shortID) > 12 {
					shortID = shortID[:12]
				}
				name := shortID
				if len(c.Names) > 0 && c.Names[0] != "" {
					name = strings.TrimPrefix(c.Names[0], "/")
				}
				stateStr := strings.ToLower(c.State)
				writable := sizeRwMap[cid]
				storageUnknown := 0
				if writable < 0 {
					writable = 0
					storageUnknown = 1
				}
				var volBytes int64

				m.inspectMu.RLock()
				insp, hasInsp := m.inspectCache[cid]
				m.inspectMu.RUnlock()

				if !hasInsp || refreshAllInspect || stateStr == "" || strings.ToLower(insp.State.Status) != stateStr {
					var fresh dockerInspect
					if err := m.dockerGet("/containers/"+cid+"/json", &fresh); err == nil {
						insp = fresh
						m.inspectMu.Lock()
						m.inspectCache[cid] = fresh
						m.inspectMu.Unlock()
					}
				}
				for _, mt := range insp.Mounts {
					if mt.Type == "volume" && mt.Name != "" {
						if volUnknown[mt.Name] {
							storageUnknown = 1
						} else {
							volBytes += volSizes[mt.Name]
						}
					}
				}

				status := strings.ToLower(insp.State.Status)
				if status == "" {
					status = stateStr
				}
				if status == "" {
					status = "unknown"
				}
				imgName := insp.Config.Image
				if imgName == "" {
					imgName = c.Image
				}
				if imgName == "" {
					imgName = "unknown"
				}
				labels := insp.Config.Labels
				if len(labels) == 0 {
					labels = c.Labels
				}
				wkKey := buildWorkloadKey(name, labels)

				var createdPtr *int64
				if c.Created > 0 {
					v := c.Created
					createdPtr = &v
				}

				var stPtr *dockerStats
				if status == "running" {
					var st dockerStats
					if err := m.dockerGet("/containers/"+cid+"/stats?stream=0&one-shot=1", &st); err == nil {
						stPtr = &st
					} else if err := m.dockerGet("/containers/"+cid+"/stats?stream=0", &st); err == nil {
						stPtr = &st
					}
				}

				results <- collectedItem{
					CID:            cid,
					ShortID:        shortID,
					Name:           name,
					WorkloadKey:    wkKey,
					ImageName:      imgName,
					Status:         status,
					StartedAtStr:   insp.State.StartedAt,
					FinishedAtStr:  insp.State.FinishedAt,
					StartedEpoch:   parseDockerTimestamp(insp.State.StartedAt),
					CreatedEpoch:   createdPtr,
					RestartCount:   insp.RestartCount,
					WritableBytes:  writable,
					VolumeBytes:    volBytes,
					StorageBytes:   writable + volBytes,
					StorageUnknown: storageUnknown,
					Stats:          stPtr,
				}
			}
		}()
	}

	for _, c := range containers {
		jobs <- c
	}
	close(jobs)
	wg.Wait()
	close(results)

	var collected []collectedItem
	wkCounts := map[string]int{}
	liveIDs := map[string]bool{}
	for it := range results {
		collected = append(collected, it)
		wkCounts[it.WorkloadKey]++
		liveIDs[it.CID] = true
	}

	if len(m.lastMetricCache) == 0 {
		if lm, err := m.store.GetLatestMetricsMap(); err == nil {
			m.lastMetricCache = lm
		}
	}

	settings := m.store.GetSettings()
	maxGap := int64(settings["poll_interval_seconds"] * config.GapMultiplier)
	if maxGap < 120 {
		maxGap = 120
	}

	existingList, _ := m.store.GetAllContainers()
	existingMap := map[string]db.Container{}
	for _, c := range existingList {
		existingMap[c.ID] = c
	}

	tx, err := m.store.DB.Begin()
	if err != nil {
		return 0
	}

	polled := 0
	for _, it := range collected {
		prev, exists := existingMap[it.CID]
		if !exists && wkCounts[it.WorkloadKey] == 1 {
			var oldCandidates []db.Container
			for _, ex := range existingMap {
				exWK := ex.Name
				if ex.WorkloadKey != nil && *ex.WorkloadKey != "" {
					exWK = *ex.WorkloadKey
				}
				if (exWK == it.WorkloadKey || ex.Name == it.Name) && !liveIDs[ex.ID] {
					oldCandidates = append(oldCandidates, ex)
				}
			}
			if len(oldCandidates) > 0 {
				primaryOld := oldCandidates[0]
				oldID := primaryOld.ID
				for _, oldRow := range oldCandidates {
					oid := oldRow.ID
					_, _ = tx.Exec("UPDATE metrics SET container_id = ? WHERE container_id = ?", it.CID, oid)
					_, _ = tx.Exec("UPDATE container_events SET container_id = ? WHERE container_id = ?", it.CID, oid)
					_, _ = tx.Exec(`
						INSERT INTO hourly_rollups (
							container_id, hour_ts, sample_count, monitored_seconds, gap_seconds, gap_count,
							runtime_seconds, cpu_ns_total, cpu_ns_recovered, peak_cpu_percent, ram_byte_seconds,
							net_rx_bytes, net_tx_bytes, net_rx_recovered, net_tx_recovered,
							blk_read_bytes, blk_write_bytes, storage_byte_seconds, storage_seconds, counter_resets
						)
						SELECT ?, hour_ts, sample_count, monitored_seconds, gap_seconds, gap_count,
						       runtime_seconds, cpu_ns_total, cpu_ns_recovered, peak_cpu_percent, ram_byte_seconds,
						       net_rx_bytes, net_tx_bytes, net_rx_recovered, net_tx_recovered,
						       blk_read_bytes, blk_write_bytes, storage_byte_seconds, storage_seconds, counter_resets
						FROM hourly_rollups WHERE container_id = ?
						ON CONFLICT(container_id, hour_ts) DO UPDATE SET
							sample_count = hourly_rollups.sample_count + excluded.sample_count,
							monitored_seconds = hourly_rollups.monitored_seconds + excluded.monitored_seconds,
							gap_seconds = hourly_rollups.gap_seconds + excluded.gap_seconds,
							gap_count = hourly_rollups.gap_count + excluded.gap_count,
							runtime_seconds = hourly_rollups.runtime_seconds + excluded.runtime_seconds,
							cpu_ns_total = hourly_rollups.cpu_ns_total + excluded.cpu_ns_total,
							cpu_ns_recovered = hourly_rollups.cpu_ns_recovered + excluded.cpu_ns_recovered,
							peak_cpu_percent = MAX(hourly_rollups.peak_cpu_percent, excluded.peak_cpu_percent),
							ram_byte_seconds = hourly_rollups.ram_byte_seconds + excluded.ram_byte_seconds,
							net_rx_bytes = hourly_rollups.net_rx_bytes + excluded.net_rx_bytes,
							net_tx_bytes = hourly_rollups.net_tx_bytes + excluded.net_tx_bytes,
							net_rx_recovered = hourly_rollups.net_rx_recovered + excluded.net_rx_recovered,
							net_tx_recovered = hourly_rollups.net_tx_recovered + excluded.net_tx_recovered,
							blk_read_bytes = hourly_rollups.blk_read_bytes + excluded.blk_read_bytes,
							blk_write_bytes = hourly_rollups.blk_write_bytes + excluded.blk_write_bytes,
							storage_byte_seconds = hourly_rollups.storage_byte_seconds + excluded.storage_byte_seconds,
							storage_seconds = hourly_rollups.storage_seconds + excluded.storage_seconds,
							counter_resets = hourly_rollups.counter_resets + excluded.counter_resets
					`, it.CID, oid)
					_, _ = tx.Exec("DELETE FROM hourly_rollups WHERE container_id = ?", oid)
					if oid != oldID {
						_, _ = tx.Exec("DELETE FROM containers WHERE id = ?", oid)
					}
					delete(existingMap, oid)
				}
				_, _ = tx.Exec(
					`UPDATE containers SET id = ?, short_id = ?, image = ?, status = ?, started_at = ?, finished_at = ?, workload_key = ?, restart_count = ?, last_seen = ?, deleted_at = NULL WHERE id = ?`,
					it.CID, it.ShortID, it.ImageName, it.Status, it.StartedAtStr, it.FinishedAtStr, it.WorkloadKey, it.RestartCount, nowTS, oldID,
				)
				_, _ = tx.Exec(
					"INSERT INTO container_events (container_id, timestamp, event_type, details) VALUES (?, ?, 'redeployed', ?)",
					it.CID, nowTS, fmt.Sprintf("Container '%s' redeployed (%s -> %s); history preserved", it.Name, oldID[:min(12, len(oldID))], it.ShortID),
				)
				if oldM, ok := m.lastMetricCache[oldID]; ok {
					m.lastMetricCache[it.CID] = oldM
					delete(m.lastMetricCache, oldID)
				}
				prev = db.Container{ID: it.CID, Name: it.Name, Status: it.Status, StartedAt: &it.StartedAtStr, RestartCount: it.RestartCount}
				exists = true
				existingMap[it.CID] = prev
			}
		}

		if !exists {
			_, _ = tx.Exec(`
				INSERT INTO containers (id, short_id, name, image, status, created_at, started_at, finished_at, workload_key, restart_count, first_seen, last_seen, deleted_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)`,
				it.CID, it.ShortID, it.Name, it.ImageName, it.Status, it.CreatedEpoch, it.StartedAtStr, it.FinishedAtStr, it.WorkloadKey, it.RestartCount, nowTS, nowTS,
			)
			_, _ = tx.Exec(
				"INSERT INTO container_events (container_id, timestamp, event_type, details) VALUES (?, ?, 'created', ?)",
				it.CID, nowTS, fmt.Sprintf("Container '%s' discovered (%s)", it.Name, it.Status),
			)
		} else {
			if it.RestartCount > prev.RestartCount {
				_, _ = tx.Exec(
					"INSERT INTO container_events (container_id, timestamp, event_type, details) VALUES (?, ?, 'restarted', ?)",
					it.CID, nowTS, fmt.Sprintf("Restart count increased %d -> %d", prev.RestartCount, it.RestartCount),
				)
			} else if isAliveStatus(it.Status) && prev.StartedAt != nil && it.StartedAtStr != "" && *prev.StartedAt != it.StartedAtStr {
				_, _ = tx.Exec(
					"INSERT INTO container_events (container_id, timestamp, event_type, details) VALUES (?, ?, 'restarted', ?)",
					it.CID, nowTS, fmt.Sprintf("Container StartedAt changed (%s -> %s)", *prev.StartedAt, it.StartedAtStr),
				)
			} else if it.Status != prev.Status {
				evType := it.Status
				if it.Status == "running" {
					evType = "started"
				} else if prev.Status == "running" {
					evType = "stopped"
				}
				_, _ = tx.Exec(
					"INSERT INTO container_events (container_id, timestamp, event_type, details) VALUES (?, ?, ?, ?)",
					it.CID, nowTS, evType, fmt.Sprintf("Status changed %s -> %s", prev.Status, it.Status),
				)
			}
			_, _ = tx.Exec(
				`UPDATE containers SET short_id = ?, name = ?, image = ?, status = ?, started_at = ?, finished_at = ?, workload_key = ?, restart_count = ?, last_seen = ?, deleted_at = NULL WHERE id = ?`,
				it.CID, it.Name, it.ImageName, it.Status, it.StartedAtStr, it.FinishedAtStr, it.WorkloadKey, it.RestartCount, nowTS, it.CID,
			)
		}

		var cpuPctPtr *float64
		var cpuNSPtr, memBytesPtr, memLimitPtr *int64
		var netRX, netTX, blkRead, blkWrite, uptime int64
		var ifJSONStr string

		prevM, hasPrevM := m.lastMetricCache[it.CID]
		sameBoot := hasPrevM && prevM.StartedAt != nil && it.StartedAtStr != "" && *prevM.StartedAt == it.StartedAtStr

		if it.Status == "running" {
			if it.StartedEpoch != nil && nowTS >= *it.StartedEpoch {
				uptime = nowTS - *it.StartedEpoch
			}
			if it.Stats != nil {
				var pCPU, pTS *int64
				if hasPrevM {
					pCPU = prevM.CPUTotalNS
					t := prevM.Timestamp
					pTS = &t
				}
				pct, ns := extractCPU(it.Stats, pCPU, pTS, nowTS, sameBoot)
				cpuPctPtr = &pct
				cpuNSPtr = &ns
				memB, memL := extractMemory(it.Stats)
				memBytesPtr = &memB
				memLimitPtr = &memL
				netRX, netTX, ifJSONStr = extractNetwork(it.Stats)
				blkRead, blkWrite = extractBlkio(it.Stats)
			}
		} else if it.Status == "paused" && hasPrevM {
			// Paused container uses no CPU, holds RAM
			zero := 0.0
			cpuPctPtr = &zero
			cpuNSPtr = prevM.CPUTotalNS
			memBytesPtr = prevM.MemoryBytes
			memLimitPtr = prevM.MemoryLimitBytes
			netRX = prevM.NetRXBytes
			netTX = prevM.NetTXBytes
			if prevM.InterfacesJSON != nil {
				ifJSONStr = *prevM.InterfacesJSON
			}
		}

		var ifJSONPtr *string
		if ifJSONStr != "" {
			ifJSONPtr = &ifJSONStr
		}

		// Incremental hourly_rollups split proportionally across hour boundaries (LOGIC.md Section 5)
		if hasPrevM && nowTS > prevM.Timestamp {
			tPrev := prevM.Timestamp
			dt := nowTS - tPrev
			isGap := dt > maxGap

			var dCPUMon, dCPURec, dRXMon, dRXRec, dTXMon, dTXRec, dBR, dBW int64
			var dRAMBS, dStBS float64
			var dRunS, dStS int64
			var dResets int
			var peakCPU float64
			if it.Status == "running" && cpuPctPtr != nil {
				peakCPU = *cpuPctPtr
			}

			// Cumulative counter deltas (sameBoot uses started_at ONLY)
			var cCPU, cRX, cTX, cBR, cBW int64
			if cpuNSPtr != nil {
				if sameBoot && prevM.CPUTotalNS != nil {
					if *cpuNSPtr >= *prevM.CPUTotalNS {
						cCPU = *cpuNSPtr - *prevM.CPUTotalNS
					} else {
						dResets = 1 // anomaly: add 0 and flag
					}
				} else if !sameBoot {
					cCPU = *cpuNSPtr
				}
			}
			drx, dtx, netAnom := deltaInterfaces(ifJSONPtr, prevM.InterfacesJSON, netRX, netTX, prevM.NetRXBytes, prevM.NetTXBytes, sameBoot)
			cRX, cTX = drx, dtx
			if netAnom {
				dResets = 1
			}
			if sameBoot {
				if blkRead >= prevM.BlkReadBytes {
					cBR = blkRead - prevM.BlkReadBytes
				}
				if blkWrite >= prevM.BlkWriteBytes {
					cBW = blkWrite - prevM.BlkWriteBytes
				}
			} else {
				cBR, cBW = blkRead, blkWrite
			}

			if isGap {
				dCPURec = cCPU
				dRXRec = cRX
				dTXRec = cTX
			} else {
				dCPUMon = cCPU
				dRXMon = cRX
				dTXMon = cTX
				dBR = cBR
				dBW = cBW

				// Alive runtime & RAM clipped to [started_at, finished_at]
				endT := nowTS
				if !isAliveStatus(it.Status) {
					if fin := parseDockerTimestamp(it.FinishedAtStr); fin != nil {
						endT = *fin
					}
				}
				startT := tPrev
				if it.StartedEpoch != nil && *it.StartedEpoch > startT {
					startT = *it.StartedEpoch
				}
				if endT > nowTS {
					endT = nowTS
				}
				if endT > startT {
					aliveDT := endT - startT
					dRunS = aliveDT
					var avgMem float64
					pAlive := isAliveStatus(prevM.Status) && prevM.MemoryBytes != nil
					cAlive := isAliveStatus(it.Status) && memBytesPtr != nil
					if pAlive && cAlive && sameBoot {
						avgMem = (float64(*prevM.MemoryBytes) + float64(*memBytesPtr)) / 2.0
					} else if cAlive {
						avgMem = float64(*memBytesPtr)
					} else if pAlive {
						avgMem = float64(*prevM.MemoryBytes)
					}
					dRAMBS = avgMem * float64(aliveDT)
				}

				if it.Status != "deleted" && prevM.Status != "deleted" && it.StorageUnknown == 0 && prevM.StorageUnknown == 0 {
					dStBS = (float64(prevM.StorageBytes+it.StorageBytes) / 2.0) * float64(dt)
					dStS = dt
				}
			}

			// Split [tPrev, nowTS] across hour boundaries proportionally
			cur := tPrev
			for cur < nowTS {
				hStart := (cur / 3600) * 3600
				hEnd := hStart + 3600
				if hEnd > nowTS {
					hEnd = nowTS
				}
				seg := hEnd - cur
				frac := float64(seg) / float64(dt)

				var monSeg, gapSeg int64
				var gapC, sampC, rstC int
				if isGap {
					gapSeg = seg
					if hEnd == nowTS {
						gapC = 1
					}
				} else {
					monSeg = seg
				}
				if hEnd == nowTS {
					sampC = 1
					rstC = dResets
				}
				_, _ = tx.Exec(`
					INSERT INTO hourly_rollups (
						container_id, hour_ts, sample_count, monitored_seconds, gap_seconds, gap_count,
						runtime_seconds, cpu_ns_total, cpu_ns_recovered, peak_cpu_percent, ram_byte_seconds,
						net_rx_bytes, net_tx_bytes, net_rx_recovered, net_tx_recovered,
						blk_read_bytes, blk_write_bytes, storage_byte_seconds, storage_seconds, counter_resets
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
					ON CONFLICT(container_id, hour_ts) DO UPDATE SET
						sample_count = hourly_rollups.sample_count + excluded.sample_count,
						monitored_seconds = hourly_rollups.monitored_seconds + excluded.monitored_seconds,
						gap_seconds = hourly_rollups.gap_seconds + excluded.gap_seconds,
						gap_count = hourly_rollups.gap_count + excluded.gap_count,
						runtime_seconds = hourly_rollups.runtime_seconds + excluded.runtime_seconds,
						cpu_ns_total = hourly_rollups.cpu_ns_total + excluded.cpu_ns_total,
						cpu_ns_recovered = hourly_rollups.cpu_ns_recovered + excluded.cpu_ns_recovered,
						peak_cpu_percent = MAX(hourly_rollups.peak_cpu_percent, excluded.peak_cpu_percent),
						ram_byte_seconds = hourly_rollups.ram_byte_seconds + excluded.ram_byte_seconds,
						net_rx_bytes = hourly_rollups.net_rx_bytes + excluded.net_rx_bytes,
						net_tx_bytes = hourly_rollups.net_tx_bytes + excluded.net_tx_bytes,
						net_rx_recovered = hourly_rollups.net_rx_recovered + excluded.net_rx_recovered,
						net_tx_recovered = hourly_rollups.net_tx_recovered + excluded.net_tx_recovered,
						blk_read_bytes = hourly_rollups.blk_read_bytes + excluded.blk_read_bytes,
						blk_write_bytes = hourly_rollups.blk_write_bytes + excluded.blk_write_bytes,
						storage_byte_seconds = hourly_rollups.storage_byte_seconds + excluded.storage_byte_seconds,
						storage_seconds = hourly_rollups.storage_seconds + excluded.storage_seconds,
						counter_resets = hourly_rollups.counter_resets + excluded.counter_resets`,
					it.CID, hStart, sampC, monSeg, gapSeg, gapC,
					int64(float64(dRunS)*frac+0.5),
					int64(float64(dCPUMon)*frac+0.5),
					int64(float64(dCPURec)*frac+0.5),
					peakCPU,
					dRAMBS*frac,
					int64(float64(dRXMon)*frac+0.5),
					int64(float64(dTXMon)*frac+0.5),
					int64(float64(dRXRec)*frac+0.5),
					int64(float64(dTXRec)*frac+0.5),
					int64(float64(dBR)*frac+0.5),
					int64(float64(dBW)*frac+0.5),
					dStBS*frac,
					int64(float64(dStS)*frac+0.5),
					rstC,
				)
				cur = hEnd
			}
		} else {
			// First sample for this container
			hStart := (nowTS / 3600) * 3600
			var pk float64
			if it.Status == "running" && cpuPctPtr != nil {
				pk = *cpuPctPtr
			}
			_, _ = tx.Exec(`
				INSERT INTO hourly_rollups (container_id, hour_ts, sample_count, peak_cpu_percent)
				VALUES (?, ?, 1, ?)
				ON CONFLICT(container_id, hour_ts) DO UPDATE SET
					sample_count = hourly_rollups.sample_count + 1,
					peak_cpu_percent = MAX(hourly_rollups.peak_cpu_percent, excluded.peak_cpu_percent)`,
				it.CID, hStart, pk,
			)
		}

		_, _ = tx.Exec(`
			INSERT INTO metrics (
				container_id, timestamp, status, started_at, finished_at, restart_count,
				cpu_percent, cpu_total_ns, memory_bytes, memory_limit_bytes,
				net_rx_bytes, net_tx_bytes, blk_read_bytes, blk_write_bytes,
				storage_bytes, writable_bytes, volume_bytes, uptime_seconds,
				interfaces_json, storage_unknown
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			it.CID, nowTS, it.Status, it.StartedAtStr, it.FinishedAtStr, it.RestartCount,
			cpuPctPtr, cpuNSPtr, memBytesPtr, memLimitPtr,
			netRX, netTX, blkRead, blkWrite,
			it.StorageBytes, it.WritableBytes, it.VolumeBytes, uptime,
			ifJSONPtr, it.StorageUnknown,
		)

		startedCopy := it.StartedAtStr
		finishedCopy := it.FinishedAtStr
		m.lastMetricCache[it.CID] = db.Metric{
			ContainerID:      it.CID,
			Timestamp:        nowTS,
			Status:           it.Status,
			StartedAt:        &startedCopy,
			FinishedAt:       &finishedCopy,
			CPUTotalNS:       cpuNSPtr,
			MemoryBytes:      memBytesPtr,
			MemoryLimitBytes: memLimitPtr,
			NetRXBytes:       netRX,
			NetTXBytes:       netTX,
			BlkReadBytes:     blkRead,
			BlkWriteBytes:    blkWrite,
			StorageBytes:     it.StorageBytes,
			InterfacesJSON:   ifJSONPtr,
			StorageUnknown:   it.StorageUnknown,
		}
		polled++
	}

	for cid, ex := range existingMap {
		if !liveIDs[cid] && ex.DeletedAt == nil {
			_, _ = tx.Exec("UPDATE containers SET status = 'deleted', deleted_at = ? WHERE id = ?", nowTS, cid)
			_, _ = tx.Exec(
				"INSERT INTO container_events (container_id, timestamp, event_type, details) VALUES (?, ?, 'deleted', 'Container no longer present on Docker host; historical data retained')",
				cid, nowTS,
			)
		}
	}

	_, _ = tx.Exec("INSERT INTO monitor_heartbeats (timestamp, containers_polled, status, message) VALUES (?, ?, 'ok', NULL)", nowTS, polled)

	if time.Since(m.lastPruneAt) >= time.Hour {
		_, _ = tx.Exec("DELETE FROM monitor_heartbeats WHERE timestamp < ?", nowTS-7*86400)
		_, _ = tx.Exec("DELETE FROM api_logs WHERE timestamp < ?", nowTS-30*86400)
		m.lastPruneAt = time.Now()
	}

	if err := tx.Commit(); err != nil {
		_ = tx.Rollback()
		return 0
	}
	return polled
}

func (m *DockerMonitor) Run(ctx context.Context) {
	_, _ = m.store.DB.Exec("INSERT INTO monitor_heartbeats (timestamp, containers_polled, status, message) VALUES (?, 0, 'started', 'Go monitor started')", time.Now().Unix())
	for {
		m.PollOnce()
		settings := m.store.GetSettings()
		interval := settings["poll_interval_seconds"]
		if interval < 10 {
			interval = 10
		} else if interval > 300 {
			interval = 300
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(interval) * time.Second):
		}
	}
}
