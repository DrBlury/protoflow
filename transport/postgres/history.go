package postgres

import (
	"context"
	"fmt"
	"time"
)

// Activity is metadata only. Never persist message bodies, raw errors or
// authorization material here. ID and At are assigned by the database.
type Activity struct {
	Instance      string    `json:"instance,omitempty"`
	ID            string    `json:"id"`
	At            time.Time `json:"at"`
	Kind          string    `json:"kind"`
	Handler       string    `json:"handler"`
	Topic         string    `json:"topic"`
	MessageID     string    `json:"message_id"`
	CorrelationID string    `json:"correlation_id"`
	DurationMS    float64   `json:"duration_ms"`
}

// ActivityWindow is the approximate number of recent observations. Sequence
// gaps and concurrent commits mean this is a rolling window, not an audit log.
const ActivityWindow = 65536

// EnableHistory creates an indexed, shared window in the queue's schema.
func (t *Transport) EnableHistory(ctx context.Context) error {
	// #nosec G201 -- newTransport validates the identifier.
	return t.install(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %[1]s.activity (
  id BIGSERIAL PRIMARY KEY,
  at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  kind VARCHAR(32) NOT NULL,
  instance VARCHAR(256) NOT NULL,
  handler VARCHAR(256) NOT NULL,
  topic VARCHAR(256) NOT NULL,
  message_id VARCHAR(256) NOT NULL,
  correlation_id VARCHAR(256) NOT NULL,
  duration_ms DOUBLE PRECISION NOT NULL
 );
 CREATE INDEX IF NOT EXISTS idx_activity_request ON %[1]s.activity(correlation_id,id)`, t.config.SchemaName))
}

// RecordActivity commits together with the delivery if called in a transaction.
func (t *Transport) RecordActivity(ctx context.Context, a Activity) error {
	var q SQL = t.db
	if w, ok := ctx.Value(transactionKey{}).(*work); ok {
		if w.owner != t {
			return fmt.Errorf("postgres: history requires the transaction's queue")
		}
		q = w.tx
	}
	// #nosec G201 -- identifier validated, metadata bound.
	insert := fmt.Sprintf(`INSERT INTO %s.activity(kind,handler,topic,message_id,correlation_id,duration_ms,instance)
 VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING id`, t.config.SchemaName)
	var id int64
	if err := q.QueryRowContext(ctx, insert, a.Kind, a.Handler, a.Topic, a.MessageID, a.CorrelationID, a.DurationMS, a.Instance).Scan(&id); err != nil {
		return err
	}
	if id <= ActivityWindow || id%256 != 0 {
		return nil
	}
	// #nosec G201 -- identifier validated when constructing the transport.
	_, err := q.ExecContext(ctx, fmt.Sprintf("DELETE FROM %s.activity WHERE id <= $1", t.config.SchemaName), id-ActivityWindow)
	return err
}

// RecentActivity applies the exact correlation filter before the page limit.
func (t *Transport) RecentActivity(ctx context.Context, limit int, correlation string) ([]Activity, error) {
	if limit < 1 || limit > 512 {
		return nil, fmt.Errorf("postgres: history limit must be 1 through 512")
	}
	args := []any{limit}
	// #nosec G201 -- newTransport validates the identifier.
	q := fmt.Sprintf("SELECT id,at,kind,handler,topic,message_id,correlation_id,duration_ms,instance FROM %s.activity", t.config.SchemaName)
	if correlation != "" {
		args = append(args, correlation)
		q += " WHERE correlation_id=$2"
	}
	rows, err := t.db.QueryContext(ctx, q+" ORDER BY id DESC LIMIT $1", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Activity, 0, limit)
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.At, &a.Kind, &a.Handler, &a.Topic, &a.MessageID, &a.CorrelationID, &a.DurationMS, &a.Instance); err != nil {
			return nil, err
		}
		a.At = a.At.UTC()
		items = append(items, a)
	}
	return items, rows.Err()
}
