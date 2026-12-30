const FIELD_ORDER = [
    "electricity_cost_per_kwh",
    "server_power_watts",
    "cpu_cost_per_core_hour",
    "ram_cost_per_gb_hour",
    "storage_cost_per_gb_month",
    "network_cost_per_gb",
    "monthly_internet_expense",
    "monthly_hardware_depreciation",
    "additional_overhead_percent",
    "poll_interval_seconds"
];

function showSettingsNotice(msg, type = "") {
    const el = document.getElementById("settings-notice");
    el.className = "notice" + (type ? " " + type : "");
    el.textContent = msg;
    el.classList.remove("hidden");
}

function renderSettingsFields(settings, labels) {
    const container = document.getElementById("settings-fields");
    container.innerHTML = FIELD_ORDER.map(key => {
        const label = labels[key] || key;
        const val = settings[key] ?? 0;
        const min = key === "poll_interval_seconds" ? "10" : "0";
        const maxAttr = key === "poll_interval_seconds" ? 'max="300"' : "";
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
    renderSettingsFields(data.settings, data.labels);
}

document.addEventListener("DOMContentLoaded", () => {
    loadSettings();

    document.getElementById("settings-form").addEventListener("submit", async (e) => {
        e.preventDefault();
        const payload = {};
        FIELD_ORDER.forEach(key => {
            const input = document.getElementById(`setting-${key}`);
            if (input) payload[key] = parseFloat(input.value);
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
