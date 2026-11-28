// NotifyKit operator dashboard. All rendering goes through el()/textContent:
// API data is never parsed as HTML.
(() => {
  "use strict";
  const TOKEN_KEY = "notifykit.platformToken";
  const PROJECT_KEY = "notifykit.project";
  const $ = (id) => document.getElementById(id);
  const SVG = "http://www.w3.org/2000/svg";

  let token = sessionStorage.getItem(TOKEN_KEY) || "";
  let projectId = "";
  let nextCursor = "";
  let timer = null;

  // ------------------------------------------------------------ helpers
  function el(tag, attrs, ...children) {
    const n = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (v == null || v === false) continue;
      if (k === "class") n.className = v;
      else if (k.startsWith("on")) n.addEventListener(k.slice(2), v);
      else n.setAttribute(k, v === true ? "" : String(v));
    }
    for (const c of children.flat()) {
      if (c == null || c === false) continue;
      n.append(c instanceof Node ? c : document.createTextNode(String(c)));
    }
    return n;
  }
  function svg(tag, attrs, text) {
    const n = document.createElementNS(SVG, tag);
    for (const [k, v] of Object.entries(attrs || {})) n.setAttribute(k, String(v));
    if (text != null) n.textContent = text;
    return n;
  }
  const fmtNum = (n) => Number(n || 0).toLocaleString();
  function fmtTime(t) {
    if (!t) return "–";
    const d = new Date(t);
    return isNaN(d) ? "–" : d.toLocaleString();
  }
  function ago(t) {
    if (!t) return "never";
    const s = Math.round((Date.now() - new Date(t).getTime()) / 1000);
    if (s < 60) return s + "s ago";
    if (s < 3600) return Math.round(s / 60) + "m ago";
    if (s < 86400) return Math.round(s / 3600) + "h ago";
    return Math.round(s / 86400) + "d ago";
  }
  function statusBadge(s) {
    const cls = { ACCEPTED: "ok", DELIVERED: "ok", VERIFIED: "ok", PROCESSED: "ok",
      FAILED: "bad", UNKNOWN: "warn", RETRYING: "warn", PENDING: "neutral", PROCESSING: "neutral",
      CANCELLED: "neutral", UNVERIFIED: "warn" }[String(s).toUpperCase()] || "neutral";
    return el("span", { class: "badge " + cls }, s || "–");
  }
  function table(headers, rows, emptyText) {
    if (!rows.length) return el("p", { class: "empty" }, emptyText || "Nothing here.");
    return el("div", { class: "scroll" }, el("table", null,
      el("thead", null, el("tr", null, headers.map((h) =>
        el("th", { class: h.num ? "num" : null }, h.label || h)))),
      el("tbody", null, rows)));
  }
  function setContent(id, node) { $(id).replaceChildren(node); }

  class AuthError extends Error {}
  async function api(path, opts = {}) {
    const res = await fetch(path, {
      method: opts.method || "GET",
      headers: { Authorization: "Bearer " + token, Accept: "application/json" },
      cache: "no-store",
    });
    let body = null;
    try { body = await res.json(); } catch { /* non-JSON */ }
    if (res.status === 401) throw new AuthError("Token rejected");
    if (!res.ok || !body || !body.success) {
      const msg = body && body.error ? body.error.message : "HTTP " + res.status;
      throw new Error(msg);
    }
    return body.data;
  }
  const P = () => "/api/v1/platform/projects/" + encodeURIComponent(projectId);

  // -------------------------------------------------------------- auth
  function showLogin(msg) {
    stopTimer();
    token = "";
    sessionStorage.removeItem(TOKEN_KEY);
    $("app").hidden = true;
    $("login").hidden = false;
    $("loginError").hidden = !msg;
    $("loginError").textContent = msg || "";
    $("token").value = "";
    $("token").focus();
  }

  $("loginForm").addEventListener("submit", async (e) => {
    e.preventDefault();
    token = $("token").value.trim();
    try {
      await start();
      sessionStorage.setItem(TOKEN_KEY, token);
    } catch (err) {
      showLogin(err instanceof AuthError ? "That token was rejected." : "Could not reach the API: " + err.message);
    }
  });
  $("logout").addEventListener("click", () => showLogin(""));

  // ------------------------------------------------------------- start
  async function start() {
    const data = await api("/api/v1/platform/projects?limit=100");
    const items = data.items || [];
    const sel = $("project");
    sel.replaceChildren(...items.map((p) => el("option", { value: p.id }, p.slug + (p.status && p.status !== "ACTIVE" ? " (" + p.status + ")" : ""))));
    const saved = localStorage.getItem(PROJECT_KEY);
    projectId = items.some((p) => p.id === saved) ? saved : (items[0] && items[0].id) || "";
    sel.value = projectId;
    $("login").hidden = true;
    $("app").hidden = false;
    if (!projectId) {
      showBanner("No projects yet. Create one with POST /api/v1/platform/projects.");
      return;
    }
    await refreshAll();
    startTimer();
  }

  function showBanner(msg) { $("banner").hidden = !msg; $("banner").textContent = msg || ""; }

  async function refreshAll() {
    if (!projectId) return;
    const hours = $("range").value;
    const results = await Promise.allSettled([
      api(P() + "/overview?hours=" + hours).then(renderOverview),
      api(P() + "/providers").then(renderProviders),
      loadNotifications(true),
      api(P() + "/dlq?limit=50").then(renderDLQ),
    ]);
    const failed = results.filter((r) => r.status === "rejected").map((r) => r.reason);
    if (failed.some((e) => e instanceof AuthError)) { showLogin("Your token is no longer accepted."); return; }
    showBanner(failed.length ? "Some panels failed to load: " + failed.map((e) => e.message).join("; ") : "");
    $("updated").textContent = new Date().toLocaleTimeString();
  }

  function startTimer() { stopTimer(); if ($("auto").checked) timer = setInterval(refreshAll, 30000); }
  function stopTimer() { if (timer) clearInterval(timer); timer = null; }

  $("project").addEventListener("change", (e) => {
    projectId = e.target.value;
    localStorage.setItem(PROJECT_KEY, projectId);
    refreshAll();
  });
  $("range").addEventListener("change", refreshAll);
  $("refresh").addEventListener("click", refreshAll);
  $("auto").addEventListener("change", startTimer);
  $("more").addEventListener("click", () => loadNotifications(false).catch((e) => showBanner(e.message)));

  // ---------------------------------------------------------- overview
  function renderOverview(o) {
    const by = (pred) => o.deliveries.filter(pred).reduce((a, d) => a + d.count, 0);
    const total = by(() => true);
    const ok = by((d) => d.status === "ACCEPTED" || d.status === "DELIVERED");
    const failed = by((d) => d.status === "FAILED");
    const unknown = by((d) => d.status === "UNKNOWN");
    const inflight = by((d) => ["PENDING", "PROCESSING", "RETRYING"].includes(d.status));
    const rate = total ? Math.round((ok / total) * 1000) / 10 + "%" : "–";
    const lag = o.outbox_lag_seconds;

    const tile = (label, value, sub, cls) =>
      el("div", { class: "tile " + (cls || "") }, el("div", { class: "label" }, label),
        el("div", { class: "value" }, value), el("div", { class: "sub" }, sub || " "));
    $("tiles").replaceChildren(
      tile("Notifications", fmtNum(o.notifications), "last: " + ago(o.last_notification_at)),
      tile("Deliveries", fmtNum(total), inflight ? fmtNum(inflight) + " in flight" : ""),
      tile("Accepted", fmtNum(ok), "success " + rate, ok ? "ok" : ""),
      tile("Failed", fmtNum(failed), unknown ? fmtNum(unknown) + " unknown" : "", failed ? "bad" : (unknown ? "warn" : "")),
      tile("Dead-lettered", fmtNum(o.dead_lettered), "all time", o.dead_lettered ? "bad" : ""),
      tile("Outbox", fmtNum(o.outbox_pending) + " pending",
        (o.outbox_failed ? o.outbox_failed + " failed · " : "") + "lag " + (lag ? Math.round(lag) + "s" : "0s"),
        o.outbox_failed || lag > 60 ? "warn" : ""),
    );

    renderChart(o.hourly, Number($("range").value));

    setContent("statuses", table(["Channel", "Status", { label: "Count", num: true }],
      o.deliveries.map((d) => el("tr", null, el("td", null, d.channel), el("td", null, statusBadge(d.status)),
        el("td", { class: "num" }, fmtNum(d.count)))), "No deliveries in this period."));

    setContent("errors", table(["Provider", "Error code", { label: "Failed attempts", num: true }],
      o.errors.map((e) => el("tr", null, el("td", null, e.provider_type || "–"),
        el("td", { class: "mono" }, e.error_code || "–"), el("td", { class: "num" }, fmtNum(e.count)))),
      "No failed attempts in this period. 🎉"));
  }

  function renderChart(hourly, hours) {
    // Fill missing hours so the time axis is continuous.
    const span = Math.min(hours, 168);
    const now = new Date(); now.setMinutes(0, 0, 0);
    const map = new Map(hourly.map((b) => [new Date(b.hour).getTime(), b]));
    const buckets = [];
    for (let i = span - 1; i >= 0; i--) {
      const t = now.getTime() - i * 3600e3;
      buckets.push(map.get(t) || { hour: t, total: 0, failed: 0 });
    }
    const W = 800, H = 180, padL = 32, padB = 20, padT = 8;
    const max = Math.max(1, ...buckets.map((b) => b.total));
    const bw = (W - padL) / buckets.length;
    const y = (v) => H - padB - ((H - padB - padT) * v) / max;
    const root = svg("svg", { viewBox: `0 0 ${W} ${H}`, preserveAspectRatio: "none", role: "img",
      "aria-label": "Deliveries per hour" });
    for (const v of [0, Math.round(max / 2), max]) {
      root.append(svg("line", { class: "grid-line", x1: padL, x2: W, y1: y(v), y2: y(v) }));
      root.append(svg("text", { class: "axis", x: padL - 4, y: y(v) + 3, "text-anchor": "end" }, v));
    }
    const labelEvery = Math.ceil(buckets.length / 8);
    buckets.forEach((b, i) => {
      const x = padL + i * bw + 1, w = Math.max(1, bw - 2);
      const total = svg("rect", { class: "bar", x, y: y(b.total), width: w, height: H - padB - y(b.total) });
      total.append(svg("title", null, `${new Date(b.hour).toLocaleString()}: ${b.total} total, ${b.failed} failed`));
      root.append(total);
      if (b.failed) root.append(svg("rect", { class: "bar failed", x, y: y(b.failed), width: w, height: H - padB - y(b.failed) }));
      if (i % labelEvery === 0) {
        const d = new Date(b.hour);
        const label = span > 24 ? d.toLocaleDateString(undefined, { month: "short", day: "numeric" }) : d.getHours() + ":00";
        root.append(svg("text", { class: "axis", x: x + w / 2, y: H - 6, "text-anchor": "middle" }, label));
      }
    });
    setContent("chart", root);
  }

  // --------------------------------------------------------- providers
  function renderProviders(data) {
    const items = data.items || [];
    const channels = ["EMAIL", "PUSH"];
    const rows = channels.map((ch) => {
      const p = items.find((i) => String(i.channel).toUpperCase() === ch);
      if (!p) return el("tr", null, el("td", null, ch), el("td", { colspan: 2 }, el("span", { class: "badge bad" }, "not configured")));
      return el("tr", null,
        el("td", null, ch),
        el("td", null, p.provider, el("div", { class: "muted small" }, "v" + p.version + (p.enabled ? "" : " · disabled"))),
        el("td", null, statusBadge(p.enabled ? p.verification_status : "DISABLED"),
          el("div", { class: "muted small" }, p.verified_at ? "verified " + ago(p.verified_at) : ""),
          p.verification_error ? el("div", { class: "reason" }, p.verification_error) : null));
    });
    setContent("providers", table(["Channel", "Provider", "Status"], rows));
  }

  // ----------------------------------------------------- notifications
  async function loadNotifications(reset) {
    const q = "?limit=25" + (!reset && nextCursor ? "&cursor=" + encodeURIComponent(nextCursor) : "");
    const data = await api(P() + "/notifications" + q);
    nextCursor = data.next_cursor || "";
    $("more").hidden = !nextCursor;
    const rows = (data.items || []).map(notificationRow);
    if (reset) {
      setContent("notifications", table(["When", "Type", "Title", "Channels", "Target"], rows, "No notifications sent yet."));
    } else {
      const tbody = $("notifications").querySelector("tbody");
      if (tbody) tbody.append(...rows);
    }
  }

  function notificationRow(n) {
    const target = n.target ? n.target.type + (n.target.user_ids && n.target.user_ids.length ? " · " + n.target.user_ids.length + " user(s)" : "") : "–";
    const tr = el("tr", { class: "click", title: n.id },
      el("td", null, fmtTime(n.created_at), el("div", { class: "muted small" }, ago(n.created_at))),
      el("td", null, n.type),
      el("td", null, n.title || el("span", { class: "muted" }, "(no title)")),
      el("td", null, (n.channels || []).join(", ")),
      el("td", null, target));
    tr.addEventListener("click", () => toggleDetail(tr, 5, () => loadDeliveries(n.id)));
    return tr;
  }

  async function toggleDetail(tr, cols, loader) {
    const next = tr.nextElementSibling;
    if (next && next.classList.contains("detail")) { next.remove(); return; }
    const cell = el("td", { colspan: cols }, el("span", { class: "muted" }, "Loading…"));
    tr.after(el("tr", { class: "detail" }, cell));
    try { cell.replaceChildren(await loader()); }
    catch (e) { cell.replaceChildren(el("span", { class: "error" }, e.message)); }
  }

  async function loadDeliveries(nid) {
    const data = await api(P() + "/notifications/" + encodeURIComponent(nid) + "/deliveries");
    const rows = (data.items || []).map((d) => {
      const tr = el("tr", { class: "click", title: d.id },
        el("td", null, d.channel),
        el("td", null, d.external_user_id, el("div", { class: "muted small mono" }, d.recipient)),
        el("td", null, statusBadge(d.status), d.dead_lettered_at ? el("div", { class: "muted small" }, "dead-lettered") : null),
        el("td", { class: "num" }, d.attempt_count + (d.retry_cycle ? " (cycle " + d.retry_cycle + ")" : "")),
        el("td", null, d.sent_at ? fmtTime(d.sent_at) : (d.next_retry_at ? "retry " + fmtTime(d.next_retry_at) : "–"),
          d.failure_reason ? el("div", { class: "reason" }, d.failure_reason) : null));
      tr.addEventListener("click", (e) => { e.stopPropagation(); toggleDetail(tr, 5, () => loadAttempts(d.id)); });
      return tr;
    });
    return table(["Channel", "User / recipient", "Status", { label: "Attempts", num: true }, "Sent / next retry"], rows,
      "No deliveries (no eligible recipients or all opted out).");
  }

  async function loadAttempts(did) {
    const data = await api(P() + "/deliveries/" + encodeURIComponent(did) + "/attempts");
    return table(["#", "When", "Status", "Provider", "Error"], (data.items || []).map((a) =>
      el("tr", null,
        el("td", null, a.attempt_number + (a.retry_cycle ? "/c" + a.retry_cycle : "")),
        el("td", null, fmtTime(a.attempted_at)),
        el("td", null, statusBadge(a.status)),
        el("td", null, a.provider_type || "–", a.provider_message_id ? el("div", { class: "muted small mono" }, a.provider_message_id) : null),
        el("td", null, a.error_code ? el("span", { class: "mono" }, a.error_code) : "–",
          a.error_message ? el("div", { class: "reason" }, a.error_message) : null))), "No attempts yet.");
  }

  // --------------------------------------------------------------- DLQ
  function renderDLQ(data) {
    const rows = (data.items || []).map((d) => {
      const btn = el("button", { class: "sm" }, "Retry");
      btn.addEventListener("click", async () => {
        if (!confirm("Retry this delivery now?")) return;
        btn.disabled = true; btn.textContent = "Retrying…";
        try {
          await api(P() + "/dlq/" + encodeURIComponent(d.delivery_id) + "/retry", { method: "POST" });
          btn.textContent = "Queued ✓";
          setTimeout(refreshAll, 1500);
        } catch (e) {
          btn.disabled = false; btn.textContent = "Retry";
          showBanner("Retry failed: " + e.message);
        }
      });
      return el("tr", null,
        el("td", null, fmtTime(d.dead_lettered_at), el("div", { class: "muted small" }, ago(d.dead_lettered_at))),
        el("td", null, d.notification_type, el("div", { class: "muted small" }, d.title || "")),
        el("td", null, d.channel, el("div", { class: "muted small mono" }, d.recipient)),
        el("td", null, d.external_user_id),
        el("td", { class: "num" }, d.attempt_count),
        el("td", null, el("div", { class: "reason" }, d.failure_reason || "–")),
        el("td", null, btn));
    });
    setContent("dlq", table(["Dead-lettered", "Type", "Channel / recipient", "User", { label: "Attempts", num: true }, "Reason", ""],
      rows, "Dead-letter queue is empty."));
  }

  // -------------------------------------------------------------- boot
  if (token) start().catch((e) => showLogin(e instanceof AuthError ? "" : "Could not reach the API: " + e.message));
  else showLogin("");
})();
