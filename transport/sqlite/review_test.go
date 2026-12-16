package sqlite

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/stretchr/testify/require"

	"github.com/drblury/protoflow/transport"
)

func TestFindDeadLettersAcrossPages(t *testing.T) {
	tr, err := New(Config{FilePath: ":memory:"}, watermill.NopLogger{})
	require.NoError(t, err)
	defer tr.Close()
	ctx := t.Context()
	const topic = "orders"
	const put = `INSERT INTO dead_letter_queue (uuid,original_topic,payload,metadata,retry_count)
 VALUES (?,?,x'0102',?,3)`
	for i := range 137 {
		metadata := `{"correlation_id":"trace.100"}`
		if i%2 == 0 {
			metadata = `{"pf_correlation_id":"trace.100"}`
		}
		if i >= 124 {
			metadata = `{"correlation_id":"other","pf_correlation_id":"trace.100"}`
		}
		_, err = tr.db.ExecContext(ctx, put, fmt.Sprintf("job-%d", i), topic, metadata)
		require.NoError(t, err)
	}
	_, err = tr.db.ExecContext(ctx, put, "job-0", "other", `{"correlation_id":"trace.100"}`)
	require.NoError(t, err)
	f := transport.DeadLetterFilter{CorrelationID: "trace.100"}
	rows, total, err := tr.FindDeadLetters(ctx, topic, f, 100, 100)
	require.NoError(t, err)
	require.EqualValues(t, 124, total)
	require.Len(t, rows, 24)
	require.Equal(t, "job-0", rows[23].MessageID)
	first := rows[23]
	for _, filter := range []transport.DeadLetterFilter{{ID: first.ID}, {MessageID: first.MessageID}} {
		rows, total, err = tr.FindDeadLetters(ctx, topic, filter, 1, 0)
		require.NoError(t, err)
		require.EqualValues(t, 1, total)
		require.Equal(t, []transport.DeadLetter{first}, rows)
	}
	for _, value := range []string{"TRACE.100", "trace", "%", "trace.10_"} {
		rows, total, err = tr.FindDeadLetters(ctx, topic, transport.DeadLetterFilter{CorrelationID: value}, 1, 0)
		require.NoError(t, err)
		require.Zero(t, total)
		require.Empty(t, rows)
	}
}

func TestReviewedMoveChecksActualRowAtCommit(t *testing.T) {
	tr, err := New(Config{FilePath: ":memory:"}, watermill.NopLogger{})
	require.NoError(t, err)
	defer tr.Close()
	ctx := t.Context()
	// Even a row ID above the JS integer boundary is exact.
	_, err = tr.db.Exec(`INSERT INTO dead_letter_queue (id,uuid,original_topic,payload,metadata,retry_count)
 VALUES (9007199254740993,'original','orders',x'0102','{"correlation_id":"request"}',3)`)
	require.NoError(t, err)
	rows, _, err := tr.ListDeadLetters(ctx, "orders", 1, 0)
	require.NoError(t, err)
	first := rows[0]
	_, err = tr.db.Exec(`UPDATE dead_letter_queue SET uuid='replacement' WHERE id=?`, first.ID)
	require.NoError(t, err)
	for _, revision := range []string{"", strings.Repeat("x", 64), first.Revision("orders")} {
		_, err = tr.ReplayReviewedDeadLetter(ctx, "orders", first.ID, revision)
		require.ErrorIs(t, err, transport.ErrDeadLetterChanged)
		n, err := tr.GetPendingCount("orders")
		require.NoError(t, err)
		require.Zero(t, n)
	}
	rows, _, err = tr.FindDeadLetters(ctx, "orders", transport.DeadLetterFilter{ID: first.ID}, 1, 0)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "replacement", rows[0].MessageID)
	moved, err := tr.ReplayReviewedDeadLetter(ctx, "orders", first.ID, rows[0].Revision("orders"))
	require.NoError(t, err)
	require.Equal(t, rows[0], moved)
}
