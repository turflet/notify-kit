package app

import (
	"context"
	"errors"
	"fmt"

	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// PublishDueDeliveriesUseCase is the single owner of business-level
// retry scheduling.
//
// In go-auth-ddd a transient provider failure moved a delivery to
// RETRYING with next_retry_at, but nothing published it again, so such
// deliveries waited forever. This use case closes that gap:
//
//   - RETRYING deliveries whose next_retry_at has passed are re-published.
//   - PROCESSING deliveries whose lease expired (the worker crashed and
//     Asynq gave up on the task) are re-published so another worker can
//     reclaim them through ClaimDelivery.
//
// Asynq's own retries stay reserved for handler crashes and
// infrastructure errors. Task IDs are derived from the delivery's ID,
// retry cycle and updated_at, so repeated polls of the same state are
// deduplicated by the queue.
type PublishDueDeliveriesUseCase struct {
	repository domain.NotificationRepository
	publisher  DeliveryTaskPublisher
	batchSize  int
}

func NewPublishDueDeliveriesUseCase(
	repository domain.NotificationRepository,
	publisher DeliveryTaskPublisher,
	batchSize int,
) *PublishDueDeliveriesUseCase {
	if batchSize <= 0 {
		batchSize = 100
	}

	return &PublishDueDeliveriesUseCase{
		repository: repository,
		publisher:  publisher,
		batchSize:  batchSize,
	}
}

// Execute publishes one batch and returns how many tasks were published.
// A failed publish is logged and retried on the next poll; the delivery's
// state in PostgreSQL is not changed here.
func (uc *PublishDueDeliveriesUseCase) Execute(ctx context.Context) (int, error) {
	if uc.repository == nil || uc.publisher == nil {
		return 0, errors.New("publish due deliveries use case is not configured")
	}

	due, err := uc.repository.GetDueDeliveries(ctx, uc.batchSize)
	if err != nil {
		return 0, fmt.Errorf("load due deliveries: %w", err)
	}

	published := 0
	var errs []error

	for _, item := range due {
		if err := ctx.Err(); err != nil {
			return published, err
		}

		d := item.Delivery

		if err := uc.publisher.PublishDelivery(ctx, d, item.Priority); err != nil {
			errs = append(errs, fmt.Errorf("publish delivery %s: %w", d.ID, err))
			continue
		}

		published++

		notiflog.From(ctx).Info("retry_scheduler.republished",
			notiflog.KeyDeliveryID, d.ID,
			notiflog.KeyNotificationID, d.NotificationID,
			notiflog.KeyStatus, d.Status,
			notiflog.KeyRetryCycle, d.RetryCycle,
			"attempt_count", d.AttemptCount,
		)
	}

	return published, errors.Join(errs...)
}
