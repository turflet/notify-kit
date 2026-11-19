package app

import (
	"context"
	"errors"
	"fmt"

	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// QueryService reads notifications, deliveries and attempts of ONE project.
type QueryService struct {
	repo domain.NotificationRepository
}

func NewQueryService(repo domain.NotificationRepository) *QueryService {
	return &QueryService{repo: repo}
}

type NotificationPage struct {
	Items      []*domain.Notification
	NextCursor string
}

func (s *QueryService) ListNotifications(ctx context.Context, projectID string, limit int, cursor string) (*NotificationPage, error) {
	limit = clampLimit(limit)
	after, err := decodeCursor(cursor)
	if err != nil {
		return nil, err
	}
	items, err := s.repo.ListNotifications(ctx, projectID, limit+1, after)
	if err != nil {
		return nil, err
	}
	page := &NotificationPage{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		page.NextCursor = encodeCursor(last.CreatedAt, last.ID)
	}
	return page, nil
}

func (s *QueryService) Notification(ctx context.Context, projectID, id string) (*domain.Notification, error) {
	return s.repo.GetNotificationByID(ctx, projectID, id)
}

// NotificationDeliveries returns ErrNotificationNotFound for a foreign or
// missing notification (not an empty list), so IDs cannot be probed.
func (s *QueryService) NotificationDeliveries(ctx context.Context, projectID, id string) ([]*domain.NotificationDelivery, error) {
	if _, err := s.repo.GetNotificationByID(ctx, projectID, id); err != nil {
		return nil, err
	}
	return s.repo.GetDeliveriesByNotificationID(ctx, projectID, id)
}

func (s *QueryService) Delivery(ctx context.Context, projectID, id string) (*domain.NotificationDelivery, error) {
	return s.repo.GetDeliveryByID(ctx, projectID, id)
}

func (s *QueryService) DeliveryAttempts(ctx context.Context, projectID, id string) ([]*domain.NotificationDeliveryAttempt, error) {
	if _, err := s.repo.GetDeliveryByID(ctx, projectID, id); err != nil {
		return nil, err
	}
	return s.repo.GetDeliveryAttempts(ctx, projectID, id)
}

// DLQService: dead-lettered deliveries of ONE project.
type DLQService struct {
	repo domain.NotificationRepository
}

func NewDLQService(repo domain.NotificationRepository) *DLQService { return &DLQService{repo: repo} }

type DLQPage struct {
	Items   []*domain.DeadLetterDelivery
	Limit   int
	Offset  int
	HasMore bool
}

func (s *DLQService) List(ctx context.Context, projectID string, limit, offset int) (*DLQPage, error) {
	limit = clampLimit(limit)
	if offset < 0 {
		return nil, domain.ErrInvalidPagination
	}
	items, err := s.repo.GetDeadLetterDeliveries(ctx, projectID, limit+1, offset)
	if err != nil {
		return nil, err
	}
	page := &DLQPage{Items: items, Limit: limit, Offset: offset}
	if len(items) > limit {
		page.Items, page.HasMore = items[:limit], true
	}
	return page, nil
}

type DLQDetail struct {
	Delivery *domain.NotificationDelivery
	Attempts []*domain.NotificationDeliveryAttempt
}

func (s *DLQService) Detail(ctx context.Context, projectID, deliveryID string) (*DLQDetail, error) {
	d, err := s.repo.GetDeliveryByID(ctx, projectID, deliveryID)
	if err != nil {
		return nil, err
	}
	if d.DeadLetteredAt == nil {
		return nil, domain.ErrDeliveryNotDeadLettered
	}
	attempts, err := s.repo.GetDeliveryAttempts(ctx, projectID, deliveryID)
	if err != nil {
		return nil, err
	}
	return &DLQDetail{Delivery: d, Attempts: attempts}, nil
}

// RetryResult describes a newly started retry cycle.
type RetryResult struct {
	Delivery      *domain.NotificationDelivery
	PreviousCycle int
}

// Retry starts a new cycle with a full attempt budget. requestedBy is the
// authenticated actor ("key:<id>"), recorded on the outbox event.
func (s *DLQService) Retry(ctx context.Context, projectID, deliveryID, requestedBy string) (*RetryResult, error) {
	if requestedBy == "" {
		return nil, errors.New("requester is required")
	}
	d, prev, err := s.repo.PrepareDeadLetterRetry(ctx, projectID, deliveryID, requestedBy)
	if err != nil {
		return nil, fmt.Errorf("prepare retry: %w", err)
	}
	notiflog.From(ctx).Info("dlq_retry.requested", "project_id", projectID, notiflog.KeyDeliveryID, d.ID,
		"previous_retry_cycle", prev, notiflog.KeyRetryCycle, d.RetryCycle, "requested_by", requestedBy)
	return &RetryResult{Delivery: d, PreviousCycle: prev}, nil
}
