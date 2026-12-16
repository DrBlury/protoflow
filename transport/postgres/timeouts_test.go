package postgres

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestTransactionTimeoutValidation(t *testing.T) {
	for _, d := range []time.Duration{-1, time.Nanosecond, 1500 * time.Microsecond, 24*time.Hour + time.Millisecond} {
		require.Error(t, (TransactionTimeouts{Statement: d}).Validate())
		require.Error(t, (TransactionTimeouts{Idle: d}).Validate())
	}
	require.NoError(t, (TransactionTimeouts{Idle: time.Millisecond, Statement: 24 * time.Hour}).Validate())
}

func TestInboxTimeoutsRespectSession(t *testing.T) {
	a, _ := transientQueues(t)
	a.db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	box, err := a.OpenInbox(ctx)
	require.NoError(t, err)
	get := func(q SQL) [2]int {
		var ms [2]int
		err := q.QueryRowContext(ctx, `SELECT
   (extract(epoch from current_setting('statement_timeout')::interval)*1000)::int,
   (extract(epoch from current_setting('idle_in_transaction_session_timeout')::interval)*1000)::int`).Scan(&ms[0], &ms[1])
		require.NoError(t, err)
		return ms
	}
	check := func(expected [2]int) error {
		return box.Transact(ctx, func(ctx context.Context) error {
			tx, ok := Tx(ctx)
			require.True(t, ok)
			require.Equal(t, expected, get(tx))
			return nil
		})
	}
	_, err = a.db.ExecContext(ctx, "SET statement_timeout = '2min'; SET idle_in_transaction_session_timeout = 0")
	require.NoError(t, err)
	require.NoError(t, check([2]int{15000, 15000}))
	require.Equal(t, [2]int{120000, 0}, get(a.db))
	_, err = a.db.ExecContext(ctx, "SET statement_timeout = '2s'; SET idle_in_transaction_session_timeout = '650ms'")
	require.NoError(t, err)
	require.NoError(t, check([2]int{2000, 650}))
	require.Equal(t, [2]int{2000, 650}, get(a.db))
}

func TestInboxRecoversWhileOriginalClientIsStalled(t *testing.T) {
	a, b := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	first, err := a.OpenInboxWithTimeouts(ctx, TransactionTimeouts{Idle: 450 * time.Millisecond})
	require.NoError(t, err)
	second, err := b.OpenInbox(ctx)
	require.NoError(t, err)
	msg := message.NewMessage("frozen", []byte("original"))
	// Start the competing attempt inside the first callback. It cannot enter
	// until the server rolls back the abandoned transaction. A client-side
	// cancellation or an early return would defeat the test.
	takeover := func(ctx context.Context) error {
		return b.PublishContext(ctx, "sales", message.NewMessage("winner", []byte("committed")))
	}
	var recovered bool
	_, err = first.Consume(ctx, "orders", msg, func(stale context.Context) error {
		require.NoError(t, a.PublishContext(stale, "sales", message.NewMessage("stale", []byte("stale"))))
		replayed, err := second.Consume(ctx, "orders", msg, takeover)
		require.NoError(t, err)
		require.False(t, replayed)
		recovered = true
		require.NoError(t, stale.Err())
		return nil // old client tries to commit after takeover
	})
	require.Error(t, err)
	require.True(t, recovered)
	replayed, err := first.Consume(ctx, "orders", msg, func(context.Context) error { return errors.New("already committed") })
	require.NoError(t, err)
	require.True(t, replayed)
	count, err := a.GetPendingCount("sales")
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
}

func TestInboxStatementTimeoutRollsBack(t *testing.T) {
	a, _ := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	box, err := a.OpenInboxWithTimeouts(ctx, TransactionTimeouts{Statement: 120 * time.Millisecond})
	require.NoError(t, err)
	msg := message.NewMessage("slow", []byte("job"))
	_, err = box.Consume(ctx, "orders", msg, func(ctx context.Context) error {
		tx, _ := Tx(ctx)
		_, err := tx.ExecContext(ctx, "SELECT pg_sleep(3)")
		return err
	})
	var pgErr *pq.Error
	require.ErrorAs(t, err, &pgErr)
	require.Equal(t, pq.ErrorCode("57014"), pgErr.Code)
	require.NoError(t, ctx.Err())
	replayed, err := box.Consume(ctx, "orders", msg, func(context.Context) error { return nil })
	require.NoError(t, err)
	require.False(t, replayed)
}

func TestTimeoutBeginWriteRejectsInvalidLimitsBeforeUse(t *testing.T) {
	_, err := (TransactionTimeouts{Idle: -1}).BeginWrite(t.Context(), nil, sql.LevelReadCommitted)
	require.Error(t, err)
}
