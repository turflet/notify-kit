// Small Project — a demo client app that uses NotifyKit as a microservice.
//
//   browser ──(cookie session)──▶ this backend ──(Bearer nk_live_…)──▶ NotifyKit
//
// The NotifyKit keys stay in this process. The browser only ever talks to
// /app/* routes here; every response includes a log of the NotifyKit calls
// that the route made, so the UI can show exactly how NotifyKit behaved.
import http from "node:http";
import fs from "node:fs";
import path from "node:path";
import crypto from "node:crypto";
import { fileURLToPath } from "node:url";
import { Store } from "./lib/store.js";
import { hashPassword, verifyPassword, DUMMY_HASH, Sessions } from "./lib/auth.js";
import { NotifyKit } from "./lib/notifykit.js";

const ROOT = path.dirname(fileURLToPath(import.meta.url));

const config = {
  port: Number(process.env.PORT || 3000),
  host: process.env.HOST || "127.0.0.1",
  notifykitUrl: process.env.NOTIFYKIT_URL || "http://localhost:8080",
  serverKey: process.env.NOTIFYKIT_SERVER_KEY || "",
  managementKey: process.env.NOTIFYKIT_MANAGEMENT_KEY || "",
  adminEmails: (process.env.ADMIN_EMAILS || "")
    .split(",")
    .map((s) => s.trim().toLowerCase())
    .filter(Boolean),
  cookieSecure: process.env.COOKIE_SECURE === "true",
  dataFile: process.env.DATA_FILE || path.join(ROOT, "data", "db.json"),
};

const store = new Store(config.dataFile);
const sessions = new Sessions();
const notifykit = new NotifyKit({
  baseUrl: config.notifykitUrl,
  serverKey: config.serverKey,
  managementKey: config.managementKey,
});

const SESSION_COOKIE = "sp_session";
const API = "/api/v1";
const enc = encodeURIComponent;

// ------------------------------------------------------------------ helpers

class AppError extends Error {
  constructor(status, code, message) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

function isAdmin(user) {
  if (!user) return false;
  if (config.adminEmails.length) return config.adminEmails.includes(user.email);
  // No ADMIN_EMAILS configured: the first registered user is the admin.
  return store.data.users[0]?.id === user.id;
}

function publicUser(u) {
  return {
    id: u.id,
    external_user_id: u.id,
    email: u.email,
    name: u.name,
    created_at: u.createdAt,
    notifykit_synced_at: u.syncedAt || null,
    is_admin: isAdmin(u),
  };
}

function str(v, field, { max = 1000, required = false, trim = true } = {}) {
  if (v === undefined || v === null || v === "") {
    if (required) throw new AppError(400, "INVALID_INPUT", `${field} is required.`);
    return undefined;
  }
  if (typeof v !== "string") throw new AppError(400, "INVALID_INPUT", `${field} must be a string.`);
  const s = trim ? v.trim() : v;
  if (required && !s) throw new AppError(400, "INVALID_INPUT", `${field} is required.`);
  if (s.length > max) throw new AppError(400, "INVALID_INPUT", `${field} is too long (max ${max}).`);
  return s;
}

/** IDs we put into NotifyKit URLs: keep them boring. */
function idParam(v, field = "id") {
  if (typeof v !== "string" || !/^[A-Za-z0-9_\-.:]{1,200}$/.test(v)) {
    throw new AppError(400, "INVALID_INPUT", `${field} is not a valid id.`);
  }
  return v;
}

function intParam(v, field, { min, max, def }) {
  if (v === null || v === undefined || v === "") return def;
  const n = Number(v);
  if (!Number.isInteger(n) || n < min || n > max) throw new AppError(400, "INVALID_INPUT", `${field} must be an integer ${min}–${max}.`);
  return n;
}

/** Turn a NotifyKit result into this route's answer. */
function fromNk(r, data = r.data) {
  return { status: r.ok ? 200 : r.status || 502, ok: r.ok, data: r.ok ? data : r.data ?? null, error: r.error };
}

function requireAdmin(ctx) {
  if (!isAdmin(ctx.user)) throw new AppError(403, "ADMIN_ONLY", "Only Small Project admins can do this (see ADMIN_EMAILS in the README).");
}

function syncUserToNotifyKit(nk, user) {
  // PUT /users/{id}: upsert the recipient so NotifyKit knows the email for
  // ALL_USERS / SELECTED_USERS sends, and so inbox/preferences/devices work.
  return nk.server("PUT", `${API}/users/${enc(user.id)}`, { email: user.email, name: user.name });
}

// ------------------------------------------------------------------ router

const routes = [];
function route(method, pattern, handler, { auth = true } = {}) {
  const keys = [];
  const re = new RegExp(
    "^" +
      pattern.replace(/:(\w+)/g, (_, k) => {
        keys.push(k);
        return "([^/]+)";
      }) +
      "$",
  );
  routes.push({ method, re, keys, handler, auth });
}

// ------------------------------------------------------------------ account

route(
  "POST",
  "/app/register",
  async (ctx) => {
    const email = str(ctx.body.email, "email", { max: 254, required: true }).toLowerCase();
    const name = str(ctx.body.name, "name", { max: 100 }) || email.split("@")[0];
    const password = str(ctx.body.password, "password", { max: 200, required: true, trim: false });
    if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email)) throw new AppError(400, "INVALID_INPUT", "Enter a valid email address.");
    if (password.length < 8) throw new AppError(400, "INVALID_INPUT", "Password must be at least 8 characters.");
    if (store.userByEmail(email)) throw new AppError(409, "EMAIL_TAKEN", "An account with this email already exists.");

    const user = {
      id: `usr_${crypto.randomBytes(9).toString("base64url")}`,
      email,
      name,
      passwordHash: await hashPassword(password),
      createdAt: new Date().toISOString(),
      syncedAt: null,
    };
    store.addUser(user);

    const sync = await syncUserToNotifyKit(ctx.nk, user);
    if (sync.ok) store.updateUser(user.id, { syncedAt: new Date().toISOString() });

    ctx.setSession(sessions.create(user.id));
    return {
      status: 201,
      ok: true,
      data: { user: publicUser(store.userById(user.id)), notifykit_sync: sync.ok ? "ok" : "failed" },
      warning: sync.ok ? null : `Account created, but syncing to NotifyKit failed (${sync.error?.code}). Use Account → Re-sync.`,
    };
  },
  { auth: false },
);

route(
  "POST",
  "/app/login",
  async (ctx) => {
    const email = str(ctx.body.email, "email", { max: 254, required: true }).toLowerCase();
    const password = str(ctx.body.password, "password", { max: 200, required: true, trim: false });
    const user = store.userByEmail(email);
    const valid = await verifyPassword(password, user ? user.passwordHash : DUMMY_HASH);
    if (!user || !valid) throw new AppError(401, "BAD_CREDENTIALS", "Email or password is incorrect.");
    ctx.setSession(sessions.create(user.id));
    return { ok: true, data: { user: publicUser(user) } };
  },
  { auth: false },
);

route(
  "POST",
  "/app/logout",
  async (ctx) => {
    if (ctx.sessionToken) sessions.destroy(ctx.sessionToken);
    ctx.clearSession();
    return { ok: true, data: { logged_out: true } };
  },
  { auth: false },
);

route("GET", "/app/me", async (ctx) => ({
  ok: true,
  data: {
    user: publicUser(ctx.user),
    notifykit: {
      url: notifykit.baseUrl,
      server_key: notifykit.hint("server"),
      management_key: notifykit.hint("management"),
    },
  },
}));

route("POST", "/app/me/sync", async (ctx) => {
  const r = await syncUserToNotifyKit(ctx.nk, ctx.user);
  if (r.ok) store.updateUser(ctx.user.id, { syncedAt: new Date().toISOString() });
  return fromNk(r);
});

route("DELETE", "/app/me", async (ctx) => {
  // DELETE /users/{id} removes recipient, inbox, preferences and devices in
  // NotifyKit; pending deliveries are CANCELLED. Then remove our own record.
  const r = await ctx.nk.server("DELETE", `${API}/users/${enc(ctx.user.id)}`);
  if (!r.ok && r.status !== 404) return fromNk(r);
  store.deleteUser(ctx.user.id);
  sessions.destroyUser(ctx.user.id);
  ctx.clearSession();
  return { ok: true, data: { deleted: true, notifykit: r.ok ? r.data : "user was not in NotifyKit" } };
});

route("GET", "/app/users", async (ctx) => {
  requireAdmin(ctx);
  return { ok: true, data: { items: store.data.users.map((u) => ({ id: u.id, email: u.email, name: u.name })) } };
});

// ------------------------------------------------------------------ send

const CHANNELS = ["EMAIL", "PUSH"];
const PRIORITIES = ["HIGH", "NORMAL", "LOW"];

route("POST", "/app/send", async (ctx) => {
  const b = ctx.body;
  const channels = Array.isArray(b.channels) ? b.channels.filter((c) => CHANNELS.includes(c)) : [];
  const payload = {
    type: str(b.type, "type", { max: 50, required: true }),
    channels, // NotifyKit itself rejects an empty list — leave that to it, so you see its error
  };
  const title = str(b.title, "title", { max: 1000 });
  const body = str(b.body, "body", { max: 16384, trim: false });
  const htmlBody = str(b.html_body, "html_body", { max: 262144, trim: false });
  if (title) payload.title = title;
  if (body) payload.body = body;
  if (htmlBody) payload.html_body = htmlBody;
  const template = str(b.template, "template", { max: 100 });
  if (template) payload.template = template;
  if (b.template_vars) {
    try {
      payload.template_vars = typeof b.template_vars === "string" ? JSON.parse(b.template_vars) : b.template_vars;
    } catch {
      throw new AppError(400, "INVALID_INPUT", "template_vars must be valid JSON (an object).");
    }
  }
  if (b.priority) {
    if (!PRIORITIES.includes(b.priority)) throw new AppError(400, "INVALID_INPUT", "priority must be HIGH, NORMAL or LOW.");
    payload.priority = b.priority;
  }
  if (b.data) {
    try {
      payload.data = typeof b.data === "string" ? JSON.parse(b.data) : b.data;
    } catch {
      throw new AppError(400, "INVALID_INPUT", "data must be valid JSON (an object).");
    }
  }
  if (b.scheduled_at) {
    const d = new Date(b.scheduled_at);
    if (Number.isNaN(d.getTime())) throw new AppError(400, "INVALID_INPUT", "scheduled_at is not a valid date.");
    payload.scheduled_at = d.toISOString();
  }

  let recipientLabel;
  const recipient = b.recipient || "me";
  if (recipient === "me") {
    payload.recipients = [{ external_user_id: ctx.user.id, email: ctx.user.email, name: ctx.user.name }];
    recipientLabel = "me";
  } else if (recipient === "user") {
    requireAdmin(ctx);
    const target = store.userById(idParam(b.user_id, "user_id"));
    if (!target) throw new AppError(404, "USER_NOT_FOUND", "No such Small Project user.");
    payload.recipients = [{ external_user_id: target.id, email: target.email, name: target.name }];
    recipientLabel = target.email;
  } else if (recipient === "all") {
    requireAdmin(ctx);
    payload.target = { type: "ALL_USERS" };
    recipientLabel = "all users";
  } else {
    throw new AppError(400, "INVALID_INPUT", "recipient must be me, user or all.");
  }

  const headers = {};
  const idem = str(b.idempotency_key, "idempotency_key", { max: 255 });
  if (idem) {
    if (!/^[\x21-\x7e]+$/.test(idem)) throw new AppError(400, "INVALID_INPUT", "Idempotency-Key must be printable ASCII without spaces.");
    headers["Idempotency-Key"] = idem;
  }

  const r = await ctx.nk.server("POST", `${API}/notifications`, payload, headers);
  if (r.ok && r.data?.notification_id) {
    store.recordSent({
      notificationId: r.data.notification_id,
      userId: ctx.user.id,
      type: payload.type,
      title: payload.title || (template ? `template: ${template}` : ""),
      channels,
      recipient: recipientLabel,
      scheduledAt: payload.scheduled_at || null,
      createdAt: new Date().toISOString(),
    });
  }
  return fromNk(r);
});

// ------------------------------------------------------------------ status

function assertCanSee(ctx, notificationId) {
  if (isAdmin(ctx.user)) return;
  const e = store.sentEntry(notificationId);
  if (!e || e.userId !== ctx.user.id) throw new AppError(404, "NOT_YOURS", "You can only view the status of notifications you sent.");
}

route("GET", "/app/my-notifications", async (ctx) => ({ ok: true, data: { items: store.sentBy(ctx.user.id).slice(0, 100) } }));

route("GET", "/app/notifications/:id/status", async (ctx) => {
  const id = idParam(ctx.params.id, "notification id");
  assertCanSee(ctx, id);
  const n = await ctx.nk.server("GET", `${API}/notifications/${enc(id)}`);
  if (!n.ok) return fromNk(n);
  const d = await ctx.nk.server("GET", `${API}/notifications/${enc(id)}/deliveries`);
  if (!d.ok) return fromNk(d);
  const deliveries = d.data?.items || [];
  const withAttempts = await Promise.all(
    deliveries.slice(0, 25).map(async (dl) => {
      const a = await ctx.nk.server("GET", `${API}/deliveries/${enc(dl.id)}/attempts`);
      return { ...dl, attempts: a.ok ? a.data?.items || [] : null, attempts_error: a.ok ? null : a.error };
    }),
  );
  return { ok: true, data: { notification: n.data, deliveries: withAttempts, deliveries_shown: withAttempts.length, deliveries_total: deliveries.length } };
});

route("GET", "/app/notifications/:nid/deliveries/:did", async (ctx) => {
  const nid = idParam(ctx.params.nid, "notification id");
  const did = idParam(ctx.params.did, "delivery id");
  assertCanSee(ctx, nid);
  const r = await ctx.nk.server("GET", `${API}/deliveries/${enc(did)}`);
  if (r.ok && r.data?.notification_id !== nid) throw new AppError(404, "NOT_FOUND", "That delivery does not belong to this notification.");
  return fromNk(r);
});

// ------------------------------------------------------------------ inbox

route("GET", "/app/inbox", async (ctx) => {
  const q = new URLSearchParams({ limit: String(intParam(ctx.query.get("limit"), "limit", { min: 1, max: 100, def: 20 })) });
  const cursor = str(ctx.query.get("cursor") || undefined, "cursor", { max: 500 });
  if (cursor) q.set("cursor", cursor);
  return fromNk(await ctx.nk.server("GET", `${API}/users/${enc(ctx.user.id)}/inbox?${q}`));
});

route("POST", "/app/inbox/:nid/read", async (ctx) => {
  const nid = idParam(ctx.params.nid, "notification id");
  return fromNk(await ctx.nk.server("PATCH", `${API}/users/${enc(ctx.user.id)}/inbox/${enc(nid)}/read`));
});

route("POST", "/app/inbox/read-all", async (ctx) =>
  fromNk(await ctx.nk.server("POST", `${API}/users/${enc(ctx.user.id)}/inbox/read-all`)),
);

// ------------------------------------------------------------------ preferences

route("GET", "/app/preferences", async (ctx) => fromNk(await ctx.nk.server("GET", `${API}/users/${enc(ctx.user.id)}/preferences`)));

route("PUT", "/app/preferences", async (ctx) => {
  const list = ctx.body.preferences;
  if (!Array.isArray(list) || list.length === 0 || list.length > 200) throw new AppError(400, "INVALID_INPUT", "preferences must be a non-empty list.");
  const preferences = list.map((p) => {
    if (typeof p?.email_enabled !== "boolean" || typeof p?.push_enabled !== "boolean") {
      throw new AppError(400, "INVALID_INPUT", "each preference needs boolean email_enabled and push_enabled.");
    }
    return { type: str(p.type, "type", { max: 50, required: true }), email_enabled: p.email_enabled, push_enabled: p.push_enabled };
  });
  return fromNk(await ctx.nk.server("PUT", `${API}/users/${enc(ctx.user.id)}/preferences`, { preferences }));
});

// ------------------------------------------------------------------ devices

route("GET", "/app/devices", async (ctx) => ({ ok: true, data: { items: store.devicesOf(ctx.user.id) } }));

route("POST", "/app/devices", async (ctx) => {
  const fcmToken = str(ctx.body.fcm_token, "fcm_token", { max: 4096, required: true });
  const platform = str(ctx.body.platform, "platform", { max: 20, required: true });
  const r = await ctx.nk.server("POST", `${API}/users/${enc(ctx.user.id)}/devices`, { fcm_token: fcmToken, platform });
  if (r.ok && r.data?.device_id) {
    store.addDevice({
      id: r.data.device_id,
      userId: ctx.user.id,
      platform: r.data.platform,
      tokenHint: fcmToken.length > 12 ? `${fcmToken.slice(0, 6)}…${fcmToken.slice(-4)}` : "…",
      createdAt: r.data.created_at,
    });
  }
  return fromNk(r);
});

route("DELETE", "/app/devices/:id", async (ctx) => {
  const id = idParam(ctx.params.id, "device id");
  if (!store.devicesOf(ctx.user.id).some((d) => d.id === id)) throw new AppError(404, "NOT_FOUND", "No such device on your account.");
  const r = await ctx.nk.server("DELETE", `${API}/users/${enc(ctx.user.id)}/devices/${enc(id)}`);
  if (r.ok || r.status === 404) store.removeDevice(ctx.user.id, id);
  return fromNk(r);
});

// ------------------------------------------------------------------ admin

route("GET", "/app/admin/project", async (ctx) => {
  requireAdmin(ctx);
  const [mgmt, server, healthz, readyz] = [
    await ctx.nk.manage("GET", `${API}/project`),
    await ctx.nk.server("GET", `${API}/project`),
    await ctx.nk.public("GET", "/healthz"),
    await ctx.nk.public("GET", "/readyz"),
  ];
  return {
    ok: mgmt.ok || server.ok,
    data: {
      management_key: mgmt.ok ? mgmt.data : { error: mgmt.error },
      server_key: server.ok ? server.data : { error: server.error },
      healthz: { status: healthz.status, body: healthz.data ?? healthz.error },
      readyz: { status: readyz.status, body: readyz.data ?? readyz.error },
    },
    error: mgmt.ok || server.ok ? null : mgmt.error,
  };
});

route("GET", "/app/admin/notifications", async (ctx) => {
  requireAdmin(ctx);
  const q = new URLSearchParams({ limit: String(intParam(ctx.query.get("limit"), "limit", { min: 1, max: 100, def: 20 })) });
  const cursor = str(ctx.query.get("cursor") || undefined, "cursor", { max: 500 });
  if (cursor) q.set("cursor", cursor);
  // Uses the management key: it holds notifications:read too.
  return fromNk(await ctx.nk.manage("GET", `${API}/notifications?${q}`));
});

function channelParam(v) {
  if (v !== "email" && v !== "push") throw new AppError(400, "INVALID_INPUT", "channel must be email or push.");
  return v;
}

route("GET", "/app/admin/providers", async (ctx) => {
  requireAdmin(ctx);
  return fromNk(await ctx.nk.manage("GET", `${API}/project/providers`));
});

route("PUT", "/app/admin/providers/email", async (ctx) => {
  requireAdmin(ctx);
  const b = ctx.body;
  const settings = {};
  const host = str(b.host, "host", { max: 255 });
  if (host) settings.host = host;
  if (b.port !== undefined && b.port !== "") settings.port = intParam(b.port, "port", { min: 1, max: 65535 });
  settings.username = str(b.username, "username", { max: 255 });
  settings.from_email = str(b.from_email, "from_email", { max: 254 });
  const fromName = str(b.from_name, "from_name", { max: 100 });
  if (fromName) settings.from_name = fromName;
  const payload = {
    provider: "BREVO_SMTP",
    settings,
    credentials: { password: str(b.password, "password", { max: 1000, trim: false }) },
    enabled: b.enabled !== false,
  };
  return fromNk(await ctx.nk.manage("PUT", `${API}/project/providers/email`, payload));
});

route("PUT", "/app/admin/providers/push", async (ctx) => {
  requireAdmin(ctx);
  const b = ctx.body;
  const sa = str(b.service_account_json, "service_account_json", { max: 20000, trim: false });
  let serviceAccount = sa;
  if (sa) {
    try {
      serviceAccount = JSON.parse(sa);
    } catch {
      throw new AppError(400, "INVALID_INPUT", "service_account_json must be the JSON file contents.");
    }
  }
  const settings = {};
  const fp = str(b.firebase_project_id, "firebase_project_id", { max: 200 });
  if (fp) settings.firebase_project_id = fp;
  const payload = { provider: "FIREBASE_FCM", settings, credentials: { service_account_json: serviceAccount }, enabled: b.enabled !== false };
  return fromNk(await ctx.nk.manage("PUT", `${API}/project/providers/push`, payload));
});

route("POST", "/app/admin/providers/:ch/test", async (ctx) => {
  requireAdmin(ctx);
  return fromNk(await ctx.nk.manage("POST", `${API}/project/providers/${channelParam(ctx.params.ch)}/test`));
});

route("DELETE", "/app/admin/providers/:ch", async (ctx) => {
  requireAdmin(ctx);
  return fromNk(await ctx.nk.manage("DELETE", `${API}/project/providers/${channelParam(ctx.params.ch)}`));
});

route("GET", "/app/admin/dlq", async (ctx) => {
  requireAdmin(ctx);
  const q = new URLSearchParams({
    limit: String(intParam(ctx.query.get("limit"), "limit", { min: 1, max: 100, def: 20 })),
    offset: String(intParam(ctx.query.get("offset"), "offset", { min: 0, max: 1e6, def: 0 })),
  });
  return fromNk(await ctx.nk.manage("GET", `${API}/admin/dlq?${q}`));
});

route("GET", "/app/admin/dlq/:id", async (ctx) => {
  requireAdmin(ctx);
  return fromNk(await ctx.nk.manage("GET", `${API}/admin/dlq/${enc(idParam(ctx.params.id))}`));
});

route("POST", "/app/admin/dlq/:id/retry", async (ctx) => {
  requireAdmin(ctx);
  return fromNk(await ctx.nk.manage("POST", `${API}/admin/dlq/${enc(idParam(ctx.params.id))}/retry`));
});

route("GET", "/app/admin/keys", async (ctx) => {
  requireAdmin(ctx);
  const r = await ctx.nk.manage("GET", `${API}/project/api-keys`);
  if (r.ok && Array.isArray(r.data?.items)) {
    // Mark which listed keys are the ones this app is configured with.
    r.data.items = r.data.items.map((k) => ({ ...k, used_by_this_app: notifykit.identify(k.prefix, k.last4) }));
  }
  return fromNk(r);
});

route("POST", "/app/admin/keys", async (ctx) => {
  requireAdmin(ctx);
  const b = ctx.body;
  const payload = {
    name: str(b.name, "name", { max: 100, required: true }),
    scopes: Array.isArray(b.scopes) ? b.scopes.filter((s) => typeof s === "string").slice(0, 20) : [],
    environment: b.environment === "test" ? "test" : "live",
    expires_at: null,
  };
  if (b.expires_at) {
    const d = new Date(b.expires_at);
    if (Number.isNaN(d.getTime())) throw new AppError(400, "INVALID_INPUT", "expires_at is not a valid date.");
    payload.expires_at = d.toISOString();
  }
  return fromNk(await ctx.nk.manage("POST", `${API}/project/api-keys`, payload));
});

route("DELETE", "/app/admin/keys/:id", async (ctx) => {
  requireAdmin(ctx);
  return fromNk(await ctx.nk.manage("DELETE", `${API}/project/api-keys/${enc(idParam(ctx.params.id))}`));
});

route("POST", "/app/admin/keys/:id/rotate", async (ctx) => {
  requireAdmin(ctx);
  const overlap = intParam(ctx.body.overlap_seconds, "overlap_seconds", { min: 0, max: 604800, def: undefined });
  const body = overlap === undefined ? {} : { overlap_seconds: overlap };
  return fromNk(await ctx.nk.manage("POST", `${API}/project/api-keys/${enc(idParam(ctx.params.id))}/rotate`, body));
});

route("GET", "/app/admin/types", async (ctx) => {
  requireAdmin(ctx);
  return fromNk(await ctx.nk.manage("GET", `${API}/project/types`));
});

route("PUT", "/app/admin/types", async (ctx) => {
  requireAdmin(ctx);
  const types = ctx.body.types;
  if (!Array.isArray(types)) throw new AppError(400, "INVALID_INPUT", "types must be a list.");
  const clean = types.map((t) => ({
    type: str(t?.type, "type", { max: 50, required: true }),
    category: str(t?.category, "category", { max: 20, required: true }),
    mandatory: t?.mandatory === true,
  }));
  return fromNk(await ctx.nk.manage("PUT", `${API}/project/types`, { types: clean }));
});

// ------------------------------------------------------------------ http server

const STATIC_TYPES = { ".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8", ".svg": "image/svg+xml" };
const PUBLIC_DIR = path.join(ROOT, "public");

function securityHeaders(res) {
  res.setHeader("X-Content-Type-Options", "nosniff");
  res.setHeader("Referrer-Policy", "no-referrer");
  res.setHeader("X-Frame-Options", "DENY");
  res.setHeader(
    "Content-Security-Policy",
    "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'",
  );
}

function serveStatic(req, res, pathname) {
  const rel = pathname === "/" ? "index.html" : pathname.slice(1);
  const file = path.resolve(PUBLIC_DIR, rel);
  if (!file.startsWith(PUBLIC_DIR + path.sep) || !fs.existsSync(file) || !fs.statSync(file).isFile()) {
    res.writeHead(404, { "Content-Type": "text/plain" });
    return res.end("Not found");
  }
  res.writeHead(200, { "Content-Type": STATIC_TYPES[path.extname(file)] || "application/octet-stream", "Cache-Control": "no-cache" });
  fs.createReadStream(file).pipe(res);
}

function parseCookies(header = "") {
  const out = {};
  for (const part of header.split(";")) {
    const i = part.indexOf("=");
    if (i > 0) out[part.slice(0, i).trim()] = decodeURIComponent(part.slice(i + 1).trim());
  }
  return out;
}

function readJsonBody(req, limit = 512 * 1024) {
  return new Promise((resolve, reject) => {
    let size = 0;
    const chunks = [];
    req.on("data", (c) => {
      size += c.length;
      if (size > limit) {
        reject(new AppError(413, "PAYLOAD_TOO_LARGE", "Request body too large."));
        req.destroy();
      } else chunks.push(c);
    });
    req.on("end", () => {
      if (!chunks.length) return resolve({});
      try {
        const v = JSON.parse(Buffer.concat(chunks).toString("utf8"));
        resolve(v && typeof v === "object" && !Array.isArray(v) ? v : {});
      } catch {
        reject(new AppError(400, "INVALID_JSON", "Request body is not valid JSON."));
      }
    });
    req.on("error", reject);
  });
}

function sendJson(res, status, body) {
  res.writeHead(status, { "Content-Type": "application/json; charset=utf-8", "Cache-Control": "no-store" });
  res.end(JSON.stringify(body));
}

const server = http.createServer(async (req, res) => {
  securityHeaders(res);
  const url = new URL(req.url, "http://local");
  const pathname = url.pathname;

  if (!pathname.startsWith("/app/")) {
    if (req.method !== "GET" && req.method !== "HEAD") return sendJson(res, 405, { ok: false });
    return serveStatic(req, res, pathname);
  }

  const nk = notifykit.session();
  const cookies = parseCookies(req.headers.cookie);
  const cookieFlags = `Path=/; HttpOnly; SameSite=Strict${config.cookieSecure ? "; Secure" : ""}`;
  const ctx = {
    req,
    nk,
    ip: req.socket.remoteAddress || "?",
    query: url.searchParams,
    params: {},
    body: {},
    sessionToken: cookies[SESSION_COOKIE],
    user: null,
    setSession: (t) => res.setHeader("Set-Cookie", `${SESSION_COOKIE}=${t}; ${cookieFlags}; Max-Age=86400`),
    clearSession: () => res.setHeader("Set-Cookie", `${SESSION_COOKIE}=; ${cookieFlags}; Max-Age=0`),
  };

  try {
    const match = routes
      .filter((r) => r.method === req.method)
      .map((r) => ({ r, m: pathname.match(r.re) }))
      .find((x) => x.m);
    if (!match) throw new AppError(404, "NO_ROUTE", `No route ${req.method} ${pathname}`);
    match.r.keys.forEach((k, i) => (ctx.params[k] = decodeURIComponent(match.m[i + 1])));

    if (req.method !== "GET") {
      // CSRF: SameSite=Strict cookie + JSON-only bodies + same-origin check.
      const origin = req.headers.origin;
      if (origin && new URL(origin).host !== req.headers.host) throw new AppError(403, "BAD_ORIGIN", "Cross-origin request refused.");
      if (!(req.headers["content-type"] || "").startsWith("application/json")) {
        throw new AppError(415, "JSON_REQUIRED", "Send Content-Type: application/json.");
      }
      ctx.body = await readJsonBody(req);
    }

    if (match.r.auth) {
      const s = sessions.get(ctx.sessionToken);
      ctx.user = s ? store.userById(s.userId) : null;
      if (!ctx.user) throw new AppError(401, "NOT_LOGGED_IN", "Please log in.");
    }

    const out = await match.r.handler(ctx);
    sendJson(res, out.status || 200, {
      ok: out.ok,
      data: out.data ?? null,
      error: out.error ? { ...out.error, source: "notifykit" } : null,
      warning: out.warning || null,
      calls: nk.calls,
    });
  } catch (err) {
    if (!(err instanceof AppError)) console.error(`[small-project] ${req.method} ${pathname}:`, err);
    const e = err instanceof AppError ? err : new AppError(500, "INTERNAL", "Unexpected error in Small Project (see its console).");
    sendJson(res, e.status, { ok: false, data: null, error: { code: e.code, message: e.message, source: "app" }, calls: nk.calls });
  }
});

server.listen(config.port, config.host, () => {
  console.log(`Small Project running at http://${config.host === "0.0.0.0" ? "localhost" : config.host}:${config.port}`);
  console.log(`  NotifyKit URL:      ${notifykit.baseUrl}`);
  console.log(`  Server key:         ${notifykit.hint("server") || "NOT SET (NOTIFYKIT_SERVER_KEY)"}`);
  console.log(`  Management key:     ${notifykit.hint("management") || "NOT SET (NOTIFYKIT_MANAGEMENT_KEY) — admin tab disabled"}`);
  console.log(`  Admins:             ${config.adminEmails.length ? config.adminEmails.join(", ") : "first registered user"}`);
});
