package notifykit_test

// Integration tests against a real PostgreSQL, skipped unless
// NOTIFYKIT_TEST_DSN is set:
//
//	NOTIFYKIT_TEST_DSN="postgres://postgres:postgres@localhost:5432/notifykit_test?sslmode=disable" go test ./...
//
// Each test gets a throw-away schema. Providers and the queue are faked;
// no Brevo/FCM credentials or Redis are needed.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/vishalyadav0987/notifykit"
	"github.com/vishalyadav0987/notifykit/internal/app"
	"github.com/vishalyadav0987/notifykit/internal/vault"
	"github.com/vishalyadav0987/notifykit/migrations"
	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

func TestMain(m *testing.M) {
	os.Setenv("NOTIFICATION_LOG_LEVEL", "error")
	if _, err := notiflog.Init(); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

const platformToken = "platform-token-0123456789abcdefghijklmnop"

// ---------------------------------------------------------- fake providers

type sentMessage struct {
	ProjectID, Credential, To string
}

// recorder captures every provider call and can script failures per
// credential (credential = the decrypted password, proving which
// project's secret was used).
type recorder struct {
	mu     sync.Mutex
	sent   []sentMessage
	script map[string][]error
}

func (r *recorder) next(cred string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	q := r.script[cred]
	if len(q) == 0 {
		return nil
	}
	r.script[cred] = q[1:]
	return q[0]
}

func (r *recorder) messages() []sentMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]sentMessage(nil), r.sent...)
}

type fakeFactory struct{ rec *recorder }

type fakeEmail struct {
	project, cred string
	rec           *recorder
}

func (f *fakeEmail) Send(_ context.Context, to, _, _ string) error {
	f.rec.mu.Lock()
	f.rec.sent = append(f.rec.sent, sentMessage{f.project, f.cred, to})
	f.rec.mu.Unlock()
	return f.rec.next(f.cred)
}

func (f *fakeEmail) Verify(context.Context) error {
	if strings.HasPrefix(f.cred, "bad") {
		return domain.NewProviderError(domain.ProviderErrorPermanent, "SMTP_PERMANENT", "auth rejected", nil)
	}
	return nil
}

func (ff fakeFactory) Email(cfg *domain.ProviderConfig, secret []byte) (domain.EmailProvider, error) {
	var c struct{ Password string }
	if err := json.Unmarshal(secret, &c); err != nil {
		return nil, err
	}
	return &fakeEmail{project: cfg.ProjectID, cred: c.Password, rec: ff.rec}, nil
}

func (ff fakeFactory) Push(cfg *domain.ProviderConfig, secret []byte) (domain.PushProvider, error) {
	return nil, fmt.Errorf("push not used in tests")
}

type capturePublisher struct {
	mu        sync.Mutex
	published []*domain.NotificationDelivery
}

func (p *capturePublisher) PublishDelivery(_ context.Context, d *domain.NotificationDelivery, _ domain.NotificationPriority) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.published = append(p.published, d)
	return nil
}

func (p *capturePublisher) drain() []*domain.NotificationDelivery {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.published
	p.published = nil
	return out
}

// ----------------------------------------------------------------- harness

type harness struct {
	t   *testing.T
	db  *sql.DB
	svc *notifykit.Service
	srv *httptest.Server
	rec *recorder
	pub *capturePublisher
}

type project struct {
	ID, Mgmt, Server string
}

func newHarness(t *testing.T, mutate ...func(*notifykit.Config)) *harness {
	t.Helper()
	dsn := os.Getenv("NOTIFYKIT_TEST_DSN")
	if dsn == "" {
		t.Skip("NOTIFYKIT_TEST_DSN not set")
	}
	driver := os.Getenv("NOTIFYKIT_TEST_DRIVER")
	if driver == "" {
		driver = "pgx"
	}

	schema := "nk_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	admin, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); admin.Close() })

	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	db, err := sql.Open(driver, dsn+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	if err := notifykit.Migrate(context.Background(), db); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	k1, _ := vault.GenerateKey()
	cfg := notifykit.Config{
		Role: notifykit.RoleAPI, DatabaseURL: "test", APIKeyPepper: "pepper-0123456789-0123456789-0123456789",
		EncryptionKeys: "1:" + k1, EncryptionActiveKey: 1, PlatformToken: platformToken,
		RateLimitRPS: 10000, RateLimitBurst: 10000,
		Delivery: app.DeliveryPolicy{MaxAttemptsPerCycle: 3, BaseRetryDelay: time.Millisecond, MaxRetryDelay: time.Millisecond},
	}
	for _, m := range mutate {
		m(&cfg)
	}

	h := &harness{t: t, db: db, rec: &recorder{script: map[string][]error{}}, pub: &capturePublisher{}}
	h.svc, err = notifykit.New(cfg, db, notifykit.Options{ProviderFactory: fakeFactory{h.rec}, Publisher: h.pub})
	if err != nil {
		t.Fatal(err)
	}
	h.srv = httptest.NewServer(h.svc.Handler())
	t.Cleanup(h.srv.Close)
	return h
}

type resp struct {
	Status  int
	Header  http.Header
	Raw     string
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   *struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
	} `json:"error"`
}

func (r resp) into(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Data, v); err != nil {
		t.Fatalf("decode data: %v (%s)", err, r.Raw)
	}
}

func (h *harness) call(method, path, key string, body any, headers ...string) resp {
	h.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, h.srv.URL+path, rd)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := resp{Status: res.StatusCode, Header: res.Header, Raw: string(raw)}
	if err := json.Unmarshal(raw, &out); err != nil {
		h.t.Fatalf("%s %s: non-JSON response %d: %s", method, path, res.StatusCode, raw)
	}
	return out
}

func (h *harness) must(r resp, status int) resp {
	h.t.Helper()
	if r.Status != status {
		h.t.Fatalf("want %d, got %d: %s", status, r.Status, r.Raw)
	}
	return r
}

// newProject creates a project with an email provider using credential.
func (h *harness) newProject(slug, credential string) project {
	h.t.Helper()
	r := h.must(h.call("POST", "/api/v1/platform/projects", platformToken, map[string]any{"slug": slug, "name": slug}), 201)
	var out struct {
		Project       struct{ ID string }
		ManagementKey struct {
			Secret string `json:"secret"`
		} `json:"management_key"`
		ServerKey struct {
			Secret string `json:"secret"`
		} `json:"server_key"`
	}
	r.into(h.t, &out)
	p := project{ID: out.Project.ID, Mgmt: out.ManagementKey.Secret, Server: out.ServerKey.Secret}
	if credential != "" {
		h.must(h.call("PUT", "/api/v1/project/providers/email", p.Mgmt, map[string]any{
			"provider":    "BREVO_SMTP",
			"settings":    map[string]any{"username": "login@" + slug, "from_email": "no-reply@" + slug + ".example.com"},
			"credentials": map[string]any{"password": credential},
		}), 200)
	}
	return p
}

func (h *harness) send(key string, body map[string]any, headers ...string) resp {
	h.t.Helper()
	return h.call("POST", "/api/v1/notifications", key, body, headers...)
}

func emailTo(typ string, users ...string) map[string]any {
	var recipients []map[string]any
	for _, u := range users {
		recipients = append(recipients, map[string]any{"external_user_id": u, "email": u + "@example.com"})
	}
	return map[string]any{"type": typ, "title": "Hello", "body": "Body", "html_body": "<p>Body</p>",
		"channels": []string{"EMAIL"}, "recipients": recipients}
}

// pump runs the outbox once and processes every published delivery.
func (h *harness) pump() {
	h.t.Helper()
	ctx := context.Background()
	proc, err := h.svc.OutboxProcessor()
	if err != nil {
		h.t.Fatal(err)
	}
	events, err := h.svc.OutboxRepository().ClaimPending(ctx, 100)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, e := range events {
		if err := proc.Execute(ctx, e); err != nil {
			h.t.Fatalf("outbox: %v", err)
		}
	}
	h.process()
}

func (h *harness) process() {
	h.t.Helper()
	for _, d := range h.pub.drain() {
		err := h.svc.DeliveryProcessor().Execute(context.Background(), app.DeliveryTask{
			ProjectID: d.ProjectID, DeliveryID: d.ID, NotificationID: d.NotificationID, RetryCycle: d.RetryCycle})
		if err != nil {
			h.t.Fatalf("process delivery: %v", err)
		}
	}
}

// retryDue makes RETRYING deliveries due and runs the scheduler + workers.
func (h *harness) retryDue() {
	h.t.Helper()
	h.exec(`UPDATE notification_deliveries SET next_retry_at = NOW() - INTERVAL '1 second' WHERE status = 'RETRYING'`)
	if _, err := h.svc.RetryScheduler().Execute(context.Background()); err != nil {
		h.t.Fatal(err)
	}
	h.process()
}

func (h *harness) exec(q string, args ...any) {
	h.t.Helper()
	if _, err := h.db.Exec(q, args...); err != nil {
		h.t.Fatalf("%s: %v", q, err)
	}
}

func (h *harness) scalar(q string, args ...any) string {
	h.t.Helper()
	var v sql.NullString
	if err := h.db.QueryRow(q, args...).Scan(&v); err != nil {
		h.t.Fatalf("%s: %v", q, err)
	}
	return v.String
}

var migrationsFS = migrations.FS
