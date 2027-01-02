package server

import (
	"encoding/json"
	"html/template"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"server-cost-analyser/internal/api"
	"server-cost-analyser/internal/auth"
	"server-cost-analyser/internal/config"
	"server-cost-analyser/internal/cost"
	"server-cost-analyser/internal/db"
)

type Server struct {
	store     *db.Store
	cfg       config.Config
	templates map[string]*template.Template
	v1        *api.V1Handler

	dashMu      sync.Mutex
	dashCache   map[string]any
	dashCacheAt time.Time
	mtdCache    *cost.AllCostsResult
	mtdCacheAt  time.Time
}

type pageData struct {
	ActivePage string
	CSRFToken  string
	Error      string
	Container  *db.Container
}

func New(store *db.Store, cfg config.Config, templateDir string) (*Server, error) {
	tmpls := make(map[string]*template.Template)
	pages := []string{"dashboard.html", "calculator.html", "container.html", "settings.html", "api_management.html", "api_docs.html"}
	basePath := filepath.Join(templateDir, "base.html")
	for _, p := range pages {
		t, err := template.ParseFiles(basePath, filepath.Join(templateDir, p))
		if err != nil {
			return nil, err
		}
		tmpls[p] = t
	}
	loginTmpl, err := template.ParseFiles(filepath.Join(templateDir, "login.html"))
	if err != nil {
		return nil, err
	}
	tmpls["login.html"] = loginTmpl

	return &Server{
		store:     store,
		cfg:       cfg,
		templates: tmpls,
		v1:        api.NewV1(store, cfg),
	}, nil
}

func (s *Server) Handler(staticDir string) http.Handler {
	mux := http.NewServeMux()

	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir(staticDir))))
	mux.Handle("/api/v1/openapi.json", s.requireAdminAPI(s.handleOpenAPISpec))
	mux.Handle("/api/v1/", s.v1)

	mux.HandleFunc("/login", s.handleLogin)
	mux.HandleFunc("/logout", s.requireAdminMutation(s.handleLogout))

	mux.HandleFunc("/", s.handleIndexOrNotFound)
	mux.HandleFunc("/calculator", s.requireAdminPage(s.handleCalculatorPage))
	mux.HandleFunc("/settings", s.requireAdminPage(s.handleSettingsPage))
	mux.HandleFunc("/api-management", s.requireAdminPage(s.handleAPIManagementPage))
	mux.HandleFunc("/api-docs", s.requireAdminPage(s.handleAPIDocsPage))
	mux.HandleFunc("/container/", s.requireAdminPage(s.handleContainerPage))

	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/containers", s.requireAdminAPI(s.handleAPIContainers))
	mux.HandleFunc("/api/dashboard", s.requireAdminAPI(s.handleAPIDashboard))
	mux.HandleFunc("/api/calculate", s.requireAdminAPI(s.handleAPICalculate))
	mux.HandleFunc("/api/container/", s.requireAdminAPI(s.handleAPIContainerDetails))
	mux.HandleFunc("/api/settings", s.requireAdminAPI(s.handleAPISettings))
	mux.HandleFunc("/api/settings/reset", s.requireAdminMutation(s.handleAPISettingsReset))

	mux.HandleFunc("/api/admin/api-overview", s.requireAdminAPI(s.handleAdminOverview))
	mux.HandleFunc("/api/admin/api-keys", s.requireAdminAPI(s.handleAdminKeys))
	mux.HandleFunc("/api/admin/api-keys/", s.requireAdminMutation(s.handleAdminKeyAction))
	mux.HandleFunc("/api/admin/api-logs", s.requireAdminAPI(s.handleAdminLogs))
	mux.HandleFunc("/api/admin/containers/", s.requireAdminMutation(s.handleAdminContainerMapping))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxRequestBytes)
		}
		mux.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) renderTemplate(w http.ResponseWriter, name string, data pageData) {
	t, ok := s.templates[name]
	if !ok {
		http.Error(w, "Template not found", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if name == "login.html" {
		_ = t.Execute(w, data)
		return
	}
	_ = t.ExecuteTemplate(w, "base.html", data)
}

func (s *Server) requireAdminPage(next func(http.ResponseWriter, *http.Request, *auth.SessionData)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := auth.GetValidSession(r, s.cfg)
		if !ok {
			http.Redirect(w, r, "/login?next="+r.URL.Path, http.StatusFound)
			return
		}
		next(w, r, sess)
	}
}

func (s *Server) requireAdminAPI(next func(http.ResponseWriter, *http.Request, *auth.SessionData)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := auth.GetValidSession(r, s.cfg)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Authentication required"})
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !auth.ValidateCSRF(r, sess) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Invalid or missing CSRF token"})
			return
		}
		next(w, r, sess)
	}
}

func (s *Server) requireAdminMutation(next func(http.ResponseWriter, *http.Request, *auth.SessionData)) http.HandlerFunc {
	return s.requireAdminAPI(next)
}

func (s *Server) handleIndexOrNotFound(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	s.requireAdminPage(func(w http.ResponseWriter, r *http.Request, sess *auth.SessionData) {
		s.renderTemplate(w, "dashboard.html", pageData{ActivePage: "dashboard", CSRFToken: sess.CSRFToken})
	})(w, r)
}

func (s *Server) handleCalculatorPage(w http.ResponseWriter, r *http.Request, sess *auth.SessionData) {
	s.renderTemplate(w, "calculator.html", pageData{ActivePage: "calculator", CSRFToken: sess.CSRFToken})
}

func (s *Server) handleSettingsPage(w http.ResponseWriter, r *http.Request, sess *auth.SessionData) {
	s.renderTemplate(w, "settings.html", pageData{ActivePage: "settings", CSRFToken: sess.CSRFToken})
}

func (s *Server) handleAPIManagementPage(w http.ResponseWriter, r *http.Request, sess *auth.SessionData) {
	s.renderTemplate(w, "api_management.html", pageData{ActivePage: "api_management", CSRFToken: sess.CSRFToken})
}

func (s *Server) handleAPIDocsPage(w http.ResponseWriter, r *http.Request, sess *auth.SessionData) {
	s.renderTemplate(w, "api_docs.html", pageData{ActivePage: "api_docs", CSRFToken: sess.CSRFToken})
}

func (s *Server) handleContainerPage(w http.ResponseWriter, r *http.Request, sess *auth.SessionData) {
	cid := strings.TrimPrefix(r.URL.Path, "/container/")
	c, _ := s.store.GetContainer(cid)
	if c == nil {
		w.WriteHeader(http.StatusNotFound)
	}
	s.renderTemplate(w, "container.html", pageData{ActivePage: "dashboard", CSRFToken: sess.CSRFToken, Container: c})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if _, ok := auth.GetValidSession(r, s.cfg); ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if r.Method == http.MethodGet {
		s.renderTemplate(w, "login.html", pageData{})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ip := auth.GetClientIP(r)
	allowed, retry := auth.CheckLoginRateLimit(s.store, ip)
	isJSON := strings.Contains(r.Header.Get("Content-Type"), "application/json")
	if !allowed {
		msg := "Too many failed login attempts. Try again in " + strconv.FormatInt(retry, 10) + "s."
		if isJSON {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": msg})
			return
		}
		w.WriteHeader(http.StatusTooManyRequests)
		s.renderTemplate(w, "login.html", pageData{Error: msg})
		return
	}

	var username, password string
	if isJSON {
		var body struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		username = body.Username
		password = body.Password
	} else {
		username = r.FormValue("username")
		password = r.FormValue("password")
	}

	if auth.AuthenticateAdmin(s.store, username, password) {
		auth.RecordAuthAttempt(s.store, ip, true)
		auth.SetSessionCookie(w, s.cfg, strings.TrimSpace(username))
		if isJSON {
			writeJSON(w, http.StatusOK, map[string]any{"success": true, "redirect": "/"})
			return
		}
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	auth.RecordAuthAttempt(s.store, ip, false)
	if isJSON {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Invalid username or password."})
		return
	}
	w.WriteHeader(http.StatusUnauthorized)
	s.renderTemplate(w, "login.html", pageData{Error: "Invalid username or password."})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, _ *auth.SessionData) {
	auth.ClearSessionCookie(w, s.cfg)
	http.Redirect(w, r, "/login", http.StatusFound)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if _, ok := auth.GetValidSession(r, s.cfg); !ok {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	hb, _ := s.store.GetLatestHeartbeat()
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "heartbeat": hb})
}

func (s *Server) handleOpenAPISpec(w http.ResponseWriter, _ *http.Request, _ *auth.SessionData) {
	writeJSON(w, http.StatusOK, api.BuildOpenAPISpec())
}

func (s *Server) handleAPIContainers(w http.ResponseWriter, _ *http.Request, _ *auth.SessionData) {
	list, _ := s.store.GetAllContainers()
	if list == nil {
		list = []db.Container{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"containers": list})
}

func (s *Server) handleAPIDashboard(w http.ResponseWriter, _ *http.Request, _ *auth.SessionData) {
	s.dashMu.Lock()
	defer s.dashMu.Unlock()
	if s.dashCache != nil && time.Since(s.dashCacheAt) < 30*time.Second {
		writeJSON(w, http.StatusOK, s.dashCache)
		return
	}

	nowTS := time.Now().Unix()
	tzName := s.store.GetTextSettings()["billing_timezone"]
	loc, err := time.LoadLocation(tzName)
	if err != nil || loc == nil {
		loc = time.UTC
	}
	nowLocal := time.Unix(nowTS, 0).In(loc)
	monthStart := time.Date(nowLocal.Year(), nowLocal.Month(), 1, 0, 0, 0, 0, loc).Unix()

	containers, _ := s.store.GetAllContainers()
	latestMap, _ := s.store.GetLatestMetricsMap()
	hb, _ := s.store.GetLatestHeartbeat()

	forecast, _ := cost.CalculateForecast(s.store, nowTS)
	var mtd *cost.AllCostsResult
	if s.mtdCache != nil && time.Since(s.mtdCacheAt) < 120*time.Second {
		mtd = s.mtdCache
	} else {
		mtd, _ = cost.CalculateAllContainersCost(s.store, monthStart, nowTS)
		s.mtdCache = mtd
		s.mtdCacheAt = time.Now()
	}

	rows := make([]map[string]any, 0, len(containers))
	var runningCount int
	var mostExp, leastExp map[string]any
	var mostVal, leastVal float64

	for _, c := range containers {
		if c.Status == "running" {
			runningCount++
		}
		latest := latestMap[c.ID]
		var estAct, estInf, estMo, sharePct float64
		if forecast != nil && c.Status != "deleted" {
			if fi, ok := forecast.Containers[c.ID]; ok {
				estAct = fi.ActualUsageCost
				estInf = fi.InfrastructureAllocation
				estMo = fi.TotalMonthlyCost
				sharePct = fi.ResourceSharePercent
			}
		}
		var mtdCost float64
		if mtd != nil {
			mtdCost = mtd.Containers[c.ID].TotalExpense
		}
		var cpuPtr, ramPtr *float64
		if c.Status == "running" && latest.CPUPercent != nil {
			v := math.Round(*latest.CPUPercent*100) / 100
			cpuPtr = &v
		}
		if c.Status == "running" && latest.MemoryBytes != nil {
			v := math.Round((float64(*latest.MemoryBytes)/cost.BytesPerGB)*1000) / 1000
			ramPtr = &v
		}
		row := map[string]any{
			"id":                        c.ID,
			"short_id":                  c.ShortID,
			"name":                      c.Name,
			"image":                     c.Image,
			"status":                    c.Status,
			"cpu_percent":               cpuPtr,
			"memory_gb":                 ramPtr,
			"actual_usage_cost":         estAct,
			"infrastructure_allocation": estInf,
			"estimated_monthly_cost":    estMo,
			"resource_share_percent":    sharePct,
			"mtd_cost":                  mtdCost,
		}
		rows = append(rows, row)
		if c.Status != "deleted" {
			if mostExp == nil || estMo > mostVal {
				mostExp = row
				mostVal = estMo
			}
			if leastExp == nil || estMo < leastVal {
				leastExp = row
				leastVal = estMo
			}
		}
	}

	var totalActualMTD, totalInfraMTD, allocInfraMTD, unallocMTD, totalMTD float64
	var estActual, estInfra, estAlloc, estMonthly, estUnalloc float64
	var provisional bool
	if mtd != nil {
		totalActualMTD = mtd.TotalActualUsageExpense
		totalInfraMTD = mtd.TotalInfrastructureExpense
		allocInfraMTD = mtd.AllocatedInfrastructure
		unallocMTD = mtd.UnallocatedExpense
		totalMTD = mtd.TotalServerExpense
	}
	if forecast != nil {
		estActual = forecast.EstimatedActualUsage
		estInfra = forecast.EstimatedInfrastructure
		estAlloc = forecast.EstimatedAllocated
		estMonthly = forecast.EstimatedMonthlyExpense
		estUnalloc = forecast.EstimatedUnallocated
		provisional = forecast.Provisional
	}
	payload := map[string]any{
		"total_containers":             len(containers),
		"running_containers":           runningCount,
		"total_actual_usage_mtd":       totalActualMTD,
		"total_infrastructure_mtd":     totalInfraMTD,
		"allocated_infrastructure_mtd": allocInfraMTD,
		"unallocated_expense_mtd":      unallocMTD,
		"total_server_expense_mtd":     totalMTD,
		"estimated_actual_usage":       estActual,
		"estimated_infrastructure":     estInfra,
		"estimated_allocated":          estAlloc,
		"estimated_monthly_expense":    estMonthly,
		"estimated_unallocated":        estUnalloc,
		"provisional":                  provisional,
		"most_expensive":               mostExp,
		"least_expensive":              leastExp,
		"containers":                   rows,
		"heartbeat":                    hb,
	}
	s.dashCache = payload
	s.dashCacheAt = time.Now()
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) handleAPICalculate(w http.ResponseWriter, r *http.Request, _ *auth.SessionData) {
	q := r.URL.Query()
	rawIDs := strings.TrimSpace(q.Get("container_ids"))
	singleID := strings.TrimSpace(q.Get("container_id"))
	var reqIDs []string
	if rawIDs != "" {
		for _, p := range strings.Split(rawIDs, ",") {
			if t := strings.TrimSpace(p); t != "" {
				reqIDs = append(reqIDs, t)
			}
		}
	}
	if singleID != "" {
		reqIDs = append(reqIDs, singleID)
	}
	if len(reqIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "At least one container_id is required"})
		return
	}
	var resolved []db.Container
	var resolvedIDs []string
	for _, id := range reqIDs {
		if c, err := s.store.GetContainer(id); err == nil && c != nil {
			resolved = append(resolved, *c)
			resolvedIDs = append(resolvedIDs, c.ID)
		}
	}
	if len(resolved) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "No matching containers found"})
		return
	}
	nowTS := time.Now().Unix()
	startTS, err1 := strconv.ParseInt(q.Get("start"), 10, 64)
	if err1 != nil || q.Get("start") == "" {
		startTS = nowTS - 86400
	}
	endTS, err2 := strconv.ParseInt(q.Get("end"), 10, 64)
	if err2 != nil || q.Get("end") == "" {
		endTS = nowTS
	}
	if endTS <= startTS {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "End date must be after start date"})
		return
	}
	res, err := cost.CalculateGroupContainersCost(s.store, resolvedIDs, startTS, endTS)
	if err != nil || res == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Unable to calculate cost"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"container":  resolved[0],
		"containers": resolved,
		"result":     res,
	})
}

func (s *Server) handleAPIContainerDetails(w http.ResponseWriter, r *http.Request, _ *auth.SessionData) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/container/")
	cid := strings.TrimSuffix(rest, "/details")
	c, err := s.store.GetContainer(cid)
	if err != nil || c == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Container not found"})
		return
	}
	nowTS := time.Now().Unix()
	q := r.URL.Query()
	startTS, err1 := strconv.ParseInt(q.Get("start"), 10, 64)
	if err1 != nil || q.Get("start") == "" {
		startTS = nowTS - 86400
	}
	endTS, err2 := strconv.ParseInt(q.Get("end"), 10, 64)
	if err2 != nil || q.Get("end") == "" {
		endTS = nowTS
	}
	if endTS <= startTS {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "End date must be after start date"})
		return
	}

	rangeCost, _ := cost.CalculateContainerCost(s.store, c.ID, startTS, endTS)
	lifetimeCost, _ := cost.CalculateContainerCost(s.store, c.ID, c.FirstSeen, nowTS)
	chartMetrics, _ := s.store.GetContainerMetricsSampled(c.ID, startTS, endTS, 300)
	latestMap, _ := s.store.GetLatestMetricsMap()
	latest, hasLatest := latestMap[c.ID]
	events, _ := s.store.GetContainerEvents(c.ID, &startTS, &endTS, 50)
	costSeries := cost.CalculateCostTimeseries(s.store, c.ID, startTS, endTS)

	ts := make([]map[string]any, 0, len(chartMetrics))
	for i, m := range chartMetrics {
		var rxKbps, txKbps float64
		if i > 0 {
			prev := chartMetrics[i-1]
			dt := m.Timestamp - prev.Timestamp
			sameBoot := m.StartedAt != nil && prev.StartedAt != nil && *m.StartedAt == *prev.StartedAt
			if dt > 0 && sameBoot {
				if m.NetRXBytes >= prev.NetRXBytes {
					rxKbps = math.Round((float64(m.NetRXBytes-prev.NetRXBytes)/1024.0)/float64(dt)*100) / 100
				}
				if m.NetTXBytes >= prev.NetTXBytes {
					txKbps = math.Round((float64(m.NetTXBytes-prev.NetTXBytes)/1024.0)/float64(dt)*100) / 100
				}
			}
		}
		var cpuP, ramMB float64
		if m.CPUPercent != nil {
			cpuP = math.Round(*m.CPUPercent*100) / 100
		}
		if m.MemoryBytes != nil {
			ramMB = math.Round((float64(*m.MemoryBytes)/(1024*1024))*100) / 100
		}
		ts = append(ts, map[string]any{
			"timestamp":   m.Timestamp,
			"status":      m.Status,
			"cpu_percent": cpuP,
			"ram_mb":      ramMB,
			"net_rx_kbps": rxKbps,
			"net_tx_kbps": txKbps,
			"storage_gb":  math.Round((float64(m.StorageBytes)/cost.BytesPerGB)*10000) / 10000,
		})
	}

	var latestPtr *db.Metric
	if hasLatest {
		latestPtr = &latest
	}
	if events == nil {
		events = []db.ContainerEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"container":     c,
		"latest":        latestPtr,
		"range_cost":    rangeCost,
		"lifetime_cost": lifetimeCost,
		"timeseries":    ts,
		"cost_series":   costSeries,
		"events":        events,
	})
}

func (s *Server) handleAPISettings(w http.ResponseWriter, r *http.Request, _ *auth.SessionData) {
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]any{
			"settings":      s.store.GetSettings(),
			"text_settings": s.store.GetTextSettings(),
			"labels":        config.SettingLabels,
			"defaults":      config.DefaultSettings,
		})
		return
	}
	var raw map[string]any
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON payload"})
		return
	}
	cleaned := map[string]float64{}
	cleanedText := map[string]string{}
	for k, v := range raw {
		if _, ok := config.DefaultTextSettings[k]; ok {
			if str, ok := v.(string); ok {
				cleanedText[k] = strings.TrimSpace(str)
			}
			continue
		}
		if _, ok := config.DefaultSettings[k]; !ok {
			continue
		}
		num, ok := v.(float64)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid numeric value for " + k})
			return
		}
		if num < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": k + " cannot be negative"})
			return
		}
		if k == "poll_interval_seconds" && (num < 10 || num > 300) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "poll_interval_seconds must be between 10 and 300"})
			return
		}
		cleaned[k] = num
	}
	updated := s.store.UpdateSettings(cleaned)
	updatedText := s.store.UpdateTextSettings(cleanedText)
	s.dashMu.Lock()
	s.dashCache = nil
	s.mtdCache = nil
	s.dashMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"settings": updated, "text_settings": updatedText, "message": "Settings saved"})
}

func (s *Server) handleAPISettingsReset(w http.ResponseWriter, _ *http.Request, _ *auth.SessionData) {
	updated := s.store.ResetSettings()
	updatedText := s.store.UpdateTextSettings(config.DefaultTextSettings)
	s.dashMu.Lock()
	s.dashCache = nil
	s.mtdCache = nil
	s.dashMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"settings": updated, "text_settings": updatedText, "message": "Settings reset to defaults"})
}

// -------------------- Admin API Management --------------------

func (s *Server) handleAdminOverview(w http.ResponseWriter, _ *http.Request, _ *auth.SessionData) {
	writeJSON(w, http.StatusOK, s.store.GetAPIOverviewStats())
}

func (s *Server) handleAdminKeys(w http.ResponseWriter, r *http.Request, _ *auth.SessionData) {
	if r.Method == http.MethodGet {
		keys, _ := s.store.ListAPIKeys()
		if keys == nil {
			keys = []db.APIKey{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
		return
	}
	var payload struct {
		Name            string  `json:"name"`
		Description     *string `json:"description"`
		Permissions     string  `json:"permissions"`
		CustomerScope   *string `json:"customer_scope"`
		RateLimitPerMin int     `json:"rate_limit_per_min"`
		ExpiresInDays   int     `json:"expires_in_days"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}
	if strings.TrimSpace(payload.Name) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "API key name is required"})
		return
	}
	if payload.Permissions == "" {
		payload.Permissions = "read"
	}
	if payload.RateLimitPerMin < 1 {
		payload.RateLimitPerMin = 60
	} else if payload.RateLimitPerMin > 10000 {
		payload.RateLimitPerMin = 10000
	}
	var expPtr *int64
	if payload.ExpiresInDays > 0 {
		v := time.Now().Unix() + int64(payload.ExpiresInDays)*86400
		expPtr = &v
	}
	rawKey, keyID, keyHash := api.GenerateAPIKey()
	rec, err := s.store.CreateAPIKey(keyID, keyHash, payload.Name, payload.Description, payload.Permissions, payload.CustomerScope, payload.RateLimitPerMin, expPtr)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to create API key"})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"key": rec, "raw_key": rawKey})
}

func (s *Server) handleAdminKeyAction(w http.ResponseWriter, r *http.Request, _ *auth.SessionData) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/admin/api-keys/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 1 && r.Method == http.MethodDelete {
		if !s.store.DeleteAPIKey(parts[0]) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "API key not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "key_id": parts[0]})
		return
	}
	if len(parts) == 2 && parts[1] == "toggle" && r.Method == http.MethodPost {
		var body struct {
			IsActive bool `json:"is_active"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if !s.store.SetAPIKeyActive(parts[0], body.IsActive) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "API key not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "key_id": parts[0], "is_active": body.IsActive})
		return
	}
	if len(parts) == 2 && parts[1] == "regenerate" && r.Method == http.MethodPost {
		_, _, newHash := api.GenerateAPIKey()
		rawKey, _, newHash2 := api.GenerateAPIKey()
		_ = newHash
		if !s.store.UpdateAPIKeyHash(parts[0], newHash2) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "API key not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "key_id": parts[0], "raw_key": rawKey})
		return
	}
	http.NotFound(w, r)
}

func (s *Server) handleAdminLogs(w http.ResponseWriter, r *http.Request, _ *auth.SessionData) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit < 1 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}
	logs, _ := s.store.GetAPILogs(limit)
	if logs == nil {
		logs = []db.APILog{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"logs": logs})
}

func (s *Server) handleAdminContainerMapping(w http.ResponseWriter, r *http.Request, _ *auth.SessionData) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/admin/containers/")
	cid := strings.TrimSuffix(rest, "/mapping")
	var payload struct {
		CustomerID        *string `json:"customer_id"`
		HostingAccountID  *string `json:"hosting_account_id"`
		ApplicationName   *string `json:"application_name"`
		ServiceIdentifier *string `json:"service_identifier"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}
	updated, err := s.store.UpdateContainerMapping(cid, payload.CustomerID, payload.HostingAccountID, payload.ApplicationName, payload.ServiceIdentifier)
	if err != nil || updated == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Container not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "container": updated})
}
