package httpapi

import (
	"net/http"
	"strings"
	"time"

	"github.com/vishalyadav0987/notifykit/internal/app"
	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// --------------------------------------------------------------- project

func (s *Server) getProject(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	p, err := s.svc.Projects.Get(r.Context(), pc.ProjectID)
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, map[string]any{"id": p.ID, "slug": p.Slug, "name": p.Name, "status": p.Status,
		"api_key": map[string]any{"id": pc.KeyID, "scopes": pc.Scopes}})
}

// ----------------------------------------------------------------- types

func (s *Server) getTypes(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	set, err := s.svc.Types.Get(r.Context(), pc.ProjectID)
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, map[string]any{"types": set.Definitions()})
}

func (s *Server) putTypes(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	var req struct {
		Types []domain.TypeDefinition `json:"types"`
	}
	if err := decodeBody(w, r, maxMgmtBody, &req); err != nil {
		fail(w, r, err)
		return
	}
	set, err := s.svc.Types.Replace(r.Context(), app.KeyActor(pc), pc.ProjectID, req.Types, requestID(r))
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, map[string]any{"types": set.Definitions()})
}

// ------------------------------------------------------------- providers

type providerDTO struct {
	Channel            domain.NotificationChannel `json:"channel"`
	Provider           domain.ProviderType        `json:"provider"`
	Settings           map[string]any             `json:"settings"`
	CredentialsHint    string                     `json:"credentials_hint"` // masked; secrets are never returned
	Enabled            bool                       `json:"enabled"`
	VerificationStatus domain.VerificationStatus  `json:"verification_status"`
	VerificationError  string                     `json:"verification_error,omitempty"`
	VerifiedAt         *time.Time                 `json:"verified_at"`
	Version            int                        `json:"version"`
	UpdatedAt          time.Time                  `json:"updated_at"`
}

func toProviderDTO(c *domain.ProviderConfig) providerDTO {
	return providerDTO{c.Channel, c.Provider, c.Config, c.CredentialsHint, c.Enabled, c.VerificationStatus,
		c.VerificationError, c.VerifiedAt, c.Version, c.UpdatedAt}
}

func channelParam(r *http.Request) (domain.NotificationChannel, error) {
	switch strings.ToLower(r.PathValue("channel")) {
	case "email":
		return domain.ChannelEmail, nil
	case "push":
		return domain.ChannelPush, nil
	}
	return "", badRequest("channel must be email or push", errorDetail{Field: "channel", Reason: "invalid"})
}

func (s *Server) listProviders(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	cfgs, err := s.svc.Providers.List(r.Context(), pc.ProjectID)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := make([]providerDTO, 0, len(cfgs))
	for _, c := range cfgs {
		out = append(out, toProviderDTO(c))
	}
	ok(w, 200, map[string]any{"items": out})
}

func (s *Server) putProvider(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	ch, err := channelParam(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	var req struct {
		Provider    domain.ProviderType `json:"provider"`
		Settings    map[string]any      `json:"settings"`
		Credentials map[string]any      `json:"credentials"`
		Enabled     *bool               `json:"enabled"`
	}
	if err := decodeBody(w, r, maxMgmtBody, &req); err != nil {
		fail(w, r, err)
		return
	}
	if req.Provider == "" {
		fail(w, r, required("provider"))
		return
	}
	cfg, err := s.svc.Providers.Put(r.Context(), app.KeyActor(pc), pc.ProjectID, ch,
		app.PutProviderInput{Provider: req.Provider, Settings: req.Settings, Credentials: req.Credentials, Enabled: req.Enabled},
		requestID(r))
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, toProviderDTO(cfg))
}

func (s *Server) testProvider(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	ch, err := channelParam(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	cfg, err := s.svc.Providers.Test(r.Context(), app.KeyActor(pc), pc.ProjectID, ch, requestID(r))
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, toProviderDTO(cfg))
}

func (s *Server) deleteProvider(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	ch, err := channelParam(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := s.svc.Providers.Delete(r.Context(), app.KeyActor(pc), pc.ProjectID, ch, requestID(r)); err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, map[string]any{"channel": ch, "deleted": true})
}

// -------------------------------------------------------------- api keys

type keyDTO struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Prefix      string         `json:"prefix"`
	Last4       string         `json:"last4"`
	Scopes      []domain.Scope `json:"scopes"`
	Environment string         `json:"environment"`
	ExpiresAt   *time.Time     `json:"expires_at"`
	LastUsedAt  *time.Time     `json:"last_used_at"`
	RevokedAt   *time.Time     `json:"revoked_at"`
	CreatedBy   string         `json:"created_by"`
	CreatedAt   time.Time      `json:"created_at"`
	// Secret is present only in create/rotate responses — store it now.
	Secret string `json:"secret,omitempty"`
}

func toKeyDTO(k *domain.APIKey, secret string) keyDTO {
	return keyDTO{k.ID, k.Name, k.Prefix, k.Last4, k.Scopes, k.Environment, k.ExpiresAt, k.LastUsedAt,
		k.RevokedAt, k.CreatedBy, k.CreatedAt, secret}
}

type createKeyRequest struct {
	Name        string         `json:"name"`
	Scopes      []domain.Scope `json:"scopes"`
	Environment string         `json:"environment"`
	ExpiresAt   *time.Time     `json:"expires_at"`
}

func (s *Server) createKey(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	var req createKeyRequest
	if err := decodeBody(w, r, maxMgmtBody, &req); err != nil {
		fail(w, r, err)
		return
	}
	k, err := s.svc.Keys.Create(r.Context(), app.KeyActor(pc), pc.ProjectID,
		app.CreateKeyInput{Name: req.Name, Scopes: req.Scopes, Environment: req.Environment, ExpiresAt: req.ExpiresAt}, requestID(r))
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 201, toKeyDTO(k.Key, k.Raw))
}

func (s *Server) listKeys(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	ks, err := s.svc.Keys.List(r.Context(), pc.ProjectID)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := make([]keyDTO, 0, len(ks))
	for _, k := range ks {
		out = append(out, toKeyDTO(k, ""))
	}
	ok(w, 200, map[string]any{"items": out})
}

func (s *Server) revokeKey(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	if err := s.svc.Keys.Revoke(r.Context(), app.KeyActor(pc), pc.ProjectID, r.PathValue("kid"), requestID(r)); err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, map[string]any{"id": r.PathValue("kid"), "revoked": true})
}

func (s *Server) rotateKey(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	overlap := app.DefaultRotateOverlap
	if r.ContentLength != 0 {
		var req struct {
			OverlapSeconds *int64 `json:"overlap_seconds"`
		}
		if err := decodeBody(w, r, maxMgmtBody, &req); err != nil {
			fail(w, r, err)
			return
		}
		if req.OverlapSeconds != nil {
			overlap = time.Duration(*req.OverlapSeconds) * time.Second
		}
	}
	k, revokeAt, err := s.svc.Keys.Rotate(r.Context(), app.KeyActor(pc), pc.ProjectID, r.PathValue("kid"), overlap, requestID(r))
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 201, map[string]any{"new_key": toKeyDTO(k.Key, k.Raw), "old_key_id": r.PathValue("kid"), "old_key_revoked_at": revokeAt})
}

// ------------------------------------------------------------------- DLQ

type dlqItemDTO struct {
	DeliveryID       string                     `json:"delivery_id"`
	NotificationID   string                     `json:"notification_id"`
	ExternalUserID   string                     `json:"external_user_id"`
	NotificationType domain.NotificationType    `json:"notification_type"`
	Title            string                     `json:"title"`
	Channel          domain.NotificationChannel `json:"channel"`
	Recipient        string                     `json:"recipient"`
	Status           domain.DeliveryStatus      `json:"status"`
	FailureReason    string                     `json:"failure_reason"`
	AttemptCount     int                        `json:"attempt_count"`
	DeadLetteredAt   time.Time                  `json:"dead_lettered_at"`
}

func (s *Server) listDLQ(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	limit, err := queryInt(r, "limit")
	if err != nil {
		fail(w, r, err)
		return
	}
	offset, err := queryInt(r, "offset")
	if err != nil {
		fail(w, r, err)
		return
	}
	p, err := s.svc.DLQ.List(r.Context(), pc.ProjectID, limit, offset)
	if err != nil {
		fail(w, r, err)
		return
	}
	items := make([]dlqItemDTO, 0, len(p.Items))
	for _, d := range p.Items {
		items = append(items, dlqItemDTO{d.DeliveryID, d.NotificationID, d.UserID, d.NotificationType, d.Title, d.Channel,
			maskRecipient(d.Channel, d.Recipient), d.Status, d.FailureReason, d.AttemptCount, d.DeadLetteredAt})
	}
	ok(w, 200, map[string]any{"items": items, "limit": p.Limit, "offset": p.Offset, "has_more": p.HasMore})
}

func (s *Server) getDLQ(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	d, err := s.svc.DLQ.Detail(r.Context(), pc.ProjectID, r.PathValue("id"))
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, map[string]any{"delivery": toDeliveryDTO(d.Delivery), "attempts": toAttemptDTOs(d.Attempts)})
}

func (s *Server) retryDLQ(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	res, err := s.svc.DLQ.Retry(r.Context(), pc.ProjectID, r.PathValue("id"), pc.Actor())
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 202, map[string]any{"delivery": toDeliveryDTO(res.Delivery),
		"previous_retry_cycle": res.PreviousCycle, "current_retry_cycle": res.Delivery.RetryCycle})
}

// -------------------------------------------------------------- platform

type projectDTO struct {
	ID        string               `json:"id"`
	Slug      string               `json:"slug"`
	Name      string               `json:"name"`
	Status    domain.ProjectStatus `json:"status"`
	CreatedAt time.Time            `json:"created_at"`
}

func toProjectDTO(p *domain.Project) projectDTO {
	return projectDTO{p.ID, p.Slug, p.Name, p.Status, p.CreatedAt}
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Slug        string `json:"slug"`
		Name        string `json:"name"`
		Environment string `json:"environment"`
	}
	if err := decodeBody(w, r, maxMgmtBody, &req); err != nil {
		fail(w, r, err)
		return
	}
	cp, err := s.svc.Projects.Create(r.Context(), req.Slug, req.Name, req.Environment, requestID(r))
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 201, map[string]any{"project": toProjectDTO(cp.Project),
		"management_key": toKeyDTO(cp.ManagementKey.Key, cp.ManagementKey.Raw),
		"server_key":     toKeyDTO(cp.ServerKey.Key, cp.ServerKey.Raw)})
}

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	limit, err := queryInt(r, "limit")
	if err != nil {
		fail(w, r, err)
		return
	}
	offset, err := queryInt(r, "offset")
	if err != nil {
		fail(w, r, err)
		return
	}
	ps, err := s.svc.Projects.List(r.Context(), limit, offset)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := make([]projectDTO, 0, len(ps))
	for _, p := range ps {
		out = append(out, toProjectDTO(p))
	}
	ok(w, 200, map[string]any{"items": out})
}

func (s *Server) getPlatformProject(w http.ResponseWriter, r *http.Request) {
	p, err := s.svc.Projects.Get(r.Context(), r.PathValue("pid"))
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, toProjectDTO(p))
}

func (s *Server) patchProject(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Status domain.ProjectStatus `json:"status"`
	}
	if err := decodeBody(w, r, maxMgmtBody, &req); err != nil {
		fail(w, r, err)
		return
	}
	p, err := s.svc.Projects.SetStatus(r.Context(), r.PathValue("pid"), req.Status, requestID(r))
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, toProjectDTO(p))
}

func (s *Server) createPlatformKey(w http.ResponseWriter, r *http.Request) {
	if _, err := s.svc.Projects.Get(r.Context(), r.PathValue("pid")); err != nil {
		fail(w, r, err)
		return
	}
	var req createKeyRequest
	if err := decodeBody(w, r, maxMgmtBody, &req); err != nil {
		fail(w, r, err)
		return
	}
	k, err := s.svc.Keys.Create(r.Context(), app.PlatformActor(), r.PathValue("pid"),
		app.CreateKeyInput{Name: req.Name, Scopes: req.Scopes, Environment: req.Environment, ExpiresAt: req.ExpiresAt}, requestID(r))
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 201, toKeyDTO(k.Key, k.Raw))
}

func maskRecipient(ch domain.NotificationChannel, r string) string {
	return notiflog.MaskRecipient(string(ch), r)
}
