package notification

import (
	"context"
	"errors"
	"time"
)

var (
	ErrTemplateNotFound = errors.New("notification template not found")
	ErrTemplateInactive = errors.New("notification template is inactive")
)

// NotificationTemplate is one entry of the platform-wide template
// catalogue. Content fields use Go template syntax ({{.name}}).
type NotificationTemplate struct {
	ID           string
	Name         string
	EmailSubject string
	EmailHTML    string
	PushTitle    string
	PushBody     string
	IsActive     bool
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// TemplateRepository reads the template catalogue.
type TemplateRepository interface {
	// GetTemplateByName returns ErrTemplateNotFound or ErrTemplateInactive
	// when the template cannot be used.
	GetTemplateByName(ctx context.Context, name string) (*NotificationTemplate, error)
}
