package transport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// DeadLetterFilter selects an exact queue row, message ID or request.
// Set at most one field. The zero value means the entire selected topic.
type DeadLetterFilter struct {
	ID            int64
	MessageID     string
	CorrelationID string
}

// Valid rejects combined filters, invalid queue IDs and identifiers that
// operators cannot see. Identifiers are compared literally, case included.
func (f DeadLetterFilter) Valid() bool {
	if f.ID != 0 {
		return f.ID > 0 && f.MessageID == "" && f.CorrelationID == ""
	}
	if f.MessageID != "" && f.CorrelationID != "" {
		return false
	}
	id := f.MessageID + f.CorrelationID
	if len(id) > 256 {
		return false
	}
	for i := range len(id) {
		if id[i] < '!' || id[i] > '~' {
			return false
		}
	}
	return true
}

// Revision identifies this exact operator-facing snapshot in a topic,
// independently of a page number or service process. It covers the identifiers,
// failure time and retry count, never the payload. This is a concurrency
// check, not an authorization credential.
func (d DeadLetter) Revision(topic string) string {
	data := fmt.Appendf(nil, "protoflow.dlq.v1:%q:%d:%q:%q:%s:%d",
		topic, d.ID, d.MessageID, d.CorrelationID, d.FailedAt.UTC().Format(time.RFC3339Nano), d.RetryCount)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ErrDeadLetterChanged indicates that the reviewed delivery no longer
// matches the selected row. The transport must leave both queues untouched.
var ErrDeadLetterChanged = errors.New("protoflow: dead letter changed since review")

// DLQReview optionally extends DLQOperations with exact lookup and a
// conditional move. Implementations must scope both operations to the given
// topic, apply filters before counting and paging, and compare the non-empty
// revision inside the same transaction that restores the message.
type DLQReview interface {
	DLQOperations
	FindDeadLetters(ctx context.Context, topic string, filter DeadLetterFilter, limit, offset int) (items []DeadLetter, total int64, err error)
	ReplayReviewedDeadLetter(ctx context.Context, topic string, id int64, revision string) (DeadLetter, error)
}

// DLQSearch adds one scoped, grouped lookup to the queue summary. Matching
// uses the same exact identifiers as FindDeadLetters. Only topics from the
// supplied subscription set are eligible, including when it is empty.
// The zero filter returns the same counts as DeadLetterCounts.
type DLQSearch interface {
	DLQCounter
	DLQReview
	CountMatchingDeadLetters(ctx context.Context, topics []string, filter DeadLetterFilter) (map[string]int64, error)
}
