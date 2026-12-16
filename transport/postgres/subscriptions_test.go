package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"

	"github.com/drblury/protoflow/transport/internal/lease"
)

func TestSubscriptionNames(t *testing.T) {
	for _, pair := range [][2]string{{"", "audit"}, {"x", ""}, {"lo op", "orders"}, {"end.", "stock"}, {"x.pfsub.billing", "two"}, {"x", "in.valid"}, {"x", "Priority"}, {"x", "pfsub"}, {strings.Repeat("x", 247), "six"}} {
		_, err := SubscriptionTopic(pair[0], pair[1])
		require.Error(t, err)
	}
	name, err := SubscriptionTopic("orders.v2", "audit-eu")
	require.NoError(t, err)
	require.Equal(t, "orders.v2.pfsub.audit-eu", name)
	topic, group, ok := SplitSubscriptionTopic(name)
	require.True(t, ok)
	require.Equal(t, "orders.v2", topic)
	require.Equal(t, "audit-eu", group)
	_, _, ok = SplitSubscriptionTopic("plain.input")
	require.False(t, ok)
}

func TestIndependentPostgresSubscriptions(t *testing.T) {
	a, b := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const source = "orders.paid"
	billing, err := SubscriptionTopic(source, "billing")
	require.NoError(t, err)
	audit, err := SubscriptionTopic(source, "audit")
	require.NoError(t, err)
	routes := map[string][]string{source: {"billing", "audit"}}
	results := make(chan error, 8)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { results <- a.EnsureSubscriptions(ctx, routes) })
	}
	wg.Wait()
	close(results)
	for e := range results {
		require.NoError(t, e)
	}
	raw := message.NewMessage("order-47", []byte("body"))
	raw.Metadata.Set("correlation_id", "example-1")
	require.Error(t, b.PublishContext(ctx, audit, raw))
	_, err = a.Subscribe(ctx, source)
	require.Error(t, err)
	_, err = a.Subscribe(ctx, "orders.paid.pfsub.missing")
	require.Error(t, err)
	// A different producer made no local declaration.
	require.NoError(t, b.PublishContext(ctx, source, raw))
	require.Empty(t, raw.Metadata.Get("pf_source_topic"))
	for _, topic := range []string{billing, audit} {
		n, err := a.GetPendingCount(topic)
		require.NoError(t, err)
		require.EqualValues(t, 1, n)
	}
	n, err := a.GetPendingCount(source)
	require.NoError(t, err)
	require.Zero(t, n)
	original, blocked, err := a.fetchAndLockMessage(ctx, billing)
	require.NoError(t, err)
	require.Equal(t, "billing", blocked.Metadata.Get("pf_subscription"))
	// A second replica competes for billing. Audit can finish independently.
	_, _, err = b.fetchAndLockMessage(ctx, billing)
	require.ErrorIs(t, err, sql.ErrNoRows)
	claim, ok, err := b.fetchAndLockMessage(ctx, audit)
	require.NoError(t, err)
	require.Equal(t, "order-47", ok.Metadata.Get("pf_source_id"))
	require.Equal(t, "example-1", ok.Metadata.Get("correlation_id"))
	require.Equal(t, "audit", ok.Metadata.Get("pf_subscription"))
	require.Equal(t, source, ok.Metadata.Get("pf_source_topic"))
	require.NotEqual(t, ok.UUID, blocked.UUID)
	require.NoError(t, b.finish(ctx, claim, lease.Ack))
	require.NoError(t, a.moveToDLQ(ctx, original))
	// A later subscriber does not receive historical messages.
	require.NoError(t, b.EnsureSubscriptions(ctx, map[string][]string{source: {"fulfillment"}}))
	ship, _ := SubscriptionTopic(source, "fulfillment")
	n, err = b.GetPendingCount(ship)
	require.NoError(t, err)
	require.Zero(t, n)
	page, n, err := b.ListDeadLetters(ctx, billing, 10, 0)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	_, err = b.ReplayReviewedDeadLetter(ctx, billing, page[0].ID, page[0].Revision(billing))
	require.NoError(t, err)
	retry, d, err := a.fetchAndLockMessage(ctx, billing)
	require.NoError(t, err)
	require.Equal(t, blocked.UUID, d.UUID)
	require.Equal(t, raw.Payload, d.Payload)
	require.NoError(t, a.finish(ctx, retry, lease.Ack))
	n, err = b.GetPendingCount(audit)
	require.NoError(t, err)
	require.Zero(t, n)
	require.NoError(t, b.PublishContext(ctx, source, raw))
	_, d, err = a.fetchAndLockMessage(ctx, billing)
	require.NoError(t, err)
	require.Equal(t, blocked.UUID, d.UUID)
	n, err = b.GetPendingCount(ship)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
}

func TestSubscriptionMigrationAndAtomicFanout(t *testing.T) {
	a, b := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	const topic = "orders"
	legacy := message.NewMessage("first", []byte("old"))
	tx, err := a.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	require.NoError(t, a.enqueue(ctx, tx, topic, []*message.Message{legacy}))
	routes := map[string][]string{topic: {"audit", "stock"}}
	ready := make(chan error, 1)
	go func() { ready <- b.EnsureSubscriptions(ctx, routes) }()
	require.NoError(t, tx.Commit())
	require.ErrorContains(t, <-ready, "drain")
	first, _, err := a.fetchAndLockMessage(ctx, topic)
	require.NoError(t, err)
	require.NoError(t, a.moveToDLQ(ctx, first))
	require.ErrorContains(t, b.EnsureSubscriptions(ctx, routes), "drain")
	_, err = a.ReplayAllDLQ(topic)
	require.NoError(t, err)
	first, _, err = a.fetchAndLockMessage(ctx, topic)
	require.NoError(t, err)
	require.NoError(t, a.finish(ctx, first, lease.Ack))
	require.NoError(t, b.EnsureSubscriptions(ctx, routes))
	// #nosec G201 -- identifier set by transientQueues.
	_, err = b.db.ExecContext(ctx, fmt.Sprintf(`CREATE FUNCTION %[1]s.skip_stock() RETURNS trigger LANGUAGE plpgsql
 AS $$ BEGIN IF NEW.topic='orders.pfsub.stock' THEN RETURN NULL; END IF; RETURN NEW; END $$;
 CREATE TRIGGER skip_stock BEFORE INSERT ON %[1]s.messages FOR EACH ROW EXECUTE FUNCTION %[1]s.skip_stock()`, a.config.SchemaName))
	require.NoError(t, err)
	inbox, err := a.OpenInbox(ctx)
	require.NoError(t, err)
	_, _, err = inbox.Request(ctx, "requests", "test", nil, func(scoped context.Context) ([]byte, error) {
		return nil, a.PublishContext(scoped, topic, legacy)
	})
	require.ErrorIs(t, err, sql.ErrNoRows)
	_, _, err = inbox.Request(ctx, "requests", "test", nil, func(scoped context.Context) ([]byte, error) {
		_ = a.PublishContext(scoped, topic, legacy)
		return []byte("erroneously reported success"), nil
	})
	require.ErrorIs(t, err, sql.ErrNoRows)
	n, err := b.GetPendingCount("orders.pfsub.audit")
	require.NoError(t, err)
	require.Zero(t, n)
	_, replayed, err := inbox.Request(ctx, "requests", "test", nil, func(context.Context) ([]byte, error) { return nil, nil })
	require.NoError(t, err)
	require.False(t, replayed)
	// No partial adoption if some other declaration is invalid.
	require.Error(t, b.EnsureSubscriptions(ctx, map[string][]string{"alpha": {"new"}, "beta": {"oops", "oops"}}))
	require.NoError(t, b.PublishContext(ctx, "alpha", message.NewMessage("next", []byte("old"))))
	n, err = b.GetPendingCount("alpha")
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	require.ErrorIs(t, a.PublishContext(ctx, topic, legacy), sql.ErrNoRows)
}
