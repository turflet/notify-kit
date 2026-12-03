package app

import (
	"context"
	"errors"
	"fmt"

	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// ProcessDeliveryRetryDueUseCase publishes the delivery of an automatic
// retry event. The existing delivery worker performs the provider call.
type ProcessDeliveryRetryDueUseCase struct {
	notificationRepository domain.NotificationRepository
	publisher              DeliveryTaskPublisher
}

func NewProcessDeliveryRetryDueUseCase(
	notificationRepository domain.NotificationRepository,
	publisher DeliveryTaskPublisher,
) *ProcessDeliveryRetryDueUseCase {
	return &ProcessDeliveryRetryDueUseCase{
		notificationRepository: notificationRepository,
		publisher:              publisher,
	}
}

// Execute acknowledges obsolete events without publishing.
func (uc *ProcessDeliveryRetryDueUseCase) Execute(ctx context.Context, event domain.DeliveryRetryDueEvent) error {
	if uc.notificationRepository == nil || uc.publisher == nil {
		return errors.New("process delivery retry due use case is not configured")
	}

	// Step 1: Load the delivery inside the event's project only.
	delivery, err := uc.notificationRepository.GetDeliveryByID(ctx, event.ProjectID, event.DeliveryID)
	if err != nil {
		return fmt.Errorf("get automatic retry delivery: %w", err)
	}
	if delivery.NotificationID != event.NotificationID {
		return errors.New("retry event notification ID does not match delivery")
	}

	lg := notiflog.From(ctx).With(
		notiflog.KeyDeliveryID, delivery.ID,
		notiflog.KeyNotificationID, delivery.NotificationID,
		notiflog.KeyRetryCycle, event.RetryCycle,
		"event_attempt_count", event.AttemptCount,
	)

	// Step 2: Check whether this event is still valid. The scheduler moved
	// the delivery to PENDING in the transaction that created the event, so
	// any other state means the delivery has moved on.
	switch {
	case delivery.Status != domain.DeliveryPending:
		lg.Info("automatic_retry.event_obsolete",
			"reason", "delivery is no longer PENDING", notiflog.KeyStatus, delivery.Status)
		return nil
	case delivery.RetryCycle != event.RetryCycle:
		lg.Info("automatic_retry.event_obsolete",
			"reason", "delivery moved to a newer retry cycle", "current_retry_cycle", delivery.RetryCycle)
		return nil
	case delivery.AttemptCount != event.AttemptCount:
		lg.Info("automatic_retry.event_obsolete",
			"reason", "delivery attempt count has changed", "current_attempt_count", delivery.AttemptCount)
		return nil
	}

	// Step 3: Publish with the original notification's priority.
	n, err := uc.notificationRepository.GetNotificationByID(ctx, event.ProjectID, delivery.NotificationID)
	if err != nil {
		return fmt.Errorf("get notification for automatic retry: %w", err)
	}
	if err := uc.publisher.PublishDelivery(ctx, delivery, n.Priority); err != nil {
		lg.Error("automatic_retry.publish_failed", notiflog.Err(err))
		return fmt.Errorf("publish automatic retry delivery task: %w", err)
	}

	lg.Info("automatic_retry.published")
	return nil
}
