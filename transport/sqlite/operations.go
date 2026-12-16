package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/drblury/protoflow/transport"
	"github.com/drblury/protoflow/transport/internal/dlq"
	"github.com/drblury/protoflow/transport/internal/lease"
)

// Keep one extra character so the HTTP boundary can reject long identifiers
// rather than display an ambiguous truncated prefix.
const correlation = `CASE WHEN json_valid(metadata) THEN
    coalesce(nullif(json_extract(metadata,'$.correlation_id'),''), json_extract(metadata,'$.pf_correlation_id'),'')
    ELSE '' END`

const summary = `id, substr(uuid,1,257), substr(` + correlation + `,1,257), failed_at, retry_count`

// ListDeadLetters reports metadata for a single source topic, newest first.
func (t *Transport) ListDeadLetters(ctx context.Context, topic string, limit, offset int) ([]transport.DeadLetter, int64, error) {
	return t.FindDeadLetters(ctx, topic, transport.DeadLetterFilter{}, limit, offset)
}

// FindDeadLetters filters before counting and paging, in the same snapshot.
func (t *Transport) FindDeadLetters(ctx context.Context, topic string, filter transport.DeadLetterFilter, limit, offset int) ([]transport.DeadLetter, int64, error) {
	where, args, err := dlq.Where(filter, correlation, "?")
	if err != nil {
		return nil, 0, err
	}
	from := ` FROM dead_letter_queue WHERE original_topic = ?` + where
	count := `SELECT COUNT(*)` + from
	page := `SELECT ` + summary + from + ` ORDER BY failed_at DESC, id DESC LIMIT ? OFFSET ?`
	return dlq.Page(ctx, t.db, count, page, topic, limit, offset, args...)
}

// ReplayDeadLetter moves exactly one message to its original topic. The first
// statement takes SQLite's write lock before a concurrent caller can claim it.
func (t *Transport) ReplayDeadLetter(ctx context.Context, topic string, id int64) (transport.DeadLetter, error) {
	return t.replayDeadLetter(ctx, topic, id, "")
}

// ReplayReviewedDeadLetter rolls back the move if any reviewed field changed.
func (t *Transport) ReplayReviewedDeadLetter(ctx context.Context, topic string, id int64, revision string) (transport.DeadLetter, error) {
	if len(revision) != 64 {
		return transport.DeadLetter{}, transport.ErrDeadLetterChanged
	}
	return t.replayDeadLetter(ctx, topic, id, revision)
}

func (t *Transport) replayDeadLetter(ctx context.Context, topic string, id int64, revision string) (transport.DeadLetter, error) {
	var entry transport.DeadLetter
	tx, err := t.db.BeginTx(ctx, nil)
	if err != nil {
		return entry, err
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.ExecContext(ctx, `INSERT INTO messages (uuid, topic, payload, metadata, retry_count)
		SELECT uuid, original_topic, payload, coalesce(metadata,'{}'), 0 FROM dead_letter_queue
		WHERE id = ? AND original_topic = ? ON CONFLICT(uuid) DO NOTHING`, id, topic)
	if err = oneRow(result, err); err == sql.ErrNoRows {
		var active bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM dead_letter_queue d JOIN messages m USING (uuid)
			WHERE d.id = ? AND d.original_topic = ?)`, id, topic).Scan(&active)
		if err == nil && active {
			return entry, transport.ErrDeliveryActive
		}
		if err == nil {
			return entry, sql.ErrNoRows
		}
	}
	if err != nil {
		return entry, err
	}
	entry, err = dlq.Scan(tx.QueryRowContext(ctx, `DELETE FROM dead_letter_queue
		WHERE id = ? AND original_topic = ? RETURNING `+summary, id, topic))
	if err != nil {
		return entry, err
	}
	if revision != "" && entry.Revision(topic) != revision {
		return transport.DeadLetter{}, transport.ErrDeadLetterChanged
	}
	return entry, tx.Commit()
}

func oneRow(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return sql.ErrNoRows
	}
	return err
}

// Move the exhausted delivery and remove the source in one transaction. A
// failed insert or delete must leave the original available after its lease.
func (t *Transport) moveToDLQ(ctx context.Context, claim lease.Claim) error {
	tx, err := t.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := oneRow(tx.ExecContext(ctx, `INSERT INTO dead_letter_queue (uuid, original_topic, payload, metadata, error_message, retry_count)
		SELECT uuid, topic, payload, metadata, 'max retries exceeded', retry_count
		FROM messages WHERE id = ? AND locked_until = ?`, claim.ID, claim.Until)); err != nil {
		return err
	}
	if err := oneRow(tx.ExecContext(ctx, `DELETE FROM messages WHERE id = ? AND locked_until = ?`, claim.ID, claim.Until)); err != nil {
		return err
	}
	return tx.Commit()
}

// DeadLetterCounts counts only selected input queues in one read.
func (t *Transport) DeadLetterCounts(ctx context.Context, topics []string) (map[string]int64, error) {
	return t.CountMatchingDeadLetters(ctx, topics, transport.DeadLetterFilter{})
}

// CountMatchingDeadLetters finds every subscribed queue holding matching
// deliveries in a single read, without selecting message bodies.
func (t *Transport) CountMatchingDeadLetters(ctx context.Context, topics []string, filter transport.DeadLetterFilter) (map[string]int64, error) {
	where, args, err := dlq.Where(filter, correlation, "?")
	if err != nil {
		return nil, err
	}
	if len(topics) == 0 {
		return map[string]int64{}, nil
	}
	values, err := json.Marshal(topics)
	if err != nil {
		return nil, err
	}
	q := `SELECT original_topic, COUNT(*) FROM dead_letter_queue
		WHERE original_topic IN (SELECT value FROM json_each(?))` + where + " GROUP BY original_topic"
	return dlq.Counts(ctx, t.db, q, string(values), args...)
}
