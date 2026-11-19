package notification

import (
	"errors"
	"time"
)

// ErrPreferenceNotEditable is returned when a user tries to switch off a
// mandatory notification type.
var ErrPreferenceNotEditable = errors.New("notification type cannot be disabled")

// NotificationPreference holds one user's channel settings for one
// notification type within one project.
type NotificationPreference struct {
	ProjectID string
	UserID    string
	Type      NotificationType

	EmailEnabled bool
	PushEnabled  bool

	CreatedAt time.Time
	UpdatedAt time.Time
}

// DefaultPreference is the effective preference when none is stored.
//
// Consent rule: MARKETING types are OFF until the user opts in; a missing
// row never implies marketing consent. Other categories default to ON.
func DefaultPreference(projectID, userID string, def TypeDefinition) *NotificationPreference {
	enabled := def.Category != CategoryMarketing
	return &NotificationPreference{
		ProjectID:    projectID,
		UserID:       userID,
		Type:         def.Type,
		EmailEnabled: enabled,
		PushEnabled:  enabled,
	}
}

// Allows reports whether the preference permits delivery on channel.
func (p *NotificationPreference) Allows(def TypeDefinition, channel NotificationChannel) bool {
	if def.Mandatory {
		return true
	}

	switch channel {
	case ChannelEmail:
		return p.EmailEnabled
	case ChannelPush:
		return p.PushEnabled
	default:
		return false
	}
}

// Validate checks the preference against the project's types.
func (p *NotificationPreference) Validate(types TypeSet) error {
	if p.ProjectID == "" || p.UserID == "" {
		return errors.New("project ID and user ID are required")
	}

	def, ok := types.Lookup(p.Type)
	if !ok {
		return ErrInvalidType
	}

	if def.Mandatory && (!p.EmailEnabled || !p.PushEnabled) {
		return ErrPreferenceNotEditable
	}

	return nil
}
