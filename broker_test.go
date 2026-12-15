package protoflow_test

import (
	"context"
	"log/slog"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/drblury/protoflow"
)

func TestBuiltinsAreAvailableOnImport(t *testing.T) {
	names := protoflow.DefaultTransportRegistry.Names()
	require.True(t, slices.IsSorted(names))
	for _, name := range []string{"channel", "gochannel", "http", "io", "kafka", "nats", "nats-jetstream", "postgres", "postgresql", "rabbitmq", "sqlite", "aws"} {
		require.True(t, protoflow.DefaultTransportRegistry.Has(name), "missing transport %s", name)
	}
}

// Run against a disposable NATS server. The JetStream test creates one
// uniquely named stream and removes only that stream when it finishes.
func TestNATSBrokers(t *testing.T) {
	endpoint := os.Getenv("PROTOFLOW_TEST_NATS_URL")
	if endpoint == "" {
		t.Skip("set PROTOFLOW_TEST_NATS_URL to a disposable server with JetStream enabled")
	}
	t.Run("core", func(t *testing.T) {
		checkDelivery(t, &protoflow.Config{PubSubSystem: "nats", NATSURL: endpoint, NATSConsumerGroup: "workers"})
	})
	t.Run("jetstream", func(t *testing.T) {
		nc, err := nats.Connect(endpoint)
		require.NoError(t, err)
		defer nc.Close()
		js, err := nc.JetStream()
		require.NoError(t, err)
		name := "PF_TEST_" + protoflow.NewEventID()
		_, err = js.AddStream(&nats.StreamConfig{Name: name, Subjects: []string{name + ".>"}, MaxAge: 2 * time.Hour, Storage: nats.MemoryStorage})
		require.NoError(t, err)
		defer func() { require.NoError(t, js.DeleteStream(name)) }()
		cfg := &protoflow.Config{PubSubSystem: "nats-jetstream", NATSURL: endpoint, NATSStreamName: name, NATSConsumerGroup: "invoices", NATSMaxDeliver: 7, NATSAckWait: 15 * time.Second}
		checkDelivery(t, cfg)
		info, err := js.StreamInfo(name)
		require.NoError(t, err)
		require.Equal(t, 2*time.Hour, info.Config.MaxAge)
		require.Equal(t, nats.MemoryStorage, info.Config.Storage)
		consumers := 0
		for consumer := range js.Consumers(name) {
			consumers++
			require.Equal(t, 7, consumer.Config.MaxDeliver)
			require.Equal(t, 15*time.Second, consumer.Config.AckWait)
			require.Contains(t, consumer.Name, "group_")
		}
		require.Equal(t, 1, consumers)
	})
}

func checkDelivery(t *testing.T, cfg *protoflow.Config) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	svc, err := protoflow.TryNewService(cfg, protoflow.NewSlogServiceLogger(slog.New(slog.DiscardHandler)), ctx, protoflow.ServiceDependencies{})
	require.NoError(t, err)
	defer svc.Stop()
	topic := "orders." + protoflow.NewEventID() + ".created"
	type delivery struct {
		msg *message.Message
		id  string
	}
	received := make(chan delivery, 1)
	err = protoflow.RegisterMessageHandler(svc, protoflow.MessageHandlerRegistration{
		Name: "invoice", ConsumeQueue: topic, Handler: func(msg *message.Message) ([]*message.Message, error) {
			received <- delivery{msg.Copy(), protoflow.CorrelationIDFromContext(msg.Context())}
			return nil, nil
		},
	})
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- svc.Start(ctx) }()
	require.NoError(t, svc.WaitReady(ctx))
	msg := message.NewMessage(protoflow.NewEventID(), []byte(`{"id":"business-id"}`))
	msg.Metadata.Set("origin", "store")
	require.NoError(t, svc.Publish(protoflow.ContextWithCorrelationID(ctx, "http-request"), topic, msg))
	select {
	case receipt := <-received:
		got := receipt.msg
		require.Equal(t, "http-request", receipt.id)
		require.Equal(t, "http-request", got.Metadata.Get(protoflow.MetadataKeyCorrelationID))
		require.Equal(t, msg.UUID, got.UUID)
		require.Equal(t, msg.Payload, got.Payload)
		require.Equal(t, "store", got.Metadata.Get("origin"))
	case <-ctx.Done():
		t.Fatal("event was not delivered")
	}
	svc.Stop()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("shutdown timeout")
	}
}
