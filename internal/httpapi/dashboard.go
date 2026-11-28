package httpapi

import (
	"context"
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"time"

	"github.com/vishalyadav0987/notifykit/internal/postgres"
	domain "github.com/vishalyadav0987/notifykit/notification"
)

// The operator dashboard: a static page (no data, no secrets) that calls the
// platform-token-protected /api/v1/platform/projects/{pid}/… read endpoints
// below. The token is typed into the page and kept in sessionStorage only.

//go:embed dashboard
var dashboardFiles embed.FS

// StatsReader serves the dashboard's aggregate numbers.
type StatsReader interface {
	Overview(ctx context.Context, projectID string, since time.Time) (*postgres.Overview, error)
}

const dashboardCSP = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; " +
	"img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

func (s *Server) dashboardRedirect(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/dashboard/", http.StatusMovedPermanently)
}

func (s *Server) dashboardAsset(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if name == "" {
		name = "index.html"
	}
	name = path.Clean("/" + name)[1:]
	b, err := fs.ReadFile(dashboardFiles, "dashboard/"+name)
	if err != nil {
		fail(w, r, &apiError{http.StatusNotFound, CodeNotFound, "route not found", nil})
		return
	}
	ctype := "application/octet-stream"
	switch path.Ext(name) {
	case ".html":
		ctype = "text/html; charset=utf-8"
	case ".js":
		ctype = "text/javascript; charset=utf-8"
	case ".css":
		ctype = "text/css; charset=utf-8"
	case ".svg":
		ctype = "image/svg+xml"
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Content-Security-Policy", dashboardCSP)
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

// asProject runs a project-scoped read handler for the project in {pid},
// authenticated by the platform token instead of a project key.
func (s *Server) asProject(h keyHandler) http.Handler {
	return s.withPlatform(func(w http.ResponseWriter, r *http.Request) {
		p, err := s.svc.Projects.Get(r.Context(), r.PathValue("pid"))
		if err != nil {
			fail(w, r, err)
			return
		}
		h(w, r, domain.ProjectContext{ProjectID: p.ID, ProjectSlug: p.Slug, KeyID: "platform-dashboard"})
	})
}

func (s *Server) projectOverview(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	if s.svc.Stats == nil {
		fail(w, r, &apiError{http.StatusNotFound, CodeNotFound, "route not found", nil})
		return
	}
	hours := 24
	if v := r.URL.Query().Get("hours"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 720 {
			fail(w, r, badRequest("hours must be 1..720", errorDetail{Field: "hours", Reason: "invalid"}))
			return
		}
		hours = n
	}
	o, err := s.svc.Stats.Overview(r.Context(), pc.ProjectID, time.Now().Add(-time.Duration(hours)*time.Hour))
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, o)
}

func (s *Server) platformRetryDLQ(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	res, err := s.svc.DLQ.Retry(r.Context(), pc.ProjectID, r.PathValue("id"), "platform")
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 202, map[string]any{"delivery": toDeliveryDTO(res.Delivery),
		"previous_retry_cycle": res.PreviousCycle, "current_retry_cycle": res.Delivery.RetryCycle})
}
