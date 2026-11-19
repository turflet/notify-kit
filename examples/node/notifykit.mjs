// NotifyKit from Node.js 18+ (built-in fetch). Run from your BACKEND only:
// the API key is a server secret and must never reach a browser or app.
//   NOTIFYKIT_URL=https://notify.example.com NOTIFYKIT_API_KEY=nk_live_... node notifykit.mjs
const BASE = process.env.NOTIFYKIT_URL;
const KEY = process.env.NOTIFYKIT_API_KEY;

async function call(method, path, body, headers = {}) {
  const res = await fetch(`${BASE}${path}`, {
    method,
    headers: { Authorization: `Bearer ${KEY}`, "Content-Type": "application/json", ...headers },
    body: body === undefined ? undefined : JSON.stringify(body),
    signal: AbortSignal.timeout(10_000),
  });
  const json = await res.json();
  if (!json.success) {
    const err = new Error(`${json.error.code}: ${json.error.message} (request ${json.error.request_id})`);
    err.status = res.status;
    err.retryAfter = res.headers.get("Retry-After");
    throw err;
  }
  return json.data;
}

// Optional: keep recipient data in sync when users sign up / change email.
export const upsertUser = (user) =>
  call("PUT", `/api/v1/users/${encodeURIComponent(user.id)}`, { email: user.email, name: user.name });

// Idempotency-Key makes retries safe: the same order never notifies twice.
export const notifyOrderCreated = (order, user) =>
  call("POST", "/api/v1/notifications", {
    type: "ORDER_CREATED",
    title: "Order confirmed",
    body: `Your order ${order.id} is confirmed.`,
    html_body: `<p>Your order <strong>${order.id}</strong> is confirmed.</p>`,
    channels: ["EMAIL"],
    recipients: [{ external_user_id: String(user.id), email: user.email, name: user.name }],
    data: { order_id: order.id },
  }, { "Idempotency-Key": `order-created-${order.id}` });

export const deliveryStatus = (deliveryId) => call("GET", `/api/v1/deliveries/${deliveryId}`);

if (import.meta.url === `file://${process.argv[1]}`) {
  const accepted = await notifyOrderCreated({ id: "ORD-100" }, { id: "user_123", email: "user@example.com", name: "A User" });
  console.log("accepted", accepted.notification_id, accepted.deliveries);
}
