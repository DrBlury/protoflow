package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/drblury/protoflow/transport/internal/lease"
)

// Compare the inserted availability to the start of the actual INSERT,
// independent of host clock skew, network latency or scheduler delays.
func checkPostgresSchedule(t *testing.T, db *sql.DB, quoted string, a *Transport) {
	t.Helper()
	_, err := db.Exec("ALTER TABLE " + quoted + ".messages ADD COLUMN observed_at TIMESTAMPTZ DEFAULT statement_timestamp()")
	require.NoError(t, err)
	topic := "delays." + rand.Text()
	now := message.NewMessage(rand.Text(), []byte("clock"))
	later := message.NewMessage(rand.Text(), []byte("clock"))
	later.Metadata.Set("protoflow_delay", "2.250000001s")
	require.NoError(t, a.Publish(topic, now, later))
	for id, want := range map[string]int64{now.UUID: 0, later.UUID: 2_250_001} {
		var got int64
		err = db.QueryRow("SELECT (EXTRACT(EPOCH FROM (available_at-observed_at))*1000000)::bigint FROM "+quoted+".messages WHERE uuid=$1", id).Scan(&got)
		require.NoError(t, err)
		require.Equal(t, want, got, "delay from PostgreSQL clock in microseconds")
	}
}

func TestPostgresLease(t *testing.T) {
	url := os.Getenv("PROTOFLOW_TEST_POSTGRES_URL")
	if url == "" {
		t.Skip("use scripts/test-brokers.sh for disposable PostgreSQL")
	}
	// Only install the failure trigger in a fresh schema we created. Other
	// packages can be exercising the default queue in the same database.
	admin, err := sql.Open("postgres", url)
	require.NoError(t, err)
	defer admin.Close()
	schema := "lease_" + strings.ToLower(rand.Text())
	quoted := pq.QuoteIdentifier(schema)
	_, err = admin.Exec("CREATE SCHEMA " + quoted)
	require.NoError(t, err)
	defer func() {
		_, err := admin.Exec("DROP SCHEMA " + quoted + " CASCADE")
		require.NoError(t, err)
	}()
	cfg := Config{ConnectionString: url, SchemaName: schema, LockTimeout: 900 * time.Millisecond, PollInterval: 30 * time.Millisecond}
	a, err := New(cfg, watermill.NopLogger{})
	require.NoError(t, err)
	defer a.Close()
	b, err := New(cfg, watermill.NopLogger{})
	require.NoError(t, err)
	defer b.Close()
	checkPostgresSchedule(t, admin, quoted, a)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	topic := "lease." + rand.Text()
	require.NoError(t, a.Publish(topic, message.NewMessage(rand.Text(), []byte("job"))))

	// A paused poller misses all renewals. The second connection takes
	// over only after real expiration on the database clock.
	first, _, err := a.fetchAndLockMessage(ctx, topic)
	require.NoError(t, err)
	var second lease.Claim
	require.Eventually(t, func() bool {
		second, _, err = b.fetchAndLockMessage(ctx, topic)
		return err == nil
	}, 4*time.Second, 50*time.Millisecond)
	require.Equal(t, first.ID, second.ID)
	require.True(t, second.Until.After(first.Until))
	_, err = a.renew(ctx, first)
	require.ErrorIs(t, err, sql.ErrNoRows)
	for _, outcome := range []lease.Result{lease.Release, lease.Ack, lease.Nack} {
		require.ErrorIs(t, a.finish(ctx, first, outcome), sql.ErrNoRows)
	}
	first.RetryCount = a.config.MaxRetries
	require.ErrorIs(t, a.finish(ctx, first, lease.Nack), sql.ErrNoRows)
	second.Until, err = b.renew(ctx, second)
	require.NoError(t, err)
	require.NoError(t, b.finish(ctx, second, lease.Ack))
	count, err := b.GetDLQCount(topic)
	require.NoError(t, err)
	require.Zero(t, count)

	// A trigger that suppresses the destination insert is not a successful
	// move. The source must still be claimable, with its original payload.
	// #nosec G201 -- The test owns this freshly created, quoted schema.
	_, err = admin.Exec(fmt.Sprintf(`CREATE FUNCTION %[1]s.skip() RETURNS trigger LANGUAGE plpgsql
		AS $$ BEGIN RETURN NULL; END $$;
		CREATE TRIGGER ignore_insert BEFORE INSERT ON %[1]s.dead_letter_queue
		FOR EACH ROW EXECUTE FUNCTION %[1]s.skip()`, quoted))
	require.NoError(t, err)
	require.NoError(t, a.Publish(topic, message.NewMessage(rand.Text(), []byte("kept"))))
	third, _, err := a.fetchAndLockMessage(ctx, topic)
	require.NoError(t, err)
	require.ErrorIs(t, a.moveToDLQ(ctx, third), sql.ErrNoRows)
	require.NoError(t, a.finish(ctx, third, lease.Release))
	remaining, msg, err := b.fetchAndLockMessage(ctx, topic)
	require.NoError(t, err)
	require.Equal(t, "kept", string(msg.Payload))
	require.NoError(t, b.finish(ctx, remaining, lease.Ack))

	// A live poller holds the same job for two full lease periods. No
	// replica should receive another copy while processing is healthy.
	require.NoError(t, a.Publish(topic, message.NewMessage(rand.Text(), []byte("slow"))))
	queue, err := a.Subscribe(ctx, topic)
	require.NoError(t, err)
	var active *message.Message
	select {
	case active = <-queue:
		require.NotNil(t, active)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	other, err := b.Subscribe(ctx, topic)
	require.NoError(t, err)
	select {
	case <-other:
		t.Fatal("replica received a delivery during renewal")
	case <-active.Context().Done():
		t.Fatal("delivery cancelled while lease was healthy")
	case <-time.After(2 * cfg.LockTimeout):
		active.Ack()
	}
	require.Eventually(t, func() bool {
		pending, err := a.GetPendingCount(topic)
		return err == nil && pending == 0
	}, 3*time.Second, 50*time.Millisecond)
}
