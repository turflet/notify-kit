package app

import (
	"context"
	"encoding/json"
	"fmt"

	domain "github.com/vishalyadav0987/notifykit/notification"
)

// DeliveryRetryDueProcessor processes an automatically scheduled retry.
type DeliveryRetryDueProcessor interface {
	Execute(ctx context.Context, event domain.DeliveryRetryDueEvent) error
}

var _ DeliveryRetryDueProcessor = (*ProcessDeliveryRetryDueUseCase)(nil)

// DeliveryRetryDueEventHandler handles DELIVERY_RETRY_DUE events: it
// decodes and validates the event, then delegates to the use case.
type DeliveryRetryDueEventHandler struct {
	retryProcessor DeliveryRetryDueProcessor
}

var _ OutboxEventHandler = (*DeliveryRetryDueEventHandler)(nil)

func NewDeliveryRetryDueEventHandler(retryProcessor DeliveryRetryDueProcessor) *DeliveryRetryDueEventHandler {
	return &DeliveryRetryDueEventHandler{retryProcessor: retryProcessor}
}

// Handle returns errors to ProcessOutboxEventUseCase, which reschedules
// the event or moves it to FAILED after MaxOutboxAttempts.
func (h *DeliveryRetryDueEventHandler) Handle(ctx context.Context, event *domain.NotificationOutboxEvent) error {
	if h.retryProcessor == nil {
		return fmt.Errorf("delivery retry due processor is not configured")
	}
	if event == nil {
		return fmt.Errorf("outbox event cannot be nil")
	}

	// Guards against registering this handler under the wrong type.
	if event.EventType != domain.OutboxEventDeliveryRetryDue {
		return fmt.Errorf("delivery retry due handler received unsupported event type %s (event %s)",
			event.EventType, event.ID)
	}

	var e domain.DeliveryRetryDueEvent
	if err := json.Unmarshal(event.Payload, &e); err != nil {
		return fmt.Errorf("decode delivery retry due event %s: %w", event.ID, err)
	}

	// The event row's project is authoritative.
	if e.ProjectID != event.ProjectID {
		return fmt.Errorf("delivery retry due event %s: project mismatch", event.ID)
	}
	if e.DeliveryID == "" || e.NotificationID == "" {
		return fmt.Errorf("delivery retry due event %s needs delivery and notification IDs", event.ID)
	}
	// Cycle 0 is the original delivery, so automatic retries may use it.
	if e.RetryCycle < 0 {
		return fmt.Errorf("delivery retry due event %s has invalid retry cycle %d", event.ID, e.RetryCycle)
	}
	// A retry always follows at least one attempt.
	if e.AttemptCount <= 0 {
		return fmt.Errorf("delivery retry due event %s has invalid attempt count %d", event.ID, e.AttemptCount)
	}
	if e.ScheduledAt.IsZero() {
		return fmt.Errorf("delivery retry due event %s has no scheduled time", event.ID)
	}

	if err := h.retryProcessor.Execute(ctx, e); err != nil {
		return fmt.Errorf("process automatic retry for delivery %s: %w", e.DeliveryID, err)
	}
	return nil
}
