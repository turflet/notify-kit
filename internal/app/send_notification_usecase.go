package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// ErrInvalidSendRequest wraps validation failures (HTTP 400).
var ErrInvalidSendRequest = errors.New("invalid notification")

// Limits on one send request.
const (
	MaxRecipientsPerRequest = 1000
	MaxHTMLBodyBytes        = 256 << 10
	MaxBodyBytes            = 16 << 10
	MaxDataBytes            = 16 << 10
	MaxResponseDeliveries   = 100
	IdempotencyTTL          = 24 * time.Hour
)

// RecipientSnapshot is a recipient supplied with the send request. It is
// upserted into project_users (nil fields keep stored values).
type RecipientSnapshot struct {
	ExternalUserID string
	Email          *string
	Name           *string
	Locale         *string
}

// SendInput is one send request inside one authenticated project.
type SendInput struct {
	ProjectID string // from the API key, never from the body

	Type        domain.NotificationType
	Title       string
	Body        string
	HTMLBody    string
	Priority    domain.NotificationPriority
	Channels    []domain.NotificationChannel
	Data        map[string]any
	ScheduledAt *time.Time

	// Template names a database template rendered with TemplateVars. It
	// fills the content fields above that are empty.
	Template     string
	TemplateVars map[string]any

	// Either Recipients (snapshots) or Target (ALL_USERS / SELECTED_USERS
	// of already-synced users).
	Recipients []RecipientSnapshot
	Target     domain.NotificationTarget

	IdempotencyKey string
	RequestHash    string // sha256 of the raw request body
}

// DeliverySummary is one created delivery.
type DeliverySummary struct {
	DeliveryID string                     `json:"delivery_id"`
	UserID     string                     `json:"external_user_id"`
	Channel    domain.NotificationChannel `json:"channel"`
	Status     domain.DeliveryStatus      `json:"status"`
}

// SendNotificationResult is stored verbatim for idempotent replays.
type SendNotificationResult struct {
	NotificationID      string            `json:"notification_id"`
	RecipientCount      int               `json:"recipient_count"`
	EmailDeliveries     int               `json:"email_deliveries"`
	PushDeliveries      int               `json:"push_deliveries"`
	ScheduledAt         *time.Time        `json:"scheduled_at"`
	Deliveries          []DeliverySummary `json:"deliveries"`
	DeliveriesTruncated bool              `json:"deliveries_truncated"`
	Replayed            bool              `json:"-"`
}

// SendNotificationUseCase validates a request, resolves eligible recipients
// inside the project and stores notification + deliveries + inbox rows +
// outbox event (+ idempotency record) in one transaction. It never calls a
// provider; the outbox worker and delivery workers do.
type SendNotificationUseCase struct {
	notifications domain.NotificationRepository
	recipients    domain.RecipientRepository
	users         domain.ProjectUserRepository
	types         domain.TypeRepository
	idempotency   IdempotencyStore
	templates     *TemplateRenderer
}

// IdempotencyStore reads stored idempotency records.
type IdempotencyStore interface {
	GetIdempotencyRecord(ctx context.Context, projectID, key string) (*domain.IdempotencyRecord, error)
}

func NewSendNotificationUseCase(n domain.NotificationRepository, r domain.RecipientRepository, u domain.ProjectUserRepository,
	t domain.TypeRepository, idem IdempotencyStore, templates *TemplateRenderer) *SendNotificationUseCase {
	return &SendNotificationUseCase{notifications: n, recipients: r, users: u, types: t, idempotency: idem, templates: templates}
}

func invalidf(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidSendRequest, fmt.Sprintf(format, a...))
}

func (uc *SendNotificationUseCase) Execute(ctx context.Context, in SendInput) (*SendNotificationResult, error) {
	if in.ProjectID == "" {
		return nil, errors.New("project is required")
	}

	// 1. Idempotent replay before any work.
	if in.IdempotencyKey != "" {
		if res, err := uc.replay(ctx, in); res != nil || err != nil {
			return res, err
		}
	}

	types, err := uc.types.Get(ctx, in.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("load types: %w", err)
	}

	// 2. Normalise the target.
	target, snapshots, err := normaliseTarget(in)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	n := &domain.Notification{
		ID: uuid.NewString(), ProjectID: in.ProjectID, Type: in.Type, Title: in.Title, Body: in.Body,
		HTMLBody: in.HTMLBody, Target: target, Channels: in.Channels, Priority: in.Priority,
		Metadata: in.Data, ScheduledAt: in.ScheduledAt, CreatedAt: now, UpdatedAt: now,
		EmailSubject: in.Title, Template: strings.TrimSpace(in.Template), TemplateVars: in.TemplateVars,
	}
	if err := uc.applyTemplate(ctx, n); err != nil {
		return nil, err
	}
	if n.Priority == "" {
		n.Priority = domain.PriorityNormal
	}
	if err := n.Validate(types); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidSendRequest, err)
	}
	if len(n.HTMLBody) > MaxHTMLBodyBytes || len(n.Body) > MaxBodyBytes {
		return nil, invalidf("html_body max %d bytes, body max %d bytes", MaxHTMLBodyBytes, MaxBodyBytes)
	}
	if raw, _ := json.Marshal(n.Metadata); len(raw) > MaxDataBytes {
		return nil, invalidf("data max %d bytes", MaxDataBytes)
	}
	def, _ := types.Lookup(n.Type)

	ctx = notiflog.With(ctx, "project_id", in.ProjectID, notiflog.KeyNotificationID, n.ID)
	lg := notiflog.From(ctx)

	// 3. Snapshots update the project's recipient store first (idempotent).
	if len(snapshots) > 0 {
		if err := uc.users.Upsert(ctx, snapshots); err != nil {
			return nil, fmt.Errorf("store recipients: %w", err)
		}
	}

	// 4. Resolve eligible recipients per channel inside this project.
	var userFilter []string
	if target.Type != domain.TargetAllUsers {
		userFilter = target.UserIDs
	}

	result := &SendNotificationResult{NotificationID: n.ID}
	seen := map[string]struct{}{}
	var deliveries []*domain.NotificationDelivery
	add := func(userID string, ch domain.NotificationChannel, recipient string) {
		deliveries = append(deliveries, &domain.NotificationDelivery{
			ID: uuid.NewString(), ProjectID: in.ProjectID, NotificationID: n.ID, UserID: userID,
			Channel: ch, Status: domain.DeliveryPending, Recipient: recipient, CreatedAt: now, UpdatedAt: now,
		})
		seen[userID] = struct{}{}
	}

	for _, ch := range n.Channels {
		switch ch {
		case domain.ChannelEmail:
			emails, err := uc.recipients.EligibleEmailRecipients(ctx, in.ProjectID, def, userFilter)
			if err != nil {
				return nil, err
			}
			for _, id := range sortedKeys(emails) {
				add(id, ch, emails[id])
				result.EmailDeliveries++
			}
		case domain.ChannelPush:
			tokens, err := uc.recipients.EligiblePushRecipients(ctx, in.ProjectID, def, userFilter)
			if err != nil {
				return nil, err
			}
			for _, id := range sortedKeys(tokens) {
				for _, t := range tokens[id] {
					add(id, ch, t)
					result.PushDeliveries++
				}
			}
		}
	}

	if len(deliveries) == 0 {
		lg.Warn("send.no_recipients", "type", n.Type)
		return nil, domain.ErrNoRecipients
	}

	result.RecipientCount = len(seen)
	for i, d := range deliveries {
		if i == MaxResponseDeliveries {
			result.DeliveriesTruncated = true
			break
		}
		result.Deliveries = append(result.Deliveries, DeliverySummary{d.ID, d.UserID, d.Channel, d.Status})
	}

	payload, _ := json.Marshal(domain.NotificationCreatedEvent{ProjectID: in.ProjectID, NotificationID: n.ID})
	event := &domain.NotificationOutboxEvent{
		ProjectID: in.ProjectID, EventType: domain.OutboxEventNotificationCreated,
		AggregateID: n.ID, Payload: payload, CreatedAt: now,
	}
	// A scheduled notification's event becomes due at its scheduled time.
	if n.ScheduledAt != nil && n.ScheduledAt.After(now) {
		at := n.ScheduledAt.UTC()
		event.NextRetryAt, result.ScheduledAt = &at, &at
	}

	var idem *domain.IdempotencyRecord
	if in.IdempotencyKey != "" {
		stored, _ := json.Marshal(result)
		idem = &domain.IdempotencyRecord{
			ProjectID: in.ProjectID, Key: in.IdempotencyKey, RequestHash: in.RequestHash,
			NotificationID: n.ID, StatusCode: 202, Response: stored, ExpiresAt: now.Add(IdempotencyTTL),
		}
	}

	// 5. One transaction. A concurrent duplicate waits on the idempotency
	// key and then replays this result.
	existing, err := uc.notifications.CreateNotificationWithDeliveriesAndOutbox(ctx, n, deliveries, event, idem)
	if errors.Is(err, domain.ErrIdempotencyReplay) {
		return replayRecord(existing, in.RequestHash)
	}
	if err != nil {
		lg.Error("send.store_failed", notiflog.Err(err))
		return nil, fmt.Errorf("store notification: %w", err)
	}

	lg.Info("send.stored", "type", n.Type, "recipients", result.RecipientCount,
		"email_deliveries", result.EmailDeliveries, "push_deliveries", result.PushDeliveries,
		"publish_at", event.NextRetryAt)

	return result, nil
}

// applyTemplate renders n.Template into the content fields the request left
// empty, so workers only ever see finished content.
func (uc *SendNotificationUseCase) applyTemplate(ctx context.Context, n *domain.Notification) error {
	if n.Template == "" {
		if len(n.TemplateVars) > 0 {
			return invalidf("template_vars needs a template")
		}
		return nil
	}
	if raw, _ := json.Marshal(n.TemplateVars); len(raw) > MaxDataBytes {
		return invalidf("template_vars max %d bytes", MaxDataBytes)
	}

	r, err := uc.templates.Render(ctx, n.Template, n.TemplateVars)
	if err != nil {
		return err
	}
	fill := func(dst *string, values ...string) {
		for _, v := range values {
			if strings.TrimSpace(*dst) == "" {
				*dst = v
			}
		}
	}

	if slices.Contains(n.Channels, domain.ChannelEmail) {
		fill(&n.HTMLBody, r.EmailHTML)
		fill(&n.EmailSubject, r.EmailSubject)
		if strings.TrimSpace(n.HTMLBody) == "" {
			return invalidf("template %q has no email_html for EMAIL", n.Template)
		}
		// The SMTP adapter refuses such a subject, but only after queueing.
		if strings.ContainsAny(n.EmailSubject, "\r\n") {
			return invalidf("email subject must be a single line")
		}
	}

	if slices.Contains(n.Channels, domain.ChannelPush) {
		// No email fallback: a push must have its own text.
		fill(&n.Title, r.PushTitle)
		fill(&n.Body, r.PushBody)
		if strings.TrimSpace(n.Title) == "" || strings.TrimSpace(n.Body) == "" {
			return invalidf("template %q has no push_title/push_body for PUSH", n.Template)
		}
	} else {
		// Inbox title and text of an email-only notification.
		fill(&n.Title, r.EmailSubject)
		fill(&n.Body, r.EmailSubject)
	}
	fill(&n.EmailSubject, n.Title)
	return nil
}

func (uc *SendNotificationUseCase) replay(ctx context.Context, in SendInput) (*SendNotificationResult, error) {
	rec, err := uc.idempotency.GetIdempotencyRecord(ctx, in.ProjectID, in.IdempotencyKey)
	if err != nil || rec == nil {
		return nil, err
	}
	if rec.ExpiresAt.Before(time.Now()) {
		return nil, nil // expired: treat as a new request (cleanup removes it)
	}
	return replayRecord(rec, in.RequestHash)
}

func replayRecord(rec *domain.IdempotencyRecord, requestHash string) (*SendNotificationResult, error) {
	if rec == nil {
		return nil, errors.New("idempotency record vanished")
	}
	if rec.RequestHash != requestHash {
		return nil, domain.ErrIdempotencyKeyReused
	}
	var res SendNotificationResult
	if err := json.Unmarshal(rec.Response, &res); err != nil {
		return nil, fmt.Errorf("decode stored response: %w", err)
	}
	res.Replayed = true
	return &res, nil
}

// normaliseTarget turns recipients / target into a stored target and the
// snapshots to upsert.
func normaliseTarget(in SendInput) (domain.NotificationTarget, []*domain.ProjectUser, error) {
	if len(in.Recipients) > 0 {
		if in.Target.Type != "" {
			return domain.NotificationTarget{}, nil, invalidf("use either recipients or target, not both")
		}
		if len(in.Recipients) > MaxRecipientsPerRequest {
			return domain.NotificationTarget{}, nil, invalidf("at most %d recipients per request", MaxRecipientsPerRequest)
		}
		ids := make([]string, 0, len(in.Recipients))
		users := make([]*domain.ProjectUser, 0, len(in.Recipients))
		dup := map[string]bool{}
		for i, r := range in.Recipients {
			u := &domain.ProjectUser{ProjectID: in.ProjectID, ExternalUserID: r.ExternalUserID,
				Email: r.Email, Name: r.Name, Locale: r.Locale}
			if err := u.Validate(); err != nil {
				return domain.NotificationTarget{}, nil, invalidf("recipients[%d]: %v", i, err)
			}
			if dup[r.ExternalUserID] {
				return domain.NotificationTarget{}, nil, invalidf("recipients[%d]: duplicate external_user_id", i)
			}
			dup[r.ExternalUserID] = true
			ids = append(ids, r.ExternalUserID)
			users = append(users, u)
		}
		t := domain.TargetSelectedUsers
		if len(ids) == 1 {
			t = domain.TargetSingleUser
		}
		return domain.NotificationTarget{Type: t, UserIDs: ids}, users, nil
	}

	switch in.Target.Type {
	case domain.TargetAllUsers:
		if len(in.Target.UserIDs) > 0 {
			return domain.NotificationTarget{}, nil, invalidf("ALL_USERS takes no user_ids")
		}
	case domain.TargetSingleUser, domain.TargetSelectedUsers:
		if len(in.Target.UserIDs) > MaxRecipientsPerRequest {
			return domain.NotificationTarget{}, nil, invalidf("at most %d user_ids per request", MaxRecipientsPerRequest)
		}
		for _, id := range in.Target.UserIDs {
			if !domain.ValidExternalUserID(id) {
				return domain.NotificationTarget{}, nil, invalidf("invalid user id")
			}
		}
	case domain.TargetSegment:
		return domain.NotificationTarget{}, nil, invalidf("SEGMENT targeting is not implemented yet")
	case "":
		return domain.NotificationTarget{}, nil, invalidf("recipients or target is required")
	}
	return in.Target, nil, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys) // deterministic delivery order
	return keys
}
