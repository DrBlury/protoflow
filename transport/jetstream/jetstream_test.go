package jetstream

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/drblury/protoflow/transport"
)

func TestRegister(t *testing.T) {
	transport.DefaultRegistry = transport.NewRegistry()
	Register()

	caps := transport.GetCapabilities(TransportName)
	assert.Equal(t, "nats-jetstream", caps.Name)
	assert.True(t, caps.SupportsDelay)
	assert.True(t, caps.SupportsNativeDLQ)
	assert.True(t, caps.SupportsTracing)
}

func TestCapabilities(t *testing.T) {
	caps := Capabilities()
	assert.Equal(t, transport.NATSJetStreamCapabilities, caps)
	assert.Equal(t, "nats-jetstream", caps.Name)
}

func TestTransportName(t *testing.T) {
	assert.Equal(t, "nats-jetstream", TransportName)
}

func TestConfig_withDefaults(t *testing.T) {
	t.Run("empty config gets defaults", func(t *testing.T) {
		cfg := Config{}
		result := cfg.withDefaults()

		assert.Equal(t, "PROTOFLOW", result.StreamName)
		assert.Equal(t, DefaultMaxDeliver, result.MaxDeliver)
		assert.Equal(t, DefaultAckWait, result.AckWait)
		assert.Equal(t, 1, result.Replicas)
	})

	t.Run("custom values preserved", func(t *testing.T) {
		cfg := Config{
			URL:             "nats://localhost:4222",
			StreamName:      "CUSTOM",
			MaxDeliver:      5,
			AckWait:         60,
			Replicas:        3,
			RetentionPolicy: "workqueue",
		}
		result := cfg.withDefaults()

		assert.Equal(t, "nats://localhost:4222", result.URL)
		assert.Equal(t, "CUSTOM", result.StreamName)
		assert.Equal(t, 5, result.MaxDeliver)
		assert.Equal(t, cfg.AckWait, result.AckWait)
		assert.Equal(t, 3, result.Replicas)
		assert.Equal(t, "workqueue", result.RetentionPolicy)
	})

	t.Run("negative values get defaults", func(t *testing.T) {
		cfg := Config{
			MaxDeliver: -1,
			AckWait:    -1,
			Replicas:   -1,
		}
		result := cfg.withDefaults()

		assert.Equal(t, DefaultMaxDeliver, result.MaxDeliver)
		assert.Equal(t, DefaultAckWait, result.AckWait)
		assert.Equal(t, 1, result.Replicas)
	})
}

func TestConstants(t *testing.T) {
	assert.Equal(t, "pf_delay_ms", MetadataDelay)
	assert.Equal(t, 3, DefaultMaxDeliver)
}

func TestDurablesAndMessageIdentity(t *testing.T) {
	tr := &Transport{}
	require.Equal(t, "consumer_orders", tr.topicToConsumer("orders"))
	dotted := tr.topicToConsumer("orders.created")
	require.NotContains(t, dotted, ".")
	require.NotEqual(t, tr.topicToConsumer("orders_created"), dotted)
	require.NotEqual(t, tr.topicToConsumer(dotted), dotted)
	tr.config.ConsumerGroup = "worker-a"
	a := tr.topicToConsumer("orders.created")
	tr.config.ConsumerGroup = "worker-b"
	require.NotEqual(t, tr.topicToConsumer("orders.created"), a)
	nm := nats.NewMsg("PROTOFLOW.orders.created")
	nm.Data = []byte(`{"id":"business-id"}`)
	require.Equal(t, "business-id", tr.natsToWatermill(nm).UUID)
	nm.Header.Set(messageIDHeader, "message-id")
	nm.Header.Set("tenant", "blue")
	wm := tr.natsToWatermill(nm)
	require.Equal(t, "message-id", wm.UUID)
	require.Equal(t, "blue", wm.Metadata.Get("tenant"))
	require.NotContains(t, wm.Metadata, messageIDHeader)
}

func TestStopInterruptsBlockedDeliveryAndAck(t *testing.T) {
	tr := &Transport{closedChan: make(chan struct{})}
	defer func() { require.True(t, tr.shouldStop(t.Context())) }()
	closed := make(chan bool, 2)
	nm := nats.NewMsg("PROTOFLOW.orders.created")
	go func() { closed <- tr.processMessage(context.Background(), nm, make(chan *message.Message)) }()
	go func() { closed <- tr.waitForAck(context.Background(), nm, message.NewMessage("test", nil)) }()
	close(tr.closedChan)
	for range 2 {
		select {
		case handled := <-closed:
			require.False(t, handled)
		case <-time.After(time.Second):
			t.Fatal("did not stop delivery")
		}
	}
}

func TestJetStreamConnectionState(t *testing.T) {
	var state transport.ConnectionStatus = &Transport{}
	require.False(t, state.TransportConnected())
	endpoint := os.Getenv("PROTOFLOW_TEST_NATS_URL")
	if endpoint == "" {
		t.Skip("requires disposable NATS")
	}
	conn, err := nats.Connect(endpoint)
	require.NoError(t, err)
	defer conn.Close()
	client := &Transport{nc: conn, closedChan: make(chan struct{})}
	require.True(t, client.TransportConnected())
	conn.Close()
	require.False(t, client.TransportConnected())
	require.NoError(t, client.Close())
	require.False(t, client.TransportConnected())
}

// A lost connection can briefly leave a pull with no responders even when
// the consumer is still present. Reuse the same subscription after reconnect.
func TestJetStreamPullSurvivesReconnect(t *testing.T) {
	endpoint := os.Getenv("PROTOFLOW_TEST_NATS_URL")
	if endpoint == "" {
		t.Skip("requires disposable NATS")
	}
	stream := "PF_TEST_" + watermill.NewULID()
	tr, err := New(Config{URL: endpoint, StreamName: stream}, watermill.NopLogger{})
	require.NoError(t, err)
	defer func() { require.NoError(t, tr.Close()) }()
	defer func() { require.NoError(t, tr.js.DeleteStream(stream)) }()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	const topic = "orders.priced"
	output, err := tr.Subscribe(ctx, topic)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		info, err := tr.js.ConsumerInfo(stream, tr.topicToConsumer(topic))
		return err == nil && info.NumWaiting > 0
	}, 3*time.Second, 10*time.Millisecond)
	require.NoError(t, tr.consumerLoss(ctx, topic, nats.ErrNoResponders))
	require.NoError(t, tr.consumerLoss(ctx, topic, nats.ErrConsumerLeadershipChanged))

	reconnected := tr.nc.StatusChanged(nats.CONNECTED)
	require.NoError(t, tr.nc.ForceReconnect())
	select {
	case <-reconnected:
	case <-ctx.Done():
		t.Fatal("JetStream client did not reconnect")
	}
	require.True(t, tr.TransportConnected())
	msg := message.NewMessage(watermill.NewULID(), []byte("after reconnect"))
	require.NoError(t, tr.Publish(topic, msg))
	select {
	case got, ok := <-output:
		require.True(t, ok, "temporary outage ended the subscription")
		require.Equal(t, msg.UUID, got.UUID)
		got.Ack()
	case <-ctx.Done():
		t.Fatal("durable stopped receiving after reconnect")
	}
}
