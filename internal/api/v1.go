package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"server-cost-analyser/internal/auth"
	"server-cost-analyser/internal/config"
	"server-cost-analyser/internal/cost"
	"server-cost-analyser/internal/db"
)

type V1Handler struct {
	store *db.Store
	cfg   config.Config

	rateMu      sync.Mutex
	rateWindows map[string][]int64
}

func NewV1(store *db.Store, cfg config.Config) *V1Handler {
	return &V1Handler{
		store:       store,
		cfg:         cfg,
		rateWindows: make(map[string][]int64),
	}
}

func HashAPIKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func GenerateAPIKey() (rawKey, keyID, keyHash string) {
	idB := make([]byte, 4)
	_, _ = rand.Read(idB)
	keyID = "dct_" + hex.EncodeToString(idB)

	secB := make([]byte, 24)
	_, _ = rand.Read(secB)
	rawKey = keyID + "." + base64.RawURLEncoding.EncodeToString(secB)
	keyHash = HashAPIKey(rawKey)
	return
}

func isoUTC(ts *int64) *string {
	if ts == nil {
		return nil
	}
	s := time.Unix(*ts, 0).UTC().Format(time.RFC3339)
	return &s
}

func isoUTCVal(ts int64) string {
	return time.Unix(ts, 0).UTC().Format(time.RFC3339)
}

func parseDateParam(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, true
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().Unix(), true
		}
	}
	return 0, false
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeOK(w http.ResponseWriter, data any) {
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": data})
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{
		"success": false,
		"error":   map[string]string{"code": code, "message": msg},
	})
}

func (h *V1Handler) checkRateLimit(keyID string, limitPerMin int) (bool, int, int64) {
	now := time.Now().Unix()
	cutoff := now - 60
	if limitPerMin < 1 {
		limitPerMin = 1
	}
	h.rateMu.Lock()
	defer h.rateMu.Unlock()
	win := h.rateWindows[keyID]
	idx := 0
	for idx < len(win) && win[idx] < cutoff {
		idx++
	}
	win = win[idx:]
	if len(win) >= limitPerMin {
		retry := 60 - (now - win[0])
		if retry < 1 {
			retry = 1
		}
		h.rateWindows[keyID] = win
		return false, 0, retry
	}
	win = append(win, now)
	h.rateWindows[keyID] = win
	return true, limitPerMin - len(win), 0
}

func (h *V1Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if origin := r.Header.Get("Origin"); origin != "" && h.cfg.CORSAllowedOrigins[origin] {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
	}

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	var loggedKeyID *string
	status := http.StatusOK
	var errMsg string

	defer func() {
		if r.Method != http.MethodOptions {
			ms := float64(time.Since(start).Microseconds()) / 1000.0
			h.store.InsertAPILog(loggedKeyID, r.Method, r.URL.Path, status, ms, auth.GetClientIP(r), errMsg)
		}
	}()

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		status = http.StatusMethodNotAllowed
		errMsg = "METHOD_NOT_ALLOWED"
		writeErr(w, status, "METHOD_NOT_ALLOWED", "External API is strictly read-only.")
		return
	}

	authHdr := r.Header.Get("Authorization")
	if !strings.HasPrefix(authHdr, "Bearer ") {
		status = http.StatusUnauthorized
		errMsg = "UNAUTHORIZED"
		writeErr(w, status, "UNAUTHORIZED", "Missing or invalid Authorization Bearer token.")
		return
	}
	rawToken := strings.TrimSpace(strings.TrimPrefix(authHdr, "Bearer "))
	if rawToken == "" {
		status = http.StatusUnauthorized
		errMsg = "UNAUTHORIZED"
		writeErr(w, status, "UNAUTHORIZED", "Empty Bearer token.")
		return
	}

	keyRec, err := h.store.GetAPIKeyByHash(HashAPIKey(rawToken))
	if err != nil || keyRec == nil {
		status = http.StatusUnauthorized
		errMsg = "UNAUTHORIZED"
		writeErr(w, status, "UNAUTHORIZED", "Invalid API key.")
		return
	}
	loggedKeyID = &keyRec.KeyID

	if keyRec.IsActive == 0 {
		status = http.StatusForbidden
		errMsg = "FORBIDDEN"
		writeErr(w, status, "FORBIDDEN", "API key has been disabled or revoked.")
		return
	}
	if keyRec.ExpiresAt != nil && *keyRec.ExpiresAt < time.Now().Unix() {
		status = http.StatusUnauthorized
		errMsg = "UNAUTHORIZED"
		writeErr(w, status, "UNAUTHORIZED", "API key has expired.")
		return
	}
	if !strings.Contains(strings.ToLower(keyRec.Permissions), "read") && !strings.Contains(keyRec.Permissions, "*") {
		status = http.StatusForbidden
		errMsg = "FORBIDDEN"
		writeErr(w, status, "FORBIDDEN", "API key lacks read permission.")
		return
	}

	allowed, remaining, retryAfter := h.checkRateLimit(keyRec.KeyID, keyRec.RateLimitPerMin)
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(keyRec.RateLimitPerMin))
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
	if !allowed {
		w.Header().Set("Retry-After", strconv.FormatInt(retryAfter, 10))
		status = http.StatusTooManyRequests
		errMsg = "RATE_LIMITED"
		writeErr(w, status, "RATE_LIMITED", "API key rate limit exceeded.")
		return
	}

	h.store.TouchAPIKeyLastUsed(keyRec.KeyID)

	subPath := strings.TrimPrefix(r.URL.Path, "/api/v1")
	switch {
	case subPath == "/server/overview":
		status, errMsg = h.handleServerOverview(w, r, keyRec)
	case subPath == "/containers":
		status, errMsg = h.handleListContainers(w, r, keyRec)
	case subPath == "/costs":
		status, errMsg = h.handleMultiCosts(w, r, keyRec)
	case strings.HasPrefix(subPath, "/containers/"):
		rest := strings.TrimPrefix(subPath, "/containers/")
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		if len(parts) == 1 && parts[0] != "" {
			status, errMsg = h.handleContainerDetail(w, r, keyRec, parts[0])
		} else if len(parts) == 2 && parts[1] == "usage" {
			status, errMsg = h.handleContainerUsage(w, r, keyRec, parts[0])
		} else if len(parts) == 2 && parts[1] == "cost" {
			status, errMsg = h.handleContainerCost(w, r, keyRec, parts[0])
		} else {
			status = http.StatusNotFound
			writeErr(w, status, "NOT_FOUND", "Endpoint not found.")
		}
	case strings.HasPrefix(subPath, "/customers/"):
		rest := strings.TrimPrefix(subPath, "/customers/")
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		if len(parts) == 2 && parts[1] == "overview" {
			status, errMsg = h.handleCustomerOverview(w, r, keyRec, parts[0])
		} else if len(parts) == 2 && parts[1] == "cost" {
			status, errMsg = h.handleCustomerCost(w, r, keyRec, parts[0])
		} else {
			status = http.StatusNotFound
			writeErr(w, status, "NOT_FOUND", "Endpoint not found.")
		}
	default:
		status = http.StatusNotFound
		writeErr(w, status, "NOT_FOUND", "Endpoint not found.")
	}
}

func authorizeContainer(c *db.Container, key *db.APIKey) bool {
	if key.CustomerScope == nil || *key.CustomerScope == "" {
		return true
	}
	return c.CustomerID != nil && *c.CustomerID == *key.CustomerScope
}

func getHostInfo() map[string]any {
	hostname, _ := os.Hostname()
	var totalRAM, availRAM float64
	var uptimeSec int64
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, _ := strconv.ParseFloat(fields[1], 64)
				if strings.HasPrefix(fields[0], "MemTotal:") {
					totalRAM = cost.BytesToGB(int64(kb * 1024))
				} else if strings.HasPrefix(fields[0], "MemAvailable:") {
					availRAM = cost.BytesToGB(int64(kb * 1024))
				}
			}
		}
	}
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		fields := strings.Fields(string(b))
		if len(fields) >= 1 {
			if f, err := strconv.ParseFloat(fields[0], 64); err == nil {
				uptimeSec = int64(f)
			}
		}
	}
	var stat syscall.Statfs_t
	var totalDisk, usedDisk, availDisk float64
	if err := syscall.Statfs("/", &stat); err == nil {
		totalDisk = float64(stat.Blocks*uint64(stat.Bsize)) / cost.BytesPerGB
		availDisk = float64(stat.Bavail*uint64(stat.Bsize)) / cost.BytesPerGB
		usedDisk = totalDisk - availDisk
	}
	return map[string]any{
		"server_id": hostname,
		"status":    "online",
		"cpu":       map[string]any{"cores": runtime.NumCPU(), "architecture": runtime.GOARCH, "model": runtime.GOOS},
		"ram":       map[string]any{"total_gb": totalRAM, "available_gb": availRAM},
		"storage": map[string]any{
			"total_gb":     float64(int(totalDisk*100)) / 100,
			"used_gb":      float64(int(usedDisk*100)) / 100,
			"available_gb": float64(int(availDisk*100)) / 100,
		},
		"uptime_seconds": uptimeSec,
	}
}

func (h *V1Handler) handleServerOverview(w http.ResponseWriter, r *http.Request, key *db.APIKey) (int, string) {
	if key.CustomerScope != nil && *key.CustomerScope != "" {
		writeErr(w, http.StatusForbidden, "FORBIDDEN", "Customer-scoped keys cannot access host-wide server overview.")
		return http.StatusForbidden, "FORBIDDEN"
	}
	nowTS := time.Now().Unix()
	containers, _ := h.store.GetAllContainers()
	recent, _ := cost.CalculateAllContainersCost(h.store, nowTS-86400, nowTS)
	var estMonthly float64
	var running, stopped, deleted int
	for _, c := range containers {
		switch c.Status {
		case "running":
			running++
		case "exited", "stopped":
			stopped++
		case "deleted":
			deleted++
		}
		if c.Status != "deleted" && recent != nil {
			if rc, ok := recent.Containers[c.ID]; ok && rc.MonitoredSeconds > 0 {
				estMonthly += (rc.TotalExpenseRaw / float64(rc.MonitoredSeconds)) * cost.SecondsPerMonth
			}
		}
	}
	info := getHostInfo()
	info["containers"] = map[string]int{"total": len(containers), "running": running, "stopped": stopped, "deleted": deleted}
	info["estimated_monthly_expense"] = float64(int(estMonthly*100+0.5)) / 100
	info["currency"] = "INR"
	writeOK(w, info)
	return http.StatusOK, ""
}

func (h *V1Handler) handleListContainers(w http.ResponseWriter, r *http.Request, key *db.APIKey) (int, string) {
	q := r.URL.Query()
	statusF := strings.ToLower(strings.TrimSpace(q.Get("status")))
	custF := strings.TrimSpace(q.Get("customer_id"))
	appF := strings.ToLower(strings.TrimSpace(q.Get("application_id")))
	search := strings.ToLower(strings.TrimSpace(q.Get("search")))

	if key.CustomerScope != nil && *key.CustomerScope != "" {
		if custF != "" && custF != *key.CustomerScope {
			writeErr(w, http.StatusForbidden, "FORBIDDEN", "Access to requested customer_id is not permitted.")
			return http.StatusForbidden, "FORBIDDEN"
		}
		custF = *key.CustomerScope
	}
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit < 1 {
		limit = 50
	} else if limit > 100 {
		limit = 100
	}

	all, _ := h.store.GetAllContainers()
	var filtered []db.Container
	for _, c := range all {
		if statusF != "" && strings.ToLower(c.Status) != statusF {
			continue
		}
		if custF != "" && (c.CustomerID == nil || *c.CustomerID != custF) {
			continue
		}
		if appF != "" {
			an := ""
			if c.ApplicationName != nil {
				an = strings.ToLower(*c.ApplicationName)
			}
			sn := ""
			if c.ServiceIdentifier != nil {
				sn = strings.ToLower(*c.ServiceIdentifier)
			}
			if appF != an && appF != sn {
				continue
			}
		}
		if search != "" {
			hay := strings.ToLower(c.Name + " " + c.ShortID + " " + c.Image)
			if !strings.Contains(hay, search) {
				continue
			}
		}
		filtered = append(filtered, c)
	}

	total := len(filtered)
	startIdx := (page - 1) * limit
	if startIdx > total {
		startIdx = total
	}
	endIdx := startIdx + limit
	if endIdx > total {
		endIdx = total
	}
	pageItems := filtered[startIdx:endIdx]

	nowTS := time.Now().Unix()
	latestMap, _ := h.store.GetLatestMetricsMap()
	recent, _ := cost.CalculateAllContainersCost(h.store, nowTS-86400, nowTS)
	minFirst := nowTS
	for _, c := range pageItems {
		if c.FirstSeen < minFirst {
			minFirst = c.FirstSeen
		}
	}
	var lifetimeAll *cost.AllCostsResult
	if len(pageItems) > 0 {
		lifetimeAll, _ = cost.CalculateAllContainersCost(h.store, minFirst, nowTS)
	}

	items := make([]map[string]any, 0, len(pageItems))
	for _, c := range pageItems {
		latest := latestMap[c.ID]
		var estMo float64
		if recent != nil && c.Status != "deleted" {
			if rc, ok := recent.Containers[c.ID]; ok && rc.MonitoredSeconds > 0 {
				estMo = float64(int(((rc.TotalExpenseRaw/float64(rc.MonitoredSeconds))*cost.SecondsPerMonth)*100+0.5)) / 100
			}
		}
		var lt cost.ContainerCost
		if lifetimeAll != nil {
			lt = lifetimeAll.Containers[c.ID]
		}
		var cpuPct, ramGB, stGB float64
		if c.Status == "running" && latest.CPUPercent != nil {
			cpuPct = *latest.CPUPercent
		}
		if c.Status == "running" && latest.MemoryBytes != nil {
			ramGB = float64(*latest.MemoryBytes) / cost.BytesPerGB
		}
		stGB = float64(latest.StorageBytes) / cost.BytesPerGB
		items = append(items, map[string]any{
			"container_id":       c.ID,
			"short_id":           c.ShortID,
			"name":               c.Name,
			"status":             c.Status,
			"image":              c.Image,
			"customer_id":        c.CustomerID,
			"hosting_account_id": c.HostingAccountID,
			"application_name":   c.ApplicationName,
			"service_identifier": c.ServiceIdentifier,
			"current": map[string]any{
				"cpu_percent":      cpuPct,
				"ram_gb":           ramGB,
				"network_rx_bytes": latest.NetRXBytes,
				"network_tx_bytes": latest.NetTXBytes,
				"storage_gb":       stGB,
			},
			"total_runtime_hours":    lt.RuntimeHours,
			"lifetime_cost":          lt.TotalExpense,
			"estimated_monthly_cost": estMo,
			"currency":               "INR",
		})
	}
	writeOK(w, map[string]any{
		"containers": items,
		"pagination": map[string]int{"page": page, "limit": limit, "total": total},
	})
	return http.StatusOK, ""
}

func (h *V1Handler) handleContainerDetail(w http.ResponseWriter, r *http.Request, key *db.APIKey, cid string) (int, string) {
	c, err := h.store.GetContainer(cid)
	if err != nil || c == nil {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "Container not found.")
		return http.StatusNotFound, "NOT_FOUND"
	}
	if !authorizeContainer(c, key) {
		writeErr(w, http.StatusForbidden, "FORBIDDEN", "Access to this container is not permitted.")
		return http.StatusForbidden, "FORBIDDEN"
	}
	nowTS := time.Now().Unix()
	latestMap, _ := h.store.GetLatestMetricsMap()
	latest := latestMap[c.ID]
	lt, _ := cost.CalculateContainerCost(h.store, c.ID, c.FirstSeen, nowTS)
	events, _ := h.store.GetContainerEvents(c.ID, nil, nil, 50)
	restarts := []map[string]any{}
	for _, e := range events {
		if e.EventType == "restarted" {
			restarts = append(restarts, map[string]any{
				"timestamp":  isoUTCVal(e.Timestamp),
				"event_type": e.EventType,
				"details":    e.Details,
			})
		}
	}
	var cpuPct, ramGB float64
	if c.Status == "running" && latest.CPUPercent != nil {
		cpuPct = *latest.CPUPercent
	}
	if c.Status == "running" && latest.MemoryBytes != nil {
		ramGB = float64(*latest.MemoryBytes) / cost.BytesPerGB
	}
	var ltTotal, rtHours float64
	if lt != nil {
		ltTotal = lt.TotalExpense
		rtHours = lt.RuntimeHours
	}
	writeOK(w, map[string]any{
		"container_id":       c.ID,
		"short_id":           c.ShortID,
		"name":               c.Name,
		"status":             c.Status,
		"image":              c.Image,
		"customer_id":        c.CustomerID,
		"hosting_account_id": c.HostingAccountID,
		"application_name":   c.ApplicationName,
		"service_identifier": c.ServiceIdentifier,
		"first_seen":         isoUTCVal(c.FirstSeen),
		"last_seen":          isoUTCVal(c.LastSeen),
		"deleted_at":         isoUTC(c.DeletedAt),
		"restart_count":      c.RestartCount,
		"restart_history":    restarts,
		"current": map[string]any{
			"cpu_percent":    cpuPct,
			"ram_gb":         ramGB,
			"storage_gb":     float64(latest.StorageBytes) / cost.BytesPerGB,
			"uptime_seconds": latest.UptimeSeconds,
		},
		"runtime_hours": rtHours,
		"lifetime_cost": map[string]any{"total": ltTotal, "currency": "INR"},
	})
	return http.StatusOK, ""
}

func (h *V1Handler) handleContainerUsage(w http.ResponseWriter, r *http.Request, key *db.APIKey, cid string) (int, string) {
	c, err := h.store.GetContainer(cid)
	if err != nil || c == nil {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "Container not found.")
		return http.StatusNotFound, "NOT_FOUND"
	}
	if !authorizeContainer(c, key) {
		writeErr(w, http.StatusForbidden, "FORBIDDEN", "Access to this container is not permitted.")
		return http.StatusForbidden, "FORBIDDEN"
	}
	nowTS := time.Now().Unix()
	startTS, ok1 := parseDateParam(r.URL.Query().Get("start_date"))
	if !ok1 {
		startTS = nowTS - 86400
	}
	endTS, ok2 := parseDateParam(r.URL.Query().Get("end_date"))
	if !ok2 {
		endTS = nowTS
	}
	if endTS <= startTS {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "end_date must be after start_date.")
		return http.StatusBadRequest, "BAD_REQUEST"
	}
	intervals := map[string]int64{"1m": 60, "5m": 300, "15m": 900, "1h": 3600, "1d": 86400}
	ivStr := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("interval")))
	if ivStr == "" {
		ivStr = "5m"
	}
	bucketSec, ok := intervals[ivStr]
	if !ok {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "Invalid interval. Allowed: 1m, 5m, 15m, 1h, 1d")
		return http.StatusBadRequest, "BAD_REQUEST"
	}

	settings := h.store.GetSettings()
	maxGap := int64(settings["poll_interval_seconds"] * config.GapMultiplier)
	if maxGap < 120 {
		maxGap = 120
	}
	samples, _ := h.store.GetContainerMetrics(c.ID, startTS, endTS)
	buckets := map[int64][]db.Metric{}
	var keys []int64
	for _, s := range samples {
		bTS := (s.Timestamp / bucketSec) * bucketSec
		if _, exists := buckets[bTS]; !exists {
			keys = append(keys, bTS)
		}
		buckets[bTS] = append(buckets[bTS], s)
	}
	points := make([]map[string]any, 0, len(keys))
	for _, bTS := range keys {
		bs := buckets[bTS]
		if len(bs) >= 2 {
			u := cost.IntegrateSamples(bs, maxGap)
			var avgCPU, avgRAM, avgSt float64
			if u.RuntimeSeconds > 0 {
				avgCPU = (float64(u.CPUNSTotal) / 1e9) / float64(u.RuntimeSeconds) * 100.0
				avgRAM = (u.RAMByteSeconds / float64(u.RuntimeSeconds)) / cost.BytesPerGB
			}
			if u.StorageSeconds > 0 {
				avgSt = (u.StorageByteSeconds / float64(u.StorageSeconds)) / cost.BytesPerGB
			}
			points = append(points, map[string]any{
				"timestamp":               isoUTCVal(bTS),
				"cpu_percent":             avgCPU,
				"ram_gb":                  avgRAM,
				"network_received_gb":     float64(u.NetRXBytes) / cost.BytesPerGB,
				"network_transmitted_gb":  float64(u.NetTXBytes) / cost.BytesPerGB,
				"storage_gb":              avgSt,
				"runtime_hours":           float64(u.RuntimeSeconds) / cost.SecondsPerHour,
			})
		} else {
			s := bs[0]
			var cp, rm float64
			if s.CPUPercent != nil {
				cp = *s.CPUPercent
			}
			if s.MemoryBytes != nil {
				rm = float64(*s.MemoryBytes) / cost.BytesPerGB
			}
			points = append(points, map[string]any{
				"timestamp":              isoUTCVal(bTS),
				"cpu_percent":            cp,
				"ram_gb":                 rm,
				"network_received_gb":    0.0,
				"network_transmitted_gb": 0.0,
				"storage_gb":             float64(s.StorageBytes) / cost.BytesPerGB,
				"runtime_hours":          0.0,
			})
		}
	}
	writeOK(w, map[string]any{
		"container_id":   c.ID,
		"container_name": c.Name,
		"period":         map[string]string{"start": isoUTCVal(startTS), "end": isoUTCVal(endTS)},
		"interval":       ivStr,
		"points":         points,
	})
	return http.StatusOK, ""
}

func formatCostPayload(cid, name string, startTS, endTS int64, res *cost.ContainerCost, includeMetrics, breakdown bool) map[string]any {
	out := map[string]any{
		"container_id":   cid,
		"container_name": name,
		"period":         map[string]string{"start": isoUTCVal(startTS), "end": isoUTCVal(endTS)},
	}
	if includeMetrics {
		out["metrics"] = map[string]any{
			"runtime_hours":          res.RuntimeHours,
			"average_cpu_percent":    res.AvgCPUPercent,
			"peak_cpu_percent":       res.PeakCPUPercent,
			"cpu_core_hours":         res.CPUCoreHours,
			"average_ram_gb":         res.AvgRAMGB,
			"ram_gb_hours":           res.RAMGBHours,
			"network_received_gb":    res.NetRXGB,
			"network_transmitted_gb": res.NetTXGB,
			"storage_gb":             res.StorageGB,
		}
	}
	if breakdown {
		out["cost"] = map[string]any{
			"cpu":            res.CPUExpense,
			"ram":            res.RAMExpense,
			"network":        res.NetworkExpense,
			"storage":        res.StorageExpense,
			"electricity":    res.ElectricityAllocation,
			"infrastructure": res.InfrastructureOverhead,
			"total":          res.TotalExpense,
			"currency":       "INR",
		}
	} else {
		out["cost"] = map[string]any{"total": res.TotalExpense, "currency": "INR"}
	}
	out["monitoring"] = map[string]any{
		"coverage_percent": res.DataCoveragePercent,
		"gap_count":        res.GapCount,
		"gap_hours":        res.GapHours,
		"data_complete":    res.GapCount == 0 && res.DataCoveragePercent >= 99.0,
	}
	return out
}

func (h *V1Handler) handleContainerCost(w http.ResponseWriter, r *http.Request, key *db.APIKey, cid string) (int, string) {
	c, err := h.store.GetContainer(cid)
	if err != nil || c == nil {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "Container not found.")
		return http.StatusNotFound, "NOT_FOUND"
	}
	if !authorizeContainer(c, key) {
		writeErr(w, http.StatusForbidden, "FORBIDDEN", "Access to this container is not permitted.")
		return http.StatusForbidden, "FORBIDDEN"
	}
	q := r.URL.Query()
	startTS, ok1 := parseDateParam(q.Get("start_date"))
	endTS, ok2 := parseDateParam(q.Get("end_date"))
	if !ok1 || !ok2 {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "start_date and end_date are required.")
		return http.StatusBadRequest, "BAD_REQUEST"
	}
	if endTS <= startTS {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "end_date must be after start_date.")
		return http.StatusBadRequest, "BAD_REQUEST"
	}
	breakdown := strings.ToLower(q.Get("breakdown")) != "false"
	includeMetrics := strings.ToLower(q.Get("include_metrics")) != "false"

	res, err := cost.CalculateContainerCost(h.store, c.ID, startTS, endTS)
	if err != nil || res == nil {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "Unable to calculate container cost.")
		return http.StatusNotFound, "NOT_FOUND"
	}
	writeOK(w, formatCostPayload(c.ID, c.Name, startTS, endTS, res, includeMetrics, breakdown))
	return http.StatusOK, ""
}

func (h *V1Handler) handleMultiCosts(w http.ResponseWriter, r *http.Request, key *db.APIKey) (int, string) {
	q := r.URL.Query()
	rawIDs := strings.TrimSpace(q.Get("container_ids"))
	startTS, ok1 := parseDateParam(q.Get("start_date"))
	endTS, ok2 := parseDateParam(q.Get("end_date"))
	if rawIDs == "" {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "container_ids query parameter is required.")
		return http.StatusBadRequest, "BAD_REQUEST"
	}
	if !ok1 || !ok2 || endTS <= startTS {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "Valid start_date and end_date are required.")
		return http.StatusBadRequest, "BAD_REQUEST"
	}
	var resolvedIDs []string
	for _, id := range strings.Split(rawIDs, ",") {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		c, err := h.store.GetContainer(id)
		if err != nil || c == nil {
			writeErr(w, http.StatusNotFound, "NOT_FOUND", "Container not found: "+id)
			return http.StatusNotFound, "NOT_FOUND"
		}
		if !authorizeContainer(c, key) {
			writeErr(w, http.StatusForbidden, "FORBIDDEN", "Access to one or more containers is not permitted.")
			return http.StatusForbidden, "FORBIDDEN"
		}
		resolvedIDs = append(resolvedIDs, c.ID)
	}
	grp, err := cost.CalculateGroupContainersCost(h.store, resolvedIDs, startTS, endTS)
	if err != nil || grp == nil {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "No cost data found.")
		return http.StatusNotFound, "NOT_FOUND"
	}
	members := make([]map[string]any, 0, len(grp.PerContainer))
	for i := range grp.PerContainer {
		m := grp.PerContainer[i]
		members = append(members, formatCostPayload(m.ContainerID, m.Name, startTS, endTS, &m, true, true))
	}
	writeOK(w, map[string]any{
		"period": map[string]string{"start": isoUTCVal(startTS), "end": isoUTCVal(endTS)},
		"combined": map[string]any{
			"container_count":         grp.ContainerCount,
			"runtime_hours":           grp.RuntimeHours,
			"container_runtime_hours": grp.ContainerRuntimeHours,
			"metrics": map[string]any{
				"average_cpu_percent":    grp.AvgCPUPercent,
				"peak_cpu_percent":       grp.PeakCPUPercent,
				"cpu_core_hours":         grp.CPUCoreHours,
				"average_ram_gb":         grp.AvgRAMGB,
				"ram_gb_hours":           grp.RAMGBHours,
				"network_received_gb":    grp.NetRXGB,
				"network_transmitted_gb": grp.NetTXGB,
				"storage_gb":             grp.StorageGB,
			},
			"cost": map[string]any{
				"cpu": grp.CPUExpense, "ram": grp.RAMExpense, "network": grp.NetworkExpense,
				"storage": grp.StorageExpense, "electricity": grp.ElectricityAllocation,
				"infrastructure": grp.InfrastructureOverhead, "total": grp.TotalExpense, "currency": "INR",
			},
			"monitoring": map[string]any{
				"coverage_percent": grp.DataCoveragePercent,
				"gap_count":        grp.GapCount,
				"gap_hours":        grp.GapHours,
			},
		},
		"containers": members,
	})
	return http.StatusOK, ""
}

func (h *V1Handler) handleCustomerOverview(w http.ResponseWriter, r *http.Request, key *db.APIKey, custID string) (int, string) {
	if key.CustomerScope != nil && *key.CustomerScope != "" && *key.CustomerScope != custID {
		writeErr(w, http.StatusForbidden, "FORBIDDEN", "Access to another customer's data is not permitted.")
		return http.StatusForbidden, "FORBIDDEN"
	}
	containers, _ := h.store.GetContainersByCustomer(custID)
	if len(containers) == 0 {
		writeOK(w, map[string]any{
			"customer_id": custID, "total_containers": 0, "running_containers": 0,
			"estimated_monthly_expense": 0.0, "lifetime_expense": 0.0, "currency": "INR", "applications": []any{},
		})
		return http.StatusOK, ""
	}
	nowTS := time.Now().Unix()
	recent, _ := cost.CalculateAllContainersCost(h.store, nowTS-86400, nowTS)
	minFirst := nowTS
	for _, c := range containers {
		if c.FirstSeen < minFirst {
			minFirst = c.FirstSeen
		}
	}
	lifetimeAll, _ := cost.CalculateAllContainersCost(h.store, minFirst, nowTS)
	var estTotal, ltTotal float64
	var running int
	apps := make([]map[string]any, 0, len(containers))
	for _, c := range containers {
		if c.Status == "running" {
			running++
		}
		var estMo, ltC float64
		if recent != nil && c.Status != "deleted" {
			if rc, ok := recent.Containers[c.ID]; ok && rc.MonitoredSeconds > 0 {
				estMo = (rc.TotalExpenseRaw / float64(rc.MonitoredSeconds)) * cost.SecondsPerMonth
			}
		}
		if lifetimeAll != nil {
			ltC = lifetimeAll.Containers[c.ID].TotalExpenseRaw
		}
		estTotal += estMo
		ltTotal += ltC
		apps = append(apps, map[string]any{
			"container_id":           c.ID,
			"container_name":         c.Name,
			"status":                 c.Status,
			"application_name":       c.ApplicationName,
			"service_identifier":     c.ServiceIdentifier,
			"hosting_account_id":     c.HostingAccountID,
			"estimated_monthly_cost": float64(int(estMo*100+0.5)) / 100,
			"lifetime_cost":          float64(int(ltC*100+0.5)) / 100,
		})
	}
	writeOK(w, map[string]any{
		"customer_id":               custID,
		"total_containers":          len(containers),
		"running_containers":        running,
		"estimated_monthly_expense": float64(int(estTotal*100+0.5)) / 100,
		"lifetime_expense":          float64(int(ltTotal*100+0.5)) / 100,
		"currency":                  "INR",
		"applications":              apps,
	})
	return http.StatusOK, ""
}

func (h *V1Handler) handleCustomerCost(w http.ResponseWriter, r *http.Request, key *db.APIKey, custID string) (int, string) {
	if key.CustomerScope != nil && *key.CustomerScope != "" && *key.CustomerScope != custID {
		writeErr(w, http.StatusForbidden, "FORBIDDEN", "Access to another customer's data is not permitted.")
		return http.StatusForbidden, "FORBIDDEN"
	}
	q := r.URL.Query()
	startTS, ok1 := parseDateParam(q.Get("start_date"))
	endTS, ok2 := parseDateParam(q.Get("end_date"))
	if !ok1 || !ok2 || endTS <= startTS {
		writeErr(w, http.StatusBadRequest, "BAD_REQUEST", "Valid start_date and end_date are required.")
		return http.StatusBadRequest, "BAD_REQUEST"
	}
	containers, _ := h.store.GetContainersByCustomer(custID)
	if len(containers) == 0 {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "No containers associated with this customer_id.")
		return http.StatusNotFound, "NOT_FOUND"
	}
	ids := make([]string, len(containers))
	for i, c := range containers {
		ids[i] = c.ID
	}
	grp, err := cost.CalculateGroupContainersCost(h.store, ids, startTS, endTS)
	if err != nil || grp == nil {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "No cost data available.")
		return http.StatusNotFound, "NOT_FOUND"
	}
	breakdown := strings.ToLower(q.Get("breakdown")) != "false"
	costObj := map[string]any{"total": grp.TotalExpense, "currency": "INR"}
	data := map[string]any{
		"customer_id":     custID,
		"period":          map[string]string{"start": isoUTCVal(startTS), "end": isoUTCVal(endTS)},
		"container_count": grp.ContainerCount,
		"cost":            costObj,
		"monitoring":      map[string]any{"coverage_percent": grp.DataCoveragePercent, "gap_count": grp.GapCount},
	}
	if breakdown {
		costObj["cpu"] = grp.CPUExpense
		costObj["ram"] = grp.RAMExpense
		costObj["network"] = grp.NetworkExpense
		costObj["storage"] = grp.StorageExpense
		costObj["electricity"] = grp.ElectricityAllocation
		costObj["infrastructure"] = grp.InfrastructureOverhead
		members := make([]map[string]any, 0, len(grp.PerContainer))
		for i := range grp.PerContainer {
			m := grp.PerContainer[i]
			members = append(members, formatCostPayload(m.ContainerID, m.Name, startTS, endTS, &m, true, true))
		}
		data["containers"] = members
	}
	writeOK(w, data)
	return http.StatusOK, ""
}

func BuildOpenAPISpec() map[string]any {
	bearer := []map[string][]string{{"BearerAuth": {}}}
	return map[string]any{
		"openapi": "3.0.3",
		"info": map[string]string{
			"title":       "Docker Cost Tracker External API",
			"version":     "1.0.0",
			"description": "Read-only REST API for retrieving Docker container resource usage, historical analytics, and hosting costs (in INR).",
		},
		"servers": []map[string]string{{"url": "/api/v1"}},
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"BearerAuth": map[string]string{"type": "http", "scheme": "bearer"},
			},
		},
		"paths": map[string]any{
			"/server/overview":                 map[string]any{"get": map[string]any{"summary": "Server hardware, container counts, and estimated monthly expense", "security": bearer}},
			"/containers":                      map[string]any{"get": map[string]any{"summary": "List containers with filters and pagination", "security": bearer}},
			"/containers/{container_id}":       map[string]any{"get": map[string]any{"summary": "Detailed container info, restarts, and lifetime cost", "security": bearer}},
			"/containers/{container_id}/usage": map[string]any{"get": map[string]any{"summary": "Historical CPU, RAM, network, storage usage", "security": bearer}},
			"/containers/{container_id}/cost":  map[string]any{"get": map[string]any{"summary": "Container cost breakdown over date range", "security": bearer}},
			"/costs":                           map[string]any{"get": map[string]any{"summary": "Combined cost for multiple containers", "security": bearer}},
			"/customers/{customer_id}/overview": map[string]any{"get": map[string]any{"summary": "Aggregated customer overview", "security": bearer}},
			"/customers/{customer_id}/cost":     map[string]any{"get": map[string]any{"summary": "Combined customer hosting cost", "security": bearer}},
		},
	}
}
