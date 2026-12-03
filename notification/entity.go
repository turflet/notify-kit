package notification

import "time"

type Notification struct {
	ID        string
	ProjectID string
	Type      NotificationType
	Title     string
	Body      string
	HTMLBody  string
	// EmailSubject defaults to Title; a template can set them separately.
	EmailSubject string
	// Template and TemplateVars record what HTMLBody etc. were rendered from.
	Template     string
	TemplateVars map[string]interface{}
	Target       NotificationTarget
	Channels     []NotificationChannel
	Priority     NotificationPriority
	Metadata     map[string]interface{}
	ScheduledAt  *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}
