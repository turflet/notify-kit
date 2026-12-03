package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/vishalyadav0987/notifykit/internal/app"
	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// ------------------------------------------------------------ DTOs (out)

type notificationDTO struct {
	ID          string                       `json:"id"`
	Type        domain.NotificationType      `json:"type"`
	Title       string                       `json:"title"`
	Body        string                       `json:"body"`
	HTMLBody    string                       `json:"html_body,omitempty"`
	Priority    domain.NotificationPriority  `json:"priority"`
	Channels    []domain.NotificationChannel `json:"channels"`
	Target      targetDTO                    `json:"target"`
	Data        map[string]any               `json:"data"`
	ScheduledAt *time.Time                   `json:"scheduled_at"`
	CreatedAt   time.Time                    `json:"created_at"`
}

type targetDTO struct {
	Type    domain.NotificationTargetType `json:"type"`
	UserIDs []string                      `json:"user_ids,omitempty"`
}

func toNotificationDTO(n *domain.Notification, withHTML bool) notificationDTO {
	d := notificationDTO{ID: n.ID, Type: n.Type, Title: n.Title, Body: n.Body, Priority: n.Priority,
		Channels: n.Channels, Target: targetDTO{n.Target.Type, n.Target.UserIDs}, Data: n.Metadata,
		ScheduledAt: n.ScheduledAt, CreatedAt: n.CreatedAt}
	if withHTML {
		d.HTMLBody = n.HTMLBody
	}
	return d
}

type deliveryDTO struct {
	ID                string                     `json:"id"`
	NotificationID    string                     `json:"notification_id"`
	ExternalUserID    string                     `json:"external_user_id"`
	Channel           domain.NotificationChannel `json:"channel"`
	Status            domain.DeliveryStatus      `json:"status"`
	Recipient         string                     `json:"recipient"` // masked
	ProviderMessageID string                     `json:"provider_message_id,omitempty"`
	FailureReason     string                     `json:"failure_reason,omitempty"`
	AttemptCount      int                        `json:"attempt_count"`
	RetryCycle        int                        `json:"retry_cycle"`
	NextRetryAt       *time.Time                 `json:"next_retry_at"`
	SentAt            *time.Time                 `json:"sent_at"`
	DeadLetteredAt    *time.Time                 `json:"dead_lettered_at"`
	CreatedAt         time.Time                  `json:"created_at"`
	UpdatedAt         time.Time                  `json:"updated_at"`
}

func toDeliveryDTO(d *domain.NotificationDelivery) deliveryDTO {
	reason := d.FailureReason
	if len(reason) > 500 {
		reason = reason[:500]
	}
	return deliveryDTO{ID: d.ID, NotificationID: d.NotificationID, ExternalUserID: d.UserID, Channel: d.Channel,
		Status: d.Status, Recipient: notiflog.MaskRecipient(string(d.Channel), d.Recipient),
		ProviderMessageID: d.ProviderID, FailureReason: reason, AttemptCount: d.AttemptCount, RetryCycle: d.RetryCycle,
		NextRetryAt: d.NextRetryAt, SentAt: d.SentAt, DeadLetteredAt: d.DeadLetteredAt, CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt}
}

type attemptDTO struct {
	AttemptNumber         int       `json:"attempt_number"`
	RetryCycle            int       `json:"retry_cycle"`
	Status                string    `json:"status"`
	ProviderType          string    `json:"provider_type,omitempty"`
	ProviderConfigVersion int       `json:"provider_config_version,omitempty"`
	ProviderMessageID     string    `json:"provider_message_id,omitempty"`
	ErrorCode             string    `json:"error_code,omitempty"`
	ErrorMessage          string    `json:"error_message,omitempty"`
	AttemptedAt           time.Time `json:"attempted_at"`
}

func toAttemptDTOs(in []*domain.NotificationDeliveryAttempt) []attemptDTO {
	out := make([]attemptDTO, 0, len(in))
	for _, a := range in {
		msg := a.ErrorMessage
		if len(msg) > 500 {
			msg = msg[:500]
		}
		out = append(out, attemptDTO{a.AttemptNumber, a.RetryCycle, a.Status, a.ProviderType,
			a.ProviderConfigVersion, a.ProviderID, a.ErrorCode, msg, a.AttemptedAt})
	}
	return out
}

type page[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
}

func queryInt(r *http.Request, name string) (int, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, badRequest(name+" must be a non-negative integer", errorDetail{Field: name, Reason: "invalid"})
	}
	return n, nil
}

// --------------------------------------------------------------- send

type sendRequest struct {
	Type        domain.NotificationType      `json:"type"`
	Title       string                       `json:"title"`
	Body        string                       `json:"body"`
	HTMLBody    string                       `json:"html_body"`
	Priority    domain.NotificationPriority  `json:"priority"`
	Channels    []domain.NotificationChannel `json:"channels"`
	Recipients  []recipientDTO               `json:"recipients"`
	Target      *targetDTO                   `json:"target"`
	Data        map[string]any               `json:"data"`
	ScheduledAt *time.Time                   `json:"scheduled_at"`

	// omitempty keeps the idempotency hash of requests without a template
	// identical to the one stored before these fields existed.
	Template     string         `json:"template,omitempty"`
	TemplateVars map[string]any `json:"template_vars,omitempty"`
}

type recipientDTO struct {
	ExternalUserID string  `json:"external_user_id"`
	Email          *string `json:"email"`
	Name           *string `json:"name"`
	Locale         *string `json:"locale"`
}

type sendResponse struct {
	NotificationID      string                `json:"notification_id"`
	Status              string                `json:"status"` // ACCEPTED = durably stored, not delivered
	ScheduledAt         *time.Time            `json:"scheduled_at"`
	RecipientCount      int                   `json:"recipient_count"`
	EmailDeliveries     int                   `json:"email_deliveries"`
	PushDeliveries      int                   `json:"push_deliveries"`
	Deliveries          []app.DeliverySummary `json:"deliveries"`
	DeliveriesTruncated bool                  `json:"deliveries_truncated"`
}

func validIdempotencyKey(k string) bool {
	if len(k) < 1 || len(k) > 255 {
		return false
	}
	for _, c := range k {
		if c < 0x21 || c > 0x7e {
			return false
		}
	}
	return true
}

func (s *Server) sendNotification(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	idemKey := r.Header.Get("Idempotency-Key")
	if idemKey != "" && !validIdempotencyKey(idemKey) {
		fail(w, r, badRequest("Idempotency-Key must be 1-255 printable ASCII characters",
			errorDetail{Field: "Idempotency-Key", Reason: "invalid"}))
		return
	}

	raw, err := readBody(w, r, maxBody)
	if err != nil {
		fail(w, r, err)
		return
	}
	var req sendRequest
	if err := decodeStrict(raw, &req); err != nil {
		fail(w, r, err)
		return
	}
	if req.Type == "" {
		fail(w, r, required("type"))
		return
	}
	if len(req.Channels) == 0 {
		fail(w, r, badRequest("at least one channel is required", errorDetail{Field: "channels", Reason: "At least one channel is required."}))
		return
	}

	// Hash the canonical form (decoded then re-encoded with sorted keys),
	// so the same request from clients that format JSON differently
	// replays instead of conflicting.
	canonical, _ := json.Marshal(req)
	sum := sha256.Sum256(canonical)
	in := app.SendInput{
		ProjectID: pc.ProjectID, Type: req.Type, Title: req.Title, Body: req.Body, HTMLBody: req.HTMLBody,
		Priority: req.Priority, Channels: req.Channels, Data: req.Data, ScheduledAt: req.ScheduledAt,
		Template: req.Template, TemplateVars: req.TemplateVars,
		IdempotencyKey: idemKey, RequestHash: hex.EncodeToString(sum[:]),
	}
	if req.Target != nil {
		in.Target = domain.NotificationTarget{Type: req.Target.Type, UserIDs: req.Target.UserIDs}
	}
	for _, rc := range req.Recipients {
		in.Recipients = append(in.Recipients, app.RecipientSnapshot{ExternalUserID: rc.ExternalUserID,
			Email: rc.Email, Name: rc.Name, Locale: rc.Locale})
	}

	res, err := s.svc.Send.Execute(r.Context(), in)
	if err != nil {
		fail(w, r, err)
		return
	}
	if res.Replayed {
		w.Header().Set("Idempotent-Replayed", "true")
	}
	ok(w, http.StatusAccepted, sendResponse{NotificationID: res.NotificationID, Status: "ACCEPTED",
		ScheduledAt: res.ScheduledAt, RecipientCount: res.RecipientCount, EmailDeliveries: res.EmailDeliveries,
		PushDeliveries: res.PushDeliveries, Deliveries: res.Deliveries, DeliveriesTruncated: res.DeliveriesTruncated})
}

// ---------------------------------------------------------- read / status

func (s *Server) listNotifications(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	limit, err := queryInt(r, "limit")
	if err != nil {
		fail(w, r, err)
		return
	}
	p, err := s.svc.Query.ListNotifications(r.Context(), pc.ProjectID, limit, r.URL.Query().Get("cursor"))
	if err != nil {
		fail(w, r, err)
		return
	}
	out := page[notificationDTO]{Items: make([]notificationDTO, 0, len(p.Items)), NextCursor: p.NextCursor}
	for _, n := range p.Items {
		out.Items = append(out.Items, toNotificationDTO(n, false))
	}
	ok(w, 200, out)
}

func (s *Server) getNotification(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	n, err := s.svc.Query.Notification(r.Context(), pc.ProjectID, r.PathValue("id"))
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, toNotificationDTO(n, true))
}

func (s *Server) notificationDeliveries(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	ds, err := s.svc.Query.NotificationDeliveries(r.Context(), pc.ProjectID, r.PathValue("id"))
	if err != nil {
		fail(w, r, err)
		return
	}
	out := make([]deliveryDTO, 0, len(ds))
	for _, d := range ds {
		out = append(out, toDeliveryDTO(d))
	}
	ok(w, 200, page[deliveryDTO]{Items: out})
}

func (s *Server) getDelivery(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	d, err := s.svc.Query.Delivery(r.Context(), pc.ProjectID, r.PathValue("id"))
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, toDeliveryDTO(d))
}

func (s *Server) deliveryAttempts(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	as, err := s.svc.Query.DeliveryAttempts(r.Context(), pc.ProjectID, r.PathValue("id"))
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, page[attemptDTO]{Items: toAttemptDTOs(as)})
}

// ------------------------------------------------------------------ users

func userID(r *http.Request) (string, error) {
	id := r.PathValue("uid")
	if !domain.ValidExternalUserID(id) {
		return "", domain.ErrInvalidUserID
	}
	return id, nil
}

type userRequest struct {
	Email    *string        `json:"email"`
	Name     *string        `json:"name"`
	Locale   *string        `json:"locale"`
	Metadata map[string]any `json:"metadata"`
}

type userDTO struct {
	ExternalUserID string         `json:"external_user_id"`
	Email          string         `json:"email"`
	Name           string         `json:"name"`
	Locale         string         `json:"locale"`
	Metadata       map[string]any `json:"metadata"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (s *Server) upsertUser(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	id, err := userID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	var req userRequest
	if err := decodeBody(w, r, maxMgmtBody, &req); err != nil {
		fail(w, r, err)
		return
	}
	u, err := s.svc.Users.Upsert(r.Context(), &domain.ProjectUser{ProjectID: pc.ProjectID, ExternalUserID: id,
		Email: req.Email, Name: req.Name, Locale: req.Locale, Metadata: req.Metadata})
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, userDTO{u.ExternalUserID, deref(u.Email), deref(u.Name), deref(u.Locale), u.Metadata, u.CreatedAt, u.UpdatedAt})
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	id, err := userID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := s.svc.Users.Delete(r.Context(), pc.ProjectID, id); err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, map[string]any{"external_user_id": id, "deleted": true})
}

type inboxItemDTO struct {
	NotificationID string                      `json:"notification_id"`
	Type           domain.NotificationType     `json:"type"`
	Title          string                      `json:"title"`
	Body           string                      `json:"body"`
	Priority       domain.NotificationPriority `json:"priority"`
	Data           map[string]any              `json:"data"`
	IsRead         bool                        `json:"is_read"`
	ReadAt         *time.Time                  `json:"read_at"`
	CreatedAt      time.Time                   `json:"created_at"`
}

func (s *Server) inbox(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	id, err := userID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	limit, err := queryInt(r, "limit")
	if err != nil {
		fail(w, r, err)
		return
	}
	p, err := s.svc.Users.Inbox(r.Context(), pc.ProjectID, id, limit, r.URL.Query().Get("cursor"))
	if err != nil {
		fail(w, r, err)
		return
	}
	items := make([]inboxItemDTO, 0, len(p.Items))
	for _, it := range p.Items {
		items = append(items, inboxItemDTO{it.NotificationID, it.Type, it.Title, it.Body, it.Priority, it.Metadata,
			it.IsRead(), it.ReadAt, it.CreatedAt})
	}
	ok(w, 200, map[string]any{"items": items, "unread_count": p.UnreadCount, "next_cursor": p.NextCursor})
}

func (s *Server) markRead(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	id, err := userID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	at, err := s.svc.Users.MarkRead(r.Context(), pc.ProjectID, id, r.PathValue("nid"))
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, map[string]any{"notification_id": r.PathValue("nid"), "read_at": at})
}

func (s *Server) markAllRead(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	id, err := userID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	n, err := s.svc.Users.MarkAllRead(r.Context(), pc.ProjectID, id)
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, map[string]any{"updated_count": n})
}

type preferenceDTO struct {
	Type         domain.NotificationType `json:"type"`
	Category     domain.TypeCategory     `json:"category,omitempty"`
	EmailEnabled *bool                   `json:"email_enabled"`
	PushEnabled  *bool                   `json:"push_enabled"`
	Mandatory    bool                    `json:"mandatory,omitempty"`
}

func toPreferenceDTOs(views []app.PreferenceView) []preferenceDTO {
	out := make([]preferenceDTO, 0, len(views))
	for _, v := range views {
		e, p := v.EmailEnabled, v.PushEnabled
		out = append(out, preferenceDTO{v.Type, v.Category, &e, &p, v.Mandatory})
	}
	return out
}

func (s *Server) getPreferences(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	id, err := userID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	views, err := s.svc.Users.Preferences(r.Context(), pc.ProjectID, id)
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, map[string]any{"preferences": toPreferenceDTOs(views)})
}

func (s *Server) putPreferences(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	id, err := userID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	var req struct {
		Preferences []struct {
			Type         domain.NotificationType `json:"type"`
			EmailEnabled *bool                   `json:"email_enabled"`
			PushEnabled  *bool                   `json:"push_enabled"`
		} `json:"preferences"`
	}
	if err := decodeBody(w, r, maxMgmtBody, &req); err != nil {
		fail(w, r, err)
		return
	}
	if len(req.Preferences) == 0 {
		fail(w, r, required("preferences"))
		return
	}
	updates := make([]app.PreferenceUpdate, 0, len(req.Preferences))
	for _, p := range req.Preferences {
		if p.Type == "" || p.EmailEnabled == nil || p.PushEnabled == nil {
			fail(w, r, badRequest("each preference needs type, email_enabled and push_enabled"))
			return
		}
		updates = append(updates, app.PreferenceUpdate{Type: p.Type, EmailEnabled: *p.EmailEnabled, PushEnabled: *p.PushEnabled})
	}
	views, err := s.svc.Users.UpdatePreferences(r.Context(), pc.ProjectID, id, updates)
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, map[string]any{"preferences": toPreferenceDTOs(views)})
}

func (s *Server) registerDevice(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	id, err := userID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	var req struct {
		FCMToken string                `json:"fcm_token"`
		Platform domain.DevicePlatform `json:"platform"`
	}
	if err := decodeBody(w, r, maxMgmtBody, &req); err != nil {
		fail(w, r, err)
		return
	}
	d, err := s.svc.Users.RegisterDevice(r.Context(), pc.ProjectID, id, req.FCMToken, req.Platform)
	if err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 201, map[string]any{"device_id": d.ID, "platform": d.Platform, "is_active": d.IsActive,
		"created_at": d.CreatedAt, "updated_at": d.UpdatedAt})
}

func (s *Server) removeDevice(w http.ResponseWriter, r *http.Request, pc domain.ProjectContext) {
	id, err := userID(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	if err := s.svc.Users.RemoveDevice(r.Context(), pc.ProjectID, id, r.PathValue("did")); err != nil {
		fail(w, r, err)
		return
	}
	ok(w, 200, map[string]any{"device_id": r.PathValue("did"), "removed": true})
}
