package journal_test

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drblury/protoflow"
	"github.com/drblury/protoflow/journal"
	"github.com/stretchr/testify/require"
)

type publisher struct {
	ready atomic.Bool
	send  func(context.Context, string, *event) error
}

func (p *publisher) Ready(context.Context) error {
	if !p.ready.Load() {
		return errors.New("offline")
	}
	return nil
}
func (p *publisher) PublishJSON(ctx context.Context, topic string, value any, _ protoflow.Metadata) error {
	return p.send(ctx, topic, value.(*event))
}

func TestRelayRestartAndSilentLoss(t *testing.T) {
	withDatabase(t, func(t *testing.T, db *sql.DB, cfg journal.Config) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		first, err := journal.Open[adjust, stock](ctx, db, cfg)
		require.NoError(t, err)
		a, _, err := first.Submit(protoflow.ContextWithCorrelationID(ctx, "req-origin"), "A", "supply", adjust{Delta: 4})
		require.NoError(t, err)
		b, _, err := first.Submit(ctx, "A", "hold", adjust{Delta: -1})
		require.NoError(t, err)
		c, _, err := first.Submit(ctx, "B", "supply", adjust{Delta: 7})
		require.NoError(t, err)
		// End the first process after the broker accepts but loses its first message.
		dropped := make(chan event, 1)
		stop, stopNow := context.WithCancel(ctx)
		pub := &publisher{send: func(_ context.Context, _ string, m *event) error {
			dropped <- *m
			stopNow()
			return nil
		}}
		pub.ready.Store(true)
		err = first.Run(stop, pub)
		stopNow()
		require.ErrorIs(t, err, context.Canceled)
		lost := <-dropped
		require.Equal(t, message(a, 4), lost)
		// A new process owns no in-memory state. The independent scope can pass
		// the leased command, but the next command in scope A must wait.
		var faults atomic.Int32
		cfg.OnError = func(err error) { faults.Add(1) }
		next, err := journal.Open[adjust, stock](ctx, db, cfg)
		require.NoError(t, err)
		sends := make(chan event, 20)
		var failOnce atomic.Bool
		pub.ready.Store(false)
		pub.send = func(delivery context.Context, topic string, m *event) error {
			if topic != cfg.Topic || (m.ID == a.ID && protoflow.CorrelationIDFromContext(delivery) != "req-origin") {
				return errors.New("lost topic or correlation")
			}
			if m.ID == a.ID && !failOnce.Swap(true) {
				return errors.New("temporary publisher failure")
			}
			op, err := next.Consume(delivery, *m, apply)
			if err != nil {
				return err
			}
			if op.State != journal.Applied {
				return errors.New("unexpected rejection")
			}
			sends <- *m
			return nil
		}
		run, stopAll := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- next.Run(run, pub) }()
		defer stopAll()
		select {
		case <-sends:
			t.Fatal("published to an unavailable broker")
		case <-time.After(100 * time.Millisecond):
		}
		pub.ready.Store(true)
		for _, expected := range []event{message(c, 7), lost, message(b, -1)} {
			select {
			case got := <-sends:
				require.Equal(t, expected, got)
			case <-ctx.Done():
				t.Fatal("relay failed to recover")
			}
		}
		stopAll()
		require.ErrorIs(t, <-done, context.Canceled)
		require.Equal(t, int32(1), faults.Load())
		persisted, err := next.Lookup(ctx, a.ID)
		require.NoError(t, err)
		require.Equal(t, int64(3), persisted.Attempts)
		again, err := first.Consume(ctx, lost, apply)
		require.NoError(t, err)
		require.Equal(t, persisted, again)
		current, err := first.Snapshot(ctx, "A")
		require.NoError(t, err)
		require.Equal(t, int64(3), current.Data.Units)
	})
}

func TestRejectLossyJSONBeforeQueueing(t *testing.T) {
	withDatabase(t, func(t *testing.T, db *sql.DB, cfg journal.Config) {
		ctx := t.Context()
		j, err := journal.Open[map[string]any, stock](ctx, db, cfg)
		require.NoError(t, err)
		_, _, err = j.Submit(ctx, "north", "key", map[string]any{"ref": int64(9007199254740993)})
		require.ErrorIs(t, err, journal.ErrInvalid)
		_, err = j.Snapshot(ctx, "north")
		require.ErrorIs(t, err, sql.ErrNoRows)
		typed, err := journal.Open[adjust, map[string]any](ctx, db, cfg)
		require.NoError(t, err)
		op, _, err := typed.Submit(ctx, "north", "key", adjust{Delta: 9007199254740993})
		require.NoError(t, err)
		require.Equal(t, int64(1), op.Sequence)
		m := message(op, 9007199254740993)
		_, err = typed.Consume(ctx, m, func(s *map[string]any, c adjust) (journal.Decision, error) {
			*s = map[string]any{"stock": c.Delta}
			return journal.Decision{Outcome: "received"}, nil
		})
		require.ErrorContains(t, err, "round trip")
		snap, err := typed.Snapshot(ctx, "north")
		require.NoError(t, err)
		require.Zero(t, snap.Processed)
		m.Scope = "n\x00"
		_, err = typed.Consume(ctx, m, func(*map[string]any, adjust) (journal.Decision, error) {
			return journal.Decision{Outcome: "unreachable"}, nil
		})
		require.ErrorIs(t, err, journal.ErrMismatch)
		_, err = typed.Lookup(ctx, "id\x00")
		require.ErrorIs(t, err, journal.ErrInvalid)
	})
}
