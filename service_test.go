package notifykit_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vishalyadav0987/notifykit"
	"github.com/vishalyadav0987/notifykit/internal/app"
	domain "github.com/vishalyadav0987/notifykit/notification"
)

func transient() error {
	return domain.NewProviderError(domain.ProviderErrorTransient, "SMTP_TEMPORARY", "421 try later", nil)
}

// ------------------------------------------------------------- auth

func TestAuthentication(t *testing.T) {
	h := newHarness(t)
	a := h.newProject("alpha", "pw-alpha")

	// Platform API needs the platform token, never a project key.
	h.must(h.call("POST", "/api/v1/platform/projects", "", map[string]any{"slug": "x1", "name": "x"}), 401)
	h.must(h.call("POST", "/api/v1/platform/projects", a.Mgmt, map[string]any{"slug": "x2", "name": "x"}), 401)
	h.must(h.call("POST", "/api/v1/platform/projects", platformToken, map[string]any{"slug": "alpha", "name": "dup"}), 409)

	// Missing / malformed / unknown keys.
	for _, key := range []string{"", "garbage", "nk_live_" + strings.Repeat("A", 43)} {
		r := h.must(h.call("GET", "/api/v1/notifications", key, nil), 401)
		if r.Error.Code != "UNAUTHENTICATED" || r.Error.RequestID == "" || r.Header.Get("WWW-Authenticate") == "" {
			t.Fatalf("401 envelope: %s", r.Raw)
		}
	}

	// Scopes: the server key cannot manage, the management key cannot send.
	h.must(h.call("GET", "/api/v1/project/providers", a.Server, nil), 403)
	h.must(h.call("GET", "/api/v1/admin/dlq", a.Server, nil), 403)
	h.must(h.send(a.Mgmt, emailTo("ORDER_CREATED", "u1")), 403)

	// Valid key → its own project context.
	var me struct {
		ID     string
		APIKey struct{ Scopes []string } `json:"api_key"`
	}
	h.must(h.call("GET", "/api/v1/project", a.Server, nil), 200).into(t, &me)
	if me.ID != a.ID || len(me.APIKey.Scopes) != len(domain.DataScopes()) {
		t.Fatalf("project context: %+v", me)
	}

	// Raw keys are never stored and never listed.
	if n := h.scalar(`SELECT COUNT(*) FROM project_api_keys WHERE key_hash = convert_to($1, 'UTF8')`, a.Server); n != "0" {
		t.Fatal("raw key stored")
	}
	list := h.must(h.call("GET", "/api/v1/project/api-keys", a.Mgmt, nil), 200)
	if strings.Contains(list.Raw, a.Server) || strings.Contains(list.Raw, a.Mgmt) || strings.Contains(list.Raw, `"secret"`) {
		t.Fatalf("key list leaks secrets: %s", list.Raw)
	}

	// Expired key.
	exp := h.must(h.call("POST", "/api/v1/project/api-keys", a.Mgmt, map[string]any{
		"name": "short", "scopes": []string{"notifications:read"}, "expires_at": time.Now().Add(time.Hour)}), 201)
	var ek struct{ ID, Secret string }
	exp.into(t, &ek)
	h.must(h.call("GET", "/api/v1/notifications", ek.Secret, nil), 200)
	h.exec(`UPDATE project_api_keys SET expires_at = NOW() - INTERVAL '1 second' WHERE id = $1`, ek.ID)
	h.must(h.call("GET", "/api/v1/notifications", ek.Secret, nil), 401)

	// Suspended project → every key stops working.
	h.must(h.call("PATCH", "/api/v1/platform/projects/"+a.ID, platformToken, map[string]any{"status": "SUSPENDED"}), 200)
	h.must(h.call("GET", "/api/v1/notifications", a.Server, nil), 401)
}

func TestKeyRotationRevocationAndEscalation(t *testing.T) {
	h := newHarness(t)
	a := h.newProject("alpha", "")

	// Rotation with overlap: both keys work until the old one's revoke time.
	var rot struct {
		NewKey struct{ ID, Secret string } `json:"new_key"`
	}
	h.must(h.call("POST", "/api/v1/project/api-keys/"+keyID(t, h, a.Mgmt, "server")+"/rotate", a.Mgmt,
		map[string]any{"overlap_seconds": 3600}), 201).into(t, &rot)
	h.must(h.call("GET", "/api/v1/notifications", a.Server, nil), 200)
	h.must(h.call("GET", "/api/v1/notifications", rot.NewKey.Secret, nil), 200)

	// Rotation without overlap revokes immediately.
	var rot2 struct {
		NewKey struct{ Secret string } `json:"new_key"`
	}
	h.must(h.call("POST", "/api/v1/project/api-keys/"+rot.NewKey.ID+"/rotate", a.Mgmt, map[string]any{"overlap_seconds": 0}), 201).into(t, &rot2)
	h.must(h.call("GET", "/api/v1/notifications", rot.NewKey.Secret, nil), 401)
	h.must(h.call("GET", "/api/v1/notifications", rot2.NewKey.Secret, nil), 200)

	// keys:manage may mint data-plane keys, but not management scopes it lacks.
	h.must(h.call("POST", "/api/v1/project/api-keys", a.Mgmt, map[string]any{"name": "x", "scopes": []string{"notifications:send"}}), 201)
	var km struct{ Secret string }
	h.must(h.call("POST", "/api/v1/project/api-keys", a.Mgmt, map[string]any{"name": "keys-only", "scopes": []string{"keys:manage"}}), 201).into(t, &km)
	h.must(h.call("POST", "/api/v1/project/api-keys", km.Secret, map[string]any{"name": "y", "scopes": []string{"dlq:manage"}}), 403)
	h.must(h.call("POST", "/api/v1/project/api-keys", km.Secret, map[string]any{"name": "y", "scopes": []string{"bogus:scope"}}), 400)
	h.must(h.call("DELETE", "/api/v1/project/api-keys/"+keyID(t, h, a.Mgmt, "management"), a.Mgmt, nil), 409)

	// Revocation.
	sk := keyID(t, h, a.Mgmt, "server")
	h.must(h.call("DELETE", "/api/v1/project/api-keys/"+sk, a.Mgmt, nil), 200)

	if n := h.scalar(`SELECT COUNT(*) FROM audit_logs WHERE project_id = $1 AND action LIKE 'api_key.%'`, a.ID); n < "4" {
		t.Fatalf("audit entries: %s", n)
	}
}

func keyID(t *testing.T, h *harness, mgmt, name string) string {
	var list struct {
		Items []struct {
			ID, Name  string
			RevokedAt *time.Time `json:"revoked_at"`
		}
	}
	h.must(h.call("GET", "/api/v1/project/api-keys", mgmt, nil), 200).into(t, &list)
	for _, k := range list.Items {
		if k.Name == name && (k.RevokedAt == nil || k.RevokedAt.After(time.Now())) {
			return k.ID
		}
	}
	t.Fatalf("key %s not found", name)
	return ""
}

// ------------------------------------------------------------- isolation

func TestTenantIsolation(t *testing.T) {
	h := newHarness(t)
	a := h.newProject("alpha", "pw-alpha")
	b := h.newProject("beta", "pw-beta")

	// The same external user ID exists in both projects: two different users.
	var sa, sb struct {
		NotificationID string `json:"notification_id"`
		Deliveries     []struct {
			DeliveryID string `json:"delivery_id"`
		}
	}
	h.must(h.send(a.Server, emailTo("ORDER_CREATED", "u1")), 202).into(t, &sa)
	h.must(h.send(b.Server, emailTo("ORDER_CREATED", "u1")), 202).into(t, &sb)
	h.pump()

	aDelivery := sa.Deliveries[0].DeliveryID

	// Every read path from B into A's resources is 404 (indistinguishable from missing).
	for _, path := range []string{
		"/api/v1/notifications/" + sa.NotificationID,
		"/api/v1/notifications/" + sa.NotificationID + "/deliveries",
		"/api/v1/deliveries/" + aDelivery,
		"/api/v1/deliveries/" + aDelivery + "/attempts",
	} {
		h.must(h.call("GET", path, b.Server, nil), 404)
		h.must(h.call("GET", path, a.Server, nil), 200)
	}
	h.must(h.call("PATCH", "/api/v1/users/u1/inbox/"+sa.NotificationID+"/read", b.Server, nil), 404)
	h.must(h.call("GET", "/api/v1/admin/dlq/"+aDelivery, b.Mgmt, nil), 404)
	h.must(h.call("POST", "/api/v1/admin/dlq/"+aDelivery+"/retry", b.Mgmt, nil), 404)
	h.must(h.call("DELETE", "/api/v1/project/api-keys/"+keyID(t, h, a.Mgmt, "server"), b.Mgmt, nil), 404)

	// Lists only show the caller's project.
	var la, lb struct{ Items []struct{ ID string } }
	h.must(h.call("GET", "/api/v1/notifications", a.Server, nil), 200).into(t, &la)
	h.must(h.call("GET", "/api/v1/notifications", b.Server, nil), 200).into(t, &lb)
	if len(la.Items) != 1 || len(lb.Items) != 1 || la.Items[0].ID != sa.NotificationID || lb.Items[0].ID != sb.NotificationID {
		t.Fatalf("lists: %+v %+v", la, lb)
	}
	var ib struct {
		Items []struct {
			NotificationID string `json:"notification_id"`
		}
	}
	h.must(h.call("GET", "/api/v1/users/u1/inbox", b.Server, nil), 200).into(t, &ib)
	if len(ib.Items) != 1 || ib.Items[0].NotificationID != sb.NotificationID {
		t.Fatalf("B's u1 sees: %+v", ib)
	}

	// Preferences/devices of u1 in B do not affect u1 in A.
	h.must(h.call("PUT", "/api/v1/users/u1/preferences", b.Server, map[string]any{"preferences": []map[string]any{
		{"type": "ORDER_CREATED", "email_enabled": false, "push_enabled": false}}}), 200)
	h.must(h.send(a.Server, map[string]any{"type": "ORDER_CREATED", "title": "t", "html_body": "<p>x</p>",
		"channels": []string{"EMAIL"}, "target": map[string]any{"type": "SINGLE_USER", "user_ids": []string{"u1"}}}), 202)
	h.must(h.send(b.Server, map[string]any{"type": "ORDER_CREATED", "title": "t", "html_body": "<p>x</p>",
		"channels": []string{"EMAIL"}, "target": map[string]any{"type": "SINGLE_USER", "user_ids": []string{"u1"}}}), 422)

	// A body project_id can never select the tenant: it is rejected.
	body := emailTo("ORDER_CREATED", "u9")
	body["project_id"] = b.ID
	if r := h.must(h.send(a.Server, body), 400); !strings.Contains(r.Raw, "project_id") {
		t.Fatalf("unknown field detail missing: %s", r.Raw)
	}

	// A queue task naming another project cannot touch the delivery.
	err := h.svc.DeliveryProcessor().Execute(context.Background(), app.DeliveryTask{
		ProjectID: b.ID, DeliveryID: aDelivery, NotificationID: sa.NotificationID})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("cross-tenant task: %v", err)
	}

	// Provider configs are per project.
	var pa struct {
		Items []struct {
			CredentialsHint string `json:"credentials_hint"`
		}
	}
	h.must(h.call("GET", "/api/v1/project/providers", a.Mgmt, nil), 200).into(t, &pa)
	if len(pa.Items) != 1 || !strings.HasSuffix(pa.Items[0].CredentialsHint, "lpha") {
		t.Fatalf("providers: %+v", pa)
	}
}

// ------------------------------------------------------------- providers

func TestProviderIsolationVaultAndNoFallback(t *testing.T) {
	h := newHarness(t)
	a := h.newProject("alpha", "pw-alpha")
	b := h.newProject("beta", "pw-beta")
	c := h.newProject("gamma", "") // no provider at all

	h.must(h.send(a.Server, emailTo("ORDER_CREATED", "ua")), 202)
	h.must(h.send(b.Server, emailTo("ORDER_CREATED", "ub")), 202)
	var sc struct {
		Deliveries []struct {
			DeliveryID string `json:"delivery_id"`
		}
	}
	h.must(h.send(c.Server, emailTo("ORDER_CREATED", "uc")), 202).into(t, &sc)
	h.pump()

	got := map[string]string{}
	for _, m := range h.rec.messages() {
		got[m.To] = m.ProjectID + "/" + m.Credential
	}
	if got["ua@example.com"] != a.ID+"/pw-alpha" || got["ub@example.com"] != b.ID+"/pw-beta" {
		t.Fatalf("wrong credentials used: %v", got)
	}
	if _, sent := got["uc@example.com"]; sent {
		t.Fatal("project without provider fell back to another project's credentials")
	}
	var dc struct {
		Status string
	}
	h.must(h.call("GET", "/api/v1/deliveries/"+sc.Deliveries[0].DeliveryID, c.Server, nil), 200).into(t, &dc)
	if dc.Status != "FAILED" || h.scalar(`SELECT error_code FROM notification_delivery_attempts WHERE delivery_id = $1`, sc.Deliveries[0].DeliveryID) != "PROVIDER_NOT_CONFIGURED" {
		t.Fatalf("no-provider delivery: %+v", dc)
	}

	// Secrets: never in responses, never in plaintext in the database.
	r := h.must(h.call("GET", "/api/v1/project/providers", a.Mgmt, nil), 200)
	if strings.Contains(r.Raw, "pw-alpha") {
		t.Fatal("provider list leaks secret")
	}
	if n := h.scalar(`SELECT COUNT(*) FROM project_provider_configs WHERE position(convert_to('pw-alpha','UTF8') in encrypted_credentials) > 0 OR config::text LIKE '%pw-alpha%'`); n != "0" {
		t.Fatal("secret stored in plaintext")
	}

	// A ciphertext copied into another project cannot be decrypted (AAD
	// binds it to project+channel): delivery retries, never sends.
	h.newProjectProviderCopy(a.ID, c.ID)
	var sc2 struct {
		Deliveries []struct {
			DeliveryID string `json:"delivery_id"`
		}
	}
	h.must(h.send(c.Server, emailTo("ORDER_CREATED", "uc2")), 202).into(t, &sc2)
	h.pump()
	if st := h.scalar(`SELECT status FROM notification_deliveries WHERE id = $1`, sc2.Deliveries[0].DeliveryID); st != "RETRYING" {
		t.Fatalf("tampered credentials: status %s", st)
	}
	for _, m := range h.rec.messages() {
		if m.To == "uc2@example.com" {
			t.Fatal("tampered ciphertext was used")
		}
	}

	// Verification and disabling.
	h.must(h.call("PUT", "/api/v1/project/providers/email", b.Mgmt, map[string]any{"provider": "BREVO_SMTP",
		"settings": map[string]any{"username": "u", "from_email": "x@beta.example.com"}, "credentials": map[string]any{"password": "bad-pw"}}), 200)
	var tv struct {
		VerificationStatus string `json:"verification_status"`
		Version            int
	}
	h.must(h.call("POST", "/api/v1/project/providers/email/test", b.Mgmt, nil), 200).into(t, &tv)
	if tv.VerificationStatus != "FAILED" || tv.Version != 2 {
		t.Fatalf("verification: %+v", tv)
	}
	h.must(h.call("PUT", "/api/v1/project/providers/email", b.Mgmt, map[string]any{"provider": "FIREBASE_FCM",
		"credentials": map[string]any{}}), 400) // provider/channel mismatch
	h.must(h.call("PUT", "/api/v1/project/providers/email", b.Mgmt, map[string]any{"provider": "BREVO_SMTP",
		"settings": map[string]any{"username": "u", "from_email": "not-an-email"}, "credentials": map[string]any{"password": "p"}}), 400)
}

// newProjectProviderCopy copies project src's encrypted email config into dst.
func (h *harness) newProjectProviderCopy(src, dst string) {
	h.exec(`INSERT INTO project_provider_configs (id, project_id, channel, provider, config, encrypted_credentials,
	          encryption_key_version, credentials_hint)
	        SELECT 'copied', $2, channel, provider, config, encrypted_credentials, encryption_key_version, 'copied'
	        FROM project_provider_configs WHERE project_id = $1 AND channel = 'EMAIL'`, src, dst)
}

// ----------------------------------------------------------- idempotency

func TestIdempotency(t *testing.T) {
	h := newHarness(t)
	a := h.newProject("alpha", "pw")
	b := h.newProject("beta", "pw")

	first := h.must(h.send(a.Server, emailTo("ORDER_CREATED", "u1"), "Idempotency-Key", "order-1"), 202)
	again := h.must(h.send(a.Server, emailTo("ORDER_CREATED", "u1"), "Idempotency-Key", "order-1"), 202)
	if string(first.Data) != string(again.Data) || again.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("replay differs:\n%s\n%s", first.Raw, again.Raw)
	}
	// Same request, different JSON formatting → still a replay.
	h.must(h.call("POST", "/api/v1/notifications", a.Server, "  "+mustJSON(emailTo("ORDER_CREATED", "u1"))+"\n", "Idempotency-Key", "order-1"), 202)
	r := h.must(h.send(a.Server, emailTo("ORDER_CREATED", "u2"), "Idempotency-Key", "order-1"), 409)
	if r.Error.Code != "IDEMPOTENCY_KEY_REUSED" {
		t.Fatal(r.Raw)
	}
	// Keys are per project.
	h.must(h.send(b.Server, emailTo("ORDER_CREATED", "u1"), "Idempotency-Key", "order-1"), 202)

	// Concurrent duplicates create exactly one notification.
	var wg sync.WaitGroup
	ids := make(chan string, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := h.send(a.Server, emailTo("PAYMENT_SUCCESS", "u3"), "Idempotency-Key", "pay-7")
			var out struct {
				NotificationID string `json:"notification_id"`
			}
			if r.Status == 202 {
				_ = json.Unmarshal(r.Data, &out)
				ids <- out.NotificationID
			} else {
				ids <- "status " + fmt.Sprint(r.Status)
			}
		}()
	}
	wg.Wait()
	close(ids)
	seen := map[string]bool{}
	for id := range ids {
		seen[id] = true
	}
	if len(seen) != 1 {
		t.Fatalf("concurrent duplicates produced %v", seen)
	}
	if n := h.scalar(`SELECT COUNT(*) FROM notifications WHERE project_id = $1 AND type = 'PAYMENT_SUCCESS'`, a.ID); n != "1" {
		t.Fatalf("notifications created: %s", n)
	}
	h.must(h.send(a.Server, emailTo("ORDER_CREATED", "u1"), "Idempotency-Key", "bad key with spaces"), 400)
}

// ----------------------------------------------------------- reliability

func TestRetrySchedulerDLQAndManualRetry(t *testing.T) {
	h := newHarness(t)
	a := h.newProject("alpha", "pw-a")

	var s struct {
		Deliveries []struct {
			DeliveryID string `json:"delivery_id"`
		}
	}
	h.must(h.send(a.Server, emailTo("ORDER_CREATED", "u1")), 202).into(t, &s)
	d := s.Deliveries[0].DeliveryID
	status := func() string { return h.scalar(`SELECT status FROM notification_deliveries WHERE id = $1`, d) }

	// MaxAttemptsPerCycle = 3: three transient failures → DLQ.
	h.rec.script["pw-a"] = []error{transient(), transient(), transient(), transient()}
	h.pump()
	if status() != "RETRYING" {
		t.Fatalf("after 1st failure: %s", status())
	}
	h.retryDue()
	h.retryDue()
	if status() != "FAILED" || h.scalar(`SELECT dead_lettered_at IS NOT NULL FROM notification_deliveries WHERE id = $1`, d) != "true" {
		t.Fatalf("expected DLQ, got %s", status())
	}

	var dlq struct {
		Items []struct {
			DeliveryID string `json:"delivery_id"`
		}
	}
	h.must(h.call("GET", "/api/v1/admin/dlq", a.Mgmt, nil), 200).into(t, &dlq)
	if len(dlq.Items) != 1 || dlq.Items[0].DeliveryID != d {
		t.Fatalf("dlq: %+v", dlq)
	}
	var detail struct {
		Attempts []struct {
			ErrorCode string `json:"error_code"`
		}
	}
	h.must(h.call("GET", "/api/v1/admin/dlq/"+d, a.Mgmt, nil), 200).into(t, &detail)
	if len(detail.Attempts) != 3 || detail.Attempts[0].ErrorCode != "SMTP_TEMPORARY" {
		t.Fatalf("attempts: %+v", detail)
	}

	// Manual retry: new cycle with a full budget (first failure retries, not DLQ).
	h.must(h.call("POST", "/api/v1/admin/dlq/"+d+"/retry", a.Mgmt, nil), 202)
	h.pump()
	if status() != "RETRYING" {
		t.Fatalf("cycle 1 first failure: %s", status())
	}
	h.retryDue()
	if status() != "ACCEPTED" || h.scalar(`SELECT retry_cycle FROM notification_deliveries WHERE id = $1`, d) != "1" {
		t.Fatalf("after manual retry: %s", status())
	}
	if h.scalar(`SELECT requested_by FROM (SELECT payload->>'requested_by' AS requested_by FROM notification_outbox_events WHERE event_type = 'DELIVERY_RETRY_REQUESTED') x`) != "key:"+keyID(t, h, a.Mgmt, "management") {
		t.Fatal("retry not attributed to the management key")
	}

	// Ambiguous outcome → UNKNOWN, not retried.
	var s2 struct {
		Deliveries []struct {
			DeliveryID string `json:"delivery_id"`
		}
	}
	h.rec.script["pw-a"] = []error{domain.NewProviderError(domain.ProviderErrorAmbiguous, "SMTP_TIMEOUT", "timeout", nil)}
	h.must(h.send(a.Server, emailTo("ORDER_CREATED", "u2")), 202).into(t, &s2)
	h.pump()
	h.retryDue()
	if st := h.scalar(`SELECT status FROM notification_deliveries WHERE id = $1`, s2.Deliveries[0].DeliveryID); st != "UNKNOWN" {
		t.Fatalf("ambiguous: %s", st)
	}

	// Retry-After is honoured.
	pe := transient().(*domain.ProviderError)
	pe.RetryAfter = time.Hour
	h.rec.script["pw-a"] = []error{pe}
	var s3 struct {
		Deliveries []struct {
			DeliveryID string `json:"delivery_id"`
		}
	}
	h.must(h.send(a.Server, emailTo("ORDER_CREATED", "u3")), 202).into(t, &s3)
	h.pump()
	if h.scalar(`SELECT next_retry_at > NOW() + INTERVAL '55 minutes' FROM notification_deliveries WHERE id = $1`, s3.Deliveries[0].DeliveryID) != "true" {
		t.Fatal("Retry-After ignored")
	}

	// Stale task from an older cycle is ignored.
	err := h.svc.DeliveryProcessor().Execute(context.Background(), app.DeliveryTask{ProjectID: a.ID, DeliveryID: d,
		NotificationID: h.scalar(`SELECT notification_id FROM notification_deliveries WHERE id = $1`, d), RetryCycle: 0})
	if err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("stale task: %v", err)
	}
}

func TestScheduledNotificationIsNotPublishedEarly(t *testing.T) {
	h := newHarness(t)
	a := h.newProject("alpha", "pw")
	body := emailTo("ORDER_CREATED", "u1")
	body["scheduled_at"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	h.must(h.send(a.Server, body), 202)
	h.pump()
	if len(h.rec.messages()) != 0 {
		t.Fatal("scheduled notification sent early")
	}
	var inbox struct{ Items []any }
	h.must(h.call("GET", "/api/v1/users/u1/inbox", a.Server, nil), 200).into(t, &inbox)
	if len(inbox.Items) != 0 {
		t.Fatal("scheduled notification visible in inbox early")
	}
}

// ------------------------------------------------------- consent & users

func TestMarketingRequiresOptInAndMandatoryIgnoresOptOut(t *testing.T) {
	h := newHarness(t)
	a := h.newProject("alpha", "pw")

	h.must(h.call("PUT", "/api/v1/users/u1", a.Server, map[string]any{"email": "u1@example.com", "name": "U One"}), 200)
	r := h.must(h.send(a.Server, map[string]any{"type": "MARKETING", "title": "Sale", "html_body": "<p>sale</p>",
		"channels": []string{"EMAIL"}, "target": map[string]any{"type": "ALL_USERS"}}), 422)
	if r.Error.Code != "NO_ELIGIBLE_RECIPIENTS" {
		t.Fatal(r.Raw)
	}
	var prefs struct {
		Preferences []struct {
			Type         string
			EmailEnabled bool `json:"email_enabled"`
		}
	}
	h.must(h.call("GET", "/api/v1/users/u1/preferences", a.Server, nil), 200).into(t, &prefs)
	for _, p := range prefs.Preferences {
		if p.Type == "MARKETING" && p.EmailEnabled {
			t.Fatal("marketing shown as enabled without opt-in")
		}
	}
	h.must(h.call("PUT", "/api/v1/users/u1/preferences", a.Server, map[string]any{"preferences": []map[string]any{
		{"type": "MARKETING", "email_enabled": true, "push_enabled": false},
		{"type": "ORDER_CREATED", "email_enabled": false, "push_enabled": false}}}), 200)
	h.must(h.send(a.Server, map[string]any{"type": "MARKETING", "title": "Sale", "html_body": "<p>sale</p>",
		"channels": []string{"EMAIL"}, "target": map[string]any{"type": "ALL_USERS"}}), 202)

	// Mandatory types cannot be disabled and ignore stored preferences.
	h.must(h.call("PUT", "/api/v1/users/u1/preferences", a.Server, map[string]any{"preferences": []map[string]any{
		{"type": "OTP", "email_enabled": false, "push_enabled": false}}}), 400)
	h.must(h.send(a.Server, map[string]any{"type": "OTP", "title": "Code", "html_body": "<p>123456</p>",
		"channels": []string{"EMAIL"}, "target": map[string]any{"type": "SINGLE_USER", "user_ids": []string{"u1"}}}), 202)

	// Custom per-project types.
	h.must(h.call("PUT", "/api/v1/project/types", a.Mgmt, map[string]any{"types": []map[string]any{
		{"type": "BOOKING_CONFIRMED", "category": "TRANSACTIONAL"}, {"type": "PROMO", "category": "MARKETING", "mandatory": true}}}), 400)
	h.must(h.call("PUT", "/api/v1/project/types", a.Mgmt, map[string]any{"types": []map[string]any{
		{"type": "BOOKING_CONFIRMED", "category": "TRANSACTIONAL"}}}), 200)
	h.must(h.send(a.Server, emailTo("ORDER_CREATED", "u1")), 400) // no longer a type of this project
	h.must(h.send(a.Server, emailTo("BOOKING_CONFIRMED", "u1")), 202)
}

func TestUserUpsertSemanticsAndDeletion(t *testing.T) {
	h := newHarness(t)
	a := h.newProject("alpha", "pw")

	h.must(h.call("PUT", "/api/v1/users/u1", a.Server, map[string]any{"email": "u1@example.com", "name": "One", "metadata": map[string]any{"tier": "gold"}}), 200)
	var u struct {
		Email, Name string
		Metadata    map[string]any
	}
	h.must(h.call("PUT", "/api/v1/users/u1", a.Server, map[string]any{"name": "Uno"}), 200).into(t, &u)
	if u.Email != "u1@example.com" || u.Name != "Uno" || u.Metadata["tier"] != "gold" {
		t.Fatalf("omitted fields must be kept: %+v", u)
	}
	h.must(h.call("PUT", "/api/v1/users/u1", a.Server, map[string]any{"email": "not-an-email"}), 400)
	h.must(h.call("PUT", "/api/v1/users/u1", a.Server, map[string]any{"metadata": map[string]any{"x": strings.Repeat("a", 9000)}}), 400)

	h.must(h.call("POST", "/api/v1/users/u1/devices", a.Server, map[string]any{"fcm_token": "tok-123", "platform": "ANDROID"}), 201)
	h.must(h.send(a.Server, emailTo("ORDER_CREATED", "u1")), 202)

	h.must(h.call("DELETE", "/api/v1/users/u1", a.Server, nil), 200)
	if h.scalar(`SELECT COUNT(*) FROM user_devices WHERE project_id = $1`, a.ID) != "0" ||
		h.scalar(`SELECT COUNT(*) FROM user_notifications WHERE project_id = $1`, a.ID) != "0" ||
		h.scalar(`SELECT COUNT(*) FROM notification_deliveries WHERE project_id = $1 AND recipient <> '[deleted]'`, a.ID) != "0" ||
		h.scalar(`SELECT status FROM notification_deliveries WHERE project_id = $1`, a.ID) != "CANCELLED" {
		t.Fatal("user data not deleted/anonymised")
	}
	h.must(h.call("DELETE", "/api/v1/users/u1", a.Server, nil), 404)
}

// ------------------------------------------------------------- API misc

func TestValidationEnvelopeLimitsAndRateLimit(t *testing.T) {
	h := newHarness(t, func(c *notifykit.Config) { c.RateLimitRPS, c.RateLimitBurst = 1, 4 })
	a := h.newProject("alpha", "pw")

	r := h.must(h.send(a.Server, map[string]any{"type": "ORDER_CREATED", "recipients": []map[string]any{{"external_user_id": "u"}}}), 400)
	if r.Success || r.Error.Code != "INVALID_REQUEST" || !strings.Contains(r.Raw, `"field":"channels"`) {
		t.Fatalf("validation envelope: %s", r.Raw)
	}
	h.must(h.call("POST", "/api/v1/notifications", a.Server, "{not json"), 400)
	big := emailTo("ORDER_CREATED", "u1")
	big["html_body"] = strings.Repeat("x", 2<<20)
	if r := h.send(a.Server, big); r.Status != 413 || r.Error.Code != "PAYLOAD_TOO_LARGE" {
		t.Fatalf("body limit: %d %s", r.Status, r.Raw)
	}

	r = h.call("GET", "/api/v1/notifications", a.Server, nil)
	if r.Status != 429 || r.Header.Get("Retry-After") == "" || r.Error.Code != "RATE_LIMITED" {
		t.Fatalf("rate limit: %d %s", r.Status, r.Raw)
	}

	h.must(h.call("GET", "/api/v1/nope", "", nil), 404)
	h.must(h.call("GET", "/healthz", "", nil), 200)
	h.must(h.call("GET", "/readyz", "", nil), 200)
}

func TestMigrateRefusesV1Database(t *testing.T) {
	h := newHarness(t)
	var schema string
	_ = h.db.QueryRow(`SELECT current_schema()`).Scan(&schema)
	h.exec(`CREATE SCHEMA ` + schema + `_v1`)
	h.exec(`CREATE TABLE ` + schema + `_v1.notifications (id TEXT PRIMARY KEY)`)
	defer h.exec(`DROP SCHEMA ` + schema + `_v1 CASCADE`)

	conn, err := h.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), `SET search_path = `+schema+`_v1`); err != nil {
		t.Fatal(err)
	}
	err = migrateOn(conn)
	if err == nil || !strings.Contains(err.Error(), "v1") {
		t.Fatalf("expected v1 refusal, got %v", err)
	}
}

func migrateOn(conn *sql.Conn) error {
	raw, _ := migrationsFS.ReadFile("000001_create_platform.up.sql")
	_, err := conn.ExecContext(context.Background(), string(raw))
	return err
}

func mustJSON(v any) string {
	b, _ := json.MarshalIndent(v, "", "    ")
	return string(b)
}
