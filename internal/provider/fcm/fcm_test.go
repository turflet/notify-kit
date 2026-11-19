package fcm

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	domain "github.com/vishalyadav0987/notifykit/notification"
)

func testAccount(t *testing.T, tokenURI string) []byte {
	t.Helper()
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	raw, _ := json.Marshal(ServiceAccount{
		Type: "service_account", ProjectID: "fb-proj", ClientEmail: "sa@fb-proj.iam.gserviceaccount.com",
		PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), TokenURI: tokenURI,
	})
	return raw
}

func TestSendAndErrorClassification(t *testing.T) {
	var tokenCalls atomic.Int32
	mode := "ok"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			tokenCalls.Add(1)
			_ = r.ParseForm()
			if parts := strings.Split(r.Form.Get("assertion"), "."); len(parts) != 3 {
				w.WriteHeader(400)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": 3600})
		case r.URL.Path == "/v1/projects/fb-proj/messages:send":
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.WriteHeader(401)
				return
			}
			switch mode {
			case "ok":
				_, _ = w.Write([]byte(`{"name":"projects/fb-proj/messages/42"}`))
			case "unregistered":
				w.WriteHeader(404)
				_, _ = w.Write([]byte(`{"error":{"status":"NOT_FOUND","details":[{"errorCode":"UNREGISTERED"}]}}`))
			case "quota":
				w.Header().Set("Retry-After", "30")
				w.WriteHeader(429)
			case "slow":
				time.Sleep(200 * time.Millisecond)
			}
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	sa, key, err := ParseServiceAccount(testAccount(t, srv.URL+"/token"))
	if err != nil {
		t.Fatal(err)
	}
	p := New(sa, key, "", WithEndpoint(srv.URL))
	ctx := context.Background()

	if err := p.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	id, err := p.Send(ctx, domain.PushMessage{Token: "t", Title: "Hi", Body: "b"})
	if err != nil || id != "projects/fb-proj/messages/42" {
		t.Fatalf("send: %q %v", id, err)
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("token should be cached, calls=%d", tokenCalls.Load())
	}

	check := func(m string, kind domain.ProviderErrorKind, code string) *domain.ProviderError {
		mode = m
		_, err := p.Send(ctx, domain.PushMessage{Token: "t"})
		pe, ok := domain.IsProviderError(err)
		if !ok || pe.Kind != kind || pe.Code != code {
			t.Fatalf("%s: got %v", m, err)
		}
		return pe
	}
	check("unregistered", domain.ProviderErrorPermanent, "FCM_UNREGISTERED")
	if pe := check("quota", domain.ProviderErrorTransient, "FCM_UNAVAILABLE"); pe.RetryAfter != 30*time.Second {
		t.Fatalf("retry-after: %v", pe.RetryAfter)
	}

	p.client = &http.Client{Timeout: 50 * time.Millisecond}
	check("slow", domain.ProviderErrorAmbiguous, "FCM_TIMEOUT")
}

func TestParseServiceAccountRejectsGarbage(t *testing.T) {
	for _, raw := range []string{`nope`, `{"type":"service_account"}`, `{"type":"service_account","client_email":"x","private_key":"not pem"}`} {
		if _, _, err := ParseServiceAccount([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}
