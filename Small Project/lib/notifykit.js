// NotifyKit REST client used only by this backend.
// The API keys live in this process; they are never sent to the browser.
//
// Every call is recorded (method, path, which key, status, error code,
// request id, replay header, timing, request + response bodies) so the UI can
// show exactly how NotifyKit answered. Secrets are redacted from that record.

const SECRET_REQUEST_FIELDS = /^(password|credentials|service_account_json|private_key|secret)$/i;

function redact(value, keyPattern) {
  if (Array.isArray(value)) return value.map((v) => redact(v, keyPattern));
  if (value && typeof value === "object") {
    const out = {};
    for (const [k, v] of Object.entries(value)) {
      out[k] = keyPattern.test(k) ? "[redacted by Small Project]" : redact(v, keyPattern);
    }
    return out;
  }
  return value;
}

export class NotifyKit {
  constructor({ baseUrl, serverKey, managementKey, timeoutMs = 15000 }) {
    this.baseUrl = baseUrl.replace(/\/+$/, "");
    this.keys = { server: serverKey || "", management: managementKey || "" };
    this.timeoutMs = timeoutMs;
  }

  /** One session per browser request; collects the NotifyKit calls it made. */
  session() {
    return new NotifyKitSession(this);
  }

  /** "nk_live_AbC…wxyz" — enough to recognise a key, never the key itself. */
  hint(which) {
    const k = this.keys[which];
    if (!k) return null;
    return k.length > 16 ? `${k.slice(0, 12)}…${k.slice(-4)}` : "(set)";
  }

  /** Does a key listed by GET /project/api-keys correspond to one of ours? */
  identify(prefix, last4) {
    for (const [which, k] of Object.entries(this.keys)) {
      if (k && prefix && last4 && k.startsWith(prefix) && k.endsWith(last4)) return which;
    }
    return null;
  }
}

class NotifyKitSession {
  constructor(nk) {
    this.nk = nk;
    this.calls = [];
  }

  /** Data-plane calls: send, status, users, inbox, preferences, devices. */
  server(method, path, body, headers) {
    return this.#call("server", method, path, body, headers);
  }

  /** Management calls: providers, API keys, DLQ, types. */
  manage(method, path, body, headers) {
    return this.#call("management", method, path, body, headers);
  }

  /** Unauthenticated calls: /healthz, /readyz. */
  public(method, path) {
    return this.#call("none", method, path);
  }

  async #call(keyName, method, path, body, extraHeaders = {}) {
    const started = Date.now();
    const entry = {
      method,
      path,
      key: keyName,
      requestHeaders: Object.keys(extraHeaders).length ? { ...extraHeaders } : undefined,
      request: body === undefined ? undefined : redact(body, SECRET_REQUEST_FIELDS),
    };
    this.calls.push(entry);

    const finish = (result) => {
      Object.assign(entry, {
        status: result.status,
        ok: result.ok,
        durationMs: Date.now() - started,
        requestId: result.requestId || result.error?.request_id || null,
        replayed: result.replayed || false,
        retryAfter: result.retryAfter || null,
        error: result.error || null,
        // A newly created/rotated key's secret is shown once in the UI panel,
        // but not kept in the scrolling log.
        response: redact(result.raw, /^secret$/),
      });
      return result;
    };

    const headers = { Accept: "application/json", ...extraHeaders };
    if (keyName !== "none") {
      const key = this.nk.keys[keyName];
      if (!key) {
        const envName = keyName === "server" ? "NOTIFYKIT_SERVER_KEY" : "NOTIFYKIT_MANAGEMENT_KEY";
        return finish({
          ok: false,
          status: 0,
          error: { code: "KEY_NOT_CONFIGURED", message: `${envName} is not set in Small Project's .env, so this call was not sent.` },
        });
      }
      headers.Authorization = `Bearer ${key}`;
    }
    if (body !== undefined) headers["Content-Type"] = "application/json";

    let res;
    let text;
    try {
      res = await fetch(this.nk.baseUrl + path, {
        method,
        headers,
        body: body === undefined ? undefined : JSON.stringify(body),
        signal: AbortSignal.timeout(this.nk.timeoutMs),
      });
      text = await res.text();
    } catch (err) {
      const reason = err.name === "TimeoutError" ? `timed out after ${this.nk.timeoutMs} ms` : err.cause?.code || err.message;
      return finish({
        ok: false,
        status: 0,
        error: { code: "NOTIFYKIT_UNREACHABLE", message: `Could not reach NotifyKit at ${this.nk.baseUrl} (${reason}). Is it running?` },
      });
    }

    let json = null;
    try {
      json = text ? JSON.parse(text) : null;
    } catch {
      /* non-JSON body */
    }
    const isEnvelope = json && typeof json === "object" && "success" in json;
    const ok = res.ok && (!isEnvelope || json.success === true);
    let error = null;
    if (!ok) {
      error = isEnvelope && json.error ? json.error : { code: `HTTP_${res.status}`, message: (text || res.statusText || "").slice(0, 500) };
    }
    return finish({
      ok,
      status: res.status,
      data: isEnvelope ? json.data : json,
      error,
      raw: json ?? (text ? text.slice(0, 2000) : null),
      requestId: res.headers.get("x-request-id"),
      replayed: res.headers.get("idempotent-replayed") === "true",
      retryAfter: res.headers.get("retry-after"),
    });
  }
}
