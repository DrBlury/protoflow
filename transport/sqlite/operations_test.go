package sqlite

import (
	"context"
	"database/sql"
	"testing"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"
)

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
			var id int64
			require.NoError(t, tr.db.QueryRow("SELECT id FROM messages").Scan(&id))
			_, err = tr.db.Exec(trigger)
			require.NoError(t, err)
			tr.nackMessage(id, "orders")
			pending, err := tr.GetPendingCount("orders")
			require.NoError(t, err)
			require.EqualValues(t, 1, pending)
			count, err := tr.GetDLQCount("orders")
			require.NoError(t, err)
			require.Zero(t, count)
			_, err = tr.db.Exec("DROP TRIGGER broken")
			require.NoError(t, err)
			tr.nackMessage(id, "orders")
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
