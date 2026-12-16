package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"
)

func TestRetentionAndMigrationGuards(t *testing.T) {
	q, _ := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	name := q.config.SchemaName
	require.NoError(t, VerifySchema(ctx, q.db, name))
	i, err := q.OpenInbox(ctx)
	require.NoError(t, err)
	_, _, err = i.Request(ctx, "commands", "k", []byte("body"), func(context.Context) ([]byte, error) { return []byte("receipt"), nil })
	require.NoError(t, err)
	m := message.NewMessage("known", []byte("payload"))
	_, err = i.Consume(ctx, "orders", m, func(context.Context) error { return nil })
	require.NoError(t, err)
	require.NoError(t, q.Publish("orders", m, message.NewMessage("other", []byte("body"))))
	claim, _, err := q.fetchAndLockMessage(ctx, "orders")
	require.NoError(t, err)
	require.NoError(t, q.moveToDLQ(ctx, claim))
	snapshot := func() RetentionPreview {
		info, err := PreviewRetention(ctx, q.db, name, time.Now().Add(time.Hour))
		require.NoError(t, err)
		info.Before = time.Time{}
		return info
	}
	require.Equal(t, RetentionPreview{Inbox: 2, OlderRequests: 1, OlderDeliveries: 1, DeadLetters: 1, Pending: 1}, snapshot())
	require.Equal(t, snapshot(), snapshot())
	_, replay, err := i.Request(ctx, "commands", "k", []byte("body"), func(context.Context) ([]byte, error) { t.Fatal("expired a request"); return nil, nil })
	require.NoError(t, err)
	require.True(t, replay)
	tx, err := q.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	require.NoError(t, err)
	require.ErrorContains(t, MigrateTx(ctx, tx, name), "READ COMMITTED")
	require.NoError(t, tx.Rollback())
	// #nosec G201 -- ephemeral schema generated from random characters only.
	_, err = q.db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s.inbox DROP CONSTRAINT inbox_pkey", name))
	require.NoError(t, err)
	require.ErrorContains(t, VerifySchema(ctx, q.db, name), "missing unique key")
	require.ErrorContains(t, Migrate(ctx, q.db, name), "missing unique key")
	// #nosec G201 -- ephemeral schema generated from random characters only.
	_, err = q.db.ExecContext(ctx, fmt.Sprintf("DROP TABLE %s.inbox", name))
	require.NoError(t, err)
	require.ErrorContains(t, VerifySchema(ctx, q.db, name), "missing permanent table")
}
