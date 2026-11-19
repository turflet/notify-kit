package notification

import "time"

type NotificationDeliveryAttempt struct {
	ID         string
	ProjectID  string
	DeliveryID string

	// AttemptNumber is the lifetime attempt number for this delivery.
	// It never resets when an administrator starts another retry cycle.
	AttemptNumber int
	// RetryCycle identifies which retry cycle this attempt belongs to.
	// Cycle 0 is the original delivery.
	RetryCycle int

	// CycleAttemptNumber is the attempt's position inside its retry cycle
	// (1..MaxAttemptsPerCycle). It is computed when the attempt is created
	// and is not stored; retry limits and backoff are based on it.
	CycleAttemptNumber int

	Status       string
	ProviderID   string
	ErrorCode    string
	ErrorMessage string
	AttemptedAt  time.Time

	// Provider configuration used for this attempt (audit trail across
	// credential rotations).
	ProviderType          string
	ProviderConfigID      string
	ProviderConfigVersion int
}
