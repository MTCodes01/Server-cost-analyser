import os
import secrets

BASE_DIR = os.path.dirname(os.path.abspath(__file__))
DATA_DIR = os.environ.get("DATA_DIR", os.path.join(BASE_DIR, "data"))
DB_PATH = os.environ.get("DB_PATH", os.path.join(DATA_DIR, "cost_tracker.db"))

HOST = os.environ.get("HOST", "0.0.0.0")
PORT = int(os.environ.get("PORT", "5050"))

# Security & Session configuration
ADMIN_USERNAME = os.environ.get("ADMIN_USERNAME", "admin")
ADMIN_PASSWORD = os.environ.get("ADMIN_PASSWORD", "")
SECRET_KEY = os.environ.get("SECRET_KEY") or secrets.token_hex(32)
SESSION_TIMEOUT = int(os.environ.get("SESSION_TIMEOUT", "3600"))
COOKIE_SECURE = os.environ.get("COOKIE_SECURE", "false").lower() in ("1", "true", "yes")
CORS_ALLOWED_ORIGINS = [
    o.strip() for o in os.environ.get("CORS_ALLOWED_ORIGINS", "").split(",") if o.strip()
]
MAX_CONTENT_LENGTH = int(os.environ.get("MAX_CONTENT_LENGTH", str(1024 * 1024)))

# Default monitoring interval in seconds (30-60s recommended)
DEFAULT_POLL_INTERVAL = int(os.environ.get("POLL_INTERVAL", "30"))

# Gaps larger than this multiple of poll_interval are treated as monitoring interruptions
GAP_MULTIPLIER = 3.5

# Default cost configuration (in INR ₹)
DEFAULT_SETTINGS = {
    "electricity_cost_per_kwh": 8.0,
    "server_power_watts": 65.0,
    "cpu_cost_per_core_hour": 0.50,
    "ram_cost_per_gb_hour": 0.25,
    "storage_cost_per_gb_month": 2.0,
    "network_cost_per_gb": 1.0,
    "monthly_internet_expense": 1000.0,
    "monthly_hardware_depreciation": 1500.0,
    "additional_overhead_percent": 10.0,
    "poll_interval_seconds": float(DEFAULT_POLL_INTERVAL),
}

SETTING_LABELS = {
    "electricity_cost_per_kwh": "Electricity cost per kWh (₹)",
    "server_power_watts": "Average server power consumption (Watts)",
    "cpu_cost_per_core_hour": "CPU cost per core-hour (₹)",
    "ram_cost_per_gb_hour": "RAM cost per GB-hour (₹)",
    "storage_cost_per_gb_month": "Storage cost per GB-month (₹)",
    "network_cost_per_gb": "Network cost per GB (₹)",
    "monthly_internet_expense": "Monthly internet expense (₹)",
    "monthly_hardware_depreciation": "Monthly hardware depreciation (₹)",
    "additional_overhead_percent": "Additional overhead (%)",
    "poll_interval_seconds": "Monitoring interval (seconds)",
}
