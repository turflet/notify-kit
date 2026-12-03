package app

import (
	"context"
	"errors"
	"fmt"

	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// DeliveryRetryScheduler schedules automatic retries.
//
// Each run moves due RETRYING deliveries back to PENDING and writes one
// DELIVERY_RETRY_DUE outbox event per delivery, in a single transaction.
// The outbox worker then publishes the delivery, so a crash or a Redis
// outage between the two steps cannot lose a retry.
type DeliveryRetryScheduler struct {
	repository domain.NotificationRepository
	batchSize  int
}

func NewDeliveryRetryScheduler(repository domain.NotificationRepository, batchSize int) *DeliveryRetryScheduler {
	if batchSize <= 0 {
		batchSize = 100
	}
	return &DeliveryRetryScheduler{repository: repository, batchSize: batchSize}
}

// Execute schedules one batch and returns how many retries were scheduled.
func (s *DeliveryRetryScheduler) Execute(ctx context.Context) (int, error) {
	if s.repository == nil {
		return 0, errors.New("delivery retry scheduler is not configured")
	}

	count, err := s.repository.ScheduleDueDeliveryRetries(ctx, s.batchSize)
	if err != nil {
		return 0, fmt.Errorf("schedule due delivery retries: %w", err)
	}
	if count > 0 {
		notiflog.From(ctx).Info("retry_scheduler.deliveries_scheduled", "count", count)
	}
	return count, nil
}
