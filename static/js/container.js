const charts = {};

function makeLineChart(canvasId, label, labels, datasets) {
    const ctx = document.getElementById(canvasId).getContext("2d");
    if (charts[canvasId]) {
        charts[canvasId].destroy();
    }
    charts[canvasId] = new Chart(ctx, {
        type: "line",
        data: { labels, datasets },
        options: {
            animation: false,
            responsive: true,
            maintainAspectRatio: false,
            interaction: { mode: "index", intersect: false },
            plugins: {
                legend: { labels: { color: "#cbd5e1", boxWidth: 12 } }
            },
            scales: {
                x: {
                    ticks: { color: "#94a3b8", maxTicksLimit: 8 },
                    grid: { color: "rgba(51, 65, 85, 0.5)" }
                },
                y: {
                    beginAtZero: true,
                    ticks: { color: "#94a3b8" },
                    grid: { color: "rgba(51, 65, 85, 0.5)" }
                }
            }
        }
    });
}

function makeBarChart(canvasId, labels, values) {
    const ctx = document.getElementById(canvasId).getContext("2d");
    if (charts[canvasId]) {
        charts[canvasId].destroy();
    }
    charts[canvasId] = new Chart(ctx, {
        type: "bar",
        data: {
            labels,
            datasets: [{
                label: "Direct + Overhead Expense (₹)",
                data: values,
                backgroundColor: "rgba(56, 189, 248, 0.65)",
                borderColor: "#38bdf8",
                borderWidth: 1,
                borderRadius: 4
            }]
        },
        options: {
            animation: false,
            responsive: true,
            maintainAspectRatio: false,
            plugins: {
                legend: { labels: { color: "#cbd5e1" } }
            },
            scales: {
                x: { ticks: { color: "#94a3b8", maxTicksLimit: 10 }, grid: { color: "rgba(51, 65, 85, 0.5)" } },
                y: { beginAtZero: true, ticks: { color: "#94a3b8" }, grid: { color: "rgba(51, 65, 85, 0.5)" } }
            }
        }
    });
}

function applyDetailPreset(preset) {
    document.querySelectorAll("#detail-presets button").forEach(b => {
        b.classList.toggle("active", b.dataset.preset === preset);
    });
    if (preset !== "custom") {
        const range = getPresetRange(preset);
        document.getElementById("detail-start").value = toDatetimeLocalValue(range.start);
        document.getElementById("detail-end").value = toDatetimeLocalValue(range.end);
    }
}

async function loadContainerDetails() {
    const startTs = fromDatetimeLocalValue(document.getElementById("detail-start").value);
    const endTs = fromDatetimeLocalValue(document.getElementById("detail-end").value);
    if (!startTs || !endTs || endTs <= startTs) return;

    const res = await fetch(`/api/container/${encodeURIComponent(window.CONTAINER_ID)}/details?start=${startTs}&end=${endTs}`);
    const data = await res.json();
    if (!res.ok) return;

    const c = data.container;
    const latest = data.latest || {};
    const rc = data.range_cost || {};
    const lc = data.lifetime_cost || {};

    document.getElementById("cur-cpu").textContent =
        latest.cpu_percent !== null && latest.cpu_percent !== undefined && c.status === "running"
            ? `${formatNum(latest.cpu_percent, 1)}%`
            : "-";
    document.getElementById("cur-ram").textContent =
        latest.memory_bytes !== null && latest.memory_bytes !== undefined && c.status === "running"
            ? `${formatNum(latest.memory_bytes / (1024 ** 2), 1)} MB`
            : "-";
    document.getElementById("cur-storage").textContent =
        latest.storage_bytes !== null && latest.storage_bytes !== undefined
            ? `${formatNum(latest.storage_bytes / (1024 ** 3), 3)} GB`
            : "-";

    const uptimeH = latest.uptime_seconds ? (latest.uptime_seconds / 3600).toFixed(1) + "h" : "-";
    document.getElementById("cur-uptime").textContent = c.status === "running" ? uptimeH : c.status;
    document.getElementById("cur-restarts").textContent = `Restarts: ${c.restart_count ?? 0}`;

    document.getElementById("lifetime-cost").textContent = formatINR(lc.total_expense || 0);
    document.getElementById("lifetime-since").textContent = `Since ${formatEpochShort(c.first_seen)}`;

    document.getElementById("range-cost").textContent = formatINR(rc.total_expense || 0);
    document.getElementById("range-coverage").textContent =
        `Coverage: ${formatNum(rc.data_coverage_percent || 0, 1)}% · Runtime: ${formatNum(rc.runtime_hours || 0, 2)}h`;

    const ts = data.timeseries || [];
    const labels = ts.map(p => formatEpochShort(p.timestamp));

    makeLineChart("chart-cpu", "CPU %", labels, [{
        label: "CPU %",
        data: ts.map(p => p.cpu_percent),
        borderColor: "#38bdf8",
        backgroundColor: "rgba(56, 189, 248, 0.15)",
        fill: true,
        tension: 0.25,
        pointRadius: 0
    }]);

    makeLineChart("chart-ram", "RAM MB", labels, [{
        label: "RAM (MB)",
        data: ts.map(p => p.ram_mb),
        borderColor: "#a855f7",
        backgroundColor: "rgba(168, 85, 247, 0.15)",
        fill: true,
        tension: 0.25,
        pointRadius: 0
    }]);

    makeLineChart("chart-net", "Network", labels, [
        {
            label: "RX (KB/s)",
            data: ts.map(p => p.net_rx_kbps),
            borderColor: "#22c55e",
            tension: 0.25,
            pointRadius: 0
        },
        {
            label: "TX (KB/s)",
            data: ts.map(p => p.net_tx_kbps),
            borderColor: "#eab308",
            tension: 0.25,
            pointRadius: 0
        }
    ]);

    makeLineChart("chart-storage", "Storage GB", labels, [{
        label: "Storage (GB)",
        data: ts.map(p => p.storage_gb),
        borderColor: "#f97316",
        backgroundColor: "rgba(249, 115, 22, 0.15)",
        fill: true,
        tension: 0.25,
        pointRadius: 0
    }]);

    const cs = data.cost_series || [];
    makeBarChart(
        "chart-cost",
        cs.map(b => formatEpochShort(b.timestamp)),
        cs.map(b => b.total_cost_with_overhead)
    );

    const detailBody = document.getElementById("detail-cost-tbody");
    if (detailBody && rc) {
        const mTag = `<span class="tag-measured">Actual Usage</span>`;
        const eTag = `<span class="tag-estimated">Infra Allocation</span>`;
        const rows = [
            ["CPU usage cost", mTag, formatINR(rc.cpu_expense || 0)],
            ["RAM usage cost", mTag, formatINR(rc.ram_expense || 0)],
            ["Network usage cost", mTag, formatINR(rc.network_expense || 0)],
            ["Storage usage cost", mTag, formatINR(rc.storage_expense || 0)],
            ["Total actual usage cost", mTag, formatINR(rc.actual_usage_cost ?? rc.direct_expense ?? 0)],
            ["Electricity allocation", eTag, formatINR(rc.electricity_allocation || 0)],
            ["Hardware depreciation allocation", eTag, formatINR(rc.hardware_depreciation_allocation || 0)],
            ["Internet expense allocation", eTag, formatINR(rc.internet_expense_allocation || 0)],
            ["Other infrastructure allocation", eTag, formatINR(rc.other_infrastructure_allocation || 0)],
            ["Additional overhead", eTag, formatINR(rc.overhead_percent_amount || 0)],
            ["Total infrastructure allocation", eTag, formatINR(rc.infrastructure_allocation ?? rc.infrastructure_overhead ?? 0)],
        ];
        detailBody.innerHTML = rows.map(([k, tag, v]) => `
            <tr><td>${k}</td><td>${tag}</td><td><strong>${v}</strong></td></tr>
        `).join("") + `<tr class="total-row"><td>Total hosting cost</td><td></td><td>${formatINR(rc.total_expense || 0)}</td></tr>`;
    }

    const eventsTbody = document.getElementById("events-tbody");
    const events = data.events || [];
    if (events.length === 0) {
        eventsTbody.innerHTML = `<tr><td colspan="3" class="muted">No lifecycle events in this range.</td></tr>`;
    } else {
        eventsTbody.innerHTML = events.map(e => `
            <tr>
                <td>${formatEpochShort(e.timestamp)}</td>
                <td><span class="badge badge-${escapeHtml(e.event_type)}">${escapeHtml(e.event_type)}</span></td>
                <td>${escapeHtml(e.details || "")}</td>
            </tr>
        `).join("");
    }
}

document.addEventListener("DOMContentLoaded", () => {
    applyDetailPreset("24h");
    loadContainerDetails();

    document.querySelectorAll("#detail-presets button").forEach(btn => {
        btn.addEventListener("click", () => {
            applyDetailPreset(btn.dataset.preset);
            if (btn.dataset.preset !== "custom") {
                loadContainerDetails();
            }
        });
    });

    ["detail-start", "detail-end"].forEach(id => {
        document.getElementById(id).addEventListener("change", () => applyDetailPreset("custom"));
    });

    document.getElementById("detail-apply").addEventListener("click", loadContainerDetails);
});
