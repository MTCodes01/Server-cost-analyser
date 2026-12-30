async function loadDashboard() {
    try {
        const res = await fetch("/api/dashboard");
        const data = await res.json();

        document.getElementById("stat-total").textContent = data.total_containers ?? 0;
        document.getElementById("stat-running").textContent = data.running_containers ?? 0;
        document.getElementById("stat-mtd").textContent = formatINR(data.total_server_expense_mtd);
        document.getElementById("stat-est-monthly").textContent = formatINR(data.estimated_monthly_expense);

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

        const tbody = document.getElementById("containers-tbody");
        if (!data.containers || data.containers.length === 0) {
            tbody.innerHTML = `<tr><td colspan="5" class="muted">No Docker containers discovered yet. Waiting for first poll...</td></tr>`;
            return;
        }

        tbody.innerHTML = data.containers.map(c => {
            const cpu = c.cpu_percent !== null ? `${formatNum(c.cpu_percent, 1)}%` : "-";
            const ram = c.memory_gb !== null ? `${formatNum(c.memory_gb, 3)} GB` : "-";
            return `
                <tr class="clickable-row" onclick="window.location='/container/${encodeURIComponent(c.id)}'">
                    <td>
                        <strong>${escapeHtml(c.name)}</strong>
                        <div class="muted mono" style="font-size:11px;">${escapeHtml(c.short_id)} · ${escapeHtml(c.image || "")}</div>
                    </td>
                    <td>${statusBadge(c.status)}</td>
                    <td>${cpu}</td>
                    <td>${ram}</td>
                    <td><strong>${formatINR(c.estimated_monthly_cost)}</strong></td>
                </tr>
            `;
        }).join("");
    } catch (err) {
        console.error("Failed to load dashboard:", err);
    }
}

document.addEventListener("DOMContentLoaded", () => {
    loadDashboard();
    setInterval(loadDashboard, 30000);
});
