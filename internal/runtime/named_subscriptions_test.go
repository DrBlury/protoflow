package runtime

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"

	conf "github.com/drblury/protoflow/internal/runtime/config"
	"github.com/drblury/protoflow/internal/runtime/handlers"
	"github.com/drblury/protoflow/internal/runtime/ids"
	"github.com/drblury/protoflow/transport/postgres"
)

func TestNamedSubscriptionsNeedPostgres(t *testing.T) {
	_, err := TryNewService(&conf.Config{PubSubSystem: "channel"}, newTestLogger(), t.Context(), ServiceDependencies{PostgresSubscriptions: map[string][]string{"p": {"one"}}})
	require.ErrorContains(t, err, "PostgresSubscriptions requires")
}

func TestIndependentSubscriberService(t *testing.T) {
	addr := os.Getenv("PROTOFLOW_TEST_POSTGRES_URL")
	if addr == "" {
		t.Skip("use scripts/test-brokers.sh")
	}
	source := "paid." + ids.CreateULID()
	audit, _ := postgres.SubscriptionTopic(source, "audit")
	bill, _ := postgres.SubscriptionTopic(source, "billing")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cfg := &conf.Config{PubSubSystem: "postgres", PostgresURL: addr}
	svc, err := TryNewService(cfg, newTestLogger(), ctx, ServiceDependencies{
		PostgresTransactions: true, PostgresSubscriptions: map[string][]string{source: {"audit", "billing"}},
	})
	require.NoError(t, err)
	defer svc.Stop()
	raw := func(*message.Message) ([]*message.Message, error) { return nil, nil }
	require.ErrorContains(t, RegisterMessageHandler(svc, MessageHandlerRegistration{Name: "conflict", ConsumeQueue: source, Handler: raw}), "subscription queue")
	require.ErrorContains(t, RegisterMessageHandler(svc, MessageHandlerRegistration{Name: "loop", ConsumeQueue: bill, PublishQueue: source, Handler: raw}), "loop")
	unblock := make(chan struct{})
	var audits, bills atomic.Int32
	require.NoError(t, RegisterMessageHandler(svc, MessageHandlerRegistration{
		Name: "billing", ConsumeQueue: bill,
		Handler: func(m *message.Message) ([]*message.Message, error) {
			select {
			case <-unblock:
				bills.Add(1)
				return nil, nil
			case <-m.Context().Done():
				return nil, m.Context().Err()
			}
		},
	}))
	require.NoError(t, RegisterJSONHandler(svc, handlers.JSONHandlerRegistration[*string, string]{
		Name: "audit", ConsumeQueue: audit,
		Handler: func(context.Context, handlers.JSONMessageContext[*string]) ([]handlers.JSONMessageOutput[string], error) {
			audits.Add(1)
			return nil, nil
		},
	}))
	done := make(chan error, 1)
	go func() { done <- svc.StartContext(ctx) }()
	defer stopTestService(t, svc, done)
	require.NoError(t, svc.WaitReady(ctx))
	require.Error(t, svc.PublishCheckedJSON(ctx, source, 123, nil))
	require.NoError(t, svc.PublishCheckedJSON(ctx, source, "good", nil))
	require.Eventually(t, func() bool {
		pending, err := svc.queue.GetPendingCount(audit)
		return err == nil && audits.Load() == 1 && pending == 0
	}, 5*time.Second, 30*time.Millisecond)
	require.Zero(t, bills.Load())
	n, err := svc.queue.GetPendingCount(bill)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	close(unblock)
	require.Eventually(t, func() bool {
		pending, err := svc.queue.GetPendingCount(bill)
		return err == nil && bills.Load() == 1 && pending == 0
	}, 5*time.Second, 30*time.Millisecond)
	require.Equal(t, int32(1), audits.Load())
}
