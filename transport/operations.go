package transport

import (
	"context"
	"errors"
	"time"
)

// DeadLetter is the limited, operator-facing projection of a failed delivery.
// Payloads, application headers and free-form errors stay inside the transport.
type DeadLetter struct {
	ID            int64     `json:"id,string"`
	MessageID     string    `json:"message_id"`
	CorrelationID string    `json:"correlation_id"`
	FailedAt      time.Time `json:"failed_at"`
	RetryCount    int       `json:"retry_count"`
}

// ErrDeliveryActive means the original message ID is already in the live queue.
// The dead letter remains intact.
var ErrDeliveryActive = errors.New("protoflow: delivery is already active")

// DLQOperations is an optional capability for the protected WebUI. Implementations
// must scope reads and atomic single-item replays to the supplied topic. Return
// sql.ErrNoRows for missing, previously replayed or mismatched deliveries.
type DLQOperations interface {
	ListDeadLetters(ctx context.Context, topic string, limit, offset int) (items []DeadLetter, total int64, err error)
	ReplayDeadLetter(ctx context.Context, topic string, id int64) (DeadLetter, error)
}

// DLQCounter is an optional companion to DLQOperations. It returns counts
// for the supplied set of input topics in one snapshot. Missing keys mean
// zero. Callers must never infer a topic from an unrelated database row.
type DLQCounter interface {
	DeadLetterCounts(ctx context.Context, topics []string) (map[string]int64, error)
}
