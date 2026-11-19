package notification

import (
	"errors"
	"time"
)

var (
	// ErrIdempotencyKeyReused: same key, different request body.
	ErrIdempotencyKeyReused = errors.New("idempotency key was already used with a different request")
)

// IdempotencyRecord stores the outcome of a send request so a retried
// request with the same Idempotency-Key gets the same answer.
type IdempotencyRecord struct {
	ProjectID      string
	Key            string
	RequestHash    string
	NotificationID string
	StatusCode     int
	Response       []byte
	CreatedAt      time.Time
	ExpiresAt      time.Time
}
