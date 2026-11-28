package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDashboardRoutes(t *testing.T) {
	h := New(Services{}, Config{PlatformToken: "secret-token"}).Handler()
	do := func(method, path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	for _, p := range []string{
		"/api/v1/platform/projects/p1/overview",
		"/api/v1/platform/projects/p1/notifications",
		"/api/v1/platform/projects/p1/providers",
		"/api/v1/platform/projects/p1/dlq",
	} {
		if rec := do("GET", p, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without token = %d, want 401", p, rec.Code)
		}
		if rec := do("GET", p, "wrong"); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s with wrong token = %d, want 401", p, rec.Code)
		}
	}
	if rec := do("POST", "/api/v1/platform/projects/p1/dlq/d1/retry", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("retry without token = %d, want 401", rec.Code)
	}

	if rec := do("GET", "/dashboard", ""); rec.Code != http.StatusMovedPermanently {
		t.Errorf("/dashboard = %d, want 301", rec.Code)
	}
	rec := do("GET", "/dashboard/", "")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("/dashboard/ = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("missing CSP: %q", csp)
	}
	for _, f := range []string{"app.js", "app.css"} {
		if rec := do("GET", "/dashboard/"+f, ""); rec.Code != 200 {
			t.Errorf("/dashboard/%s = %d", f, rec.Code)
		}
	}
	for _, p := range []string{"/dashboard/missing.js", "/dashboard/..%2fserver.go", "/dashboard/%2e%2e/server.go"} {
		if rec := do("GET", p, ""); rec.Code != http.StatusNotFound && rec.Code != http.StatusMovedPermanently {
			t.Errorf("GET %s = %d, want 404", p, rec.Code)
		}
	}

	// Platform API disabled → dashboard data routes are 404, like the rest of /platform.
	off := New(Services{}, Config{}).Handler()
	req := httptest.NewRequest("GET", "/api/v1/platform/projects/p1/overview", nil)
	r2 := httptest.NewRecorder()
	off.ServeHTTP(r2, req)
	if r2.Code != http.StatusNotFound {
		t.Errorf("overview with platform disabled = %d, want 404", r2.Code)
	}
}
