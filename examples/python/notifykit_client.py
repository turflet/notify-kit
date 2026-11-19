"""NotifyKit from Python (requests). Server-side only: never ship the API key
to browsers or mobile apps.

    NOTIFYKIT_URL=https://notify.example.com NOTIFYKIT_API_KEY=nk_live_... python notifykit_client.py
"""
import os
import requests


class NotifyKitError(Exception):
    def __init__(self, status, error, retry_after=None):
        super().__init__(f"{error['code']}: {error['message']} (request {error['request_id']})")
        self.status, self.code, self.retry_after = status, error["code"], retry_after


class NotifyKit:
    def __init__(self, base_url=None, api_key=None, timeout=10):
        self.base = (base_url or os.environ["NOTIFYKIT_URL"]).rstrip("/")
        self.session = requests.Session()
        self.session.headers["Authorization"] = f"Bearer {api_key or os.environ['NOTIFYKIT_API_KEY']}"
        self.timeout = timeout

    def _call(self, method, path, json=None, headers=None):
        r = self.session.request(method, self.base + path, json=json, headers=headers, timeout=self.timeout)
        body = r.json()
        if not body["success"]:
            raise NotifyKitError(r.status_code, body["error"], r.headers.get("Retry-After"))
        return body["data"]

    def upsert_user(self, user_id, email=None, name=None, metadata=None):
        payload = {k: v for k, v in {"email": email, "name": name, "metadata": metadata}.items() if v is not None}
        return self._call("PUT", f"/api/v1/users/{requests.utils.quote(str(user_id), safe='')}", payload)

    def send(self, payload, idempotency_key=None):
        headers = {"Idempotency-Key": idempotency_key} if idempotency_key else None
        return self._call("POST", "/api/v1/notifications", payload, headers)

    def delivery(self, delivery_id):
        return self._call("GET", f"/api/v1/deliveries/{delivery_id}")


if __name__ == "__main__":
    nk = NotifyKit()
    accepted = nk.send(
        {
            "type": "ORDER_CREATED",
            "title": "Order confirmed",
            "body": "Your order ORD-100 is confirmed.",
            "html_body": "<p>Your order <strong>ORD-100</strong> is confirmed.</p>",
            "channels": ["EMAIL"],
            "recipients": [{"external_user_id": "user_123", "email": "user@example.com", "name": "A User"}],
            "data": {"order_id": "ORD-100"},
        },
        idempotency_key="order-created-ORD-100",
    )
    print("accepted", accepted["notification_id"], accepted["deliveries"])
