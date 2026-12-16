package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/lib/pq"

	"github.com/drblury/protoflow/transport"
	"github.com/drblury/protoflow/transport/internal/dlq"
)

const correlation = `coalesce(nullif(metadata->>'correlation_id',''), metadata->>'pf_correlation_id','')`

const summary = `id, left(uuid,257), left(` + correlation + `,257), failed_at, retry_count`

// ListDeadLetters reports metadata for a single source topic, newest first.
func (t *Transport) ListDeadLetters(ctx context.Context, topic string, limit, offset int) ([]transport.DeadLetter, int64, error) {
	return t.FindDeadLetters(ctx, topic, transport.DeadLetterFilter{}, limit, offset)
}

// FindDeadLetters filters before counting and paging, in the same snapshot.
func (t *Transport) FindDeadLetters(ctx context.Context, topic string, filter transport.DeadLetterFilter, limit, offset int) ([]transport.DeadLetter, int64, error) {
	where, args, err := dlq.Where(filter, correlation, "$2")
	if err != nil {
		return nil, 0, err
	}
	// #nosec G201 -- New validates the schema. Filter expressions are fixed, and all values are bound.
	from := fmt.Sprintf(` FROM %s.dead_letter_queue WHERE original_topic = $1`, t.config.SchemaName) + where
	paging := " LIMIT $2 OFFSET $3"
	if len(args) != 0 {
		paging = " LIMIT $3 OFFSET $4"
	}
	count := `SELECT COUNT(*)` + from
	page := `SELECT ` + summary + from + ` ORDER BY failed_at DESC, id DESC` + paging
	return dlq.Page(ctx, t.db, count, page, topic, limit, offset, args...)
}

// ReplayDeadLetter atomically claims a row in the selected topic and restores
// the original delivery identity. A failed insert rolls back the entire move.
func (t *Transport) ReplayDeadLetter(ctx context.Context, topic string, id int64) (transport.DeadLetter, error) {
	return t.replayDeadLetter(ctx, topic, id, "", nil)
}

// ReplayReviewedDeadLetter rolls back the move if any reviewed field changed.
func (t *Transport) ReplayReviewedDeadLetter(ctx context.Context, topic string, id int64, revision string) (transport.DeadLetter, error) {
	if len(revision) != 64 {
		return transport.DeadLetter{}, transport.ErrDeadLetterChanged
	}
	return t.replayDeadLetter(ctx, topic, id, revision, nil)
}

// ReplayAuditedDeadLetter commits the reviewed move and operator decision
// together. An empty revision is reserved for legacy bearer clients.
func (t *Transport) ReplayAuditedDeadLetter(ctx context.Context, audit OperationAudit) (transport.DeadLetter, error) {
	if audit.Action != "replay" || audit.Topic == "" || audit.QueueID <= 0 {
		return transport.DeadLetter{}, errors.New("postgres: invalid audited replay")
	}
	return t.replayDeadLetter(ctx, audit.Topic, audit.QueueID, audit.Revision, &audit)
}

func (t *Transport) replayDeadLetter(ctx context.Context, topic string, id int64, revision string, audit *OperationAudit) (transport.DeadLetter, error) {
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
	tx, err := BeginWrite(ctx, t.db, sql.LevelDefault)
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
	if revision != "" && entry.Revision(topic) != revision {
		return transport.DeadLetter{}, transport.ErrDeadLetterChanged
	}
	if audit != nil {
		if err = t.RecordAudit(ctx, tx, *audit, "replayed"); err != nil {
			return transport.DeadLetter{}, err
		}
	}
	return entry, tx.Commit()
}

// DeadLetterCounts counts only selected input queues in one read.
func (t *Transport) DeadLetterCounts(ctx context.Context, topics []string) (map[string]int64, error) {
	return t.CountMatchingDeadLetters(ctx, topics, transport.DeadLetterFilter{})
}

// CountMatchingDeadLetters finds every subscribed queue holding matching
// deliveries in a single read, without selecting message bodies.
func (t *Transport) CountMatchingDeadLetters(ctx context.Context, topics []string, filter transport.DeadLetterFilter) (map[string]int64, error) {
	where, args, err := dlq.Where(filter, correlation, "$2")
	if err != nil {
		return nil, err
	}
	if len(topics) == 0 {
		return map[string]int64{}, nil
	}
	// #nosec G201 -- The schema is validated when the transport is created.
	q := fmt.Sprintf(`SELECT original_topic, COUNT(*) FROM %s.dead_letter_queue
		WHERE original_topic = ANY($1)`, t.config.SchemaName) + where + " GROUP BY original_topic"
	return dlq.Counts(ctx, t.db, q, pq.Array(topics), args...)
}
