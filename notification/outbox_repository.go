package notification

import "errors"

// ErrOutboxLeaseLost is returned when an outbox event can no longer be
// updated by the caller because its lease expired and another worker
// reclaimed it (or it was already finalised).
var ErrOutboxLeaseLost = errors.New("notification outbox event lease lost")
