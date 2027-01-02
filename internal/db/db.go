package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
	"server-cost-analyser/internal/config"
)

type Store struct {
	DB *sql.DB
}

type Container struct {
	ID                string  `json:"id"`
	ShortID           string  `json:"short_id"`
	Name              string  `json:"name"`
	Image             string  `json:"image"`
	Status            string  `json:"status"`
	CreatedAt         *int64  `json:"created_at"`
	StartedAt         *string `json:"started_at"`
	RestartCount      int     `json:"restart_count"`
	FirstSeen         int64   `json:"first_seen"`
	LastSeen          int64   `json:"last_seen"`
	DeletedAt         *int64  `json:"deleted_at"`
	CustomerID        *string `json:"customer_id"`
	HostingAccountID  *string `json:"hosting_account_id"`
	ApplicationName   *string `json:"application_name"`
	ServiceIdentifier *string `json:"service_identifier"`
	WorkloadKey       *string `json:"workload_key"`
	FinishedAt        *string `json:"finished_at"`
}

type Metric struct {
	ID               int64    `json:"id"`
	ContainerID      string   `json:"container_id"`
	Timestamp        int64    `json:"timestamp"`
	Status           string   `json:"status"`
	StartedAt        *string  `json:"started_at"`
	FinishedAt       *string  `json:"finished_at"`
	RestartCount     int      `json:"restart_count"`
	CPUPercent       *float64 `json:"cpu_percent"`
	CPUTotalNS       *int64   `json:"cpu_total_ns"`
	MemoryBytes      *int64   `json:"memory_bytes"`
	MemoryLimitBytes *int64   `json:"memory_limit_bytes"`
	NetRXBytes       int64    `json:"net_rx_bytes"`
	NetTXBytes       int64    `json:"net_tx_bytes"`
	BlkReadBytes     int64    `json:"blk_read_bytes"`
	BlkWriteBytes    int64    `json:"blk_write_bytes"`
	StorageBytes     int64    `json:"storage_bytes"`
	WritableBytes    int64    `json:"writable_bytes"`
	VolumeBytes      int64    `json:"volume_bytes"`
	UptimeSeconds    int64    `json:"uptime_seconds"`
	InterfacesJSON   *string  `json:"interfaces_json,omitempty"`
	StorageUnknown   int      `json:"storage_unknown"`
}

type ContainerEvent struct {
	ID          int64   `json:"id"`
	ContainerID string  `json:"container_id"`
	Timestamp   int64   `json:"timestamp"`
	EventType   string  `json:"event_type"`
	Details     *string `json:"details"`
}

type Heartbeat struct {
	ID               int64   `json:"id"`
	Timestamp        int64   `json:"timestamp"`
	ContainersPolled int     `json:"containers_polled"`
	Status           string  `json:"status"`
	Message          *string `json:"message"`
}

type APIKey struct {
	ID              int64   `json:"id"`
	KeyID           string  `json:"key_id"`
	KeyHash         string  `json:"-"`
	Name            string  `json:"name"`
	Description     *string `json:"description"`
	Permissions     string  `json:"permissions"`
	CustomerScope   *string `json:"customer_scope"`
	RateLimitPerMin int     `json:"rate_limit_per_min"`
	IsActive        int     `json:"is_active"`
	ExpiresAt       *int64  `json:"expires_at"`
	CreatedAt       int64   `json:"created_at"`
	LastUsedAt      *int64  `json:"last_used_at"`
}

type APILog struct {
	ID             int64   `json:"id"`
	Timestamp      int64   `json:"timestamp"`
	KeyID          *string `json:"key_id"`
	Method         string  `json:"method"`
	Endpoint       string  `json:"endpoint"`
	StatusCode     int     `json:"status_code"`
	ResponseTimeMs float64 `json:"response_time_ms"`
	IPAddress      *string `json:"ip_address"`
	ErrorMessage   *string `json:"error_message"`
}

type RollupSummary struct {
	SampleCount        int
	MonitoredSeconds   int64
	GapSeconds         int64
	GapCount           int
	RuntimeSeconds     int64
	CPUNSTotal         int64
	CPUNSRecovered     int64
	PeakCPUPercent     float64
	RAMByteSeconds     float64
	NetRXBytes         int64
	NetTXBytes         int64
	NetRXRecovered     int64
	NetTXRecovered     int64
	BlkReadBytes       int64
	BlkWriteBytes      int64
	StorageByteSeconds float64
	StorageSeconds     int64
	CounterResets      int
}

func Open(dbPath string) (*Store, error) {
	dir := filepath.Dir(dbPath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(10000)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-8000)", dbPath)
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(4)
	sqlDB.SetMaxIdleConns(2)

	s := &Store{DB: sqlDB}
	if err := s.initSchema(); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.DB.Close()
}

func (s *Store) initSchema() error {
	schema := `
	CREATE TABLE IF NOT EXISTS settings (
		key TEXT PRIMARY KEY,
		value REAL NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE TABLE IF NOT EXISTS settings_text (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE TABLE IF NOT EXISTS host_capacity (
		key TEXT PRIMARY KEY,
		value REAL NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE TABLE IF NOT EXISTS settings_history (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		effective_from INTEGER NOT NULL,
		settings_json TEXT NOT NULL,
		text_settings_json TEXT NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_settings_history_ts ON settings_history (effective_from);
	CREATE TABLE IF NOT EXISTS containers (
		id TEXT PRIMARY KEY,
		short_id TEXT NOT NULL,
		name TEXT NOT NULL,
		image TEXT,
		status TEXT NOT NULL,
		created_at INTEGER,
		started_at TEXT,
		restart_count INTEGER NOT NULL DEFAULT 0,
		first_seen INTEGER NOT NULL,
		last_seen INTEGER NOT NULL,
		deleted_at INTEGER
	);
	CREATE TABLE IF NOT EXISTS metrics (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		container_id TEXT NOT NULL,
		timestamp INTEGER NOT NULL,
		status TEXT NOT NULL,
		started_at TEXT,
		restart_count INTEGER NOT NULL DEFAULT 0,
		cpu_percent REAL,
		cpu_total_ns INTEGER,
		memory_bytes INTEGER,
		memory_limit_bytes INTEGER,
		net_rx_bytes INTEGER,
		net_tx_bytes INTEGER,
		blk_read_bytes INTEGER,
		blk_write_bytes INTEGER,
		storage_bytes INTEGER,
		writable_bytes INTEGER,
		volume_bytes INTEGER,
		uptime_seconds INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX IF NOT EXISTS idx_metrics_container_ts ON metrics (container_id, timestamp);
	CREATE INDEX IF NOT EXISTS idx_metrics_ts ON metrics (timestamp);

	CREATE TABLE IF NOT EXISTS container_events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		container_id TEXT NOT NULL,
		timestamp INTEGER NOT NULL,
		event_type TEXT NOT NULL,
		details TEXT
	);
	CREATE INDEX IF NOT EXISTS idx_events_container_ts ON container_events (container_id, timestamp);

	CREATE TABLE IF NOT EXISTS monitor_heartbeats (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp INTEGER NOT NULL,
		containers_polled INTEGER NOT NULL DEFAULT 0,
		status TEXT NOT NULL DEFAULT 'ok',
		message TEXT
	);
	CREATE INDEX IF NOT EXISTS idx_heartbeats_ts ON monitor_heartbeats (timestamp);

	CREATE TABLE IF NOT EXISTS admin_users (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT UNIQUE NOT NULL,
		password_hash TEXT NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE TABLE IF NOT EXISTS auth_attempts (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		ip_address TEXT NOT NULL,
		timestamp INTEGER NOT NULL,
		success INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX IF NOT EXISTS idx_auth_attempts_ip_ts ON auth_attempts (ip_address, timestamp);

	CREATE TABLE IF NOT EXISTS api_keys (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		key_id TEXT UNIQUE NOT NULL,
		key_hash TEXT UNIQUE NOT NULL,
		name TEXT NOT NULL,
		description TEXT,
		permissions TEXT NOT NULL DEFAULT 'read',
		customer_scope TEXT,
		rate_limit_per_min INTEGER NOT NULL DEFAULT 60,
		is_active INTEGER NOT NULL DEFAULT 1,
		expires_at INTEGER,
		created_at INTEGER NOT NULL,
		last_used_at INTEGER
	);
	CREATE INDEX IF NOT EXISTS idx_api_keys_hash ON api_keys (key_hash);

	CREATE TABLE IF NOT EXISTS api_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp INTEGER NOT NULL,
		key_id TEXT,
		method TEXT NOT NULL,
		endpoint TEXT NOT NULL,
		status_code INTEGER NOT NULL,
		response_time_ms REAL NOT NULL,
		ip_address TEXT,
		error_message TEXT
	);
	CREATE INDEX IF NOT EXISTS idx_api_logs_ts ON api_logs (timestamp);
	CREATE INDEX IF NOT EXISTS idx_api_logs_key ON api_logs (key_id, timestamp);

	CREATE TABLE IF NOT EXISTS hourly_rollups (
		container_id TEXT NOT NULL,
		hour_ts INTEGER NOT NULL,
		sample_count INTEGER NOT NULL DEFAULT 0,
		monitored_seconds INTEGER NOT NULL DEFAULT 0,
		gap_seconds INTEGER NOT NULL DEFAULT 0,
		gap_count INTEGER NOT NULL DEFAULT 0,
		runtime_seconds INTEGER NOT NULL DEFAULT 0,
		cpu_ns_total INTEGER NOT NULL DEFAULT 0,
		peak_cpu_percent REAL NOT NULL DEFAULT 0.0,
		ram_byte_seconds REAL NOT NULL DEFAULT 0.0,
		net_rx_bytes INTEGER NOT NULL DEFAULT 0,
		net_tx_bytes INTEGER NOT NULL DEFAULT 0,
		blk_read_bytes INTEGER NOT NULL DEFAULT 0,
		blk_write_bytes INTEGER NOT NULL DEFAULT 0,
		storage_byte_seconds REAL NOT NULL DEFAULT 0.0,
		storage_seconds INTEGER NOT NULL DEFAULT 0,
		counter_resets INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (container_id, hour_ts)
	);
	CREATE INDEX IF NOT EXISTS idx_rollups_hour ON hourly_rollups (hour_ts);
	`
	if _, err := s.DB.Exec(schema); err != nil {
		return err
	}

	// Safe non-destructive column migrations on containers
	rows, err := s.DB.Query("PRAGMA table_info(containers)")
	if err != nil {
		return err
	}
	existingCols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil {
			existingCols[name] = true
		}
	}
	_ = rows.Close()

	for _, col := range []string{"customer_id", "hosting_account_id", "application_name", "service_identifier", "workload_key", "finished_at"} {
		if !existingCols[col] {
			if _, err := s.DB.Exec(fmt.Sprintf("ALTER TABLE containers ADD COLUMN %s TEXT;", col)); err != nil {
				return err
			}
		}
	}
	_, _ = s.DB.Exec("CREATE INDEX IF NOT EXISTS idx_containers_customer ON containers (customer_id);")
	_, _ = s.DB.Exec("CREATE INDEX IF NOT EXISTS idx_containers_app ON containers (application_name);")
	_, _ = s.DB.Exec("CREATE INDEX IF NOT EXISTS idx_containers_workload ON containers (workload_key);")

	// Safe column migrations on metrics and hourly_rollups
	mCols := map[string]bool{}
	if mr, err := s.DB.Query("PRAGMA table_info(metrics)"); err == nil {
		for mr.Next() {
			var cid, nn, pk int
			var name, ct string
			var df sql.NullString
			if mr.Scan(&cid, &name, &ct, &nn, &df, &pk) == nil {
				mCols[name] = true
			}
		}
		_ = mr.Close()
	}
	if !mCols["finished_at"] {
		_, _ = s.DB.Exec("ALTER TABLE metrics ADD COLUMN finished_at TEXT;")
	}
	if !mCols["interfaces_json"] {
		_, _ = s.DB.Exec("ALTER TABLE metrics ADD COLUMN interfaces_json TEXT;")
	}
	if !mCols["storage_unknown"] {
		_, _ = s.DB.Exec("ALTER TABLE metrics ADD COLUMN storage_unknown INTEGER NOT NULL DEFAULT 0;")
	}

	rCols := map[string]bool{}
	if rr, err := s.DB.Query("PRAGMA table_info(hourly_rollups)"); err == nil {
		for rr.Next() {
			var cid, nn, pk int
			var name, ct string
			var df sql.NullString
			if rr.Scan(&cid, &name, &ct, &nn, &df, &pk) == nil {
				rCols[name] = true
			}
		}
		_ = rr.Close()
	}
	for _, rc := range []string{"cpu_ns_recovered", "net_rx_recovered", "net_tx_recovered"} {
		if !rCols[rc] {
			_, _ = s.DB.Exec(fmt.Sprintf("ALTER TABLE hourly_rollups ADD COLUMN %s INTEGER NOT NULL DEFAULT 0;", rc))
		}
	}

	now := time.Now().Unix()
	for k, v := range config.DefaultSettings {
		_, _ = s.DB.Exec("INSERT OR IGNORE INTO settings (key, value, updated_at) VALUES (?, ?, ?)", k, v, now)
	}
	for k, v := range config.DefaultTextSettings {
		_, _ = s.DB.Exec("INSERT OR IGNORE INTO settings_text (key, value, updated_at) VALUES (?, ?, ?)", k, v, now)
	}

	// Ensure at least one initial settings snapshot exists in settings_history
	var histCnt int
	if err := s.DB.QueryRow("SELECT COUNT(*) FROM settings_history").Scan(&histCnt); err == nil && histCnt == 0 {
		s.RecordSettingsSnapshot(now)
	}

	_ = s.ConsolidateDuplicateNames()
	_ = s.BackfillHourlyRollupsIfEmpty()
	return nil
}

func nullStrPtr(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	v := ns.String
	return &v
}

func nullIntPtr(ni sql.NullInt64) *int64 {
	if !ni.Valid {
		return nil
	}
	v := ni.Int64
	return &v
}

func nullFloatPtr(nf sql.NullFloat64) *float64 {
	if !nf.Valid {
		return nil
	}
	v := nf.Float64
	return &v
}

func scanContainer(scanner interface{ Scan(...any) error }) (Container, error) {
	var c Container
	var img, startedAt, finishedAt, custID, acctID, appName, svcID, wkKey sql.NullString
	var createdAt, deletedAt sql.NullInt64
	err := scanner.Scan(
		&c.ID, &c.ShortID, &c.Name, &img, &c.Status, &createdAt, &startedAt,
		&c.RestartCount, &c.FirstSeen, &c.LastSeen, &deletedAt,
		&custID, &acctID, &appName, &svcID, &wkKey, &finishedAt,
	)
	if err != nil {
		return c, err
	}
	c.Image = img.String
	c.CreatedAt = nullIntPtr(createdAt)
	c.StartedAt = nullStrPtr(startedAt)
	c.FinishedAt = nullStrPtr(finishedAt)
	c.DeletedAt = nullIntPtr(deletedAt)
	c.CustomerID = nullStrPtr(custID)
	c.HostingAccountID = nullStrPtr(acctID)
	c.ApplicationName = nullStrPtr(appName)
	c.ServiceIdentifier = nullStrPtr(svcID)
	c.WorkloadKey = nullStrPtr(wkKey)
	return c, nil
}

const containerCols = `id, short_id, name, image, status, created_at, started_at, restart_count, first_seen, last_seen, deleted_at, customer_id, hosting_account_id, application_name, service_identifier, workload_key, finished_at`

func (s *Store) GetSettings() map[string]float64 {
	out := make(map[string]float64, len(config.DefaultSettings))
	for k, v := range config.DefaultSettings {
		out[k] = v
	}
	rows, err := s.DB.Query("SELECT key, value FROM settings")
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var v float64
		if err := rows.Scan(&k, &v); err == nil {
			out[k] = v
		}
	}
	return out
}

func (s *Store) UpdateSettings(updates map[string]float64) map[string]float64 {
	now := time.Now().Unix()
	tx, err := s.DB.Begin()
	if err == nil {
		for k, v := range updates {
			if _, ok := config.DefaultSettings[k]; ok {
				_, _ = tx.Exec(
					`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
					 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
					k, v, now,
				)
			}
		}
		_ = tx.Commit()
	}
	s.RecordSettingsSnapshot(now)
	return s.GetSettings()
}

func (s *Store) RecordSettingsSnapshot(ts int64) {
	numJSON, _ := json.Marshal(s.GetSettings())
	txtJSON, _ := json.Marshal(s.GetTextSettings())
	_, _ = s.DB.Exec(
		"INSERT INTO settings_history (effective_from, settings_json, text_settings_json) VALUES (?, ?, ?)",
		ts, string(numJSON), string(txtJSON),
	)
}

func (s *Store) GetSettingsAt(ts int64) (map[string]float64, map[string]string, bool) {
	var numStr, txtStr string
	err := s.DB.QueryRow(
		"SELECT settings_json, text_settings_json FROM settings_history WHERE effective_from <= ? ORDER BY effective_from DESC, id DESC LIMIT 1",
		ts,
	).Scan(&numStr, &txtStr)
	if err != nil {
		return s.GetSettings(), s.GetTextSettings(), false
	}
	numMap := s.GetSettings()
	txtMap := s.GetTextSettings()
	_ = json.Unmarshal([]byte(numStr), &numMap)
	_ = json.Unmarshal([]byte(txtStr), &txtMap)
	return numMap, txtMap, true
}

func (s *Store) ResetSettings() map[string]float64 {
	return s.UpdateSettings(config.DefaultSettings)
}

func (s *Store) GetTextSettings() map[string]string {
	out := make(map[string]string, len(config.DefaultTextSettings))
	for k, v := range config.DefaultTextSettings {
		out[k] = v
	}
	rows, err := s.DB.Query("SELECT key, value FROM settings_text")
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) == nil {
			out[k] = v
		}
	}
	return out
}

func (s *Store) UpdateTextSettings(updates map[string]string) map[string]string {
	now := time.Now().Unix()
	tx, err := s.DB.Begin()
	if err == nil {
		for k, v := range updates {
			if _, ok := config.DefaultTextSettings[k]; ok {
				_, _ = tx.Exec(
					`INSERT INTO settings_text (key, value, updated_at) VALUES (?, ?, ?)
					 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
					k, strings.TrimSpace(v), now,
				)
			}
		}
		_ = tx.Commit()
	}
	s.RecordSettingsSnapshot(now)
	return s.GetTextSettings()
}

func (s *Store) SetHostCapacity(cpuCores, ramGiB, diskGiB float64) {
	now := time.Now().Unix()
	for k, v := range map[string]float64{"cpu": cpuCores, "ram": ramGiB, "disk": diskGiB} {
		if v > 0 {
			_, _ = s.DB.Exec(
				`INSERT INTO host_capacity (key, value, updated_at) VALUES (?, ?, ?)
				 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
				k, v, now,
			)
		}
	}
}

func (s *Store) GetHostCapacity() (cpuCores, ramGiB, diskGiB float64) {
	rows, err := s.DB.Query("SELECT key, value FROM host_capacity")
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var v float64
		if rows.Scan(&k, &v) == nil {
			switch k {
			case "cpu":
				cpuCores = v
			case "ram":
				ramGiB = v
			case "disk":
				diskGiB = v
			}
		}
	}
	return
}

func (s *Store) GetHeartbeatsInRange(startTS, endTS int64) ([]Heartbeat, error) {
	rows, err := s.DB.Query(
		"SELECT id, timestamp, containers_polled, status, message FROM monitor_heartbeats WHERE timestamp >= ? AND timestamp <= ? ORDER BY timestamp ASC",
		startTS, endTS,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Heartbeat
	for rows.Next() {
		var hb Heartbeat
		var msg sql.NullString
		if rows.Scan(&hb.ID, &hb.Timestamp, &hb.ContainersPolled, &hb.Status, &msg) == nil {
			hb.Message = nullStrPtr(msg)
			list = append(list, hb)
		}
	}
	return list, nil
}

func (s *Store) GetAllContainers() ([]Container, error) {
	q := fmt.Sprintf(`SELECT %s FROM containers ORDER BY
		CASE status
			WHEN 'running' THEN 0 WHEN 'restarting' THEN 1 WHEN 'paused' THEN 2
			WHEN 'exited' THEN 3 WHEN 'created' THEN 4 WHEN 'dead' THEN 5
			WHEN 'deleted' THEN 6 ELSE 7
		END, name ASC`, containerCols)
	rows, err := s.DB.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Container
	for rows.Next() {
		c, err := scanContainer(rows)
		if err == nil {
			list = append(list, c)
		}
	}
	return list, nil
}

func (s *Store) GetContainer(id string) (*Container, error) {
	q := fmt.Sprintf("SELECT %s FROM containers WHERE id = ?", containerCols)
	c, err := scanContainer(s.DB.QueryRow(q, id))
	if err == nil {
		return &c, nil
	}
	q2 := fmt.Sprintf("SELECT %s FROM containers WHERE short_id = ?", containerCols)
	c2, err := scanContainer(s.DB.QueryRow(q2, id))
	if err == nil {
		return &c2, nil
	}
	return nil, err
}

func (s *Store) GetContainersByCustomer(customerID string) ([]Container, error) {
	q := fmt.Sprintf("SELECT %s FROM containers WHERE customer_id = ? ORDER BY name ASC", containerCols)
	rows, err := s.DB.Query(q, customerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Container
	for rows.Next() {
		if c, err := scanContainer(rows); err == nil {
			list = append(list, c)
		}
	}
	return list, nil
}

func (s *Store) UpdateContainerMapping(id string, custID, acctID, appName, svcID *string) (*Container, error) {
	c, err := s.GetContainer(id)
	if err != nil {
		return nil, err
	}
	norm := func(p *string) any {
		if p == nil || strings.TrimSpace(*p) == "" {
			return nil
		}
		return strings.TrimSpace(*p)
	}
	_, err = s.DB.Exec(
		`UPDATE containers SET customer_id = ?, hosting_account_id = ?, application_name = ?, service_identifier = ? WHERE id = ?`,
		norm(custID), norm(acctID), norm(appName), norm(svcID), c.ID,
	)
	if err != nil {
		return nil, err
	}
	return s.GetContainer(c.ID)
}

func (s *Store) GetLatestMetricsMap() (map[string]Metric, error) {
	rows, err := s.DB.Query(`
		SELECT m.id, m.container_id, m.timestamp, m.status, m.started_at, m.finished_at, m.restart_count,
		       m.cpu_percent, m.cpu_total_ns, m.memory_bytes, m.memory_limit_bytes,
		       COALESCE(m.net_rx_bytes, 0), COALESCE(m.net_tx_bytes, 0),
		       COALESCE(m.blk_read_bytes, 0), COALESCE(m.blk_write_bytes, 0),
		       COALESCE(m.storage_bytes, 0), COALESCE(m.writable_bytes, 0),
		       COALESCE(m.volume_bytes, 0), COALESCE(m.uptime_seconds, 0),
		       m.interfaces_json, COALESCE(m.storage_unknown, 0)
		FROM metrics m
		INNER JOIN (SELECT MAX(id) AS max_id FROM metrics GROUP BY container_id) latest
		ON m.id = latest.max_id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]Metric)
	for rows.Next() {
		var m Metric
		var startedAt, finishedAt, ifJSON sql.NullString
		var cpuPct sql.NullFloat64
		var cpuNS, memB, memLim sql.NullInt64
		err := rows.Scan(
			&m.ID, &m.ContainerID, &m.Timestamp, &m.Status, &startedAt, &finishedAt, &m.RestartCount,
			&cpuPct, &cpuNS, &memB, &memLim, &m.NetRXBytes, &m.NetTXBytes,
			&m.BlkReadBytes, &m.BlkWriteBytes, &m.StorageBytes, &m.WritableBytes,
			&m.VolumeBytes, &m.UptimeSeconds, &ifJSON, &m.StorageUnknown,
		)
		if err == nil {
			m.StartedAt = nullStrPtr(startedAt)
			m.FinishedAt = nullStrPtr(finishedAt)
			m.InterfacesJSON = nullStrPtr(ifJSON)
			m.CPUPercent = nullFloatPtr(cpuPct)
			m.CPUTotalNS = nullIntPtr(cpuNS)
			m.MemoryBytes = nullIntPtr(memB)
			m.MemoryLimitBytes = nullIntPtr(memLim)
			out[m.ContainerID] = m
		}
	}
	return out, nil
}

func (s *Store) GetMetricsInRangeByContainer(startTS, endTS int64) (map[string][]Metric, error) {
	rows, err := s.DB.Query(`
		SELECT id, container_id, timestamp, status, started_at, finished_at, restart_count,
		       cpu_percent, cpu_total_ns, memory_bytes, memory_limit_bytes,
		       COALESCE(net_rx_bytes, 0), COALESCE(net_tx_bytes, 0),
		       COALESCE(blk_read_bytes, 0), COALESCE(blk_write_bytes, 0),
		       COALESCE(storage_bytes, 0), COALESCE(writable_bytes, 0),
		       COALESCE(volume_bytes, 0), COALESCE(uptime_seconds, 0),
		       interfaces_json, COALESCE(storage_unknown, 0)
		FROM metrics
		WHERE timestamp >= ? AND timestamp <= ?
		ORDER BY container_id ASC, timestamp ASC
	`, startTS, endTS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][]Metric)
	for rows.Next() {
		var m Metric
		var startedAt, finishedAt, ifJSON sql.NullString
		var cpuPct sql.NullFloat64
		var cpuNS, memB, memLim sql.NullInt64
		if err := rows.Scan(
			&m.ID, &m.ContainerID, &m.Timestamp, &m.Status, &startedAt, &finishedAt, &m.RestartCount,
			&cpuPct, &cpuNS, &memB, &memLim, &m.NetRXBytes, &m.NetTXBytes,
			&m.BlkReadBytes, &m.BlkWriteBytes, &m.StorageBytes, &m.WritableBytes,
			&m.VolumeBytes, &m.UptimeSeconds, &ifJSON, &m.StorageUnknown,
		); err == nil {
			m.StartedAt = nullStrPtr(startedAt)
			m.FinishedAt = nullStrPtr(finishedAt)
			m.InterfacesJSON = nullStrPtr(ifJSON)
			m.CPUPercent = nullFloatPtr(cpuPct)
			m.CPUTotalNS = nullIntPtr(cpuNS)
			m.MemoryBytes = nullIntPtr(memB)
			m.MemoryLimitBytes = nullIntPtr(memLim)
			out[m.ContainerID] = append(out[m.ContainerID], m)
		}
	}
	return out, nil
}

func (s *Store) GetContainerMetrics(cid string, startTS, endTS int64) ([]Metric, error) {
	rows, err := s.DB.Query(`
		SELECT id, container_id, timestamp, status, started_at, finished_at, restart_count,
		       cpu_percent, cpu_total_ns, memory_bytes, memory_limit_bytes,
		       COALESCE(net_rx_bytes, 0), COALESCE(net_tx_bytes, 0),
		       COALESCE(blk_read_bytes, 0), COALESCE(blk_write_bytes, 0),
		       COALESCE(storage_bytes, 0), COALESCE(writable_bytes, 0),
		       COALESCE(volume_bytes, 0), COALESCE(uptime_seconds, 0),
		       interfaces_json, COALESCE(storage_unknown, 0)
		FROM metrics
		WHERE container_id = ? AND timestamp >= ? AND timestamp <= ?
		ORDER BY timestamp ASC
	`, cid, startTS, endTS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Metric
	for rows.Next() {
		var m Metric
		var startedAt, finishedAt, ifJSON sql.NullString
		var cpuPct sql.NullFloat64
		var cpuNS, memB, memLim sql.NullInt64
		if err := rows.Scan(
			&m.ID, &m.ContainerID, &m.Timestamp, &m.Status, &startedAt, &finishedAt, &m.RestartCount,
			&cpuPct, &cpuNS, &memB, &memLim, &m.NetRXBytes, &m.NetTXBytes,
			&m.BlkReadBytes, &m.BlkWriteBytes, &m.StorageBytes, &m.WritableBytes,
			&m.VolumeBytes, &m.UptimeSeconds, &ifJSON, &m.StorageUnknown,
		); err == nil {
			m.StartedAt = nullStrPtr(startedAt)
			m.FinishedAt = nullStrPtr(finishedAt)
			m.InterfacesJSON = nullStrPtr(ifJSON)
			m.CPUPercent = nullFloatPtr(cpuPct)
			m.CPUTotalNS = nullIntPtr(cpuNS)
			m.MemoryBytes = nullIntPtr(memB)
			m.MemoryLimitBytes = nullIntPtr(memLim)
			list = append(list, m)
		}
	}
	return list, nil
}

func (s *Store) GetContainerMetricsSampled(cid string, startTS, endTS int64, maxPoints int) ([]Metric, error) {
	all, err := s.GetContainerMetrics(cid, startTS, endTS)
	if err != nil || len(all) <= maxPoints || maxPoints <= 0 {
		return all, err
	}
	stride := len(all) / maxPoints
	if stride <= 1 {
		return all, nil
	}
	sampled := make([]Metric, 0, maxPoints+1)
	for i := 0; i < len(all); i += stride {
		sampled = append(sampled, all[i])
	}
	if sampled[len(sampled)-1].Timestamp != all[len(all)-1].Timestamp {
		sampled = append(sampled, all[len(all)-1])
	}
	return sampled, nil
}

func (s *Store) GetContainerEvents(cid string, startTS, endTS *int64, limit int) ([]ContainerEvent, error) {
	clauses := []string{"container_id = ?"}
	args := []any{cid}
	if startTS != nil {
		clauses = append(clauses, "timestamp >= ?")
		args = append(args, *startTS)
	}
	if endTS != nil {
		clauses = append(clauses, "timestamp <= ?")
		args = append(args, *endTS)
	}
	args = append(args, limit)
	q := fmt.Sprintf("SELECT id, container_id, timestamp, event_type, details FROM container_events WHERE %s ORDER BY timestamp DESC LIMIT ?", strings.Join(clauses, " AND "))
	rows, err := s.DB.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []ContainerEvent
	for rows.Next() {
		var e ContainerEvent
		var det sql.NullString
		if err := rows.Scan(&e.ID, &e.ContainerID, &e.Timestamp, &e.EventType, &det); err == nil {
			e.Details = nullStrPtr(det)
			list = append(list, e)
		}
	}
	return list, nil
}

func (s *Store) GetLatestHeartbeat() (*Heartbeat, error) {
	var hb Heartbeat
	var msg sql.NullString
	err := s.DB.QueryRow("SELECT id, timestamp, containers_polled, status, message FROM monitor_heartbeats ORDER BY timestamp DESC LIMIT 1").
		Scan(&hb.ID, &hb.Timestamp, &hb.ContainersPolled, &hb.Status, &msg)
	if err != nil {
		return nil, err
	}
	hb.Message = nullStrPtr(msg)
	return &hb, nil
}

func (s *Store) GetHourlyRollupsSummary(startHourTS, endHourExcl int64) (map[string]RollupSummary, error) {
	out := make(map[string]RollupSummary)
	if endHourExcl <= startHourTS {
		return out, nil
	}
	rows, err := s.DB.Query(`
		SELECT container_id, SUM(sample_count), SUM(monitored_seconds), SUM(gap_seconds), SUM(gap_count),
		       SUM(runtime_seconds), SUM(cpu_ns_total), COALESCE(SUM(cpu_ns_recovered), 0), MAX(peak_cpu_percent), SUM(ram_byte_seconds),
		       SUM(net_rx_bytes), SUM(net_tx_bytes), COALESCE(SUM(net_rx_recovered), 0), COALESCE(SUM(net_tx_recovered), 0),
		       SUM(blk_read_bytes), SUM(blk_write_bytes),
		       SUM(storage_byte_seconds), SUM(storage_seconds), SUM(counter_resets)
		FROM hourly_rollups
		WHERE hour_ts >= ? AND hour_ts < ?
		GROUP BY container_id
	`, startHourTS, endHourExcl)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid string
		var r RollupSummary
		if err := rows.Scan(
			&cid, &r.SampleCount, &r.MonitoredSeconds, &r.GapSeconds, &r.GapCount,
			&r.RuntimeSeconds, &r.CPUNSTotal, &r.CPUNSRecovered, &r.PeakCPUPercent, &r.RAMByteSeconds,
			&r.NetRXBytes, &r.NetTXBytes, &r.NetRXRecovered, &r.NetTXRecovered,
			&r.BlkReadBytes, &r.BlkWriteBytes,
			&r.StorageByteSeconds, &r.StorageSeconds, &r.CounterResets,
		); err == nil {
			out[cid] = r
		}
	}
	return out, nil
}

func (s *Store) ConsolidateDuplicateNames() error {
	all, err := s.GetAllContainers()
	if err != nil {
		return err
	}
	byName := map[string][]Container{}
	for _, c := range all {
		byName[c.Name] = append(byName[c.Name], c)
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	for _, group := range byName {
		if len(group) <= 1 {
			continue
		}
		var live []Container
		for _, c := range group {
			if c.Status != "deleted" {
				live = append(live, c)
			}
		}
		if len(live) >= 2 {
			continue
		}
		primary := group[0]
		if len(live) == 1 {
			primary = live[0]
		}
		minFirstSeen := primary.FirstSeen
		var custID, acctID, appName, svcID *string
		for _, c := range group {
			if c.FirstSeen < minFirstSeen {
				minFirstSeen = c.FirstSeen
			}
			if custID == nil && c.CustomerID != nil {
				custID = c.CustomerID
			}
			if acctID == nil && c.HostingAccountID != nil {
				acctID = c.HostingAccountID
			}
			if appName == nil && c.ApplicationName != nil {
				appName = c.ApplicationName
			}
			if svcID == nil && c.ServiceIdentifier != nil {
				svcID = c.ServiceIdentifier
			}
		}
		for _, other := range group {
			if other.ID == primary.ID || other.Status != "deleted" {
				continue
			}
			_, _ = tx.Exec("UPDATE metrics SET container_id = ? WHERE container_id = ?", primary.ID, other.ID)
			_, _ = tx.Exec("UPDATE container_events SET container_id = ? WHERE container_id = ?", primary.ID, other.ID)
			_, _ = tx.Exec(`
				INSERT INTO hourly_rollups (
					container_id, hour_ts, sample_count, monitored_seconds, gap_seconds, gap_count,
					runtime_seconds, cpu_ns_total, peak_cpu_percent, ram_byte_seconds,
					net_rx_bytes, net_tx_bytes, blk_read_bytes, blk_write_bytes,
					storage_byte_seconds, storage_seconds, counter_resets
				)
				SELECT ?, hour_ts, sample_count, monitored_seconds, gap_seconds, gap_count,
				       runtime_seconds, cpu_ns_total, peak_cpu_percent, ram_byte_seconds,
				       net_rx_bytes, net_tx_bytes, blk_read_bytes, blk_write_bytes,
				       storage_byte_seconds, storage_seconds, counter_resets
				FROM hourly_rollups WHERE container_id = ?
				ON CONFLICT(container_id, hour_ts) DO UPDATE SET
					sample_count = hourly_rollups.sample_count + excluded.sample_count,
					monitored_seconds = hourly_rollups.monitored_seconds + excluded.monitored_seconds,
					gap_seconds = hourly_rollups.gap_seconds + excluded.gap_seconds,
					gap_count = hourly_rollups.gap_count + excluded.gap_count,
					runtime_seconds = hourly_rollups.runtime_seconds + excluded.runtime_seconds,
					cpu_ns_total = hourly_rollups.cpu_ns_total + excluded.cpu_ns_total,
					peak_cpu_percent = MAX(hourly_rollups.peak_cpu_percent, excluded.peak_cpu_percent),
					ram_byte_seconds = hourly_rollups.ram_byte_seconds + excluded.ram_byte_seconds,
					net_rx_bytes = hourly_rollups.net_rx_bytes + excluded.net_rx_bytes,
					net_tx_bytes = hourly_rollups.net_tx_bytes + excluded.net_tx_bytes,
					blk_read_bytes = hourly_rollups.blk_read_bytes + excluded.blk_read_bytes,
					blk_write_bytes = hourly_rollups.blk_write_bytes + excluded.blk_write_bytes,
					storage_byte_seconds = hourly_rollups.storage_byte_seconds + excluded.storage_byte_seconds,
					storage_seconds = hourly_rollups.storage_seconds + excluded.storage_seconds,
					counter_resets = hourly_rollups.counter_resets + excluded.counter_resets
			`, primary.ID, other.ID)
			_, _ = tx.Exec("DELETE FROM hourly_rollups WHERE container_id = ?", other.ID)
			_, _ = tx.Exec("DELETE FROM containers WHERE id = ?", other.ID)
		}
		_, _ = tx.Exec(`
			UPDATE containers SET first_seen = ?,
				customer_id = COALESCE(customer_id, ?),
				hosting_account_id = COALESCE(hosting_account_id, ?),
				application_name = COALESCE(application_name, ?),
				service_identifier = COALESCE(service_identifier, ?)
			WHERE id = ?`, minFirstSeen, custID, acctID, appName, svcID, primary.ID)
	}
	return tx.Commit()
}

func (s *Store) BackfillHourlyRollupsIfEmpty() error {
	var dummy int
	if err := s.DB.QueryRow("SELECT 1 FROM hourly_rollups LIMIT 1").Scan(&dummy); err == nil {
		return nil
	}
	if err := s.DB.QueryRow("SELECT 1 FROM metrics LIMIT 1").Scan(&dummy); err != nil {
		return nil
	}
	settings := s.GetSettings()
	maxGap := int64(settings["poll_interval_seconds"] * config.GapMultiplier)
	if maxGap < 120 {
		maxGap = 120
	}
	rows, err := s.DB.Query("SELECT DISTINCT container_id FROM metrics")
	if err != nil {
		return err
	}
	var cids []string
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err == nil {
			cids = append(cids, cid)
		}
	}
	_ = rows.Close()

	for _, cid := range cids {
		samples, err := s.GetContainerMetrics(cid, 0, time.Now().Unix()+86400)
		if err != nil || len(samples) == 0 {
			continue
		}
		buckets := map[int64]*RollupSummary{}
		for i, curr := range samples {
			hTS := (curr.Timestamp / 3600) * 3600
			b, ok := buckets[hTS]
			if !ok {
				b = &RollupSummary{}
				buckets[hTS] = b
			}
			b.SampleCount++
			if curr.Status == "running" && curr.CPUPercent != nil && *curr.CPUPercent > b.PeakCPUPercent {
				b.PeakCPUPercent = *curr.CPUPercent
			}
			if i == 0 {
				continue
			}
			prev := samples[i-1]
			dt := curr.Timestamp - prev.Timestamp
			if dt <= 0 {
				continue
			}
			if dt > maxGap {
				b.GapSeconds += dt
				b.GapCount++
				continue
			}
			b.MonitoredSeconds += dt
			if curr.Status != "deleted" {
				b.StorageByteSeconds += (float64(prev.StorageBytes+curr.StorageBytes) / 2.0) * float64(dt)
				b.StorageSeconds += dt
			}
			if curr.Status == "running" {
				b.RuntimeSeconds += dt
				sameBoot := prev.Status == "running" && prev.StartedAt != nil && curr.StartedAt != nil && *prev.StartedAt == *curr.StartedAt
				if curr.CPUTotalNS != nil {
					if sameBoot && prev.CPUTotalNS != nil && *curr.CPUTotalNS >= *prev.CPUTotalNS {
						b.CPUNSTotal += *curr.CPUTotalNS - *prev.CPUTotalNS
					} else {
						if sameBoot && prev.CPUTotalNS != nil && *curr.CPUTotalNS < *prev.CPUTotalNS {
							b.CounterResets++
						}
						b.CPUNSTotal += *curr.CPUTotalNS
					}
				}
				if curr.MemoryBytes != nil {
					avgM := float64(*curr.MemoryBytes)
					if prev.Status == "running" && prev.MemoryBytes != nil {
						avgM = (float64(*prev.MemoryBytes) + float64(*curr.MemoryBytes)) / 2.0
					}
					b.RAMByteSeconds += avgM * float64(dt)
				}
				delta := func(c, p int64) int64 {
					if sameBoot && c >= p {
						return c - p
					}
					return c
				}
				b.NetRXBytes += delta(curr.NetRXBytes, prev.NetRXBytes)
				b.NetTXBytes += delta(curr.NetTXBytes, prev.NetTXBytes)
				b.BlkReadBytes += delta(curr.BlkReadBytes, prev.BlkReadBytes)
				b.BlkWriteBytes += delta(curr.BlkWriteBytes, prev.BlkWriteBytes)
			}
		}
		tx, err := s.DB.Begin()
		if err == nil {
			for hTS, b := range buckets {
				_, _ = tx.Exec(`
					INSERT OR REPLACE INTO hourly_rollups (
						container_id, hour_ts, sample_count, monitored_seconds, gap_seconds, gap_count,
						runtime_seconds, cpu_ns_total, peak_cpu_percent, ram_byte_seconds,
						net_rx_bytes, net_tx_bytes, blk_read_bytes, blk_write_bytes,
						storage_byte_seconds, storage_seconds, counter_resets
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					cid, hTS, b.SampleCount, b.MonitoredSeconds, b.GapSeconds, b.GapCount,
					b.RuntimeSeconds, b.CPUNSTotal, b.PeakCPUPercent, b.RAMByteSeconds,
					b.NetRXBytes, b.NetTXBytes, b.BlkReadBytes, b.BlkWriteBytes,
					b.StorageByteSeconds, b.StorageSeconds, b.CounterResets,
				)
			}
			_ = tx.Commit()
		}
	}
	return nil
}

// -------------------- API Key & Log Helpers --------------------

func (s *Store) CreateAPIKey(keyID, keyHash, name string, desc *string, perms string, scope *string, rateLimit int, expiresAt *int64) (*APIKey, error) {
	now := time.Now().Unix()
	var dAny, sAny any
	if desc != nil && strings.TrimSpace(*desc) != "" {
		dAny = strings.TrimSpace(*desc)
	}
	if scope != nil && strings.TrimSpace(*scope) != "" {
		sAny = strings.TrimSpace(*scope)
	}
	_, err := s.DB.Exec(`
		INSERT INTO api_keys (key_id, key_hash, name, description, permissions, customer_scope, rate_limit_per_min, is_active, expires_at, created_at, last_used_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?, NULL)`,
		keyID, keyHash, strings.TrimSpace(name), dAny, perms, sAny, rateLimit, expiresAt, now,
	)
	if err != nil {
		return nil, err
	}
	return s.GetAPIKeyByHash(keyHash)
}

func (s *Store) ListAPIKeys() ([]APIKey, error) {
	rows, err := s.DB.Query(`
		SELECT id, key_id, name, description, permissions, customer_scope, rate_limit_per_min, is_active, expires_at, created_at, last_used_at
		FROM api_keys ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []APIKey
	for rows.Next() {
		var k APIKey
		var desc, scope sql.NullString
		var exp, lastUsed sql.NullInt64
		if err := rows.Scan(&k.ID, &k.KeyID, &k.Name, &desc, &k.Permissions, &scope, &k.RateLimitPerMin, &k.IsActive, &exp, &k.CreatedAt, &lastUsed); err == nil {
			k.Description = nullStrPtr(desc)
			k.CustomerScope = nullStrPtr(scope)
			k.ExpiresAt = nullIntPtr(exp)
			k.LastUsedAt = nullIntPtr(lastUsed)
			list = append(list, k)
		}
	}
	return list, nil
}

func (s *Store) GetAPIKeyByHash(keyHash string) (*APIKey, error) {
	var k APIKey
	var desc, scope sql.NullString
	var exp, lastUsed sql.NullInt64
	err := s.DB.QueryRow(`
		SELECT id, key_id, key_hash, name, description, permissions, customer_scope, rate_limit_per_min, is_active, expires_at, created_at, last_used_at
		FROM api_keys WHERE key_hash = ?`, keyHash).
		Scan(&k.ID, &k.KeyID, &k.KeyHash, &k.Name, &desc, &k.Permissions, &scope, &k.RateLimitPerMin, &k.IsActive, &exp, &k.CreatedAt, &lastUsed)
	if err != nil {
		return nil, err
	}
	k.Description = nullStrPtr(desc)
	k.CustomerScope = nullStrPtr(scope)
	k.ExpiresAt = nullIntPtr(exp)
	k.LastUsedAt = nullIntPtr(lastUsed)
	return &k, nil
}

func (s *Store) SetAPIKeyActive(keyID string, active bool) bool {
	val := 0
	if active {
		val = 1
	}
	res, err := s.DB.Exec("UPDATE api_keys SET is_active = ? WHERE key_id = ?", val, keyID)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

func (s *Store) UpdateAPIKeyHash(keyID, newHash string) bool {
	res, err := s.DB.Exec("UPDATE api_keys SET key_hash = ?, is_active = 1 WHERE key_id = ?", newHash, keyID)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

func (s *Store) DeleteAPIKey(keyID string) bool {
	res, err := s.DB.Exec("DELETE FROM api_keys WHERE key_id = ?", keyID)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

func (s *Store) TouchAPIKeyLastUsed(keyID string) {
	_, _ = s.DB.Exec("UPDATE api_keys SET last_used_at = ? WHERE key_id = ?", time.Now().Unix(), keyID)
}

func (s *Store) InsertAPILog(keyID *string, method, endpoint string, status int, latencyMs float64, ip, errMsg string) {
	var kAny, ipAny, eAny any
	if keyID != nil {
		kAny = *keyID
	}
	if ip != "" {
		ipAny = ip
	}
	if errMsg != "" {
		eAny = errMsg
	}
	_, _ = s.DB.Exec(
		`INSERT INTO api_logs (timestamp, key_id, method, endpoint, status_code, response_time_ms, ip_address, error_message) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		time.Now().Unix(), kAny, method, endpoint, status, latencyMs, ipAny, eAny,
	)
}

func (s *Store) GetAPILogs(limit int) ([]APILog, error) {
	rows, err := s.DB.Query("SELECT id, timestamp, key_id, method, endpoint, status_code, response_time_ms, ip_address, error_message FROM api_logs ORDER BY timestamp DESC, id DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []APILog
	for rows.Next() {
		var l APILog
		var kid, ip, errM sql.NullString
		if err := rows.Scan(&l.ID, &l.Timestamp, &kid, &l.Method, &l.Endpoint, &l.StatusCode, &l.ResponseTimeMs, &ip, &errM); err == nil {
			l.KeyID = nullStrPtr(kid)
			l.IPAddress = nullStrPtr(ip)
			l.ErrorMessage = nullStrPtr(errM)
			list = append(list, l)
		}
	}
	return list, nil
}

func (s *Store) GetAPIOverviewStats() map[string]any {
	dayAgo := time.Now().Unix() - 86400
	var total, okCnt, failCnt, last24, activeKeys int64
	_ = s.DB.QueryRow(`
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN status_code >= 200 AND status_code < 400 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN status_code >= 400 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN timestamp >= ? THEN 1 ELSE 0 END), 0)
		FROM api_logs`, dayAgo).Scan(&total, &okCnt, &failCnt, &last24)
	_ = s.DB.QueryRow("SELECT COUNT(*) FROM api_keys WHERE is_active = 1").Scan(&activeKeys)

	type topEp struct {
		Endpoint string `json:"endpoint"`
		Hits     int64  `json:"hits"`
	}
	var top []topEp
	if rows, err := s.DB.Query("SELECT endpoint, COUNT(*) AS hits FROM api_logs GROUP BY endpoint ORDER BY hits DESC LIMIT 5"); err == nil {
		defer rows.Close()
		for rows.Next() {
			var t topEp
			if err := rows.Scan(&t.Endpoint, &t.Hits); err == nil {
				top = append(top, t)
			}
		}
	}
	return map[string]any{
		"api_status":          "online",
		"active_keys":         activeKeys,
		"total_requests":      total,
		"successful_requests": okCnt,
		"failed_requests":     failCnt,
		"requests_24h":        last24,
		"top_endpoints":       top,
	}
}
