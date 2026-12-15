package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/drblury/protoflow"
)

// Run relays the oldest undecided command of each scope. It exits when ctx
// is canceled. It is safe to run several relays against one database. Leases
// expire, so a stopped publisher or a lost transport delivery cannot strand
// the head command. Keep host clocks synchronized.
//
// The relay never holds a transaction open while publishing. Per-scope order
// is enforced by Consume even if the broker reorders or duplicates messages.
func (j *Journal[C, S]) Run(ctx context.Context, pub protoflow.JSONProducer) error {
	if pub == nil {
		return errors.New("journal requires a JSON producer")
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		sent, err := j.dispatch(ctx, pub)
		if err != nil && ctx.Err() == nil {
			if j.cfg.OnError != nil {
				j.cfg.OnError(err)
			}
			// A busy ingress must not turn a database outage into a hot loop.
			select {
			case <-ctx.Done():
			case <-ticker.C:
			}
			continue
		}
		if sent {
			continue
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		case <-j.wake:
		}
	}
	return ctx.Err()
}

type readiness interface{ Ready(context.Context) error }

func (j *Journal[C, S]) dispatch(ctx context.Context, pub protoflow.JSONProducer) (bool, error) {
	if ready, ok := pub.(readiness); ok && ready.Ready(ctx) != nil {
		// A local service can still be starting or temporarily disconnected.
		return false, nil
	}
	now := time.Now()
	var m Message[C]
	var payload, correlation string
	err := j.db.QueryRowContext(ctx, j.bind(claim), now.Add(j.cfg.RetryAfter).UnixMilli(), j.cfg.Topic,
		j.cfg.Topic, now.UnixMilli(), now.UnixMilli()).Scan(&m.ID, &m.Scope, &m.Sequence, &payload, &correlation)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lease command: %w", err)
	}
	if err = json.Unmarshal([]byte(payload), &m.Command); err != nil {
		return false, fmt.Errorf("decode command %s: %w", m.ID, err)
	}
	ctx = protoflow.ContextWithCorrelationID(ctx, correlation)
	if err = pub.PublishJSON(ctx, j.cfg.Topic, &m, nil); err != nil {
		return false, fmt.Errorf("publish command %s: %w", m.ID, err)
	}
	return true, nil
}

// Recheck the lease and decision in the UPDATE. Another publisher or
// consumer may have updated the same row while this statement was waiting.
const claim = `UPDATE protoflow_commands SET retry_ms=?, attempts=attempts+1
 WHERE topic=? AND id=(
  SELECT c.id FROM protoflow_commands c
  JOIN protoflow_command_scopes s ON c.topic=s.topic AND c.scope=s.scope
  WHERE c.topic=? AND c.position=s.processed+1 AND c.state='pending' AND c.retry_ms<=?
  ORDER BY c.retry_ms,c.scope LIMIT 1
 )
 AND state='pending' AND retry_ms<=?
 RETURNING id,scope,position,payload,correlation_id`
