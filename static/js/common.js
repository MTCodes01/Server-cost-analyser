function getCsrfToken() {
    const meta = document.querySelector('meta[name="csrf-token"]');
    return meta ? meta.getAttribute("content") : "";
}

// Automatically attach CSRF token to same-origin mutating fetch() calls and handle 401 redirects
const _origFetch = window.fetch.bind(window);
window.fetch = async function (resource, init = {}) {
    const method = (init.method || "GET").toUpperCase();
    const urlStr = typeof resource === "string" ? resource : (resource.url || "");
    const isSameOrigin = !urlStr.startsWith("http://") && !urlStr.startsWith("https://");
    if (isSameOrigin && method !== "GET" && method !== "HEAD") {
        const headers = new Headers(init.headers || {});
        if (!headers.has("X-CSRF-Token")) {
            headers.set("X-CSRF-Token", getCsrfToken());
        }
        init = { ...init, headers };
    }
    const resp = await _origFetch(resource, init);
    if (resp.status === 401 && isSameOrigin && !urlStr.startsWith("/api/v1/") && !urlStr.startsWith("/login")) {
        window.location.href = "/login";
    }
    return resp;
};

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

function updateMonitorPill(hb) {
    const pill = document.getElementById("monitor-pill");
    const mobilePill = document.getElementById("monitor-pill-mobile");
    const text = document.getElementById("monitor-pill-text");
    if (!pill || !text) return;
    let stateClass = "monitor-pill";
    let label = "Monitor starting...";
    if (hb) {
        const age = Math.floor(Date.now() / 1000) - hb.timestamp;
        if (hb.status === "docker_unavailable") {
            stateClass = "monitor-pill error";
            label = "Docker unreachable";
        } else if (hb.status === "error") {
            stateClass = "monitor-pill error";
            label = "Monitor error";
        } else if (hb.status === "started") {
            stateClass = "monitor-pill";
            label = "Polling containers...";
        } else if (age > 180) {
            stateClass = "monitor-pill error";
            label = `Stale (${age}s ago)`;
        } else {
            stateClass = "monitor-pill ok";
            label = `Monitoring (${hb.containers_polled} containers)`;
        }
    }
    pill.className = stateClass;
    text.textContent = label;
    if (mobilePill) {
        mobilePill.className = stateClass + " monitor-pill-mobile";
        mobilePill.title = label;
    }
}

async function refreshMonitorPill() {
    if (document.hidden) return;
    const pill = document.getElementById("monitor-pill");
    const text = document.getElementById("monitor-pill-text");
    if (!pill || !text) return;
    try {
        const res = await fetch("/api/health");
        const data = await res.json();
        updateMonitorPill(data.heartbeat);
    } catch {
        pill.className = "monitor-pill error";
        text.textContent = "Offline";
    }
}

document.addEventListener("DOMContentLoaded", () => {
    const navToggle = document.getElementById("nav-toggle");
    const primaryNav = document.getElementById("primary-nav");
    if (navToggle && primaryNav) {
        navToggle.addEventListener("click", () => {
            const isOpen = primaryNav.classList.toggle("open");
            navToggle.setAttribute("aria-expanded", String(isOpen));
        });
        document.addEventListener("keydown", (e) => {
            if (e.key === "Escape" && primaryNav.classList.contains("open")) {
                primaryNav.classList.remove("open");
                navToggle.setAttribute("aria-expanded", "false");
                navToggle.focus();
            }
        });
    }

    // On the Dashboard, /api/dashboard already includes heartbeat — avoid duplicate /api/health polls
    if (window.location.pathname !== "/") {
        refreshMonitorPill();
        setInterval(refreshMonitorPill, 30000);
    }
});
