package app

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// Every method here works inside ONE project (projectID comes from the
// authenticated API key) for one external user ID. The client backend is
// responsible for authenticating its end user before calling.

const (
	DefaultPageSize = 20
	MaxPageSize     = 100
)

var (
	ErrInvalidCursor       = errors.New("invalid pagination cursor")
	ErrDuplicatePreference = errors.New("duplicate notification type in request")
)

// UserService: recipients, inbox, preferences and devices.
type UserService struct {
	users       domain.ProjectUserRepository
	inbox       domain.InboxRepository
	preferences domain.PreferenceRepository
	devices     domain.DeviceRepository
	types       domain.TypeRepository
}

func NewUserService(users domain.ProjectUserRepository, inbox domain.InboxRepository, prefs domain.PreferenceRepository,
	devices domain.DeviceRepository, types domain.TypeRepository) *UserService {
	return &UserService{users: users, inbox: inbox, preferences: prefs, devices: devices, types: types}
}

// ------------------------------------------------------------------- users

// Upsert creates or updates a recipient. Omitted (nil) fields keep their
// stored value; an empty string clears it.
func (s *UserService) Upsert(ctx context.Context, u *domain.ProjectUser) (*domain.ProjectUser, error) {
	if err := u.Validate(); err != nil {
		return nil, err
	}
	if err := s.users.Upsert(ctx, []*domain.ProjectUser{u}); err != nil {
		return nil, err
	}
	return s.users.Get(ctx, u.ProjectID, u.ExternalUserID)
}

// Delete removes recipient data (see ProjectUserRepository.Delete).
func (s *UserService) Delete(ctx context.Context, projectID, userID string) error {
	if !domain.ValidExternalUserID(userID) {
		return domain.ErrUserNotFound
	}
	if err := s.users.Delete(ctx, projectID, userID); err != nil {
		return err
	}
	notiflog.From(ctx).Info("user.deleted", "project_id", projectID, notiflog.KeyUserID, userID)
	return nil
}

// ------------------------------------------------------------------- inbox

type InboxPage struct {
	Items       []*domain.InboxItem
	UnreadCount int
	NextCursor  string
}

func (s *UserService) Inbox(ctx context.Context, projectID, userID string, limit int, cursor string) (*InboxPage, error) {
	limit = clampLimit(limit)
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, err
	}
	var ic *domain.InboxCursor
	if after != nil {
		ic = &domain.InboxCursor{CreatedAt: after.CreatedAt, NotificationID: after.ID}
	}

	items, err := s.inbox.ListForUser(ctx, projectID, userID, limit+1, ic)
	if err != nil {
		return nil, err
	}
	page := &InboxPage{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		page.NextCursor = encodeCursor(last.CreatedAt, last.NotificationID)
	}
	if page.UnreadCount, err = s.inbox.CountUnread(ctx, projectID, userID); err != nil {
		return nil, err
	}
	return page, nil
}

func (s *UserService) MarkRead(ctx context.Context, projectID, userID, notificationID string) (time.Time, error) {
	return s.inbox.MarkRead(ctx, projectID, userID, notificationID)
}

func (s *UserService) MarkAllRead(ctx context.Context, projectID, userID string) (int64, error) {
	return s.inbox.MarkAllRead(ctx, projectID, userID)
}

// ------------------------------------------------------------- preferences

type PreferenceView struct {
	Type         domain.NotificationType
	Category     domain.TypeCategory
	EmailEnabled bool
	PushEnabled  bool
	Mandatory    bool
}

type PreferenceUpdate struct {
	Type         domain.NotificationType
	EmailEnabled bool
	PushEnabled  bool
}

// Preferences lists every project type with the user's effective setting.
func (s *UserService) Preferences(ctx context.Context, projectID, userID string) ([]PreferenceView, error) {
	types, err := s.types.Get(ctx, projectID)
	if err != nil {
		return nil, err
	}
	stored, err := s.preferences.GetPreferencesByUserID(ctx, projectID, userID)
	if err != nil {
		return nil, err
	}
	byType := make(map[domain.NotificationType]*domain.NotificationPreference, len(stored))
	for _, p := range stored {
		byType[p.Type] = p
	}

	defs := types.Definitions()
	views := make([]PreferenceView, 0, len(defs))
	for _, d := range defs {
		p, ok := byType[d.Type]
		if !ok || d.Mandatory {
			p = domain.DefaultPreference(projectID, userID, d)
		}
		views = append(views, PreferenceView{Type: d.Type, Category: d.Category,
			EmailEnabled: p.EmailEnabled || d.Mandatory, PushEnabled: p.PushEnabled || d.Mandatory, Mandatory: d.Mandatory})
	}
	return views, nil
}

func (s *UserService) UpdatePreferences(ctx context.Context, projectID, userID string, updates []PreferenceUpdate) ([]PreferenceView, error) {
	if len(updates) == 0 {
		return nil, errors.New("at least one preference is required")
	}
	types, err := s.types.Get(ctx, projectID)
	if err != nil {
		return nil, err
	}

	seen := map[domain.NotificationType]bool{}
	toSave := make([]*domain.NotificationPreference, 0, len(updates))
	for _, u := range updates {
		if seen[u.Type] {
			return nil, ErrDuplicatePreference
		}
		seen[u.Type] = true
		p := &domain.NotificationPreference{ProjectID: projectID, UserID: userID, Type: u.Type,
			EmailEnabled: u.EmailEnabled, PushEnabled: u.PushEnabled}
		if err := p.Validate(types); err != nil {
			return nil, err
		}
		toSave = append(toSave, p)
	}

	if err := s.preferences.SavePreferences(ctx, toSave); err != nil {
		return nil, err
	}
	return s.Preferences(ctx, projectID, userID)
}

// ----------------------------------------------------------------- devices

func (s *UserService) RegisterDevice(ctx context.Context, projectID, userID, token string, platform domain.DevicePlatform) (*domain.UserDevice, error) {
	d := &domain.UserDevice{ProjectID: projectID, UserID: userID, FCMToken: token, Platform: platform}
	if err := d.Validate(); err != nil {
		return nil, err
	}
	// The device belongs to a known recipient; create the user row if the
	// client registered the device before syncing the user.
	if err := s.users.Upsert(ctx, []*domain.ProjectUser{{ProjectID: projectID, ExternalUserID: userID}}); err != nil {
		return nil, err
	}
	if err := s.devices.RegisterDevice(ctx, d); err != nil {
		return nil, err
	}
	notiflog.From(ctx).Info("device.registered", "project_id", projectID, notiflog.KeyUserID, userID,
		"device_id", d.ID, "fcm_token", notiflog.MaskToken(token))
	return d, nil
}

func (s *UserService) RemoveDevice(ctx context.Context, projectID, userID, deviceID string) error {
	return s.devices.DeactivateUserDevice(ctx, projectID, userID, deviceID)
}

// ------------------------------------------------------------------ cursor

func clampLimit(limit int) int {
	if limit <= 0 {
		return DefaultPageSize
	}
	return min(limit, MaxPageSize)
}

func encodeCursor(createdAt time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(createdAt.UTC().Format(time.RFC3339Nano) + "|" + id))
}

func decodeCursor(cursor string) (*domain.PageCursor, error) {
	if cursor == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return nil, ErrInvalidCursor
	}
	ts, id, ok := strings.Cut(string(raw), "|")
	if !ok || id == "" {
		return nil, ErrInvalidCursor
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidCursor, err)
	}
	return &domain.PageCursor{CreatedAt: t, ID: id}, nil
}
