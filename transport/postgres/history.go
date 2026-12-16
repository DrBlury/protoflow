package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/lib/pq"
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

// EnableHistory validates access to the rolling metadata window.
// The queue migrations create the table before the transport is returned.
func (t *Transport) EnableHistory(ctx context.Context) error {
	// #nosec G201 -- schema identifier validated by newTransport.
	_, err := t.db.ExecContext(ctx, fmt.Sprintf("SELECT id FROM %s.activity LIMIT 0", t.config.SchemaName))
	return err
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
	return t.recentActivity(ctx, limit, correlation, nil)
}

// RecentActivityForTopics filters the shared window before paging. An empty
// or nil allowlist always returns zero observations.
func (t *Transport) RecentActivityForTopics(ctx context.Context, limit int, correlation string, topics []string) ([]Activity, error) {
	if len(topics) == 0 {
		return []Activity{}, nil
	}
	return t.recentActivity(ctx, limit, correlation, topics)
}

func (t *Transport) recentActivity(ctx context.Context, limit int, correlation string, topics []string) ([]Activity, error) {
	if limit < 1 || limit > 512 {
		return nil, fmt.Errorf("postgres: history limit must be 1 through 512")
	}
	args := []any{limit}
	// #nosec G201 -- newTransport validates the identifier.
	q := fmt.Sprintf("SELECT id,at,kind,handler,topic,message_id,correlation_id,duration_ms,instance FROM %s.activity", t.config.SchemaName)
	if topics != nil {
		args = append(args, pq.Array(topics))
		q += " WHERE topic=ANY($2)"
		if correlation != "" {
			args = append(args, correlation)
			q += " AND correlation_id=$3"
		}
	} else if correlation != "" {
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
