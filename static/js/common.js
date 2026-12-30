function formatINR(val) {
    const num = Number(val || 0);
    return "₹" + num.toLocaleString("en-IN", { minimumFractionDigits: 2, maximumFractionDigits: 2 });
}

function formatNum(val, decimals = 2) {
    const num = Number(val || 0);
    return num.toLocaleString("en-IN", { minimumFractionDigits: decimals, maximumFractionDigits: decimals });
}

function statusBadge(status) {
    const s = (status || "unknown").toLowerCase();
    return `<span class="badge badge-${escapeHtml(s)}">${escapeHtml(s)}</span>`;
}

function escapeHtml(str) {
    return String(str ?? "")
        .replace(/&/g, "&amp;")
        .replace(/</g, "&lt;")
        .replace(/>/g, "&gt;")
        .replace(/"/g, "&quot;");
}

function toDatetimeLocalValue(epochSec) {
    const d = new Date(epochSec * 1000);
    const pad = (n) => String(n).padStart(2, "0");
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function fromDatetimeLocalValue(val) {
    if (!val) return null;
    const ms = new Date(val).getTime();
    return Number.isNaN(ms) ? null : Math.floor(ms / 1000);
}

function getPresetRange(preset) {
    const now = Math.floor(Date.now() / 1000);
    const dNow = new Date(now * 1000);

    if (preset === "24h") {
        return { start: now - 86400, end: now };
    }
    if (preset === "7d") {
        return { start: now - 7 * 86400, end: now };
    }
    if (preset === "30d") {
        return { start: now - 30 * 86400, end: now };
    }
    if (preset === "this_month") {
        const start = Math.floor(new Date(dNow.getFullYear(), dNow.getMonth(), 1, 0, 0, 0).getTime() / 1000);
        return { start, end: now };
    }
    if (preset === "last_month") {
        const start = Math.floor(new Date(dNow.getFullYear(), dNow.getMonth() - 1, 1, 0, 0, 0).getTime() / 1000);
        const end = Math.floor(new Date(dNow.getFullYear(), dNow.getMonth(), 1, 0, 0, 0).getTime() / 1000);
        return { start, end };
    }
    return { start: now - 86400, end: now };
}

function formatEpochShort(epochSec) {
    if (!epochSec) return "-";
    const d = new Date(epochSec * 1000);
    return d.toLocaleString("en-IN", {
        month: "short",
        day: "numeric",
        hour: "2-digit",
        minute: "2-digit",
    });
}

async function refreshMonitorPill() {
    const pill = document.getElementById("monitor-pill");
    const text = document.getElementById("monitor-pill-text");
    if (!pill || !text) return;
    try {
        const res = await fetch("/api/health");
        const data = await res.json();
        const hb = data.heartbeat;
        if (!hb) {
            pill.className = "monitor-pill";
            text.textContent = "Monitor starting...";
            return;
        }
        const age = Math.floor(Date.now() / 1000) - hb.timestamp;
        if (hb.status === "docker_unavailable") {
            pill.className = "monitor-pill error";
            text.textContent = "Docker unreachable";
        } else if (hb.status === "error") {
            pill.className = "monitor-pill error";
            text.textContent = "Monitor error";
        } else if (hb.status === "started") {
            pill.className = "monitor-pill";
            text.textContent = "Polling containers...";
        } else if (age > 180) {
            pill.className = "monitor-pill error";
            text.textContent = `Stale (${age}s ago)`;
        } else {
            pill.className = "monitor-pill ok";
            text.textContent = `Monitoring (${hb.containers_polled} containers)`;
        }
    } catch {
        pill.className = "monitor-pill error";
        text.textContent = "Offline";
    }
}

document.addEventListener("DOMContentLoaded", () => {
    refreshMonitorPill();
    setInterval(refreshMonitorPill, 30000);
});
