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
const summary = `id, substr(uuid,1,257),
  substr(CASE WHEN json_valid(metadata) THEN
    coalesce(nullif(json_extract(metadata,'$.correlation_id'),''), json_extract(metadata,'$.pf_correlation_id'),'')
    ELSE '' END,1,257), failed_at, retry_count`

// ListDeadLetters reports metadata for a single source topic, newest first.
func (t *Transport) ListDeadLetters(ctx context.Context, topic string, limit, offset int) ([]transport.DeadLetter, int64, error) {
	const count = `SELECT COUNT(*) FROM dead_letter_queue WHERE original_topic = ?`
	const page = `SELECT ` + summary + ` FROM dead_letter_queue WHERE original_topic = ?
		ORDER BY failed_at DESC, id DESC LIMIT ? OFFSET ?`
	return dlq.Page(ctx, t.db, count, page, topic, limit, offset)
}

// ReplayDeadLetter moves exactly one message to its original topic. The first
// statement takes SQLite's write lock before a concurrent caller can claim it.
func (t *Transport) ReplayDeadLetter(ctx context.Context, topic string, id int64) (transport.DeadLetter, error) {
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
	if len(topics) == 0 {
		return map[string]int64{}, nil
	}
	values, err := json.Marshal(topics)
	if err != nil {
		return nil, err
	}
	const q = `SELECT original_topic, COUNT(*) FROM dead_letter_queue
		WHERE original_topic IN (SELECT value FROM json_each(?))
		GROUP BY original_topic`
	return dlq.Counts(ctx, t.db, q, string(values))
}
