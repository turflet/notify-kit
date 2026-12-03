// Small Project — browser side. Talks ONLY to this app's backend (/app/*).
// Everything is rendered with textContent, never innerHTML, because titles,
// bodies and error messages come from other systems.
"use strict";

const $ = (sel, root = document) => root.querySelector(sel);
const $$ = (sel, root = document) => [...root.querySelectorAll(sel)];

function h(tag, attrs = {}, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k === "class") el.className = v;
    else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "text") el.textContent = v;
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const kid of kids.flat()) {
    if (kid === null || kid === undefined || kid === false) continue;
    el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
  return el;
}

const fmtDate = (s) => (s ? new Date(s).toLocaleString() : "—");
const statusTag = (s) => h("span", { class: `status s-${s}` }, s ?? "—");
const json = (v) => h("pre", { class: "json" }, JSON.stringify(v, null, 2));
const table = (headers, rows) =>
  h("div", { class: "tablewrap" }, h("table", {}, h("thead", {}, h("tr", {}, headers.map((x) => h("th", {}, x)))), h("tbody", {}, rows)));

let me = null;

// ------------------------------------------------------------------ backend calls + log

async function api(method, path, body) {
  const started = Date.now();
  let res;
  let out;
  try {
    res = await fetch(path, {
      method,
      credentials: "same-origin",
      headers: body !== undefined ? { "Content-Type": "application/json" } : {},
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
    out = await res.json();
  } catch (e) {
    out = { ok: false, error: { code: "BACKEND_UNREACHABLE", message: `Small Project backend did not answer: ${e.message}`, source: "app" }, calls: [] };
  }
  logGroup(method, path, res?.status ?? 0, out, Date.now() - started);
  if (res?.status === 401 && out.error?.source === "app" && out.error.code === "NOT_LOGGED_IN") showAuth();
  return out;
}

const MAX_GROUPS = 80;

function logGroup(method, path, status, out, ms) {
  const list = $("#log-list");
  const calls = out.calls || [];
  const head = h(
    "div",
    { class: "group-head" },
    h("span", { class: `code-tag ${out.ok ? "ok-c" : "err-c"}` }, status || "ERR"),
    h("span", { class: "path" }, `${method} ${path}`),
    h("time", {}, `${new Date().toLocaleTimeString()} · ${ms} ms`),
  );
  const group = h("div", { class: "group" }, head);

  if (out.error?.source === "app") {
    group.append(
      h("div", { class: "call" }, h("div", { class: "call-line" }, h("span", { class: "keytag" }, "Small Project"), h("span", { class: "code-tag err-c" }, out.error.code), h("span", {}, out.error.message))),
    );
  }
  if (!calls.length && out.error?.source !== "app") {
    group.append(h("div", { class: "call kv" }, "No NotifyKit call (handled by Small Project only)."));
  }
  for (const c of calls) group.append(renderCall(c));
  list.prepend(group);
  while (list.children.length > MAX_GROUPS) list.lastChild.remove();
}

function renderCall(c) {
  const cls = c.ok ? "ok-c" : c.status === 429 || c.status === 0 ? "warn-c" : "err-c";
  const keyLabel = { server: "server key", management: "management key", none: "no auth" }[c.key] || c.key;
  const line = h(
    "div",
    { class: "call-line" },
    h("span", { class: "keytag" }, `NotifyKit · ${keyLabel}`),
    h("span", { class: `code-tag ${cls}` }, c.status || "—"),
    h("span", { class: "path" }, `${c.method} ${c.path}`),
    c.error ? h("span", { class: `code-tag ${cls}` }, c.error.code) : c.ok ? h("span", { class: "code-tag ok-c" }, "success") : null,
    h("span", { class: "kv" }, `${c.durationMs ?? "?"} ms`),
  );
  const meta = [];
  if (c.requestId) meta.push(`X-Request-ID: ${c.requestId}`);
  if (c.replayed) meta.push("Idempotent-Replayed: true");
  if (c.retryAfter) meta.push(`Retry-After: ${c.retryAfter}`);
  if (c.requestHeaders) for (const [k, v] of Object.entries(c.requestHeaders)) meta.push(`sent ${k}: ${v}`);
  const el = h("div", { class: "call" }, line);
  if (c.error?.message) el.append(h("div", { class: cls }, c.error.message));
  if (c.error?.details?.length) el.append(h("ul", { class: "kv" }, c.error.details.map((d) => h("li", {}, `${d.field || "?"}: ${d.reason || ""}`))));
  if (meta.length) el.append(h("div", { class: "kv" }, meta.join(" · ")));
  const det = h("details", {}, h("summary", { class: "small" }, "request / response"));
  if (c.request !== undefined) det.append(h("div", { class: "kv" }, "Request body"), json(c.request));
  det.append(h("div", { class: "kv" }, "Response body"), json(c.response ?? null));
  el.append(det);
  return el;
}

/** Inline result banner for a panel. */
function banner(target, out, okText) {
  const el = typeof target === "string" ? $(target) : target;
  const box = h("div", { class: `banner ${out.ok ? "ok" : "err"}` });
  if (out.ok) {
    box.append(h("b", {}, "✓ "), okText || "Success");
  } else {
    const e = out.error || { code: "UNKNOWN", message: "Unknown error" };
    box.append(h("b", { class: "code" }, e.code), " — ", e.message || "");
    if (e.details?.length) box.append(h("ul", {}, e.details.map((d) => h("li", {}, `${d.field || "?"}: ${d.reason || ""}`))));
    const last = (out.calls || []).at(-1);
    const meta = [];
    meta.push(e.source === "app" ? "from Small Project" : `from NotifyKit${last ? ` · HTTP ${last.status}` : ""}`);
    if (e.request_id || last?.requestId) meta.push(`request id ${e.request_id || last.requestId}`);
    box.append(h("div", { class: "meta" }, meta.join(" · ")));
  }
  const lastCall = (out.calls || []).at(-1);
  if (out.ok && lastCall?.replayed) box.append(h("div", { class: "meta" }, "Idempotent-Replayed: true — NotifyKit returned the original 202 body; no new notification was created."));
  if (out.warning) el.append(h("div", { class: "banner warn" }, out.warning));
  el.prepend(box);
  return box;
}

function clear(sel) {
  const el = typeof sel === "string" ? $(sel) : sel;
  el.replaceChildren();
  return el;
}

// ------------------------------------------------------------------ auth view

function showAuth() {
  me = null;
  $("#app-view").hidden = true;
  $("#whoami").hidden = true;
  $("#auth-view").hidden = false;
}

async function showApp(user) {
  me = user;
  $("#auth-view").hidden = true;
  $("#app-view").hidden = false;
  $("#whoami").hidden = false;
  $("#who-email").textContent = user.email;
  $("#who-admin").hidden = !user.is_admin;
  $("#admin-tab-btn").hidden = !user.is_admin;
  $("#admin-notifs").hidden = !user.is_admin;
  $$("#send-recipient option[data-admin]").forEach((o) => (o.disabled = !user.is_admin));
  renderAccount();
  await loadTypesForSend();
  refreshMine();
  refreshUnread();
}

$("#tab-login").addEventListener("click", () => switchAuth("login"));
$("#tab-register").addEventListener("click", () => switchAuth("register"));
function switchAuth(which) {
  $("#tab-login").classList.toggle("active", which === "login");
  $("#tab-register").classList.toggle("active", which === "register");
  $("#login-form").hidden = which !== "login";
  $("#register-form").hidden = which !== "register";
  clear("#auth-result");
}

$("#login-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const f = new FormData(e.target);
  const out = await api("POST", "/app/login", { email: f.get("email"), password: f.get("password") });
  clear("#auth-result");
  if (out.ok) {
    e.target.reset();
    showApp(out.data.user);
  } else banner("#auth-result", out);
});

$("#register-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const f = new FormData(e.target);
  const out = await api("POST", "/app/register", { name: f.get("name"), email: f.get("email"), password: f.get("password") });
  clear("#auth-result");
  if (out.ok) {
    e.target.reset();
    await showApp(out.data.user);
    if (out.warning) banner("#account-result", out, "Account created");
  } else banner("#auth-result", out);
});

$("#logout").addEventListener("click", async () => {
  await api("POST", "/app/logout", {});
  showAuth();
});

// ------------------------------------------------------------------ tabs

$("#tabs").addEventListener("click", (e) => {
  const b = e.target.closest("button[data-tab]");
  if (b) openTab(b.dataset.tab);
});

function openTab(name) {
  $$("#tabs button").forEach((b) => b.classList.toggle("active", b.dataset.tab === name));
  $$("main .panel").forEach((p) => (p.hidden = p.dataset.panel !== name));
  if (name !== "status") stopAuto();
  if (name === "inbox") loadInbox();
  if (name === "preferences") loadPrefs();
  if (name === "devices") loadDevices();
  if (name === "status") refreshMine();
  if (name === "account") renderAccount();
}

$("#admin-subtabs").addEventListener("click", (e) => {
  const b = e.target.closest("button[data-sub]");
  if (!b) return;
  $$("#admin-subtabs button").forEach((x) => x.classList.toggle("active", x === b));
  $$("[data-subpanel]").forEach((p) => (p.hidden = p.dataset.subpanel !== b.dataset.sub));
});

// ------------------------------------------------------------------ send

async function loadTypesForSend() {
  // The preferences call lists every project type — handy for the dropdown.
  const out = await api("GET", "/app/preferences");
  const sel = clear("#send-type");
  const types = out.ok ? out.data.preferences.map((p) => p.type) : ["ORDER_CREATED", "ANNOUNCEMENT", "MARKETING", "SECURITY_ALERT"];
  for (const t of types) sel.append(h("option", { value: t, selected: t === "ANNOUNCEMENT" }, t));
}

$("#send-recipient").addEventListener("change", async (e) => {
  const wrap = $("#send-user-wrap");
  wrap.hidden = e.target.value !== "user";
  if (e.target.value === "user") {
    const out = await api("GET", "/app/users");
    const sel = clear("#send-user");
    if (out.ok) for (const u of out.data.items) sel.append(h("option", { value: u.id }, `${u.email} (${u.id})`));
  }
});

$("#idem-gen").addEventListener("click", () => {
  $("#idem-key").value = `sp-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
});

// Known templates, so the form can pre-fill sensible variables, type and
// channels. A real app generates and stores the OTP on its backend; the
// sample values here are only there to show the rendered email. A template
// you add in the database that is not listed here still works: add an
// <option> for it, and (optionally) an entry here for the pre-filled vars.
const TEMPLATE_SAMPLES = {
  otp_email: {
    type: "OTP",
    channels: ["EMAIL"],
    vars: () => ({
      app_name: "Small Project",
      otp: String(crypto.getRandomValues(new Uint32Array(1))[0] % 1000000).padStart(6, "0"),
      expires_minutes: 5,
    }),
  },
  welcome_email: {
    type: "ANNOUNCEMENT",
    channels: ["EMAIL"],
    vars: () => ({ app_name: "Small Project", user_name: "Vishal" }),
  },
};

$("#send-template").addEventListener("change", (e) => {
  const form = $("#send-form");
  const preset = TEMPLATE_SAMPLES[e.target.value];
  const usingTemplate = e.target.value !== "";
  // A template fills title/body/html_body, so hide and disable those fields:
  // disabled fields are left out of FormData, so the template is used.
  $$("#send-form [data-content]").forEach((label) => {
    label.hidden = usingTemplate;
    label.querySelector("input, textarea").disabled = usingTemplate;
  });
  // The variables box is editable whenever a template is selected, even one
  // with no preset: start it from an empty object you can fill in.
  $("#send-vars-wrap").hidden = !usingTemplate;
  form.elements.template_vars.disabled = !usingTemplate;
  if (!usingTemplate) return;
  form.elements.template_vars.value = JSON.stringify(preset ? preset.vars() : {}, null, 2);
  if (preset) {
    form.elements.type.value = preset.type;
    form.elements.priority.value = preset.type === "OTP" ? "HIGH" : "NORMAL";
    $$('#send-form input[name="ch"]').forEach((c) => (c.checked = preset.channels.includes(c.value)));
  }
});

let lastSendPayload = null;

function sendPayloadFromForm(form) {
  const f = new FormData(form);
  const scheduled = f.get("scheduled_at");
  return {
    recipient: f.get("recipient"),
    user_id: f.get("user_id") || undefined,
    type: f.get("type"),
    channels: f.getAll("ch"),
    priority: f.get("priority"),
    title: f.get("title"),
    body: f.get("body"),
    html_body: f.get("html_body"),
    template: f.get("template") || undefined,
    template_vars: f.get("template_vars") || undefined,
    data: f.get("data") || undefined,
    // datetime-local is local time; convert to an absolute UTC instant.
    scheduled_at: scheduled ? new Date(scheduled).toISOString() : undefined,
    idempotency_key: f.get("idempotency_key") || undefined,
  };
}

async function doSend(payload) {
  lastSendPayload = payload;
  $("#send-again").disabled = false;
  const out = await api("POST", "/app/send", payload);
  const el = clear("#send-result");
  if (!out.ok) return banner(el, out);
  const d = out.data;
  banner(el, out, `202 Accepted — notification ${d.notification_id} is durably stored (not yet delivered).`);
  el.append(
    table(
      ["recipients", "email deliveries", "push deliveries", "scheduled_at", "truncated"],
      [h("tr", {}, h("td", {}, d.recipient_count), h("td", {}, d.email_deliveries), h("td", {}, d.push_deliveries), h("td", {}, d.scheduled_at ? fmtDate(d.scheduled_at) : "now"), h("td", {}, String(d.deliveries_truncated)))],
    ),
    table(
      ["delivery id", "user", "channel", "status"],
      (d.deliveries || []).map((x) => h("tr", {}, h("td", { class: "mono" }, x.delivery_id), h("td", { class: "mono" }, x.external_user_id), h("td", {}, x.channel), h("td", {}, statusTag(x.status)))),
    ),
    h("button", { onclick: () => viewStatus(d.notification_id) }, "View delivery status →"),
  );
  refreshMine();
}

$("#send-form").addEventListener("submit", (e) => {
  e.preventDefault();
  doSend(sendPayloadFromForm(e.target));
});
$("#send-again").addEventListener("click", () => lastSendPayload && doSend(lastSendPayload));

// ------------------------------------------------------------------ status

async function refreshMine() {
  const out = await api("GET", "/app/my-notifications");
  if (!out.ok) return;
  const sel = $("#status-mine");
  const current = sel.value;
  sel.replaceChildren(h("option", { value: "" }, "— my sent notifications —"));
  for (const n of out.data.items) {
    sel.append(h("option", { value: n.notificationId, selected: n.notificationId === current }, `${new Date(n.createdAt).toLocaleTimeString()} · ${n.type} · ${n.channels.join("+")} → ${n.recipient}${n.scheduledAt ? " (scheduled)" : ""}`));
  }
}

$("#status-mine").addEventListener("change", (e) => {
  if (e.target.value) viewStatus(e.target.value);
});
$("#status-load").addEventListener("click", () => loadStatus($("#status-id").value.trim()));

function viewStatus(id) {
  openTab("status");
  $("#status-id").value = id;
  loadStatus(id);
}

let autoTimer = null;
function stopAuto() {
  clearInterval(autoTimer);
  autoTimer = null;
  $("#status-auto").checked = false;
}
$("#status-auto").addEventListener("change", (e) => {
  clearInterval(autoTimer);
  autoTimer = e.target.checked ? setInterval(() => loadStatus($("#status-id").value.trim(), true), 5000) : null;
});

async function loadStatus(id, quiet = false) {
  if (!id) return;
  const out = await api("GET", `/app/notifications/${encodeURIComponent(id)}/status`);
  const el = clear("#status-result");
  if (!out.ok) {
    if (quiet) stopAuto();
    return banner(el, out);
  }
  const { notification: n, deliveries } = out.data;
  banner(el, out, `${n.type} · "${n.title}" · priority ${n.priority} · channels ${n.channels.join(", ")}`);
  el.append(
    h("div", { class: "kv" }, `id ${n.id} · created ${fmtDate(n.created_at)} · scheduled ${n.scheduled_at ? fmtDate(n.scheduled_at) : "no"} · target ${n.target?.type || "recipients"}`),
    h("details", {}, h("summary", {}, "notification body / html / data"), json({ body: n.body, html_body: n.html_body, data: n.data })),
  );
  if (out.data.deliveries_total > out.data.deliveries_shown) {
    el.append(h("div", { class: "banner warn" }, `Showing attempts for the first ${out.data.deliveries_shown} of ${out.data.deliveries_total} deliveries.`));
  }
  const rows = [];
  for (const d of deliveries) {
    rows.push(
      h(
        "tr",
        {},
        h("td", {}, d.channel),
        h("td", { class: "mono" }, d.recipient || d.external_user_id),
        h("td", {}, statusTag(d.status), d.dead_lettered_at ? h("div", { class: "err-c small" }, "dead-lettered") : null),
        h("td", {}, `${d.attempt_count} (cycle ${d.retry_cycle})`),
        h("td", {}, d.next_retry_at ? fmtDate(d.next_retry_at) : "—"),
        h("td", {}, d.sent_at ? fmtDate(d.sent_at) : "—"),
        h("td", {}, d.failure_reason || ""),
        h("td", {}, h("button", { class: "ghost small", onclick: () => deliveryDetail(n.id, d.id) }, "Details")),
      ),
    );
    const attempts = d.attempts || [];
    rows.push(
      h(
        "tr",
        { class: "sub" },
        h(
          "td",
          { colspan: "8" },
          d.attempts === null
            ? `attempts unavailable: ${d.attempts_error?.code}`
            : attempts.length === 0
              ? "No attempts yet — the worker hasn't picked it up (PENDING) or it's scheduled."
              : table(
                  ["#", "cycle", "status", "provider", "error", "at"],
                  attempts.map((a) =>
                    h(
                      "tr",
                      {},
                      h("td", {}, a.attempt_number),
                      h("td", {}, a.retry_cycle),
                      h("td", {}, statusTag(a.status)),
                      h("td", {}, a.provider_type ? `${a.provider_type} v${a.provider_config_version ?? "?"}` : "—"),
                      h("td", {}, a.error_code ? `${a.error_code}${a.error_message ? `: ${a.error_message}` : ""}` : ""),
                      h("td", {}, fmtDate(a.attempted_at)),
                    ),
                  ),
                ),
        ),
      ),
    );
  }
  el.append(table(["channel", "recipient", "status", "attempts", "next retry", "sent", "failure", ""], rows), h("div", { id: "delivery-detail" }));
}

async function deliveryDetail(nid, did) {
  const out = await api("GET", `/app/notifications/${encodeURIComponent(nid)}/deliveries/${encodeURIComponent(did)}`);
  const el = $("#delivery-detail") || $("#status-result");
  el.replaceChildren(h("h3", {}, `Delivery ${did}`), out.ok ? json(out.data) : h("div"));
  if (!out.ok) banner(el, out);
}

let allCursor = null;
$("#all-notifs-load").addEventListener("click", () => loadAllNotifs(false));
async function loadAllNotifs(more) {
  const q = more && allCursor ? `?cursor=${encodeURIComponent(allCursor)}` : "";
  const out = await api("GET", `/app/admin/notifications${q}`);
  const el = $("#all-notifs-result");
  if (!more) el.replaceChildren();
  $("#all-notifs-more")?.remove();
  if (!out.ok) return banner(el, out);
  allCursor = out.data.next_cursor || null;
  el.append(
    table(
      ["created", "type", "title", "channels", "target", ""],
      out.data.items.map((n) =>
        h("tr", {}, h("td", {}, fmtDate(n.created_at)), h("td", {}, n.type), h("td", {}, n.title), h("td", {}, n.channels.join(", ")), h("td", {}, n.target?.type || ""), h("td", {}, h("button", { class: "ghost small", onclick: () => viewStatus(n.id) }, "Status"))),
      ),
    ),
  );
  if (allCursor) el.append(h("button", { id: "all-notifs-more", class: "ghost", onclick: () => loadAllNotifs(true) }, "Load more (next_cursor)"));
}

// ------------------------------------------------------------------ inbox

let inboxCursor = null;

async function refreshUnread() {
  const out = await api("GET", "/app/inbox?limit=1");
  const b = $("#unread-badge");
  if (out.ok && out.data.unread_count > 0) {
    b.textContent = out.data.unread_count;
    b.hidden = false;
  } else b.hidden = true;
}

$("#inbox-load").addEventListener("click", () => loadInbox());
async function loadInbox(more = false) {
  const q = more && inboxCursor ? `?cursor=${encodeURIComponent(inboxCursor)}` : "";
  const out = await api("GET", `/app/inbox${q}`);
  const el = $("#inbox-result");
  if (!more) el.replaceChildren();
  $("#inbox-more")?.remove();
  if (!out.ok) return banner(el, out);
  inboxCursor = out.data.next_cursor || null;
  const b = $("#unread-badge");
  b.textContent = out.data.unread_count;
  b.hidden = !out.data.unread_count;
  if (!more) el.append(h("p", {}, h("b", {}, out.data.unread_count), " unread"));
  if (!out.data.items.length && !more) el.append(h("p", { class: "muted" }, "Inbox is empty. Send yourself a notification from the Send tab."));
  else
    el.append(
      table(
        ["received", "type", "title", "body", "priority", ""],
        out.data.items.map((it) =>
          h(
            "tr",
            { class: it.is_read ? "" : "unread" },
            h("td", {}, fmtDate(it.created_at)),
            h("td", {}, it.type),
            h("td", {}, it.title),
            h("td", {}, it.body),
            h("td", {}, it.priority),
            h("td", {}, it.is_read ? h("span", { class: "muted small" }, `read ${fmtDate(it.read_at)}`) : h("button", { class: "ghost small", onclick: () => markRead(it.notification_id) }, "Mark read")),
          ),
        ),
      ),
    );
  if (inboxCursor) el.append(h("button", { id: "inbox-more", class: "ghost", onclick: () => loadInbox(true) }, "Load more (next_cursor)"));
}

async function markRead(nid) {
  const out = await api("POST", `/app/inbox/${encodeURIComponent(nid)}/read`, {});
  await loadInbox();
  banner("#inbox-result", out, `Marked read at ${fmtDate(out.data?.read_at)} (PATCH is idempotent — try again to see)`);
}

$("#inbox-readall").addEventListener("click", async () => {
  const out = await api("POST", "/app/inbox/read-all", {});
  await loadInbox();
  banner("#inbox-result", out, `updated_count: ${out.data?.updated_count}`);
});

// ------------------------------------------------------------------ preferences

let prefs = [];

$("#prefs-load").addEventListener("click", () => loadPrefs());
async function loadPrefs() {
  const out = await api("GET", "/app/preferences");
  if (!out.ok) return banner(clear("#prefs-result"), out);
  prefs = out.data.preferences;
  renderPrefs();
}

function renderPrefs() {
  const el = clear("#prefs-result");
  const box = (p, field) =>
    h("input", {
      type: "checkbox",
      checked: p[field],
      // Mandatory types can't be switched off — but leave them clickable so you can watch NotifyKit refuse with a 400.
      onchange: (e) => (p[field] = e.target.checked),
    });
  el.append(
    table(
      ["type", "category", "mandatory", "email", "push"],
      prefs.map((p) => h("tr", {}, h("td", { class: "mono" }, p.type), h("td", {}, p.category || ""), h("td", {}, p.mandatory ? "yes" : ""), h("td", {}, box(p, "email_enabled")), h("td", {}, box(p, "push_enabled")))),
    ),
    h("p", { class: "hint" }, "Tip: untick a mandatory type and save to see NotifyKit's 400 INVALID_REQUEST."),
  );
}

async function savePrefs(list, okText) {
  const out = await api("PUT", "/app/preferences", { preferences: list.map((p) => ({ type: p.type, email_enabled: p.email_enabled, push_enabled: p.push_enabled })) });
  if (out.ok) {
    prefs = out.data.preferences;
    renderPrefs();
  }
  banner("#prefs-result", out, okText);
}

$("#prefs-save").addEventListener("click", () => savePrefs(prefs, "Preferences saved"));
$("#prefs-marketing").addEventListener("click", async () => {
  if (!prefs.length) await loadPrefs();
  const marketing = prefs.filter((p) => p.category === "MARKETING").map((p) => ({ ...p, email_enabled: true, push_enabled: true }));
  if (!marketing.length) return banner(clear("#prefs-result"), { ok: false, error: { code: "NO_MARKETING_TYPES", message: "This project has no MARKETING-category types.", source: "app" } });
  savePrefs(marketing, `Opted in to ${marketing.map((p) => p.type).join(", ")} (email + push)`);
});

// ------------------------------------------------------------------ devices

$("#device-gen").addEventListener("click", () => {
  const bytes = crypto.getRandomValues(new Uint8Array(48));
  $("#device-token").value = "fake-fcm-" + [...bytes].map((b) => b.toString(16).padStart(2, "0")).join("");
});

$("#device-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const f = new FormData(e.target);
  const out = await api("POST", "/app/devices", { fcm_token: f.get("fcm_token"), platform: f.get("platform") });
  await loadDevices();
  banner("#devices-result", out, `201 Created — device ${out.data?.device_id} (${out.data?.platform}), active: ${out.data?.is_active}`);
  if (out.ok) e.target.reset();
});

async function loadDevices() {
  const out = await api("GET", "/app/devices");
  const el = clear("#devices-result");
  if (!out.ok) return banner(el, out);
  if (!out.data.items.length) return el.append(h("p", { class: "muted" }, "No devices registered from this app yet."));
  el.append(
    table(
      ["device id", "platform", "token", "registered", ""],
      out.data.items.map((d) =>
        h("tr", {}, h("td", { class: "mono" }, d.id), h("td", {}, d.platform), h("td", { class: "mono" }, d.tokenHint), h("td", {}, fmtDate(d.createdAt)), h("td", {}, h("button", { class: "danger small", onclick: () => removeDevice(d.id) }, "Remove"))),
      ),
    ),
  );
}

async function removeDevice(id) {
  const out = await api("DELETE", `/app/devices/${encodeURIComponent(id)}`);
  await loadDevices();
  banner("#devices-result", out, `Device ${id} deactivated`);
}

// ------------------------------------------------------------------ account

async function renderAccount() {
  const out = await api("GET", "/app/me");
  if (!out.ok) return;
  me = out.data.user;
  const nk = out.data.notifykit;
  $("#account-info").replaceChildren(
    table(
      ["", ""],
      [
        ["Email", me.email],
        ["Name", me.name],
        ["external_user_id (sent to NotifyKit)", me.external_user_id],
        ["Synced to NotifyKit", me.notifykit_synced_at ? fmtDate(me.notifykit_synced_at) : "not yet — press Re-sync"],
        ["Admin in Small Project", me.is_admin ? "yes" : "no"],
        ["NotifyKit URL", nk.url],
        ["Server key (on the backend)", nk.server_key || "NOT SET"],
        ["Management key (on the backend)", nk.management_key || "NOT SET"],
      ].map(([k, v]) => h("tr", {}, h("th", {}, k), h("td", { class: "mono" }, v))),
    ),
  );
}

$("#account-sync").addEventListener("click", async () => {
  const out = await api("POST", "/app/me/sync", {});
  await renderAccount();
  banner(clear("#account-result"), out, "Synced: NotifyKit upserted this user (email, name)");
  if (out.ok) $("#account-result").append(json(out.data));
});

$("#account-delete").addEventListener("click", async () => {
  if (!confirm("Delete your account here AND your recipient data in NotifyKit (inbox, preferences, devices)? Pending deliveries are cancelled.")) return;
  const out = await api("DELETE", "/app/me");
  if (out.ok) {
    showAuth();
    banner("#auth-result", out, "Account deleted (DELETE /api/v1/users/{id})");
  } else banner(clear("#account-result"), out);
});

// ------------------------------------------------------------------ admin: project

$("#project-load").addEventListener("click", async () => {
  const out = await api("GET", "/app/admin/project");
  const el = clear("#project-result");
  banner(el, out, "Loaded");
  if (!out.data) return;
  const d = out.data;
  el.append(
    table(
      ["check", "result"],
      [
        h("tr", {}, h("th", {}, "GET /healthz"), h("td", {}, statusTag(d.healthz.status === 200 ? "ok" : "err"), " ", JSON.stringify(d.healthz.body))),
        h("tr", {}, h("th", {}, "GET /readyz"), h("td", {}, statusTag(d.readyz.status === 200 ? "ok" : "err"), " ", JSON.stringify(d.readyz.body))),
      ],
    ),
    h("h3", {}, "GET /project with the management key"),
    json(d.management_key),
    h("h3", {}, "GET /project with the server key"),
    json(d.server_key),
  );
});

// ------------------------------------------------------------------ admin: providers

$("#providers-load").addEventListener("click", loadProviders);
async function loadProviders() {
  const out = await api("GET", "/app/admin/providers");
  const el = clear("#providers-result");
  if (!out.ok) return banner(el, out);
  if (!out.data.items.length) return el.append(h("p", { class: "muted" }, "No providers configured. Sends will fail with PROVIDER_NOT_CONFIGURED (there is no fallback)."));
  el.append(
    table(
      ["channel", "provider", "enabled", "verification", "version", "credentials", "settings", "updated"],
      out.data.items.map((p) =>
        h(
          "tr",
          {},
          h("td", {}, p.channel),
          h("td", {}, p.provider),
          h("td", {}, String(p.enabled)),
          h("td", {}, statusTag(p.verification_status), p.verification_error ? h("div", { class: "err-c small" }, p.verification_error) : null),
          h("td", {}, p.version),
          h("td", { class: "mono" }, p.credentials_hint),
          h("td", { class: "mono" }, JSON.stringify(p.settings)),
          h("td", {}, fmtDate(p.updated_at)),
        ),
      ),
    ),
  );
}

function providerResult(out, okText) {
  const el = clear("#providers-result");
  banner(el, out, okText);
  if (out.ok) el.append(json(out.data));
}

$("#email-provider-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const f = new FormData(e.target);
  const out = await api("PUT", "/app/admin/providers/email", {
    host: f.get("host"),
    port: f.get("port"),
    username: f.get("username"),
    password: f.get("password"),
    from_email: f.get("from_email"),
    from_name: f.get("from_name"),
    enabled: f.get("enabled") === "on",
  });
  providerResult(out, `Email provider saved — version ${out.data?.version}, ${out.data?.verification_status}. Now press Test.`);
  if (out.ok) e.target.elements.password.value = "";
});

$("#push-provider-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const f = new FormData(e.target);
  const out = await api("PUT", "/app/admin/providers/push", {
    firebase_project_id: f.get("firebase_project_id"),
    service_account_json: f.get("service_account_json"),
    enabled: f.get("enabled") === "on",
  });
  providerResult(out, `Push provider saved — version ${out.data?.version}, ${out.data?.verification_status}. Now press Test.`);
  if (out.ok) e.target.elements.service_account_json.value = "";
});

$$("[data-test]").forEach((b) =>
  b.addEventListener("click", async () => {
    const out = await api("POST", `/app/admin/providers/${b.dataset.test}/test`, {});
    providerResult(out, `Test finished — verification_status ${out.data?.verification_status}${out.data?.verification_error ? `: ${out.data.verification_error}` : ""}`);
  }),
);

$$("[data-delete]").forEach((b) =>
  b.addEventListener("click", async () => {
    if (!confirm(`Delete the ${b.dataset.delete} provider? Sends on that channel will fail with PROVIDER_NOT_CONFIGURED.`)) return;
    const out = await api("DELETE", `/app/admin/providers/${b.dataset.delete}`);
    providerResult(out, `${b.dataset.delete} provider deleted`);
  }),
);

// ------------------------------------------------------------------ admin: DLQ

const DLQ_LIMIT = 20;
let dlqOffset = 0;
$("#dlq-load").addEventListener("click", () => loadDlq(0));
$("#dlq-prev").addEventListener("click", () => loadDlq(Math.max(0, dlqOffset - DLQ_LIMIT)));
$("#dlq-next").addEventListener("click", () => loadDlq(dlqOffset + DLQ_LIMIT));

async function loadDlq(offset) {
  dlqOffset = offset;
  const out = await api("GET", `/app/admin/dlq?limit=${DLQ_LIMIT}&offset=${offset}`);
  const el = clear("#dlq-result");
  if (!out.ok) return banner(el, out);
  $("#dlq-prev").disabled = offset === 0;
  $("#dlq-next").disabled = !out.data.has_more;
  if (!out.data.items.length) return el.append(h("p", { class: "muted" }, "Dead-letter queue is empty."));
  el.append(
    table(
      ["dead-lettered", "type", "title", "channel", "recipient", "status", "attempts", "failure", ""],
      out.data.items.map((d) =>
        h(
          "tr",
          {},
          h("td", {}, fmtDate(d.dead_lettered_at)),
          h("td", {}, d.notification_type),
          h("td", {}, d.title),
          h("td", {}, d.channel),
          h("td", { class: "mono" }, d.recipient),
          h("td", {}, statusTag(d.status)),
          h("td", {}, d.attempt_count),
          h("td", {}, d.failure_reason),
          h("td", {}, h("div", { class: "actions" }, h("button", { class: "ghost small", onclick: () => dlqDetail(d.delivery_id) }, "Detail"), h("button", { class: "small", onclick: () => dlqRetry(d.delivery_id) }, "Retry"))),
        ),
      ),
    ),
    h("div", { id: "dlq-detail" }),
  );
}

async function dlqDetail(id) {
  const out = await api("GET", `/app/admin/dlq/${encodeURIComponent(id)}`);
  const el = $("#dlq-detail");
  el.replaceChildren(h("h3", {}, `Dead letter ${id}`));
  if (!out.ok) return banner(el, out);
  el.append(json(out.data));
}

async function dlqRetry(id) {
  const out = await api("POST", `/app/admin/dlq/${encodeURIComponent(id)}/retry`, {});
  await loadDlq(dlqOffset);
  banner("#dlq-result", out, `202 — retry cycle ${out.data?.previous_retry_cycle} → ${out.data?.current_retry_cycle}, full attempt budget. Status is now ${out.data?.delivery?.status}.`);
}

// ------------------------------------------------------------------ admin: API keys

const SCOPES = [
  "notifications:send", "notifications:read", "users:write", "inbox:read", "inbox:write", "preferences:read",
  "preferences:write", "devices:write", "providers:manage", "keys:manage", "dlq:manage", "types:manage",
];
$("#scope-boxes").append(...SCOPES.map((s) => h("label", { class: "check" }, h("input", { type: "checkbox", name: "scopes", value: s }), s)));

$("#keys-load").addEventListener("click", loadKeys);
async function loadKeys() {
  const out = await api("GET", "/app/admin/keys");
  const el = clear("#keys-result");
  if (!out.ok) return banner(el, out);
  el.append(
    table(
      ["name", "key", "scopes", "env", "last used", "expires", "revoked", ""],
      out.data.items.map((k) =>
        h(
          "tr",
          {},
          h("td", {}, k.name, k.used_by_this_app ? h("div", {}, h("span", { class: "pill" }, `this app's ${k.used_by_this_app} key`)) : null),
          h("td", { class: "mono" }, `${k.prefix}…${k.last4}`),
          h("td", { class: "mono" }, k.scopes.join(" ")),
          h("td", {}, k.environment),
          h("td", {}, fmtDate(k.last_used_at)),
          h("td", {}, fmtDate(k.expires_at)),
          h("td", {}, k.revoked_at ? fmtDate(k.revoked_at) : ""),
          h(
            "td",
            {},
            k.revoked_at && new Date(k.revoked_at) <= new Date()
              ? ""
              : h("div", { class: "actions" }, h("button", { class: "ghost small", onclick: () => rotateKey(k) }, "Rotate"), h("button", { class: "danger small", onclick: () => revokeKey(k) }, "Revoke")),
          ),
        ),
      ),
    ),
  );
}

function showSecret(out, okText, key) {
  const el = clear("#keys-result");
  banner(el, out, okText);
  if (out.ok && key?.secret) {
    el.append(h("p", {}, h("b", {}, "Copy the secret now — NotifyKit shows it exactly once:")), h("div", { class: "secret" }, key.secret));
  }
}

$("#key-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const f = new FormData(e.target);
  const exp = f.get("expires_at");
  const out = await api("POST", "/app/admin/keys", {
    name: f.get("name"),
    environment: f.get("environment"),
    scopes: f.getAll("scopes"),
    expires_at: exp ? new Date(exp).toISOString() : undefined,
  });
  showSecret(out, `201 Created — key ${out.data?.prefix}…${out.data?.last4}`, out.data);
  if (out.ok) e.target.reset();
});

async function revokeKey(k) {
  const warn = k.used_by_this_app ? `\n\nWARNING: this is the ${k.used_by_this_app} key Small Project uses — it will stop working.` : "";
  if (!confirm(`Revoke key "${k.name}" (${k.prefix}…${k.last4}) immediately?${warn}`)) return;
  const out = await api("DELETE", `/app/admin/keys/${encodeURIComponent(k.id)}`);
  await loadKeys();
  banner("#keys-result", out, `Key ${k.id} revoked`);
}

async function rotateKey(k) {
  const warn = k.used_by_this_app ? `\n\nThis is the ${k.used_by_this_app} key Small Project uses: put the new secret in .env and restart before the overlap ends.` : "";
  const v = prompt(`Rotate "${k.name}". Overlap in seconds before the old key is revoked (0–604800, default 86400):${warn}`, "86400");
  if (v === null) return;
  const out = await api("POST", `/app/admin/keys/${encodeURIComponent(k.id)}/rotate`, { overlap_seconds: v === "" ? undefined : Number(v) });
  showSecret(out, `Rotated — old key revoked at ${fmtDate(out.data?.old_key_revoked_at)}`, out.data?.new_key);
}

// ------------------------------------------------------------------ admin: types

$("#types-load").addEventListener("click", async () => {
  const out = await api("GET", "/app/admin/types");
  clear("#types-result");
  if (!out.ok) return banner("#types-result", out);
  $("#types-json").value = JSON.stringify(out.data, null, 2);
});

$("#types-save").addEventListener("click", async () => {
  let body;
  try {
    body = JSON.parse($("#types-json").value);
  } catch {
    return banner(clear("#types-result"), { ok: false, error: { code: "INVALID_JSON", message: "The types editor does not contain valid JSON.", source: "app" } });
  }
  const out = await api("PUT", "/app/admin/types", body);
  banner(clear("#types-result"), out, "Types saved");
  if (out.ok) {
    $("#types-json").value = JSON.stringify(out.data, null, 2);
    loadTypesForSend();
  }
});

// ------------------------------------------------------------------ log + boot

$("#log-clear").addEventListener("click", () => clear("#log-list"));

(async function boot() {
  const out = await api("GET", "/app/me");
  if (out.ok) return showApp(out.data.user);
  showAuth();
  if (out.error?.code === "BACKEND_UNREACHABLE") {
    // Opened via Live Server / file:// instead of the Node backend.
    $$("#auth-view form, #auth-view .seg").forEach((el) => (el.hidden = true));
    $("#auth-result").append(
      h("div", { class: "banner err" }, h("b", {}, "This page must be served by Small Project's backend. "), "Run ", h("code", {}, "npm start"), " in the Small Project folder and open ", h("a", { href: "http://localhost:3000" }, "http://localhost:3000"), " (not Live Server or the file directly)."),
    );
  }
})();
