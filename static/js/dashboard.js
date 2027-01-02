let cachedContainers = [];
let sortKey = "estimated_monthly_cost";
let sortDir = "desc";
let lastTableHtml = "";

const NUMERIC_SORT_KEYS = new Set([
    "cpu_percent",
    "memory_gb",
    "actual_usage_cost",
    "infrastructure_allocation",
    "estimated_monthly_cost"
]);

function sortContainers(list) {
    if (!sortKey) return list;
    const isNum = NUMERIC_SORT_KEYS.has(sortKey);
    return [...list].sort((a, b) => {
        const va = a[sortKey];
        const vb = b[sortKey];

        const aNull = va === null || va === undefined;
        const bNull = vb === null || vb === undefined;
        if (aNull && bNull) return a.name.localeCompare(b.name);
        if (aNull) return 1;
        if (bNull) return -1;

        let cmp = 0;
        if (isNum) {
            cmp = Number(va) - Number(vb);
        } else {
            cmp = String(va).localeCompare(String(vb), undefined, { sensitivity: "base" });
        }
        if (cmp === 0) {
            return a.name.localeCompare(b.name);
        }
        return sortDir === "asc" ? cmp : -cmp;
    });
}

function updateSortHeaders() {
    document.querySelectorAll("th.sortable").forEach(th => {
        const key = th.dataset.sort;
        const indicator = th.querySelector(".sort-indicator");
        if (key === sortKey) {
            th.classList.add("active-sort");
            if (indicator) indicator.textContent = sortDir === "asc" ? "▲" : "▼";
        } else {
            th.classList.remove("active-sort");
            if (indicator) indicator.textContent = "↕";
        }
    });
    const mobileSelect = document.getElementById("mobile-sort-select");
    const mobileDir = document.getElementById("mobile-sort-dir");
    if (mobileSelect && mobileSelect.value !== sortKey) {
        mobileSelect.value = sortKey;
    }
    if (mobileDir) {
        mobileDir.textContent = sortDir === "asc" ? "↑ Asc" : "↓ Desc";
    }
}

function renderContainersTable() {
    const tbody = document.getElementById("containers-tbody");
    if (!cachedContainers || cachedContainers.length === 0) {
        tbody.innerHTML = `<tr class="empty-row"><td colspan="7" class="muted">No Docker containers discovered yet. Waiting for first poll...</td></tr>`;
        return;
    }

    const sorted = sortContainers(cachedContainers);
    const html = sorted.map(c => {
        const cpu = c.cpu_percent !== null ? `${formatNum(c.cpu_percent, 1)}%` : "-";
        const ram = c.memory_gb !== null ? `${formatNum(c.memory_gb, 3)} GB` : "-";
        return `
            <tr class="clickable-row" onclick="window.location='/container/${encodeURIComponent(c.id)}'">
                <td class="cell-primary" data-label="Container">
                    <div class="cell-primary-main">
                        <strong>${escapeHtml(c.name)}</strong>
                        <div class="muted mono container-meta" title="${escapeHtml(c.short_id)} · ${escapeHtml(c.image || "")}">${escapeHtml(c.short_id)} · ${escapeHtml(c.image || "")}</div>
                    </div>
                    <div class="cell-primary-badge">${statusBadge(c.status)}</div>
                </td>
                <td class="cell-status" data-label="Status">${statusBadge(c.status)}</td>
                <td class="cell-metric mono" data-label="CPU">${cpu}</td>
                <td class="cell-metric mono" data-label="RAM">${ram}</td>
                <td class="cell-metric mono" data-label="Actual">${formatINR(c.actual_usage_cost || 0)}</td>
                <td class="cell-metric mono" data-label="Infra">${formatINR(c.infrastructure_allocation || 0)}</td>
                <td class="cell-total mono" data-label="Est. Monthly Cost"><strong>${formatINR(c.estimated_monthly_cost || 0)}</strong></td>
            </tr>
        `;
    }).join("");
    if (html !== lastTableHtml) {
        tbody.innerHTML = html;
        lastTableHtml = html;
    }
}

async function loadDashboard(force = false) {
    if (!force && document.hidden) return;
    try {
        const res = await fetch("/api/dashboard");
        const data = await res.json();
        if (typeof updateMonitorPill === "function" && data.heartbeat) {
            updateMonitorPill(data.heartbeat);
        }

        document.getElementById("stat-total").textContent = data.total_containers ?? 0;
        document.getElementById("stat-running").textContent = data.running_containers ?? 0;

        document.getElementById("stat-est-actual").textContent = formatINR(data.estimated_actual_usage || 0);
        document.getElementById("stat-mtd-actual").textContent = `MTD: ${formatINR(data.total_actual_usage_mtd || 0)}`;

        document.getElementById("stat-est-infra").textContent = formatINR(data.estimated_infrastructure || 0);
        document.getElementById("stat-infra-sub").textContent =
            `Alloc: ${formatINR(data.estimated_allocated || 0)} · Unalloc: ${formatINR(data.estimated_unallocated || 0)}`;

        document.getElementById("stat-est-monthly").textContent = formatINR(data.estimated_monthly_expense || 0);
        document.getElementById("stat-mtd").textContent =
            `MTD: ${formatINR(data.total_server_expense_mtd || 0)}${data.provisional ? " (provisional)" : ""}`;

        if (data.most_expensive) {
            document.getElementById("stat-most-cost").textContent = formatINR(data.most_expensive.estimated_monthly_cost);
            document.getElementById("stat-most-name").textContent = data.most_expensive.name + " / mo";
        } else {
            document.getElementById("stat-most-cost").textContent = "-";
            document.getElementById("stat-most-name").textContent = "No active containers";
        }

        if (data.least_expensive) {
            document.getElementById("stat-least-cost").textContent = formatINR(data.least_expensive.estimated_monthly_cost);
            document.getElementById("stat-least-name").textContent = data.least_expensive.name + " / mo";
        } else {
            document.getElementById("stat-least-cost").textContent = "-";
            document.getElementById("stat-least-name").textContent = "No active containers";
        }

        cachedContainers = data.containers || [];
        renderContainersTable();
    } catch (err) {
        console.error("Failed to load dashboard:", err);
    }
}

document.addEventListener("DOMContentLoaded", () => {
    document.querySelectorAll("th.sortable").forEach(th => {
        th.addEventListener("click", () => {
            const key = th.dataset.sort;
            if (sortKey === key) {
                sortDir = sortDir === "asc" ? "desc" : "asc";
            } else {
                sortKey = key;
                sortDir = NUMERIC_SORT_KEYS.has(key) ? "desc" : "asc";
            }
            const mobileSelect = document.getElementById("mobile-sort-select");
    if (mobileSelect) {
        mobileSelect.addEventListener("change", () => {
            sortKey = mobileSelect.value;
            sortDir = NUMERIC_SORT_KEYS.has(sortKey) ? "desc" : "asc";
            updateSortHeaders();
            renderContainersTable();
        });
    }
    const mobileDir = document.getElementById("mobile-sort-dir");
    if (mobileDir) {
        mobileDir.addEventListener("click", () => {
            sortDir = sortDir === "asc" ? "desc" : "asc";
            updateSortHeaders();
            renderContainersTable();
        });
    }

    updateSortHeaders();
            renderContainersTable();
        });
    });

    const mobileSelect = document.getElementById("mobile-sort-select");
    if (mobileSelect) {
        mobileSelect.addEventListener("change", () => {
            sortKey = mobileSelect.value;
            sortDir = NUMERIC_SORT_KEYS.has(sortKey) ? "desc" : "asc";
            updateSortHeaders();
            renderContainersTable();
        });
    }
    const mobileDir = document.getElementById("mobile-sort-dir");
    if (mobileDir) {
        mobileDir.addEventListener("click", () => {
            sortDir = sortDir === "asc" ? "desc" : "asc";
            updateSortHeaders();
            renderContainersTable();
        });
    }

    updateSortHeaders();
    loadDashboard(true);
    setInterval(() => loadDashboard(false), 30000);
    document.addEventListener("visibilitychange", () => {
        if (!document.hidden) loadDashboard(true);
    });
});
