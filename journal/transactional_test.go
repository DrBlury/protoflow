package journal_test

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/drblury/protoflow"
	"github.com/drblury/protoflow/journal"
	"github.com/drblury/protoflow/transport/postgres"
	"github.com/stretchr/testify/require"
)

func TestJournalAdmissionTimeout(t *testing.T) {
	withDatabase(t, func(t *testing.T, db *sql.DB, cfg journal.Config) {
		cfg.PostgresTimeouts.Statement = 120 * time.Millisecond
		_, err := journal.Open[adjust, stock](t.Context(), db, cfg)
		require.ErrorContains(t, err, "PostgresTimeouts")
		if cfg.Dialect != journal.Postgres {
			return
		}
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		defer cancel()
		cfg.PostgresTransactions = true
		cfg.RetryAfter = 0
		j, err := journal.Open[adjust, stock](ctx, db, cfg)
		require.NoError(t, err)
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		_, err = tx.ExecContext(ctx, "LOCK TABLE protoflow_commands IN ACCESS EXCLUSIVE MODE")
		require.NoError(t, err)
		_, _, err = j.Submit(ctx, "hub", "original", adjust{Delta: 4})
		require.ErrorContains(t, err, "statement timeout")
		require.NoError(t, ctx.Err())
		require.NoError(t, tx.Rollback())
		op, again, err := j.Submit(ctx, "hub", "original", adjust{Delta: 4})
		require.NoError(t, err)
		require.False(t, again)
		require.Equal(t, int64(1), op.Sequence)
	})
}

func TestJournalReadOnlySession(t *testing.T) {
	withDatabase(t, func(t *testing.T, db *sql.DB, cfg journal.Config) {
		if cfg.Dialect != journal.Postgres {
			return
		}
		db.SetMaxOpenConns(1)
		ctx := t.Context()
		j, err := journal.Open[adjust, stock](ctx, db, cfg)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, "SET default_transaction_read_only = on")
		require.NoError(t, err)
		_, _, err = j.Submit(ctx, "hub", "original", adjust{Delta: 4})
		require.ErrorIs(t, err, postgres.ErrReadOnly)
		_, err = db.ExecContext(ctx, "RESET default_transaction_read_only")
		require.NoError(t, err)
		op, again, err := j.Submit(ctx, "hub", "original", adjust{Delta: 4})
		require.NoError(t, err)
		require.False(t, again)
		require.Equal(t, int64(1), op.Sequence)
	})
}

// Two API relays, no workers. The original implementation published yet
// another copy on every lease expiration, even while the first was queued.
func TestTransactionalJournal(t *testing.T) {
	withDatabase(t, func(t *testing.T, db *sql.DB, cfg journal.Config) {
		cfg.PostgresTransactions = true
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		_, err := journal.Open[adjust, stock](ctx, db, cfg)
		require.ErrorContains(t, err, "RetryAfter")
		cfg.RetryAfter = 0
		j, err := journal.Open[adjust, stock](ctx, db, cfg)
		if cfg.Dialect == journal.SQLite {
			require.ErrorContains(t, err, "PostgreSQL")
			return
		}
		require.NoError(t, err)
		require.ErrorContains(t, j.Run(ctx, &publisher{}), "transactional")
		config := &protoflow.Config{PubSubSystem: "postgres", PostgresURL: os.Getenv("PROTOFLOW_TEST_POSTGRES_URL"), PostgresMaxOpenConns: 3}
		log := protoflow.NewSlogServiceLogger(slog.New(slog.DiscardHandler))
		svc, err := protoflow.TryNewService(config, log, ctx, protoflow.ServiceDependencies{PostgresTransactions: true, PublishOnly: true})
		require.NoError(t, err)
		require.True(t, svc.PostgresTransactionsEnabled())
		defer svc.Stop()
		require.NoError(t, protoflow.RegisterJSONHandler(svc, protoflow.JSONHandlerRegistration[*event, *struct{}]{
			Name: "relay", ConsumeQueue: cfg.Topic,
			Handler: func(context.Context, protoflow.JSONMessageContext[*event]) ([]protoflow.JSONMessageOutput[*struct{}], error) {
				return nil, errors.New("publishing replica received a command")
			},
		}))
		done := make(chan error, 1)
		go func() { done <- svc.StartContext(ctx) }()
		require.NoError(t, svc.WaitReady(ctx))
		defer func() {
			svc.Stop()
			if err := <-done; !errors.Is(err, context.Canceled) {
				require.NoError(t, err)
			}
		}()

		one, _, err := j.Submit(ctx, "hub", "batch-1", adjust{Delta: 7})
		require.NoError(t, err)
		two, _, err := j.Submit(ctx, "hub", "batch-2", adjust{Delta: 2})
		require.NoError(t, err)
		msg := message(one, 7)
		_, err = j.Consume(ctx, msg, apply)
		require.ErrorContains(t, err, "transaction")

		// Deliberately break decoding after the journal claims the row.
		// The marker and attempts must roll back together.
		ready := make(chan error, 1)
		cfg.OnError = func(err error) {
			select {
			case ready <- err:
			default:
			}
		}
		other, err := journal.Open[adjust, stock](ctx, db, cfg)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, "UPDATE protoflow_commands SET payload='malformed',retry_ms=7999999999999 WHERE id=$1", one.ID)
		require.NoError(t, err)
		run, stop := context.WithCancel(ctx)
		defer stop()
		relays := make(chan error, 2)
		go func() { relays <- other.Run(run, svc) }()
		select {
		case err = <-ready:
			require.ErrorContains(t, err, "decode command")
		case <-ctx.Done():
			t.Fatal("relay never attempted invalid row")
		}
		persisted, err := j.Lookup(ctx, one.ID)
		require.NoError(t, err)
		require.Zero(t, persisted.Attempts)
		_, err = db.ExecContext(ctx, `UPDATE protoflow_commands SET payload='{"delta":7}' WHERE id=$1`, one.ID)
		require.NoError(t, err)
		go func() { relays <- j.Run(run, svc) }()
		count := func(want int) bool {
			var actual int
			return db.QueryRowContext(ctx, "SELECT count(*) FROM protoflow.messages WHERE topic=$1", cfg.Topic).Scan(&actual) == nil && actual == want
		}
		require.Eventually(t, func() bool { return count(1) }, 3*time.Second, 20*time.Millisecond)
		require.Never(t, func() bool { return !count(1) }, 600*time.Millisecond, 50*time.Millisecond)
		persisted, err = j.Lookup(ctx, one.ID)
		require.NoError(t, err)
		require.EqualValues(t, 1, persisted.Attempts)
		var next int64
		require.NoError(t, db.QueryRowContext(ctx, "SELECT retry_ms FROM protoflow_commands WHERE id=$1", one.ID).Scan(&next))
		require.Greater(t, next, time.Now().Add(365*24*time.Hour).UnixMilli())
		second, err := j.Lookup(ctx, two.ID)
		require.NoError(t, err)
		require.Zero(t, second.Attempts)

		// A later failure in the handler must roll back the scope and decision,
		// then a clean retry can progress the next command in the same scope.
		failure := errors.New("downstream insert failed")
		err = svc.PostgresTransaction(ctx, func(tx context.Context) error {
			require.ErrorContains(t, svc.PostgresTransaction(tx, func(context.Context) error { return nil }), "nested")
			op, err := j.Consume(tx, msg, apply)
			require.NoError(t, err)
			require.Equal(t, journal.Applied, op.State)
			return failure
		})
		require.ErrorIs(t, err, failure)
		state, err := j.Snapshot(ctx, "hub")
		require.NoError(t, err)
		require.Zero(t, state.Processed)
		require.Zero(t, state.Data.Units)
		require.True(t, count(1))
		for range 2 {
			require.NoError(t, svc.PostgresTransaction(ctx, func(tx context.Context) error {
				_, err := j.Consume(tx, msg, apply)
				return err
			}))
		}
		require.Eventually(t, func() bool { return count(2) }, 3*time.Second, 20*time.Millisecond)
		stop()
		for range 2 {
			require.ErrorIs(t, <-relays, context.Canceled)
		}
		state, err = j.Snapshot(ctx, "hub")
		require.NoError(t, err)
		require.EqualValues(t, 1, state.Processed)
		require.EqualValues(t, 7, state.Data.Units)
		_, err = db.ExecContext(ctx, "DELETE FROM protoflow.messages WHERE topic=$1", cfg.Topic)
		require.NoError(t, err)
	})
}

func TestSuppressedJournalWrite(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	j, err := journal.Open[adjust, stock](ctx, db, journal.Config{Dialect: journal.SQLite, Topic: "write.check"})
	require.NoError(t, err)
	exec := func(query string) { t.Helper(); _, err := db.ExecContext(ctx, query); require.NoError(t, err) }
	exec("CREATE TRIGGER skip BEFORE INSERT ON protoflow_commands BEGIN SELECT RAISE(IGNORE); END")
	_, _, err = j.Submit(ctx, "hub", "first", adjust{Delta: 4})
	require.Error(t, err)
	exec("DROP TRIGGER skip")
	op, _, err := j.Submit(ctx, "hub", "first", adjust{Delta: 4})
	require.NoError(t, err)
	require.EqualValues(t, 1, op.Sequence)
	for _, table := range []string{"protoflow_commands", "protoflow_command_scopes"} {
		exec("CREATE TRIGGER skip BEFORE UPDATE ON " + table + " BEGIN SELECT RAISE(IGNORE); END")
		_, err = j.Consume(ctx, message(op, 4), apply)
		require.Error(t, err)
		state, err := j.Snapshot(ctx, "hub")
		require.NoError(t, err)
		require.Zero(t, state.Processed)
		require.Zero(t, state.Data.Units)
		exec("DROP TRIGGER skip")
	}
	_, err = j.Consume(ctx, message(op, 4), apply)
	require.NoError(t, err)
}
