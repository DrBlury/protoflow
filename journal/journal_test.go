package journal_test

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drblury/protoflow"
	"github.com/drblury/protoflow/journal"
	_ "github.com/lib/pq"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

type adjust struct {
	Delta   int64  `json:"delta"`
	Private string `json:"-"`
}
type stock struct {
	Units int64 `json:"units"`
}
type event = journal.Message[adjust]

func withDatabase(t *testing.T, run func(*testing.T, *sql.DB, journal.Config)) {
	t.Helper()
	for _, dialect := range []journal.Dialect{journal.SQLite, journal.Postgres} {
		t.Run(string(dialect), func(t *testing.T) {
			driver, dsn := "sqlite3", filepath.Join(t.TempDir(), "commands.sqlite")+"?_busy_timeout=10000&_journal_mode=WAL&_foreign_keys=on"
			if dialect == journal.Postgres {
				driver, dsn = "postgres", os.Getenv("PROTOFLOW_TEST_POSTGRES_URL")
				if dsn == "" {
					t.Skip("use scripts/test-brokers.sh for the disposable PostgreSQL test")
				}
			}
			db, err := sql.Open(driver, dsn)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			db.SetMaxOpenConns(8)
			cfg := journal.Config{Dialect: dialect, Topic: "stock." + protoflow.NewEventID(), RetryAfter: 70 * time.Millisecond}
			run(t, db, cfg)
		})
	}
}

func apply(s *stock, c adjust) (journal.Decision, error) {
	if c.Private != "" {
		return journal.Decision{}, errors.New("data outside the admitted payload")
	}
	s.Units += c.Delta
	if s.Units < 0 {
		return journal.Decision{Rejection: "insufficient stock"}, nil
	}
	return journal.Decision{Outcome: "adjusted"}, nil
}

func message(op journal.Operation, delta int64) event {
	return event{ID: op.ID, Scope: op.Scope, Sequence: op.Sequence, Command: adjust{Delta: delta}}
}

func TestAdmissionAndOrdering(t *testing.T) {
	withDatabase(t, func(t *testing.T, db *sql.DB, cfg journal.Config) {
		ctx := t.Context()
		j, err := journal.Open[adjust, stock](ctx, db, cfg)
		require.NoError(t, err)
		_, err = j.Snapshot(ctx, "A")
		require.ErrorIs(t, err, sql.ErrNoRows)
		_, err = j.Lookup(ctx, "missing")
		require.ErrorIs(t, err, sql.ErrNoRows)
		a, replay, err := j.Submit(protoflow.ContextWithCorrelationID(ctx, "req-1"), "A", "first", adjust{Delta: 12})
		require.NoError(t, err)
		require.False(t, replay)
		require.Equal(t, journal.Pending, a.State)
		again, replay, err := j.Submit(protoflow.ContextWithCorrelationID(ctx, "req-2"), "A", "first", adjust{Delta: 12})
		require.NoError(t, err)
		require.True(t, replay)
		require.Equal(t, a, again)
		require.Equal(t, "req-1", again.CorrelationID)
		_, _, err = j.Submit(ctx, "A", "first", adjust{Delta: 2})
		require.ErrorIs(t, err, journal.ErrConflict)
		other, replay, err := j.Submit(ctx, "B", "first", adjust{Delta: 2})
		require.NoError(t, err)
		require.False(t, replay)
		require.NotEqual(t, other.ID, a.ID)
		require.NotEmpty(t, other.CorrelationID)
		cfg.Topic += ".more"
		second, err := journal.Open[adjust, stock](ctx, db, cfg)
		require.NoError(t, err)
		_, err = second.Lookup(ctx, a.ID)
		require.ErrorIs(t, err, sql.ErrNoRows)
		b, _, err := j.Submit(ctx, "A", "second", adjust{Delta: -13})
		require.NoError(t, err)
		require.Equal(t, int64(2), b.Sequence)
		_, err = j.Consume(ctx, message(b, -13), apply)
		require.ErrorIs(t, err, journal.ErrOutOfOrder)
		for _, wrong := range []event{message(a, -1), {ID: a.ID, Scope: "B", Sequence: a.Sequence, Command: adjust{Delta: 12}}, {ID: a.ID, Scope: "A", Sequence: 2, Command: adjust{Delta: 12}}, {ID: "unknown", Scope: "A"}, {Scope: "other"}} {
			_, err = j.Consume(ctx, wrong, apply)
			require.ErrorIs(t, err, journal.ErrMismatch)
		}
		temporary := errors.New("retry")
		_, err = j.Consume(ctx, message(a, 12), func(s *stock, _ adjust) (journal.Decision, error) {
			s.Units = 100
			return journal.Decision{}, temporary
		})
		require.ErrorIs(t, err, temporary)
		for _, d := range []journal.Decision{{}, {Outcome: "yes", Rejection: "no"}} {
			_, err = j.Consume(ctx, message(a, 12), func(*stock, adjust) (journal.Decision, error) { return d, nil })
			require.Error(t, err)
		}
		m := message(a, 12)
		m.Command.Private = "must be ignored"
		done, err := j.Consume(ctx, m, apply)
		require.NoError(t, err)
		require.Equal(t, journal.Applied, done.State)
		refused, err := j.Consume(ctx, message(b, -13), apply)
		require.NoError(t, err)
		require.Equal(t, journal.Rejected, refused.State)
		require.Equal(t, "insufficient stock", refused.Reason)
		saved, err := j.Snapshot(ctx, "A")
		require.NoError(t, err)
		require.Equal(t, journal.Snapshot[stock]{Accepted: 2, Processed: 2, Data: stock{12}}, saved)
		page, err := j.History(ctx, "A", 1, 100)
		require.NoError(t, err)
		require.Equal(t, []journal.Operation{refused}, page)
		for _, n := range []int{0, 101} {
			_, err = j.History(ctx, "A", 0, n)
			require.Error(t, err)
		}
	})
}

func TestCompetingSubmittersAndConsumers(t *testing.T) {
	withDatabase(t, func(t *testing.T, db *sql.DB, cfg journal.Config) {
		ctx := t.Context()
		j, err := journal.Open[adjust, stock](ctx, db, cfg)
		require.NoError(t, err)
		const count = 20
		var wg sync.WaitGroup
		var admitted, decisions atomic.Int32
		result := make(chan error, count)
		for i := range count {
			wg.Go(func() {
				op, replay, err := j.Submit(ctx, "north", "lot-1", adjust{Delta: 10})
				if err == nil {
					if !replay {
						admitted.Add(1)
					}
					var receipt journal.Operation
					receipt, err = j.Consume(ctx, message(op, 10), func(s *stock, c adjust) (journal.Decision, error) {
						decisions.Add(1)
						return apply(s, c)
					})
					if err == nil && (receipt.ID != op.ID || receipt.State != journal.Applied) {
						err = fmt.Errorf("consumer %d got a different result", i)
					}
				}
				result <- err
			})
		}
		wg.Wait()
		for range count {
			require.NoError(t, <-result)
		}
		require.Equal(t, int32(1), admitted.Load())
		require.Equal(t, int32(1), decisions.Load())
		for i := range count {
			wg.Go(func() {
				_, _, err := j.Submit(ctx, "north", fmt.Sprintf("hold-%d", i), adjust{Delta: -1})
				result <- err
			})
		}
		wg.Wait()
		for range count {
			require.NoError(t, <-result)
		}
		ops, err := j.History(ctx, "north", 1, 100)
		require.NoError(t, err)
		require.Len(t, ops, count)
		for i, op := range ops {
			require.Equal(t, int64(i+2), op.Sequence)
			end, err := j.Consume(ctx, message(op, -1), apply)
			require.NoError(t, err)
			if i < 10 {
				require.Equal(t, journal.Applied, end.State)
			} else {
				require.Equal(t, journal.Rejected, end.State)
			}
		}
		saved, err := j.Snapshot(ctx, "north")
		require.NoError(t, err)
		require.Equal(t, journal.Snapshot[stock]{Accepted: 21, Processed: 21}, saved)
	})
}

func TestInvalidInput(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	ctx := t.Context()
	for _, cfg := range []journal.Config{{}, {Dialect: journal.SQLite}, {Dialect: journal.SQLite, Topic: "a..b"}, {Dialect: journal.SQLite, Topic: "ok", RetryAfter: -time.Second}} {
		_, err = journal.Open[adjust, stock](ctx, db, cfg)
		require.Error(t, err)
	}
	j, err := journal.Open[adjust, stock](ctx, db, journal.Config{Dialect: journal.SQLite, Topic: "test"})
	require.NoError(t, err)
	for _, bad := range []string{"", "..", "%2f", "é", "a/b", "a\n"} {
		_, _, err = j.Submit(ctx, bad, "key", adjust{})
		require.ErrorIs(t, err, journal.ErrInvalid)
		_, _, err = j.Submit(ctx, "scope", bad, adjust{})
		require.ErrorIs(t, err, journal.ErrInvalid)
	}
	require.Error(t, j.Run(ctx, nil))
	_, err = j.Consume(ctx, event{}, nil)
	require.Error(t, err)
}

func TestCompatibleCommandUpgrade(t *testing.T) {
	type original struct {
		Ref  int64
		SKUs []string
	}
	type updated struct {
		SKUs []string
		Ref  int64
	}
	withDatabase(t, func(t *testing.T, db *sql.DB, cfg journal.Config) {
		ctx := t.Context()
		before, err := journal.Open[original, stock](ctx, db, cfg)
		require.NoError(t, err)
		const ref = 9007199254740993
		op, _, err := before.Submit(ctx, "hub", "token", original{ref, []string{"A", "B"}})
		require.NoError(t, err)
		after, err := journal.Open[updated, stock](ctx, db, cfg)
		require.NoError(t, err)
		current := updated{[]string{"A", "B"}, ref}
		replay, seen, err := after.Submit(ctx, "hub", "token", current)
		require.NoError(t, err)
		require.True(t, seen)
		require.Equal(t, op, replay)
		for _, wrong := range []updated{{[]string{"A", "B"}, ref - 1}, {[]string{"B", "A"}, ref}} {
			_, _, err = after.Submit(ctx, "hub", "token", wrong)
			require.ErrorIs(t, err, journal.ErrConflict)
		}
		decision, err := after.Consume(ctx, journal.Message[updated]{ID: op.ID, Scope: op.Scope, Sequence: op.Sequence, Command: current}, func(_ *stock, c updated) (journal.Decision, error) {
			require.Equal(t, current, c)
			return journal.Decision{Outcome: "checked"}, nil
		})
		require.NoError(t, err)
		require.Equal(t, "checked", decision.Outcome)
	})
}
