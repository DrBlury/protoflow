package postgres

import (
	"context"
	"fmt"

	"github.com/lib/pq"
)

// InterruptionStats measures the unsettled rows for a set of input topics.
// All replicas sharing those inputs see the same counters. Aggregate with
// max, not sum. Held deliveries remain in the interrupted total.
type InterruptionStats struct {
	Interrupted    int64
	Held           int64
	MaxConsecutive int64
	OldestSeconds  float64
}

// InterruptionStats uses the partial interruption index. It does not read
// bodies or scan the inbox and is independent of the dashboard's page limit.
func (t *Transport) InterruptionStats(ctx context.Context, topics []string) (InterruptionStats, error) {
	var stats InterruptionStats
	if len(topics) == 0 {
		return stats, nil
	}
	// #nosec G201 -- schema verified at startup. Topics are bound as an array.
	q := fmt.Sprintf(`SELECT count(*), count(*) FILTER(WHERE status='held'),
  coalesce(max(consecutive_interruptions),0),
  greatest(0,extract(epoch FROM statement_timestamp()-min(created_at)))
  FROM %s.messages WHERE interruptions>0 AND topic=ANY($1) AND status IN ('pending','held')`, t.config.SchemaName)
	err := t.db.QueryRowContext(ctx, q, pq.Array(topics)).Scan(&stats.Interrupted, &stats.Held, &stats.MaxConsecutive, &stats.OldestSeconds)
	return stats, err
}
