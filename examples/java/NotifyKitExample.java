// NotifyKit from Java 17+ (java.net.http). Server-side only.
//   javac NotifyKitExample.java && NOTIFYKIT_URL=... NOTIFYKIT_API_KEY=nk_live_... java NotifyKitExample
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.time.Duration;

public class NotifyKitExample {
    private static final HttpClient HTTP = HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(5)).build();

    static String send(String baseUrl, String apiKey, String idempotencyKey, String jsonBody) throws Exception {
        HttpRequest request = HttpRequest.newBuilder()
            .uri(URI.create(baseUrl + "/api/v1/notifications"))
            .timeout(Duration.ofSeconds(10))
            .header("Authorization", "Bearer " + apiKey)
            .header("Content-Type", "application/json")
            .header("Idempotency-Key", idempotencyKey)
            .POST(HttpRequest.BodyPublishers.ofString(jsonBody))
            .build();

        HttpResponse<String> response = HTTP.send(request, HttpResponse.BodyHandlers.ofString());
        // 202 = durably accepted (not yet delivered). Errors carry
        // {"success":false,"error":{"code","message","request_id"}}.
        if (response.statusCode() == 429) {
            String retry = response.headers().firstValue("Retry-After").orElse("1");
            throw new IllegalStateException("NotifyKit rate limited; retry after " + retry + "s");
        }
        if (response.statusCode() < 200 || response.statusCode() >= 300) {
            throw new IllegalStateException("NotifyKit " + response.statusCode() + ": " + response.body());
        }
        return response.body();
    }

    public static void main(String[] args) throws Exception {
        String body = """
            {
              "type": "ORDER_CREATED",
              "title": "Order confirmed",
              "body": "Your order ORD-100 is confirmed.",
              "html_body": "<p>Your order <strong>ORD-100</strong> is confirmed.</p>",
              "channels": ["EMAIL"],
              "recipients": [{"external_user_id": "user_123", "email": "user@example.com", "name": "A User"}],
              "data": {"order_id": "ORD-100"}
            }""";
        System.out.println(send(System.getenv("NOTIFYKIT_URL"), System.getenv("NOTIFYKIT_API_KEY"),
            "order-created-ORD-100", body));
    }
}
