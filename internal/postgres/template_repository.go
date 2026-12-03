package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	domain "github.com/vishalyadav0987/notifykit/notification"
)

// TemplateRepository reads the platform-wide template catalogue.
type TemplateRepository struct{ db *sql.DB }

var _ domain.TemplateRepository = (*TemplateRepository)(nil)

func NewTemplateRepository(db *sql.DB) *TemplateRepository { return &TemplateRepository{db: db} }

func (r *TemplateRepository) GetTemplateByName(ctx context.Context, name string) (*domain.NotificationTemplate, error) {
	var t domain.NotificationTemplate
	err := r.db.QueryRowContext(ctx, `
		SELECT id, name, email_subject, email_html, push_title, push_body, is_active, created_at, updated_at
		FROM notification_templates WHERE name = $1`, name,
	).Scan(&t.ID, &t.Name, &t.EmailSubject, &t.EmailHTML, &t.PushTitle, &t.PushBody, &t.IsActive, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrTemplateNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get template: %w", err)
	}
	if !t.IsActive {
		return nil, domain.ErrTemplateInactive
	}
	return &t, nil
}
