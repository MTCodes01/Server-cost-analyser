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
	"measured_kwh":                  0.0,
	"cpu_cost_per_core_hour":        0.50,
	"ram_cost_per_gb_hour":          0.25,
	"storage_cost_per_gb_month":     2.0,
	"network_cost_per_gb":           0.0,
	"network_allowance_gb":          0.0,
	"monthly_internet_expense":      1000.0,
	"monthly_hardware_depreciation": 1500.0,
	"monthly_other_expense":         0.0,
	"additional_overhead_percent":   0.0,
	"cpu_capacity":                  0.0,
	"ram_capacity_gb":               0.0,
	"disk_capacity_gb":              0.0,
	"weight_cpu":                    0.60,
	"weight_ram":                    0.30,
	"weight_disk":                   0.10,
	"forecast_window_days":          7.0,
	"poll_interval_seconds":         float64(DefaultPollInterval),
}

var DefaultTextSettings = map[string]string{
	"network_billing_mode":     "flat",
	"network_billed_direction": "tx",
	"billing_timezone":         "UTC",
}

var SettingLabels = map[string]string{
	"electricity_cost_per_kwh":      "Electricity cost per kWh (₹)",
	"server_power_watts":            "Average server power consumption (Watts)",
	"measured_kwh":                  "Measured kWh (optional, 0 = use Watts)",
	"monthly_hardware_depreciation": "Monthly hardware depreciation (₹)",
	"monthly_internet_expense":      "Monthly internet expense (₹)",
	"monthly_other_expense":         "Monthly other expense (₹)",
	"additional_overhead_percent":   "Additional overhead (%)",
	"network_billing_mode":          "Network billing mode (flat / metered)",
	"network_allowance_gb":          "Monthly network allowance (GB)",
	"network_billed_direction":      "Network billed direction (tx / rx_tx)",
	"network_cost_per_gb":           "Network overage / rate-card cost per GB (₹)",
	"cpu_capacity":                  "CPU capacity (logical cores, 0 = auto)",
	"ram_capacity_gb":               "RAM capacity (GiB, 0 = auto)",
	"disk_capacity_gb":              "Disk capacity (GiB, 0 = auto)",
	"weight_cpu":                    "Allocation weight: CPU (0-1)",
	"weight_ram":                    "Allocation weight: RAM (0-1)",
	"weight_disk":                   "Allocation weight: Disk (0-1)",
	"billing_timezone":              "Billing timezone (IANA, e.g. Asia/Kolkata)",
	"forecast_window_days":          "Forecast window (days)",
	"cpu_cost_per_core_hour":        "Rate card: CPU per core-hour (₹)",
	"ram_cost_per_gb_hour":          "Rate card: RAM per GiB-hour (₹)",
	"storage_cost_per_gb_month":     "Rate card: Storage per GiB-month (₹)",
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
