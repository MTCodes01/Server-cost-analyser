async function loadApiOverview() {
    const res = await fetch("/api/admin/api-overview");
    if (!res.ok) return;
    const data = await res.json();
    document.getElementById("api-stat-status").textContent = (data.api_status || "online").toUpperCase();
    document.getElementById("api-stat-keys").textContent = `${data.active_keys ?? 0} active key(s)`;
    document.getElementById("api-stat-total").textContent = data.total_requests ?? 0;
    document.getElementById("api-stat-ok").textContent = data.successful_requests ?? 0;
    document.getElementById("api-stat-fail").textContent = data.failed_requests ?? 0;
    document.getElementById("api-stat-24h").textContent = data.requests_24h ?? 0;
    const top = (data.top_endpoints || [])[0];
    document.getElementById("api-stat-top").textContent = top ? `Top: ${top.endpoint} (${top.hits})` : "Top: -";
}

function showRawKeyBanner(rawKey) {
    const banner = document.getElementById("new-key-banner");
    document.getElementById("new-key-value").textContent = rawKey;
    banner.classList.remove("hidden");
}

async function loadApiKeys() {
    const res = await fetch("/api/admin/api-keys");
    if (!res.ok) return;
    const data = await res.json();
    const tbody = document.getElementById("api-keys-tbody");
    const keys = data.keys || [];
    if (keys.length === 0) {
        tbody.innerHTML = `<tr><td colspan="7" class="muted">No API keys created yet.</td></tr>`;
        return;
    }

    tbody.innerHTML = keys.map(k => {
        const expText = k.expires_at ? `Exp: ${formatEpochShort(k.expires_at)}` : "Never expires";
        const activeBadge = k.is_active
            ? `<span class="badge badge-running">Active</span>`
            : `<span class="badge badge-deleted">Disabled</span>`;
        return `
            <tr>
                <td>
                    <strong>${escapeHtml(k.name)}</strong>
                    <div class="muted mono" style="font-size:11px;">${escapeHtml(k.key_id)} · ${escapeHtml(k.description || "")}</div>
                </td>
                <td>${k.customer_scope ? `<span class="mono">${escapeHtml(k.customer_scope)}</span>` : `<span class="muted">Platform-wide</span>`}</td>
                <td>${k.rate_limit_per_min}/min</td>
                <td>${activeBadge}<div class="muted" style="font-size:11px;">${expText}</div></td>
                <td>${formatEpochShort(k.created_at)}</td>
                <td>${k.last_used_at ? formatEpochShort(k.last_used_at) : "-"}</td>
                <td style="white-space:nowrap;">
                    <button class="btn btn-secondary" style="padding:4px 9px; font-size:11px;" onclick="toggleKey('${escapeHtml(k.key_id)}', ${k.is_active ? "false" : "true"})">${k.is_active ? "Disable" : "Enable"}</button>
                    <button class="btn btn-secondary" style="padding:4px 9px; font-size:11px;" onclick="regenKey('${escapeHtml(k.key_id)}')">Regenerate</button>
                    <button class="btn btn-secondary" style="padding:4px 9px; font-size:11px; color:var(--red);" onclick="revokeKey('${escapeHtml(k.key_id)}')">Revoke</button>
                </td>
            </tr>
        `;
    }).join("");
}

async function toggleKey(keyId, nextActive) {
    await fetch(`/api/admin/api-keys/${encodeURIComponent(keyId)}/toggle`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ is_active: nextActive })
    });
    await Promise.all([loadApiKeys(), loadApiOverview()]);
}

async function regenKey(keyId) {
    if (!confirm(`Regenerate key ${keyId}? The old key will stop working immediately.`)) return;
    const res = await fetch(`/api/admin/api-keys/${encodeURIComponent(keyId)}/regenerate`, { method: "POST" });
    const data = await res.json();
    if (res.ok && data.raw_key) {
        showRawKeyBanner(data.raw_key);
        await loadApiKeys();
    }
}

async function revokeKey(keyId) {
    if (!confirm(`Permanently revoke and delete API key ${keyId}?`)) return;
    await fetch(`/api/admin/api-keys/${encodeURIComponent(keyId)}`, { method: "DELETE" });
    await Promise.all([loadApiKeys(), loadApiOverview()]);
}

async function loadContainerMappings() {
    const res = await fetch("/api/containers");
    if (!res.ok) return;
    const data = await res.json();
    const tbody = document.getElementById("mapping-tbody");
    const list = data.containers || [];
    if (list.length === 0) {
        tbody.innerHTML = `<tr><td colspan="6" class="muted">No containers discovered yet.</td></tr>`;
        return;
    }

    tbody.innerHTML = list.map(c => `
        <tr>
            <td>
                <strong>${escapeHtml(c.name)}</strong> ${statusBadge(c.status)}
                <div class="muted mono" style="font-size:11px;">${escapeHtml(c.short_id)}</div>
            </td>
            <td><input type="text" id="map-cust-${escapeHtml(c.id)}" value="${escapeHtml(c.customer_id || "")}" placeholder="cust_123" style="width:130px;"></td>
            <td><input type="text" id="map-acct-${escapeHtml(c.id)}" value="${escapeHtml(c.hosting_account_id || "")}" placeholder="acct_456" style="width:130px;"></td>
            <td><input type="text" id="map-app-${escapeHtml(c.id)}" value="${escapeHtml(c.application_name || "")}" placeholder="my-site" style="width:140px;"></td>
            <td><input type="text" id="map-svc-${escapeHtml(c.id)}" value="${escapeHtml(c.service_identifier || "")}" placeholder="web" style="width:110px;"></td>
            <td style="white-space:nowrap;">
                <button class="btn" style="padding:5px 10px; font-size:12px;" onclick="saveMapping('${escapeHtml(c.id)}')">Save</button>
                <button class="btn btn-secondary" style="padding:5px 10px; font-size:12px;" onclick="clearMapping('${escapeHtml(c.id)}')">Clear</button>
            </td>
        </tr>
    `).join("");
}

async function saveMapping(cid) {
    const payload = {
        customer_id: document.getElementById(`map-cust-${cid}`).value,
        hosting_account_id: document.getElementById(`map-acct-${cid}`).value,
        application_name: document.getElementById(`map-app-${cid}`).value,
        service_identifier: document.getElementById(`map-svc-${cid}`).value
    };
    const res = await fetch(`/api/admin/containers/${encodeURIComponent(cid)}/mapping`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload)
    });
    if (res.ok) {
        await loadContainerMappings();
    }
}

async function clearMapping(cid) {
    const res = await fetch(`/api/admin/containers/${encodeURIComponent(cid)}/mapping`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ customer_id: null, hosting_account_id: null, application_name: null, service_identifier: null })
    });
    if (res.ok) {
        await loadContainerMappings();
    }
}

async function loadApiLogs() {
    const res = await fetch("/api/admin/api-logs?limit=50");
    if (!res.ok) return;
    const data = await res.json();
    const tbody = document.getElementById("api-logs-tbody");
    const logs = data.logs || [];
    if (logs.length === 0) {
        tbody.innerHTML = `<tr><td colspan="7" class="muted">No API requests logged yet.</td></tr>`;
        return;
    }

    tbody.innerHTML = logs.map(l => {
        const badgeCls = l.status_code < 400 ? "badge-running" : "badge-deleted";
        return `
            <tr>
                <td>${formatEpochShort(l.timestamp)}</td>
                <td class="mono">${escapeHtml(l.key_id || "anonymous")}</td>
                <td>${escapeHtml(l.method)}</td>
                <td class="mono">${escapeHtml(l.endpoint)}</td>
                <td><span class="badge ${badgeCls}">${l.status_code}</span></td>
                <td>${formatNum(l.response_time_ms, 1)} ms</td>
                <td class="mono">${escapeHtml(l.ip_address || "-")}</td>
            </tr>
        `;
    }).join("");
}

document.addEventListener("DOMContentLoaded", () => {
    loadApiOverview();
    loadApiKeys();
    loadContainerMappings();
    loadApiLogs();

    document.getElementById("create-key-form").addEventListener("submit", async (e) => {
        e.preventDefault();
        const payload = {
            name: document.getElementById("key-name").value,
            description: document.getElementById("key-desc").value,
            customer_scope: document.getElementById("key-scope").value,
            rate_limit_per_min: parseInt(document.getElementById("key-rate").value, 10) || 60,
            expires_in_days: parseInt(document.getElementById("key-exp").value, 10) || 0
        };
        const res = await fetch("/api/admin/api-keys", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(payload)
        });
        const data = await res.json();
        if (res.ok && data.raw_key) {
            showRawKeyBanner(data.raw_key);
            document.getElementById("create-key-form").reset();
            document.getElementById("key-rate").value = "60";
            document.getElementById("key-exp").value = "0";
            await Promise.all([loadApiKeys(), loadApiOverview()]);
        }
    });

    document.getElementById("copy-new-key").addEventListener("click", async () => {
        const val = document.getElementById("new-key-value").textContent;
        await navigator.clipboard.writeText(val);
        document.getElementById("copy-new-key").textContent = "Copied!";
        setTimeout(() => { document.getElementById("copy-new-key").textContent = "Copy Key"; }, 2000);
    });

    document.getElementById("refresh-logs-btn").addEventListener("click", () => {
        loadApiLogs();
        loadApiOverview();
    });
});
