package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func transientQueues(t *testing.T) (*Transport, *Transport) {
	t.Helper()
	address := os.Getenv("PROTOFLOW_TEST_POSTGRES_URL")
	if address == "" {
		t.Skip("use scripts/test-brokers.sh")
	}
	schema := "tx_" + strings.ToLower(rand.Text())
	admin, err := sql.Open("postgres", address)
	require.NoError(t, err)
	defer admin.Close()
	_, err = admin.Exec("CREATE SCHEMA " + pq.QuoteIdentifier(schema))
	require.NoError(t, err)
	t.Cleanup(func() {
		c, err := sql.Open("postgres", address)
		require.NoError(t, err)
		defer c.Close()
		_, err = c.Exec("DROP SCHEMA " + pq.QuoteIdentifier(schema) + " CASCADE")
		require.NoError(t, err)
	})
	open := func() *Transport {
		tr, err := New(Config{ConnectionString: address, SchemaName: schema, MaxOpenConns: 3, PollInterval: 10 * time.Millisecond}, watermill.NopLogger{})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, tr.Close()) })
		return tr
	}
	return open(), open()
}

func TestWritableEndpoint(t *testing.T) {
	tr, _ := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	inbox, err := tr.OpenInbox(ctx)
	require.NoError(t, err)
	// A single real PostgreSQL session. lib/pq explicitly requests READ WRITE
	// at BeginTx even when a session has default_transaction_read_only=on.
	tr.db.SetMaxOpenConns(1)
	_, err = tr.db.ExecContext(ctx, "SET default_transaction_read_only = on")
	require.NoError(t, err)
	require.ErrorIs(t, tr.CheckWritable(ctx), ErrReadOnly)
	called := false
	try := func() (bool, error) {
		_, replayed, e := inbox.Request(ctx, "worker", "one", []byte("body"), func(context.Context) ([]byte, error) {
			called = true
			return []byte("result"), nil
		})
		return replayed, e
	}
	_, err = try()
	require.ErrorIs(t, err, ErrReadOnly)
	require.False(t, called)
	require.ErrorIs(t, tr.PublishContext(ctx, "orders", message.NewMessage("id", []byte("body"))), ErrReadOnly)
	require.ErrorIs(t, tr.ReplayDLQMessage(1), ErrReadOnly)
	_, err = tr.db.ExecContext(ctx, "RESET default_transaction_read_only")
	require.NoError(t, err)
	require.NoError(t, tr.CheckWritable(ctx))
	replayed, err := try()
	require.NoError(t, err)
	require.False(t, replayed)
	require.True(t, called)
	replayed, err = try()
	require.NoError(t, err)
	require.True(t, replayed)
}

func TestDeliveryKeyRetriedAcrossWorkers(t *testing.T) {
	a, b := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	first, err := a.OpenInbox(ctx)
	require.NoError(t, err)
	other, err := b.OpenInbox(ctx)
	require.NoError(t, err)
	_, err = DeliveryKey(ctx, "invoice.create")
	require.Error(t, err)
	_, _, err = first.Request(ctx, "invoices", "test", nil, func(ctx context.Context) ([]byte, error) {
		_, err := DeliveryKey(ctx, "invoice.create")
		require.Error(t, err)
		return nil, nil
	})
	require.NoError(t, err)
	var keys []string
	fault := errors.New("response lost")
	attempt := func(box *Inbox, topic, id string, fail error) {
		t.Helper()
		dup, err := box.Consume(ctx, topic, message.NewMessage(id, []byte("payload")), func(ctx context.Context) error {
			_, err := DeliveryKey(ctx, " ")
			require.Error(t, err)
			key, err := DeliveryKey(ctx, "invoice.create")
			require.NoError(t, err)
			require.Regexp(t, "^pf1_[0-9a-f]{64}$", key)
			notify, err := DeliveryKey(ctx, "invoice.notify")
			require.NoError(t, err)
			require.NotEqual(t, notify, key)
			keys = append(keys, key)
			return fail
		})
		require.ErrorIs(t, err, fail)
		require.False(t, dup)
	}
	attempt(first, "orders", "work-1", fault)
	attempt(other, "orders", "work-1", nil)
	attempt(other, "orders", "work-2", nil)
	attempt(first, "other", "work-1", nil)
	require.Len(t, keys, 4)
	require.Equal(t, keys[0], keys[1])
	require.NotEqual(t, keys[0], keys[2])
	require.NotEqual(t, keys[0], keys[3])
	// Changing this protocol would break retries across rolling upgrades.
	require.Equal(t, "pf1_d7e13e24504083c7e5ce59ef23784075314881c4c1c96923d5d8d937307f82fe", keys[0])
}

func TestPoolReservationAndCancellation(t *testing.T) {
	q, _ := transientQueues(t)
	require.Equal(t, 3, q.GetDB().Stats().MaxOpenConnections)
	require.Equal(t, 1, cap(q.slots))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := newTransport(ctx, q.config, watermill.NopLogger{}, 1)
	require.ErrorIs(t, err, context.Canceled)
	small, err := New(Config{ConnectionString: q.config.ConnectionString, SchemaName: q.config.SchemaName, MaxOpenConns: 2}, watermill.NopLogger{})
	require.NoError(t, err)
	defer small.Close()
	_, err = small.OpenInbox(t.Context())
	require.ErrorContains(t, err, "at least three")
}

func TestInboxCompetingTransactions(t *testing.T) {
	a, b := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	i, err := a.OpenInbox(ctx)
	require.NoError(t, err)
	j, err := b.OpenInbox(ctx)
	require.NoError(t, err)
	var count, replays atomic.Int32
	var batch sync.WaitGroup
	for n := range 24 {
		batch.Go(func() {
			box, q := i, a
			if n%2 == 1 {
				box, q = j, b
			}
			got, replay, err := box.Request(ctx, "tenant-1", "order-27", []byte("qty=3"), func(ctx context.Context) ([]byte, error) {
				count.Add(1)
				return []byte("receipt"), q.PublishContext(ctx, "placed", message.NewMessage(rand.Text(), []byte("job")))
			})
			if err != nil || string(got) != "receipt" {
				t.Errorf("submission %d failed (%v)", n, err)
			}
			if replay {
				replays.Add(1)
			}
		})
	}
	batch.Wait()
	require.EqualValues(t, 1, count.Load())
	require.EqualValues(t, 23, replays.Load())
	n, err := b.GetPendingCount("placed")
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	callback := func(ctx context.Context) ([]byte, error) { return []byte("next"), nil }
	_, _, err = i.Request(ctx, "tenant-1", "order-27", []byte("qty=4"), callback)
	require.ErrorIs(t, err, ErrConflict)
	_, dup, err := i.Request(ctx, "tenant-2", "order-27", []byte("qty=4"), callback)
	require.NoError(t, err)
	require.False(t, dup)
	_, _, err = i.Request(ctx, "tenant-1", "", nil, callback)
	require.Error(t, err)
	_, _, err = i.Request(ctx, "tenant-1", "nested", nil, func(ctx context.Context) ([]byte, error) {
		_, _, err := i.Request(ctx, "tenant-1", "nested", nil, callback)
		return nil, err
	})
	require.Error(t, err)
}

func TestTransactionalFanoutFailure(t *testing.T) {
	a, b := transientQueues(t)
	ctx := t.Context()
	i, err := a.OpenInbox(ctx)
	require.NoError(t, err)
	original := message.NewMessage("order-9", []byte("qty=7"))
	const counter = "effects"
	table := pq.QuoteIdentifier(a.config.SchemaName) + "." + counter
	_, err = a.db.ExecContext(ctx, "CREATE TABLE "+table+"(cents int)")
	require.NoError(t, err)
	succeed := false
	apply := func(ctx context.Context) error {
		tx, ok := Tx(ctx)
		if !ok {
			return errors.New("no transaction")
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+table+" VALUES (700)"); err != nil {
			return err
		}
		if err := a.PublishContext(ctx, "first", message.NewMessage("first", []byte("branch 1"))); err != nil {
			return err
		}
		second := "first" // violates the unique queue ID after the first insert
		if succeed {
			second = "second"
		}
		return a.PublishContext(ctx, "second", message.NewMessage(second, []byte("branch 2")))
	}
	_, err = i.Consume(ctx, "input", original, apply)
	require.Error(t, err)
	verify := func(want int) {
		var rows int
		require.NoError(t, a.db.QueryRow("SELECT COUNT(*) FROM "+table).Scan(&rows))
		require.Equal(t, want, rows)
		for _, topic := range []string{"first", "second"} {
			n, err := a.GetPendingCount(topic)
			require.NoError(t, err)
			require.EqualValues(t, want, n)
		}
	}
	verify(0)
	_, err = i.Consume(ctx, "input", original, func(ctx context.Context) error {
		return b.PublishContext(ctx, "not-here", message.NewMessage("misroute", []byte("bad")))
	})
	require.Error(t, err)
	require.Panics(t, func() {
		_, _ = i.Consume(ctx, "input", original, func(ctx context.Context) error { panic("boom") })
	})
	succeed = true
	for _, retry := range []bool{false, true} {
		dup, err := i.Consume(ctx, "input", original, apply)
		require.NoError(t, err)
		require.Equal(t, retry, dup)
		verify(1)
	}
	original.Payload = []byte("changed")
	_, err = i.Consume(ctx, "input", original, apply)
	require.ErrorIs(t, err, ErrConflict)
	verify(1)
}

func TestPostgresDrainAndReplayIdentity(t *testing.T) {
	a, b := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const topic = "work"
	messages, err := a.Subscribe(ctx, topic)
	require.NoError(t, err)
	require.NoError(t, b.Publish(topic, message.NewMessage("initial", []byte("one"))))
	var msg *message.Message
	select {
	case msg = <-messages:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	short, stop := context.WithTimeout(ctx, 80*time.Millisecond)
	defer stop()
	require.ErrorIs(t, a.Drain(short), context.DeadlineExceeded)
	require.NoError(t, b.Publish(topic, message.NewMessage("next", []byte("two"))))
	msg.Ack()
	require.NoError(t, a.Drain(ctx))
	require.NoError(t, a.Drain(ctx))
	select {
	case <-messages:
		t.Fatal("draining instance took another claim")
	case <-time.After(60 * time.Millisecond):
	}
	n, err := b.GetPendingCount(topic)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	for k := range 2 {
		want := fmt.Sprintf("replay-%d", k)
		var id int64
		err = b.db.QueryRowContext(ctx, "INSERT INTO "+pq.QuoteIdentifier(b.config.SchemaName)+".dead_letter_queue(uuid,original_topic,payload) VALUES ($1,'work',$2) RETURNING id", want, []byte("dlq")).Scan(&id)
		require.NoError(t, err)
		if k == 0 {
			err = b.ReplayDLQMessage(id)
		} else {
			n, err = b.ReplayAllDLQ(topic)
			require.EqualValues(t, 1, n)
		}
		require.NoError(t, err)
		var got string
		err = b.db.QueryRowContext(ctx, "SELECT uuid FROM "+pq.QuoteIdentifier(b.config.SchemaName)+".messages WHERE uuid=$1", want).Scan(&got)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}
