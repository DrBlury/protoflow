package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/lib/pq"

	"github.com/drblury/protoflow/transport"
	"github.com/drblury/protoflow/transport/internal/dlq"
)

const summary = `id, left(uuid,257),
	left(coalesce(nullif(metadata->>'correlation_id',''), metadata->>'pf_correlation_id',''),257),
	failed_at, retry_count`

// ListDeadLetters reports metadata for a single source topic, newest first.
func (t *Transport) ListDeadLetters(ctx context.Context, topic string, limit, offset int) ([]transport.DeadLetter, int64, error) {
	// #nosec G201 -- New validates the schema identifier. All request values are parameters.
	count := fmt.Sprintf(`SELECT COUNT(*) FROM %s.dead_letter_queue WHERE original_topic = $1`, t.config.SchemaName)
	// #nosec G201 -- New validates the schema identifier.
	page := fmt.Sprintf(`SELECT `+summary+` FROM %s.dead_letter_queue WHERE original_topic = $1
		ORDER BY failed_at DESC, id DESC LIMIT $2 OFFSET $3`, t.config.SchemaName)
	return dlq.Page(ctx, t.db, count, page, topic, limit, offset)
}

// ReplayDeadLetter atomically claims a row in the selected topic and restores
// the original delivery identity. A failed insert rolls back the entire move.
func (t *Transport) ReplayDeadLetter(ctx context.Context, topic string, id int64) (transport.DeadLetter, error) {
	// #nosec G201 -- New validates the schema identifier.
	query := fmt.Sprintf(`WITH claimed AS (
		DELETE FROM %[1]s.dead_letter_queue WHERE id = $1 AND original_topic = $2
		RETURNING id, uuid, original_topic, metadata, payload, failed_at, retry_count
	), restored AS (
		INSERT INTO %[1]s.messages (uuid, topic, payload, metadata, retry_count)
		SELECT uuid, original_topic, payload, metadata, 0 FROM claimed
		RETURNING uuid
	)
	SELECT `+summary+` FROM claimed JOIN restored USING(uuid)`, t.config.SchemaName)
	tx, err := t.db.BeginTx(ctx, nil)
	if err != nil {
		return transport.DeadLetter{}, err
	}
	defer func() { _ = tx.Rollback() }()
	entry, err := dlq.Scan(tx.QueryRowContext(ctx, query, id, topic))
	var databaseError *pq.Error
	if errors.As(err, &databaseError) && databaseError.Code.Name() == "unique_violation" {
		return entry, transport.ErrDeliveryActive
	}
	if err != nil {
		return entry, err
	}
	return entry, tx.Commit()
}

// DeadLetterCounts counts only selected input queues in one read.
func (t *Transport) DeadLetterCounts(ctx context.Context, topics []string) (map[string]int64, error) {
	if len(topics) == 0 {
		return map[string]int64{}, nil
	}
	// #nosec G201 -- The schema is validated when the transport is created.
	q := fmt.Sprintf(`SELECT original_topic, COUNT(*) FROM %s.dead_letter_queue
		WHERE original_topic = ANY($1) GROUP BY original_topic`, t.config.SchemaName)
	return dlq.Counts(ctx, t.db, q, pq.Array(topics))
}
