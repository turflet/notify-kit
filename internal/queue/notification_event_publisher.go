package queue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/hibiken/asynq"

	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// Publisher enqueues delivery tasks into the project's own queues.
type Publisher struct {
	client   *asynq.Client
	names    Names
	maxRetry int
	timeout  time.Duration
}

// NewPublisher creates a publisher. maxRetry is Asynq's retry budget for
// handler crashes / infrastructure errors only (business retries are
// owned by the retry scheduler); timeout must exceed the provider timeout.
func NewPublisher(client *asynq.Client, names Names, maxRetry int, timeout time.Duration) *Publisher {
	if maxRetry < 0 {
		maxRetry = 0
	}
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	return &Publisher{
		client:   client,
		names:    names,
		maxRetry: maxRetry,
		timeout:  timeout,
	}
}

// TaskID is deterministic per delivery state: ID + retry cycle + the
// delivery's updated_at. Re-publishing the same state (outbox re-dispatch,
// scheduler polls) hits asynq.ErrTaskIDConflict and is skipped, while a new
// state (next retry, expired lease, DLQ retry) gets a new ID even if an
// older task with the same delivery is still archived in Redis.
func TaskID(prefix string, d *domain.NotificationDelivery) string {
	return fmt.Sprintf(
		"%s:%s:delivery:%s:cycle:%d:v:%d",
		prefix,
		d.ProjectID,
		d.ID,
		d.RetryCycle,
		d.UpdatedAt.UTC().UnixMicro(),
	)
}

func (p *Publisher) PublishDelivery(
	ctx context.Context,
	delivery *domain.NotificationDelivery,
	priority domain.NotificationPriority,
) error {
	if delivery == nil {
		return fmt.Errorf("notification delivery is required")
	}

	if delivery.ProjectID == "" || delivery.ID == "" || delivery.NotificationID == "" ||
		delivery.UserID == "" {
		return fmt.Errorf("invalid notification delivery")
	}

	queue := p.names.Queue(priority)
	if queue == "" {
		return domain.ErrInvalidPriority
	}

	payload, err := MarshalDeliveryPayload(DeliveryTaskPayload{
		ProjectID:      delivery.ProjectID,
		DeliveryID:     delivery.ID,
		NotificationID: delivery.NotificationID,
		UserID:         delivery.UserID,
		Channel:        string(delivery.Channel),
		RetryCycle:     delivery.RetryCycle,
	})
	if err != nil {
		return fmt.Errorf("marshal delivery payload: %w", err)
	}

	taskType := p.names.TaskType(TaskTypeSendEmail)
	if delivery.Channel == domain.ChannelPush {
		taskType = p.names.TaskType(TaskTypeSendPush)
	} else if delivery.Channel != domain.ChannelEmail {
		return domain.ErrInvalidChannel
	}

	// Generate a stable task ID for this delivery and retry cycle.
	taskID := TaskID(p.names.Prefix, delivery)

	task := asynq.NewTask(
		taskType,
		payload,
		asynq.Queue(queue),
		asynq.TaskID(taskID),
		asynq.MaxRetry(p.maxRetry),
		asynq.Timeout(p.timeout),
	)

	lg := notiflog.From(ctx).With(
		"project_id", delivery.ProjectID,
		notiflog.KeyDeliveryID, delivery.ID,
		notiflog.KeyNotificationID, delivery.NotificationID,
		notiflog.KeyRetryCycle, delivery.RetryCycle,
		notiflog.KeyChannel, delivery.Channel,
		notiflog.KeyTaskID, taskID,
		notiflog.KeyQueue, queue,
	)

	_, err = p.client.EnqueueContext(ctx, task)
	if err != nil {
		// The same delivery + retry cycle is already queued (e.g. the
		// outbox event was re-processed after a crash). The task ID is
		// deterministic, so this is a successful duplicate, not a failure.
		if errors.Is(err, asynq.ErrTaskIDConflict) {
			lg.Info("queue.duplicate_task_skipped")
			return nil
		}

		lg.Error("queue.enqueue_failed", notiflog.Err(err))
		return fmt.Errorf("enqueue notification delivery: %w", err)
	}

	lg.Info("queue.task_enqueued")

	return nil
}
