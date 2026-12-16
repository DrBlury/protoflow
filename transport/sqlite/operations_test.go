package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"

	"github.com/drblury/protoflow/transport/internal/lease"
)

func TestExpiredWorkerCannotSettleReclaimedMessage(t *testing.T) {
	ctx := t.Context()
	cfg := Config{FilePath: filepath.Join(t.TempDir(), "jobs.db")}
	a, err := New(cfg, watermill.NopLogger{})
	require.NoError(t, err)
	defer a.Close()
	b, err := New(cfg, watermill.NopLogger{})
	require.NoError(t, err)
	defer b.Close()
	require.NoError(t, a.Publish("jobs", message.NewMessage("one", []byte("job"))))
	first, _, err := a.fetchAndLockMessage(ctx, "jobs")
	require.NoError(t, err)
	// Simulate the worker being paused past expiry. Retain its old handle.
	_, err = a.db.ExecContext(ctx, "UPDATE messages SET locked_until = ? WHERE id = ?", time.Now().UTC().Add(-time.Minute), first.ID)
	require.NoError(t, err)
	second, _, err := b.fetchAndLockMessage(ctx, "jobs")
	require.NoError(t, err)
	require.Equal(t, first.ID, second.ID)
	require.NotEqual(t, first.Until, second.Until)
	_, err = a.renew(ctx, first)
	require.ErrorIs(t, err, sql.ErrNoRows)
	for _, outcome := range []lease.Result{lease.Release, lease.Ack, lease.Nack} {
		require.ErrorIs(t, a.finish(ctx, first, outcome), sql.ErrNoRows)
	}
	a.config.MaxRetries = 1
	require.ErrorIs(t, a.finish(ctx, first, lease.Nack), sql.ErrNoRows)
	second.Until, err = b.renew(ctx, second)
	require.NoError(t, err)
	require.NoError(t, b.finish(ctx, second, lease.Ack))
	count, err := b.GetDLQCount("jobs")
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestFailedNackLeavesExactlyOneSource(t *testing.T) {
	for name, trigger := range map[string]string{
		"failed insert":  `CREATE TRIGGER broken BEFORE INSERT ON dead_letter_queue BEGIN SELECT RAISE(ABORT,'insert'); END`,
		"ignored insert": `CREATE TRIGGER broken BEFORE INSERT ON dead_letter_queue BEGIN SELECT RAISE(IGNORE); END`,
		"failed delete":  `CREATE TRIGGER broken BEFORE DELETE ON messages BEGIN SELECT RAISE(ABORT,'delete'); END`,
		"ignored delete": `CREATE TRIGGER broken BEFORE DELETE ON messages BEGIN SELECT RAISE(IGNORE); END`,
	} {
		t.Run(name, func(t *testing.T) {
			tr, err := New(Config{FilePath: ":memory:"}, watermill.NopLogger{})
			require.NoError(t, err)
			defer tr.Close()
			require.NoError(t, tr.Publish("orders", message.NewMessage("original", []byte("one"))))
			claim, _, err := tr.fetchAndLockMessage(t.Context(), "orders")
			require.NoError(t, err)
			_, err = tr.db.Exec(trigger)
			require.NoError(t, err)
			require.Error(t, tr.finish(t.Context(), claim, lease.Nack))
			pending, err := tr.GetPendingCount("orders")
			require.NoError(t, err)
			require.EqualValues(t, 1, pending)
			count, err := tr.GetDLQCount("orders")
			require.NoError(t, err)
			require.Zero(t, count)
			_, err = tr.db.Exec("DROP TRIGGER broken")
			require.NoError(t, err)
			require.NoError(t, tr.finish(t.Context(), claim, lease.Nack))
			count, err = tr.GetDLQCount("orders")
			require.NoError(t, err)
			require.EqualValues(t, 1, count)
		})
	}
}

func TestScopedReplayRollsBackOnFailure(t *testing.T) {
	tr, err := New(Config{FilePath: ":memory:"}, watermill.NopLogger{})
	require.NoError(t, err)
	defer tr.Close()
	_, err = tr.db.Exec(`INSERT INTO dead_letter_queue (uuid,original_topic,payload,metadata,retry_count)
	VALUES ('original','orders',x'0102','{"pf_correlation_id":"request","private":"hidden"}',5),
	('second','orders',x'0304',NULL,4),
	('third','other',x'0506','{}',0)`)
	require.NoError(t, err)
	ctx := t.Context()
	rows, total, err := tr.ListDeadLetters(ctx, "orders", 1, 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, total)
	require.Len(t, rows, 1)
	entry := rows[0]
	require.Equal(t, "request", entry.CorrelationID)
	require.Equal(t, "original", entry.MessageID)
	require.Equal(t, 5, entry.RetryCount)
	require.False(t, entry.FailedAt.IsZero())
	rows, total, err = tr.ListDeadLetters(ctx, "orders", 1, 2)
	require.NoError(t, err)
	require.EqualValues(t, 2, total)
	require.NotNil(t, rows)
	require.Empty(t, rows)
	_, _, err = tr.ListDeadLetters(ctx, "orders", 101, 0)
	require.Error(t, err)
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	_, err = tr.ReplayDeadLetter(stopped, "orders", entry.ID)
	require.ErrorIs(t, err, context.Canceled)
	_, err = tr.ReplayDeadLetter(ctx, "other", entry.ID)
	require.ErrorIs(t, err, sql.ErrNoRows)
	_, err = tr.db.Exec(`CREATE TRIGGER broken BEFORE DELETE ON dead_letter_queue BEGIN SELECT RAISE(ABORT,'blocked'); END`)
	require.NoError(t, err)
	_, err = tr.ReplayDeadLetter(ctx, "orders", entry.ID)
	require.Error(t, err)
	_, err = tr.db.Exec("DROP TRIGGER broken")
	require.NoError(t, err)
	pending, err := tr.GetPendingCount("orders")
	require.NoError(t, err)
	require.Zero(t, pending)
	replayed, err := tr.ReplayDeadLetter(ctx, "orders", entry.ID)
	require.NoError(t, err)
	require.Equal(t, entry, replayed)
	_, err = tr.ReplayDeadLetter(ctx, "orders", entry.ID)
	require.ErrorIs(t, err, sql.ErrNoRows)
	var payload []byte
	var metadata string
	var attempts int
	require.NoError(t, tr.db.QueryRow(`SELECT payload,metadata,retry_count FROM messages WHERE uuid='original'`).Scan(&payload, &metadata, &attempts))
	require.Equal(t, []byte{1, 2}, payload)
	require.JSONEq(t, `{"pf_correlation_id":"request","private":"hidden"}`, metadata)
	require.Zero(t, attempts)
}

func TestScopedQueueCountsAndMissingLegacyReplay(t *testing.T) {
	tr := newTestTransport(t)
	defer tr.Close()
	ctx := t.Context()
	insert := func(topic, id string) int64 {
		res, err := tr.db.ExecContext(ctx, `INSERT INTO dead_letter_queue(uuid, original_topic,payload,metadata,retry_count)
			VALUES (?, ?, 'private', '{}', 0)`, id, topic)
		require.NoError(t, err)
		n, err := res.LastInsertId()
		require.NoError(t, err)
		return n
	}
	const quoted = "shop, floor's orders"
	id := insert(quoted, "one")
	insert(quoted, "two")
	insert("private.jobs", "private")
	for _, topics := range [][]string{nil, {}, {"jobs"}, {"shop", "floor's orders"}} {
		counts, err := tr.DeadLetterCounts(ctx, topics)
		require.NoError(t, err)
		require.Empty(t, counts)
	}
	counts, err := tr.DeadLetterCounts(ctx, []string{quoted, quoted})
	require.NoError(t, err)
	require.Equal(t, map[string]int64{quoted: 2}, counts)
	require.NoError(t, tr.ReplayDLQMessage(id))
	require.ErrorIs(t, tr.ReplayDLQMessage(id), sql.ErrNoRows)
	counts, err = tr.DeadLetterCounts(ctx, []string{quoted})
	require.NoError(t, err)
	require.Equal(t, map[string]int64{quoted: 1}, counts)
}
