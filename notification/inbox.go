package notification

import (
	"errors"
	"time"
)

// ErrInboxItemNotFound is returned when the notification does not exist in
// the user's inbox. It is deliberately the same answer for "does not
// exist" and "belongs to another user".
var ErrInboxItemNotFound = errors.New("notification not found in inbox")

// InboxItem is one notification as seen in a user's inbox.
type InboxItem struct {
	ProjectID      string
	UserID         string
	NotificationID string
	Type           NotificationType
	Title          string
	Body           string
	Priority       NotificationPriority
	Metadata       map[string]interface{}

	ReadAt    *time.Time
	CreatedAt time.Time
}

// IsRead reports whether the user has read the notification.
func (i *InboxItem) IsRead() bool {
	return i.ReadAt != nil
}

// InboxCursor is a keyset pagination position: items strictly older than
// (CreatedAt, NotificationID) are returned next.
type InboxCursor struct {
	CreatedAt      time.Time
	NotificationID string
}
