let activePreset = "24h";

function applyPreset(preset) {
    activePreset = preset;
    document.querySelectorAll("#quick-filters button").forEach(btn => {
        btn.classList.toggle("active", btn.dataset.preset === preset);
    });
    if (preset !== "custom") {
        const range = getPresetRange(preset);
        document.getElementById("calc-start").value = toDatetimeLocalValue(range.start);
        document.getElementById("calc-end").value = toDatetimeLocalValue(range.end);
    }
}

async function loadContainersDropdown() {
    const res = await fetch("/api/containers");
    const data = await res.json();
    const select = document.getElementById("calc-container");
    const list = data.containers || [];

    if (list.length === 0) {
        select.innerHTML = `<option value="">No containers discovered yet</option>`;
        return;
    }

    select.innerHTML = list.map(c =>
        `<option value="${escapeHtml(c.id)}">${escapeHtml(c.name)} (${escapeHtml(c.status)}) — ${escapeHtml(c.short_id)}</option>`
    ).join("");

    const params = new URLSearchParams(window.location.search);
    const preselected = params.get("container_id");
    if (preselected) {
        select.value = preselected;
    }
}

async function runCalculation() {
    const containerId = document.getElementById("calc-container").value;
    const startTs = fromDatetimeLocalValue(document.getElementById("calc-start").value);
    const endTs = fromDatetimeLocalValue(document.getElementById("calc-end").value);
    const notice = document.getElementById("calc-notice");
    const panel = document.getElementById("calc-results-panel");

    if (!containerId) {
        notice.className = "notice warn";
        notice.textContent = "Please select a Docker container.";
        notice.classList.remove("hidden");
        panel.classList.add("hidden");
        return;
    }

    if (!startTs || !endTs || endTs <= startTs) {
        notice.className = "notice error";
        notice.textContent = "End date & time must be after Start date & time.";
        notice.classList.remove("hidden");
        panel.classList.add("hidden");
        return;
    }

    const res = await fetch(`/api/calculate?container_id=${encodeURIComponent(containerId)}&start=${startTs}&end=${endTs}`);
    const data = await res.json();

    if (!res.ok) {
        notice.className = "notice error";
        notice.textContent = data.error || "Failed to calculate cost.";
        notice.classList.remove("hidden");
        panel.classList.add("hidden");
        return;
    }

    const r = data.result;
    const c = data.container;

    if (r.sample_count === 0) {
        notice.className = "notice warn";
        notice.textContent = "No monitoring samples recorded for this container in the selected range. Missing metrics are not assumed to be zero.";
        notice.classList.remove("hidden");
    } else if (r.gap_count > 0 || r.data_coverage_percent < 95) {
        notice.className = "notice warn";
        notice.textContent = `Data coverage: ${formatNum(r.data_coverage_percent, 1)}% (${r.monitored_hours}h monitored, ${r.gap_count} monitoring gap(s) totaling ${r.gap_hours}h). Unmonitored intervals are excluded rather than assumed zero.`;
        notice.classList.remove("hidden");
    } else {
        notice.classList.add("hidden");
    }

    document.getElementById("calc-result-title").textContent = `${c.name} (${c.status})`;
    document.getElementById("calc-result-meta").textContent =
        `Coverage: ${formatNum(r.data_coverage_percent, 1)}% · Samples: ${r.sample_count} · Restarts in range: ${r.restart_events_in_range ?? 0} · Resource share: ${formatNum(r.resource_share_percent, 2)}%`;

    const measuredTag = `<span class="tag-measured">Measured</span>`;
    const estTag = `<span class="tag-estimated">Estimated</span>`;

    const rows = [
        ["Total runtime", measuredTag, `${formatNum(r.runtime_hours, 2)} Hours`],
        ["Average CPU usage", measuredTag, `${formatNum(r.avg_cpu_percent, 2)} % (${formatNum(r.cpu_core_hours, 4)} core-hrs)`],
        ["Peak CPU usage", measuredTag, `${formatNum(r.peak_cpu_percent, 2)} %`],
        ["Average RAM", measuredTag, `${formatNum(r.avg_ram_gb, 4)} GB (${formatNum(r.ram_gb_hours, 4)} GB-hrs)`],
        ["Total network received", measuredTag, `${formatNum(r.net_rx_gb, 4)} GB`],
        ["Total network transmitted", measuredTag, `${formatNum(r.net_tx_gb, 4)} GB`],
        ["Storage consumed", measuredTag, `${formatNum(r.storage_gb, 4)} GB`],
        ["CPU expense", measuredTag, formatINR(r.cpu_expense)],
        ["RAM expense", measuredTag, formatINR(r.ram_expense)],
        ["Network expense", measuredTag, formatINR(r.network_expense)],
        ["Storage expense", measuredTag, formatINR(r.storage_expense)],
        ["Electricity allocation", estTag, formatINR(r.electricity_allocation)],
        ["Infrastructure overhead", estTag, formatINR(r.infrastructure_overhead)],
    ];

    const tbody = document.getElementById("calc-results-tbody");
    tbody.innerHTML = rows.map(([metric, tag, val]) => `
        <tr>
            <td>${metric}</td>
            <td>${tag}</td>
            <td><strong>${val}</strong></td>
        </tr>
    `).join("") + `
        <tr class="total-row">
            <td>Total hosting expense</td>
            <td></td>
            <td>${formatINR(r.total_expense)}</td>
        </tr>
    `;

    panel.classList.remove("hidden");
}

document.addEventListener("DOMContentLoaded", async () => {
    applyPreset("24h");
    await loadContainersDropdown();

    document.querySelectorAll("#quick-filters button").forEach(btn => {
        btn.addEventListener("click", () => {
            applyPreset(btn.dataset.preset);
            if (btn.dataset.preset !== "custom") {
                runCalculation();
            }
        });
    });

    ["calc-start", "calc-end"].forEach(id => {
        document.getElementById(id).addEventListener("change", () => applyPreset("custom"));
    });

    document.getElementById("calc-submit").addEventListener("click", runCalculation);

    if (document.getElementById("calc-container").value) {
        runCalculation();
    }
});
