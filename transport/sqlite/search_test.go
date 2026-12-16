package sqlite

import (
	"context"
	"testing"

	"github.com/drblury/protoflow/transport"
	"github.com/stretchr/testify/require"
)

func TestSearchAcrossSubscribedTopics(t *testing.T) {
	tr := newTestTransport(t)
	defer tr.Close()
	var scoped transport.DLQSearch = tr
	ctx := t.Context()
	const stock = "stock.reserve"
	const audit = "audit, John's"
	const request = "Web+%7B/1?=A_"
	topics := []string{stock, audit, "empty", stock}
	insert := func(topic, id, metadata string) int64 {
		result, err := tr.db.ExecContext(ctx, `INSERT INTO dead_letter_queue(uuid,original_topic,payload,metadata,retry_count)
       VALUES(?,?,'unavailable',?,0)`, id, topic, metadata)
		require.NoError(t, err)
		n, err := result.LastInsertId()
		require.NoError(t, err)
		return n
	}
	const meta = `{"correlation_id":"Web+%7B/1?=A_"}`
	row := insert(stock, "w-1", meta)
	insert(stock, "w-2", `{"pf_correlation_id":"Web+%7B/1?=A_"}`)
	insert(audit, "w-3", `{"correlation_id":"","pf_correlation_id":"Web+%7B/1?=A_"}`)
	insert(stock, "w-4", `{"correlation_id":"web+%7B/1?=A_","pf_correlation_id":"Web+%7B/1?=A_"}`)
	insert(stock, "w-5", "malformed")
	insert("unrelated.queue", "w-6", meta)
	both := transport.DeadLetterFilter{CorrelationID: request}
	for _, tc := range []struct {
		f        transport.DeadLetterFilter
		expected map[string]int64
	}{
		{transport.DeadLetterFilter{}, map[string]int64{stock: 4, audit: 1}},
		{both, map[string]int64{stock: 2, audit: 1}},
		{transport.DeadLetterFilter{MessageID: "w-3"}, map[string]int64{audit: 1}},
		{transport.DeadLetterFilter{ID: row}, map[string]int64{stock: 1}},
		{transport.DeadLetterFilter{MessageID: "w-6"}, map[string]int64{}},
		{transport.DeadLetterFilter{CorrelationID: "%"}, map[string]int64{}},
	} {
		counts, err := scoped.CountMatchingDeadLetters(ctx, topics, tc.f)
		require.NoError(t, err)
		require.Equal(t, tc.expected, counts)
		for _, topic := range topics {
			_, total, err := tr.FindDeadLetters(ctx, topic, tc.f, 1, 0)
			require.NoError(t, err)
			require.Equal(t, counts[topic], total)
		}
	}
	none, err := scoped.CountMatchingDeadLetters(ctx, nil, both)
	require.NoError(t, err)
	require.Empty(t, none)
	invalid := transport.DeadLetterFilter{CorrelationID: request, MessageID: "w-1"}
	_, err = scoped.CountMatchingDeadLetters(ctx, topics, invalid)
	require.Error(t, err)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = scoped.CountMatchingDeadLetters(canceled, topics, both)
	require.ErrorIs(t, err, context.Canceled)
}
