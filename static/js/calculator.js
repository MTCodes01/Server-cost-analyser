let activePreset = "24h";
let allContainers = [];
const selectedIds = new Set();

function isGroupByName() {
    const el = document.getElementById("calc-group-by-name");
    return el ? el.checked : true;
}

function getIdsForName(name) {
    return allContainers.filter(c => c.name === name).map(c => c.id);
}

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

function updateSelectedCount() {
    const el = document.getElementById("calc-selected-count");
    if (el) el.textContent = `${selectedIds.size} container ID(s) selected`;
}

function getPickerEntries() {
    const query = (document.getElementById("calc-filter").value || "").trim().toLowerCase();
    const matches = query
        ? allContainers.filter(c =>
            (c.name || "").toLowerCase().includes(query) ||
            (c.short_id || "").toLowerCase().includes(query)
        )
        : allContainers;

    if (!isGroupByName()) {
        return matches.map(c => ({
            key: c.id,
            name: c.name,
            status: c.status,
            ids: [c.id],
            olderCount: 0,
            title: `${c.name} (${c.short_id})`
        }));
    }

    // Group all redeployed instances (running + deleted) under a single entry per container name
    const byName = new Map();
    matches.forEach(c => {
        if (!byName.has(c.name)) {
            byName.set(c.name, { primary: c, ids: [c.id] });
        } else {
            byName.get(c.name).ids.push(c.id);
        }
    });

    return Array.from(byName.values()).map(entry => ({
        key: entry.primary.name,
        name: entry.primary.name,
        status: entry.primary.status,
        ids: entry.ids,
        olderCount: entry.ids.length - 1,
        title: `${entry.primary.name} (${entry.ids.length} instance(s))`
    }));
}

function renderContainerPicker() {
    const listEl = document.getElementById("calc-container-list");
    const entries = getPickerEntries();

    if (allContainers.length === 0) {
        listEl.innerHTML = `<div class="muted" style="padding:8px;">No containers discovered yet.</div>`;
        updateSelectedCount();
        return;
    }

    if (entries.length === 0) {
        listEl.innerHTML = `<div class="muted" style="padding:8px;">No containers match your filter.</div>`;
        updateSelectedCount();
        return;
    }

    listEl.innerHTML = entries.map((entry, idx) => {
        const allChecked = entry.ids.every(id => selectedIds.has(id));
        const olderBadge = entry.olderCount > 0
            ? `<span class="muted" style="font-size:11px;">+${entry.olderCount} older</span>`
            : "";
        return `
            <label class="picker-item" title="${escapeHtml(entry.title)}">
                <input type="checkbox" data-entry-idx="${idx}" ${allChecked ? "checked" : ""}>
                <span class="picker-item-name">${escapeHtml(entry.name)}</span>
                ${olderBadge}
                ${statusBadge(entry.status)}
            </label>
        `;
    }).join("");

    listEl.querySelectorAll('input[type="checkbox"]').forEach(cb => {
        cb.addEventListener("change", () => {
            const entry = entries[parseInt(cb.dataset.entryIdx, 10)];
            if (!entry) return;
            entry.ids.forEach(id => {
                if (cb.checked) selectedIds.add(id);
                else selectedIds.delete(id);
            });
            updateSelectedCount();
        });
    });
    updateSelectedCount();
}

async function loadContainersPicker() {
    const res = await fetch("/api/containers");
    const data = await res.json();
    allContainers = data.containers || [];

    const params = new URLSearchParams(window.location.search);
    const preselected = params.get("container_id");
    if (preselected) {
        const match = allContainers.find(c => c.id === preselected);
        if (match) {
            if (isGroupByName()) {
                getIdsForName(match.name).forEach(id => selectedIds.add(id));
            } else {
                selectedIds.add(match.id);
            }
        }
    } else if (allContainers.length > 0) {
        if (isGroupByName()) {
            getIdsForName(allContainers[0].name).forEach(id => selectedIds.add(id));
        } else {
            selectedIds.add(allContainers[0].id);
        }
    }

    renderContainerPicker();
}

async function runCalculation() {
    const ids = Array.from(selectedIds);
    const startTs = fromDatetimeLocalValue(document.getElementById("calc-start").value);
    const endTs = fromDatetimeLocalValue(document.getElementById("calc-end").value);
    const notice = document.getElementById("calc-notice");
    const panel = document.getElementById("calc-results-panel");
    const groupPanel = document.getElementById("calc-group-breakdown-panel");

    if (ids.length === 0) {
        notice.className = "notice warn";
        notice.textContent = "Please select at least one Docker container.";
        notice.classList.remove("hidden");
        panel.classList.add("hidden");
        groupPanel.classList.add("hidden");
        return;
    }

    if (!startTs || !endTs || endTs <= startTs) {
        notice.className = "notice error";
        notice.textContent = "End date & time must be after Start date & time.";
        notice.classList.remove("hidden");
        panel.classList.add("hidden");
        groupPanel.classList.add("hidden");
        return;
    }

    const res = await fetch(
        `/api/calculate?container_ids=${encodeURIComponent(ids.join(","))}&start=${startTs}&end=${endTs}`
    );
    const data = await res.json();

    if (!res.ok) {
        notice.className = "notice error";
        notice.textContent = data.error || "Failed to calculate cost.";
        notice.classList.remove("hidden");
        panel.classList.add("hidden");
        groupPanel.classList.add("hidden");
        return;
    }

    const r = data.result;
    const containers = data.containers || [data.container];

    if (r.sample_count === 0) {
        notice.className = "notice warn";
        notice.textContent = "No monitoring samples recorded for the selected container(s) in this range. Missing metrics are not assumed to be zero.";
        notice.classList.remove("hidden");
    } else if (r.gap_count > 0 || r.data_coverage_percent < 95) {
        notice.className = "notice warn";
        notice.textContent = `Data coverage: ${formatNum(r.data_coverage_percent, 1)}% (${r.monitored_hours}h monitored, ${r.gap_count} monitoring gap(s) totaling ${r.gap_hours}h). Unmonitored intervals are excluded rather than assumed zero.`;
        notice.classList.remove("hidden");
    } else {
        notice.classList.add("hidden");
    }

    if (containers.length === 1) {
        document.getElementById("calc-result-title").textContent = `${containers[0].name} (${containers[0].status})`;
        document.getElementById("calc-result-meta").textContent =
            `Coverage: ${formatNum(r.data_coverage_percent, 1)}% (${r.monitored_hours}h monitored) · Samples/container: ${r.sample_count} · Restarts: ${r.restart_events_in_range ?? 0} · Resource share: ${formatNum(r.resource_share_percent, 2)}%`;
    } else {
        document.getElementById("calc-result-title").textContent = `Group of ${containers.length} Container Instances`;
        document.getElementById("calc-result-meta").textContent =
            `Coverage: ${formatNum(r.data_coverage_percent, 1)}% (${r.monitored_hours}h of ${r.requested_hours}h) · Container-hrs: ${formatNum(r.container_runtime_hours, 2)}h · Samples/container: ${r.sample_count} · Resource share: ${formatNum(r.resource_share_percent, 2)}%`;
    }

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
        ["CPU usage cost", measuredTag, formatINR(r.cpu_expense)],
        ["RAM usage cost", measuredTag, formatINR(r.ram_expense)],
        ["Network usage cost", measuredTag, formatINR(r.network_expense)],
        ["Storage usage cost", measuredTag, formatINR(r.storage_expense)],
        ["Total actual usage cost", measuredTag, `<strong>${formatINR(r.actual_usage_cost ?? r.direct_expense)}</strong>`],
        ["Electricity allocation", estTag, formatINR(r.electricity_allocation)],
        ["Hardware depreciation allocation", estTag, formatINR(r.hardware_depreciation_allocation ?? 0)],
        ["Internet expense allocation", estTag, formatINR(r.internet_expense_allocation ?? 0)],
        ["Other infrastructure allocation", estTag, formatINR(r.other_infrastructure_allocation ?? 0)],
        ["Additional overhead", estTag, formatINR(r.overhead_percent_amount ?? 0)],
        ["Total infrastructure allocation", estTag, `<strong>${formatINR(r.infrastructure_allocation ?? r.infrastructure_overhead)}</strong>`],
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
            <td>Total hosting cost</td>
            <td></td>
            <td>${formatINR(r.total_expense)}</td>
        </tr>
    `;

    panel.classList.remove("hidden");

    const members = r.per_container || [];
    if (members.length > 1) {
        const gbody = document.getElementById("calc-group-breakdown-tbody");
        gbody.innerHTML = members.map(m => `
            <tr class="clickable-row" onclick="window.location='/container/${encodeURIComponent(m.container_id)}'">
                <td>
                    <strong>${escapeHtml(m.name)}</strong>
                    <div class="muted mono" style="font-size:11px;">${escapeHtml(m.short_id)}</div>
                </td>
                <td>${statusBadge(m.status)}</td>
                <td>${formatNum(m.runtime_hours, 2)}h</td>
                <td>${formatNum(m.avg_cpu_percent, 1)}%</td>
                <td>${formatNum(m.avg_ram_gb, 3)} GB</td>
                <td>${formatINR(m.direct_expense)}</td>
                <td>${formatINR(m.estimated_allocated_expense)}</td>
                <td><strong>${formatINR(m.total_expense)}</strong></td>
            </tr>
        `).join("");
        groupPanel.classList.remove("hidden");
    } else {
        groupPanel.classList.add("hidden");
    }
}

document.addEventListener("DOMContentLoaded", async () => {
    applyPreset("24h");
    await loadContainersPicker();

    document.getElementById("calc-filter").addEventListener("input", renderContainerPicker);
    document.getElementById("calc-group-by-name").addEventListener("change", renderContainerPicker);

    document.getElementById("calc-select-visible").addEventListener("click", () => {
        getPickerEntries().forEach(entry => entry.ids.forEach(id => selectedIds.add(id)));
        renderContainerPicker();
    });

    document.getElementById("calc-clear-selection").addEventListener("click", () => {
        selectedIds.clear();
        renderContainerPicker();
    });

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

    if (selectedIds.size > 0) {
        runCalculation();
    }
});
