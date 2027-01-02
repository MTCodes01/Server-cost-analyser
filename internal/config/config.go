package config

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	DefaultPollInterval = 30
	GapMultiplier       = 3.5
)

type Config struct {
	DataDir            string
	DBPath             string
	Host               string
	Port               string
	AdminUsername      string
	AdminPassword      string
	SecretKey          string
	SessionTimeout     int64
	CookieSecure       bool
	CORSAllowedOrigins map[string]bool
	MaxRequestBytes    int64
	PollInterval       int
	Mode               string
}

var DefaultSettings = map[string]float64{
	"electricity_cost_per_kwh":      8.0,
	"server_power_watts":            65.0,
	"cpu_cost_per_core_hour":        0.50,
	"ram_cost_per_gb_hour":          0.25,
	"storage_cost_per_gb_month":     2.0,
	"network_cost_per_gb":           1.0,
	"monthly_internet_expense":      1000.0,
	"monthly_hardware_depreciation": 1500.0,
	"additional_overhead_percent":   10.0,
	"poll_interval_seconds":         float64(DefaultPollInterval),
}

var SettingLabels = map[string]string{
	"electricity_cost_per_kwh":      "Electricity cost per kWh (₹)",
	"server_power_watts":            "Average server power consumption (Watts)",
	"cpu_cost_per_core_hour":        "CPU cost per core-hour (₹)",
	"ram_cost_per_gb_hour":          "RAM cost per GB-hour (₹)",
	"storage_cost_per_gb_month":     "Storage cost per GB-month (₹)",
	"network_cost_per_gb":           "Network cost per GB (₹)",
	"monthly_internet_expense":      "Monthly internet expense (₹)",
	"monthly_hardware_depreciation": "Monthly hardware depreciation (₹)",
	"additional_overhead_percent":   "Additional overhead (%)",
	"poll_interval_seconds":         "Monitoring interval (seconds)",
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func Load() Config {
	dataDir := envOr("DATA_DIR", filepath.Join(".", "data"))
	dbPath := envOr("DB_PATH", filepath.Join(dataDir, "cost_tracker.db"))
	sessionTimeout, err := strconv.ParseInt(envOr("SESSION_TIMEOUT", "3600"), 10, 64)
	if err != nil || sessionTimeout <= 0 {
		sessionTimeout = 3600
	}
	pollInt, err := strconv.Atoi(envOr("POLL_INTERVAL", "30"))
	if err != nil || pollInt < 10 {
		pollInt = DefaultPollInterval
	}
	cookieSecure := strings.ToLower(envOr("COOKIE_SECURE", "false"))
	isSecure := cookieSecure == "1" || cookieSecure == "true" || cookieSecure == "yes"

	origins := make(map[string]bool)
	for _, o := range strings.Split(os.Getenv("CORS_ALLOWED_ORIGINS"), ",") {
		if t := strings.TrimSpace(o); t != "" {
			origins[t] = true
		}
	}

	secret := strings.TrimSpace(os.Getenv("SECRET_KEY"))
	if secret == "" {
		secret = randomHex(32)
	}

	return Config{
		DataDir:            dataDir,
		DBPath:             dbPath,
		Host:               envOr("HOST", "0.0.0.0"),
		Port:               envOr("PORT", "5050"),
		AdminUsername:      envOr("ADMIN_USERNAME", "admin"),
		AdminPassword:      os.Getenv("ADMIN_PASSWORD"),
		SecretKey:          secret,
		SessionTimeout:     sessionTimeout,
		CookieSecure:       isSecure,
		CORSAllowedOrigins: origins,
		MaxRequestBytes:    1024 * 1024,
		PollInterval:       pollInt,
		Mode:               strings.ToLower(envOr("MODE", "server")),
	}
}
