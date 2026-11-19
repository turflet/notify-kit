package queue

import (
	"context"

	"github.com/hibiken/asynq"

	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// Names namespaces NotifyKit's queues, task types and task IDs so the
// service can share a Redis with other software. Queues are shared by all
// projects (priority-based); every task carries its project_id and the
// worker re-verifies it against the delivery row.
//
// With Prefix "notifykit" the queues are
// "notifykit:notification:critical|default|low".
type Names struct {
	Prefix string
}

// Queue maps a priority to its namespaced queue.
func (n Names) Queue(p domain.NotificationPriority) string {
	q := p.QueueName()
	if q == "" {
		return ""
	}
	return n.Prefix + ":notification:" + q
}

// TaskType namespaces a task type.
func (n Names) TaskType(t string) string {
	return n.Prefix + ":" + t
}

// ServerQueues returns the weighted queues a worker server listens on.
func (n Names) ServerQueues() map[string]int {
	return map[string]int{
		n.Queue(domain.PriorityHigh):   6,
		n.Queue(domain.PriorityNormal): 3,
		n.Queue(domain.PriorityLow):    1,
	}
}

// NewServer creates the Asynq worker server for this project's queues.
func NewServer(redis asynq.RedisConnOpt, names Names, concurrency int) *asynq.Server {
	if concurrency <= 0 {
		concurrency = 10
	}

	return asynq.NewServer(redis, asynq.Config{
		Concurrency: concurrency,
		Queues:      names.ServerQueues(),
		ErrorHandler: asynq.ErrorHandlerFunc(
			func(ctx context.Context, task *asynq.Task, err error) {
				notiflog.L().Error("task.error",
					"task_type", task.Type(),
					notiflog.Err(err),
				)
			},
		),
	})
}
