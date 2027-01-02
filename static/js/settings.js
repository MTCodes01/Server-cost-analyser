const FIELD_ORDER = [
    "monthly_hardware_depreciation",
    "monthly_internet_expense",
    "monthly_other_expense",
    "electricity_cost_per_kwh",
    "server_power_watts",
    "measured_kwh",
    "additional_overhead_percent",
    "network_billing_mode",
    "network_allowance_gb",
    "network_billed_direction",
    "network_cost_per_gb",
    "cpu_capacity",
    "ram_capacity_gb",
    "disk_capacity_gb",
    "weight_cpu",
    "weight_ram",
    "weight_disk",
    "billing_timezone",
    "forecast_window_days",
    "cpu_cost_per_core_hour",
    "ram_cost_per_gb_hour",
    "storage_cost_per_gb_month",
    "poll_interval_seconds"
];

const SELECT_OPTIONS = {
    network_billing_mode: ["flat", "metered"],
    network_billed_direction: ["tx", "rx_tx"]
};

const TEXT_FIELDS = new Set(["network_billing_mode", "network_billed_direction", "billing_timezone"]);

function showSettingsNotice(msg, type = "") {
    const el = document.getElementById("settings-notice");
    el.className = "notice" + (type ? " " + type : "");
    el.textContent = msg;
    el.classList.remove("hidden");
}

function renderSettingsFields(settings, textSettings, labels) {
    const container = document.getElementById("settings-fields");
    container.innerHTML = FIELD_ORDER.map(key => {
        const label = labels[key] || key;
        if (SELECT_OPTIONS[key]) {
            const cur = textSettings[key] || SELECT_OPTIONS[key][0];
            const opts = SELECT_OPTIONS[key].map(o =>
                `<option value="${o}" ${cur === o ? "selected" : ""}>${o}</option>`
            ).join("");
            return `
                <div class="form-group">
                    <label for="setting-${key}">${escapeHtml(label)}</label>
                    <select id="setting-${key}" name="${key}">${opts}</select>
                </div>
            `;
        }
        if (TEXT_FIELDS.has(key)) {
            const val = textSettings[key] ?? "UTC";
            return `
                <div class="form-group">
                    <label for="setting-${key}">${escapeHtml(label)}</label>
                    <input type="text" id="setting-${key}" name="${key}" value="${escapeHtml(val)}" required>
                </div>
            `;
        }
        const val = settings[key] ?? 0;
        const min = key === "poll_interval_seconds" ? "10" : "0";
        const maxAttr = key === "poll_interval_seconds" ? 'max="300"' : (key.startsWith("weight_") ? 'max="1"' : "");
        const step = key === "poll_interval_seconds" ? "1" : "any";
        return `
            <div class="form-group">
                <label for="setting-${key}">${escapeHtml(label)}</label>
                <input type="number" id="setting-${key}" name="${key}" value="${val}" min="${min}" ${maxAttr} step="${step}" required>
            </div>
        `;
    }).join("");
}

async function loadSettings() {
    const res = await fetch("/api/settings");
    const data = await res.json();
    renderSettingsFields(data.settings || {}, data.text_settings || {}, data.labels || {});
}

document.addEventListener("DOMContentLoaded", () => {
    loadSettings();

    document.getElementById("settings-form").addEventListener("submit", async (e) => {
        e.preventDefault();
        const payload = {};
        FIELD_ORDER.forEach(key => {
            const input = document.getElementById(`setting-${key}`);
            if (!input) return;
            payload[key] = TEXT_FIELDS.has(key) ? input.value.trim() : parseFloat(input.value);
        });

        const res = await fetch("/api/settings", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(payload)
        });
        const data = await res.json();
        if (res.ok) {
            showSettingsNotice("Settings saved successfully. All cost calculations will immediately use these rates.");
        } else {
            showSettingsNotice(data.error || "Failed to save settings.", "error");
        }
    });

    document.getElementById("settings-reset").addEventListener("click", async () => {
        const res = await fetch("/api/settings/reset", { method: "POST" });
        if (res.ok) {
            await loadSettings();
            showSettingsNotice("Settings reset to defaults.");
        }
    });
});
