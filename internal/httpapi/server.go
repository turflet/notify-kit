// Package httpapi is NotifyKit's public REST API (HTTPS + JSON).
//
// Three identities, never interchangeable:
//   - project API key  (Authorization: Bearer nk_live_…) → one project, scoped
//   - platform token   (Authorization: Bearer <NOTIFYKIT_PLATFORM_TOKEN>) → /api/v1/platform only
//   - external_user_id → a user INSIDE the authenticated project (path param)
package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/vishalyadav0987/notifykit/internal/app"
	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// Services the API depends on.
type Services struct {
	Auth      *app.Authenticator
	Send      *app.SendNotificationUseCase
	Query     *app.QueryService
	Users     *app.UserService
	DLQ       *app.DLQService
	Keys      *app.KeyService
	Providers *app.ProviderService
	Types     *app.TypeService
	Projects  *app.ProjectService
	Stats     StatsReader // optional: dashboard overview
}

// Config tunes the API.
type Config struct {
	// PlatformToken enables /api/v1/platform/* (empty = disabled, 404).
	PlatformToken string
	// RateLimitRPS / RateLimitBurst are per project, per replica.
	RateLimitRPS   float64
	RateLimitBurst int
	// Readiness reports dependency health for /readyz.
	Readiness func(ctx context.Context) map[string]error
}

type Server struct {
	svc      Services
	cfg      Config
	limiter  *limiter
	platform [32]byte
}

func New(svc Services, cfg Config) *Server {
	if cfg.RateLimitRPS <= 0 {
		cfg.RateLimitRPS = 50
	}
	if cfg.RateLimitBurst <= 0 {
		cfg.RateLimitBurst = 100
	}
	s := &Server{svc: svc, cfg: cfg, limiter: newLimiter(cfg.RateLimitRPS, cfg.RateLimitBurst)}
	if cfg.PlatformToken != "" {
		s.platform = sha256.Sum256([]byte(cfg.PlatformToken))
	}
	return s
}

// Handler returns the full HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	key := s.withKey

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { ok(w, 200, map[string]string{"status": "ok"}) })
	mux.HandleFunc("GET /readyz", s.readyz)

	// Data plane (project API key).
	mux.Handle("POST /api/v1/notifications", key(domain.ScopeNotificationsSend, s.sendNotification))
	mux.Handle("GET /api/v1/notifications", key(domain.ScopeNotificationsRead, s.listNotifications))
	mux.Handle("GET /api/v1/notifications/{id}", key(domain.ScopeNotificationsRead, s.getNotification))
	mux.Handle("GET /api/v1/notifications/{id}/deliveries", key(domain.ScopeNotificationsRead, s.notificationDeliveries))
	mux.Handle("GET /api/v1/deliveries/{id}", key(domain.ScopeNotificationsRead, s.getDelivery))
	mux.Handle("GET /api/v1/deliveries/{id}/attempts", key(domain.ScopeNotificationsRead, s.deliveryAttempts))

	mux.Handle("PUT /api/v1/users/{uid}", key(domain.ScopeUsersWrite, s.upsertUser))
	mux.Handle("DELETE /api/v1/users/{uid}", key(domain.ScopeUsersWrite, s.deleteUser))
	mux.Handle("GET /api/v1/users/{uid}/inbox", key(domain.ScopeInboxRead, s.inbox))
	mux.Handle("PATCH /api/v1/users/{uid}/inbox/{nid}/read", key(domain.ScopeInboxWrite, s.markRead))
	mux.Handle("POST /api/v1/users/{uid}/inbox/read-all", key(domain.ScopeInboxWrite, s.markAllRead))
	mux.Handle("GET /api/v1/users/{uid}/preferences", key(domain.ScopePreferencesRead, s.getPreferences))
	mux.Handle("PUT /api/v1/users/{uid}/preferences", key(domain.ScopePreferencesWrite, s.putPreferences))
	mux.Handle("POST /api/v1/users/{uid}/devices", key(domain.ScopeDevicesWrite, s.registerDevice))
	mux.Handle("DELETE /api/v1/users/{uid}/devices/{did}", key(domain.ScopeDevicesWrite, s.removeDevice))

	// Project management (management scopes).
	mux.Handle("GET /api/v1/project", key("", s.getProject))
	mux.Handle("GET /api/v1/project/types", key(domain.ScopeTypesManage, s.getTypes))
	mux.Handle("PUT /api/v1/project/types", key(domain.ScopeTypesManage, s.putTypes))
	mux.Handle("GET /api/v1/project/providers", key(domain.ScopeProvidersManage, s.listProviders))
	mux.Handle("PUT /api/v1/project/providers/{channel}", key(domain.ScopeProvidersManage, s.putProvider))
	mux.Handle("POST /api/v1/project/providers/{channel}/test", key(domain.ScopeProvidersManage, s.testProvider))
	mux.Handle("DELETE /api/v1/project/providers/{channel}", key(domain.ScopeProvidersManage, s.deleteProvider))
	mux.Handle("POST /api/v1/project/api-keys", key(domain.ScopeKeysManage, s.createKey))
	mux.Handle("GET /api/v1/project/api-keys", key(domain.ScopeKeysManage, s.listKeys))
	mux.Handle("DELETE /api/v1/project/api-keys/{kid}", key(domain.ScopeKeysManage, s.revokeKey))
	mux.Handle("POST /api/v1/project/api-keys/{kid}/rotate", key(domain.ScopeKeysManage, s.rotateKey))
	mux.Handle("GET /api/v1/admin/dlq", key(domain.ScopeDLQManage, s.listDLQ))
	mux.Handle("GET /api/v1/admin/dlq/{id}", key(domain.ScopeDLQManage, s.getDLQ))
	mux.Handle("POST /api/v1/admin/dlq/{id}/retry", key(domain.ScopeDLQManage, s.retryDLQ))

	// Platform operator (separate credential).
	mux.Handle("POST /api/v1/platform/projects", s.withPlatform(s.createProject))
	mux.Handle("GET /api/v1/platform/projects", s.withPlatform(s.listProjects))
	mux.Handle("GET /api/v1/platform/projects/{pid}", s.withPlatform(s.getPlatformProject))
	mux.Handle("PATCH /api/v1/platform/projects/{pid}", s.withPlatform(s.patchProject))
	mux.Handle("POST /api/v1/platform/projects/{pid}/api-keys", s.withPlatform(s.createPlatformKey))

	// Operator dashboard: read views of one project + DLQ retry (platform token).
	mux.Handle("GET /api/v1/platform/projects/{pid}/overview", s.asProject(s.projectOverview))
	mux.Handle("GET /api/v1/platform/projects/{pid}/notifications", s.asProject(s.listNotifications))
	mux.Handle("GET /api/v1/platform/projects/{pid}/notifications/{id}/deliveries", s.asProject(s.notificationDeliveries))
	mux.Handle("GET /api/v1/platform/projects/{pid}/deliveries/{id}/attempts", s.asProject(s.deliveryAttempts))
	mux.Handle("GET /api/v1/platform/projects/{pid}/providers", s.asProject(s.listProviders))
	mux.Handle("GET /api/v1/platform/projects/{pid}/dlq", s.asProject(s.listDLQ))
	mux.Handle("POST /api/v1/platform/projects/{pid}/dlq/{id}/retry", s.asProject(s.platformRetryDLQ))
	mux.HandleFunc("GET /dashboard", s.dashboardRedirect)
	mux.HandleFunc("GET /dashboard/{file...}", s.dashboardAsset)

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fail(w, r, &apiError{http.StatusNotFound, CodeNotFound, "route not found", nil})
	})

	return s.base(mux)
}

// base: request ID, panic recovery, security headers, access log.
func (s *Server) base(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if !requestIDPattern.MatchString(id) {
			id = newRequestID()
		}
		ctx := context.WithValue(r.Context(), keyRequestID, id)
		ctx = notiflog.With(ctx, "request_id", id)
		r = r.WithContext(ctx)

		w.Header().Set("X-Request-ID", id)
		w.Header().Set("X-Content-Type-Options", "nosniff")

		rec := &statusRecorder{ResponseWriter: w, status: 200}
		start := time.Now()
		defer func() {
			if p := recover(); p != nil {
				notiflog.From(ctx).Error("http.panic", "panic", p)
				fail(rec, r, &apiError{http.StatusInternalServerError, CodeInternal, "internal server error", nil})
			}
			// Never logs headers, bodies or query strings (may hold secrets/PII).
			notiflog.From(ctx).Info("http.request", "method", r.Method, "route", r.Pattern,
				"status", rec.status, notiflog.Since(start))
		}()
		next.ServeHTTP(rec, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) { s.status = code; s.ResponseWriter.WriteHeader(code) }

func bearer(r *http.Request) string {
	v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return strings.TrimSpace(v)
}

type keyHandler func(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext)

// withKey authenticates a project API key, builds the immutable
// ProjectContext, enforces the scope and the project's rate limit.
func (s *Server) withKey(scope domain.Scope, h keyHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pc, err := s.svc.Auth.Authenticate(r.Context(), bearer(r))
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="notifykit"`)
			fail(w, r, err)
			return
		}
		if scope != "" && !pc.Has(scope) {
			fail(w, r, &apiError{http.StatusForbidden, CodeForbidden, "api key lacks scope " + string(scope), nil})
			return
		}
		if wait, allowed := s.limiter.allow(pc.ProjectID); !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
			fail(w, r, &apiError{http.StatusTooManyRequests, CodeRateLimited, "rate limit exceeded", nil})
			return
		}
		ctx := context.WithValue(r.Context(), keyProject, pc)
		ctx = notiflog.With(ctx, "project_id", pc.ProjectID, "key_id", pc.KeyID)
		h(w, r.WithContext(ctx), pc)
	})
}

// withPlatform checks the platform operator token (constant time). The
// platform API is disabled (404) when no token is configured.
func (s *Server) withPlatform(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.PlatformToken == "" {
			fail(w, r, &apiError{http.StatusNotFound, CodeNotFound, "route not found", nil})
			return
		}
		got := sha256.Sum256([]byte(bearer(r)))
		if subtle.ConstantTimeCompare(got[:], s.platform[:]) != 1 {
			fail(w, r, app.ErrUnauthenticated)
			return
		}
		h(w, r)
	})
}

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Readiness == nil {
		ok(w, 200, map[string]string{"status": "ready"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	checks := map[string]string{}
	ready := true
	for name, err := range s.cfg.Readiness(ctx) {
		if err != nil {
			checks[name], ready = "unavailable", false // never leak connection details
		} else {
			checks[name] = "ok"
		}
	}
	if !ready {
		writeJSON(w, http.StatusServiceUnavailable, envelope{Data: checks, Error: &errorBody{
			Code: CodeUnavailable, Message: "dependencies unavailable", RequestID: requestID(r)}})
		return
	}
	ok(w, 200, checks)
}
