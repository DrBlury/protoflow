package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/drblury/protoflow"
	"github.com/drblury/protoflow/transport/postgres"
)

// Run relays the oldest undecided command of each scope. It exits when ctx
// is canceled. Several relays can safely share a database. With a remote
// broker the relay publishes outside the lock and renews expired leases.
// With PostgresTransactions the queue insert and dispatch marker commit
// together. Consume enforces per-scope order even on redelivery.
func (j *Journal[C, S]) Run(ctx context.Context, pub protoflow.JSONProducer) error {
	if pub == nil {
		return errors.New("journal requires a JSON producer")
	}
	if j.cfg.PostgresTransactions {
		svc, ok := pub.(*protoflow.Service)
		if !ok || !svc.PostgresTransactionsEnabled() {
			return errors.New("journal: use a transactional *protoflow.Service with the journal database")
		}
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
	if j.cfg.PostgresTransactions {
		svc := pub.(*protoflow.Service) // verified at Run entry
		var sent bool
		err := svc.PostgresTransaction(ctx, func(ctx context.Context) error {
			tx, _ := postgres.Tx(ctx)
			var err error
			// A committed marker is outside the lease clock even if the worker
			// pool stays at zero. A rollback releases the head for the next relay.
			sent, err = j.handoff(ctx, tx, pub, claimPostgres, math.MaxInt64)
			return err
		})
		return sent && err == nil, err
	}
	return j.handoff(ctx, j.db, pub, claim, time.Now().Add(j.cfg.RetryAfter).UnixMilli())
}

func (j *Journal[C, S]) handoff(ctx context.Context, db postgres.SQL, pub protoflow.JSONProducer, query string, next int64) (bool, error) {
	due := time.Now().UnixMilli()
	if j.cfg.PostgresTransactions {
		// A host clock ahead of the other replicas must not delay dispatch.
		// This mode has only two states, undispatched and handed off.
		due = math.MaxInt64 - 1
	}
	var m Message[C]
	var payload, correlation string
	err := db.QueryRowContext(ctx, j.bind(query), next, j.cfg.Topic,
		j.cfg.Topic, due, due).Scan(&m.ID, &m.Scope, &m.Sequence, &payload, &correlation)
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
const claim = claimHead + claimTail
const claimPostgres = claimHead + " FOR UPDATE OF c SKIP LOCKED" + claimTail

const claimHead = `UPDATE protoflow_commands SET retry_ms=?, attempts=attempts+1
 WHERE topic=? AND id=(
  SELECT c.id FROM protoflow_commands c
  JOIN protoflow_command_scopes s ON c.topic=s.topic AND c.scope=s.scope
  WHERE c.topic=? AND c.position=s.processed+1 AND c.state='pending' AND c.retry_ms<=?
  ORDER BY c.retry_ms,c.scope LIMIT 1`
const claimTail = `
 )
 AND state='pending' AND retry_ms<=?
 RETURNING id,scope,position,payload,correlation_id`
