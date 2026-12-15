package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"

	ce "github.com/drblury/protoflow/internal/runtime/cloudevents"
	configpkg "github.com/drblury/protoflow/internal/runtime/config"
)

func TestCloudEventForwarding(t *testing.T) {
	for _, system := range []string{"channel", "sqlite", "postgres"} {
		t.Run(system, func(t *testing.T) {
			cfg := &configpkg.Config{
				PubSubSystem: system, SQLiteFile: filepath.Join(t.TempDir(), "events.db"),
				PostgresURL:          os.Getenv("PROTOFLOW_TEST_POSTGRES_URL"),
				RetryInitialInterval: time.Millisecond, RetryMaxInterval: 5 * time.Millisecond,
			}
			if system == "postgres" && cfg.PostgresURL == "" {
				t.Skip("set PROTOFLOW_TEST_POSTGRES_URL to a disposable database")
			}
			checkForwarding(t, cfg)
		})
	}
}

func checkForwarding(t *testing.T, cfg *configpkg.Config) {
	t.Helper()
	s, err := TryNewService(cfg, newTestLogger(), t.Context(), ServiceDependencies{})
	require.NoError(t, err)
	defer s.Stop()
	evt := ce.New("orders."+NewEventID(), "store", map[string]string{"order": "A"})
	ce.SetMaxAttempts(&evt, 9)
	var calls []int
	var second time.Time
	// Handler invocations may overlap on a broken implementation. Keep the
	// observations in a buffered channel until shutdown.
	type attempt struct {
		number             int
		when               time.Time
		contextID, eventID string
	}
	attempts := make(chan attempt, 16)
	err = RegisterCloudEventsHandler(s, CloudEventsHandlerRegistration{
		Name: "receipt", EventType: evt.Type, MaxAttempts: 3,
		Handler: func(ctx context.Context, e ce.Event) error {
			n := ce.GetAttempt(e)
			select {
			case attempts <- attempt{n, time.Now(), CorrelationIDFromContext(ctx), ce.GetCorrelationID(e)}:
			case <-ctx.Done():
				return ctx.Err()
			}
			if n == 2 {
				return ce.ErrRetryAfter(250*time.Millisecond, nil)
			}
			return ce.ErrRetry
		},
	})
	require.NoError(t, err)
	require.Equal(t, "receipt", s.handlers[0].Name)
	forwarded := make(chan *message.Message, 2)
	err = RegisterMessageHandler(s, MessageHandlerRegistration{
		Name: "inspect", ConsumeQueue: ce.DLQTopic(evt.Type),
		Handler: func(msg *message.Message) ([]*message.Message, error) { forwarded <- msg.Copy(); return nil, nil },
	})
	require.NoError(t, err)
	done := startTestService(t, s)
	require.NoError(t, s.PublishEvent(ContextWithCorrelationID(t.Context(), "request-24"), evt))
	select {
	case msg := <-forwarded:
		dlq := tryFromWatermillMessage(msg)
		require.NotEqual(t, evt.ID, msg.UUID)
		require.Equal(t, evt.Type, dlq.Type)
		require.Equal(t, evt.ID, dlq.ID)
		require.True(t, ce.IsDeadLetter(dlq))
		require.Equal(t, evt.Type, ce.GetOriginalTopic(dlq))
		require.Equal(t, 3, ce.GetAttempt(dlq))
		require.Zero(t, ce.GetDelay(dlq))
		require.Equal(t, "request-24", ce.GetCorrelationID(dlq))
		require.Equal(t, "request-24", messageCorrelation(msg))
	case <-time.After(6 * time.Second):
		t.Fatal("expected an event on the dead-letter topic")
	}
	stopTestService(t, s, done)
	close(attempts)
	for a := range attempts {
		require.Equal(t, "request-24", a.contextID)
		require.Equal(t, "request-24", a.eventID)
		calls = append(calls, a.number)
		if a.number == 2 {
			second = a.when
		}
		if a.number == 3 && s.GetTransportCapabilities().SupportsDelay {
			require.GreaterOrEqual(t, a.when.Sub(second), 240*time.Millisecond)
		}
	}
	require.Equal(t, []int{1, 2, 3}, calls)
	require.Equal(t, 9, ce.GetMaxAttempts(evt))
	require.False(t, ce.IsDeadLetter(evt))
	require.Empty(t, ce.GetCorrelationID(evt))
}

func TestRetriesStopOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	msg := message.NewMessage("retry", nil)
	msg.SetContext(ctx)
	calls := 0
	h := (&Service{}).retryMiddlewareWithConfig(RetryMiddlewareConfig{InitialInterval: time.Minute})(func(*message.Message) ([]*message.Message, error) {
		calls++
		cancel()
		return nil, ce.ErrRetry
	})
	_, err := h(msg)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, calls)
}

func TestPoisonForwarding(t *testing.T) {
	for _, system := range []string{"channel", "sqlite", "postgres"} {
		t.Run(system, func(t *testing.T) {
			topic := "invalid." + NewEventID()
			cfg := &configpkg.Config{
				PubSubSystem: system, PoisonQueue: topic + ".poison",
				SQLiteFile:  filepath.Join(t.TempDir(), "poison.db"),
				PostgresURL: os.Getenv("PROTOFLOW_TEST_POSTGRES_URL"),
			}
			if system == "postgres" && cfg.PostgresURL == "" {
				t.Skip("set PROTOFLOW_TEST_POSTGRES_URL to a disposable database")
			}
			svc, err := TryNewService(cfg, newTestLogger(), t.Context(), ServiceDependencies{})
			require.NoError(t, err)
			defer svc.Stop()
			require.NoError(t, RegisterMessageHandler(svc, MessageHandlerRegistration{
				Name: "reject", ConsumeQueue: topic,
				Handler: func(*message.Message) ([]*message.Message, error) { return nil, ce.ErrUnprocessable },
			}))
			received := make(chan *message.Message, 2)
			require.NoError(t, RegisterMessageHandler(svc, MessageHandlerRegistration{
				Name: "inspect", ConsumeQueue: cfg.PoisonQueue,
				Handler: func(msg *message.Message) ([]*message.Message, error) { received <- msg.Copy(); return nil, nil },
			}))
			done := startTestService(t, svc)
			source := message.NewMessage(NewEventID(), []byte("original"))
			source.Metadata.Set("protoflow_delay", "10ms")
			require.NoError(t, svc.Publish(ContextWithCorrelationID(t.Context(), "request-61"), topic, source))
			select {
			case got := <-received:
				require.NotEqual(t, source.UUID, got.UUID)
				require.Equal(t, source.UUID, got.Metadata.Get("protoflow_original_uuid"))
				require.Equal(t, topic, got.Metadata.Get("topic_poisoned"))
				require.Equal(t, "reject", got.Metadata.Get("handler_poisoned"))
				require.Equal(t, "request-61", messageCorrelation(got))
				require.Empty(t, got.Metadata.Get("protoflow_delay"))
				require.Equal(t, source.Payload, got.Payload)
			case <-time.After(3 * time.Second):
				t.Fatal("missing poison delivery")
			}
			stopTestService(t, svc, done)
		})
	}
}
