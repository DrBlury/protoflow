package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	ce "github.com/drblury/protoflow/internal/runtime/cloudevents"
	configpkg "github.com/drblury/protoflow/internal/runtime/config"
	loggingpkg "github.com/drblury/protoflow/internal/runtime/logging"
	transportpkg "github.com/drblury/protoflow/internal/runtime/transport"
)

type countedTransport struct {
	testPublisher
	testSubscriber
	calls atomic.Int32
}

func (c *countedTransport) Close() error { c.calls.Add(1); return nil }
func (c *countedTransport) deps() ServiceDependencies {
	return ServiceDependencies{TransportFactory: failingTransportFactory{transport: transportpkg.Transport{Publisher: c, Subscriber: c}}}
}

func TestConstructorReleasesSharedTransportOnMiddlewareError(t *testing.T) {
	adapter := &countedTransport{}
	sentinel := errors.New("builder rejected configuration")
	deps := adapter.deps()
	deps.Middlewares = []MiddlewareRegistration{{Name: "custom", Builder: func(*Service) (message.HandlerMiddleware, error) { return nil, sentinel }}}
	s, err := TryNewService(&configpkg.Config{}, newTestLogger(), t.Context(), deps)
	require.Nil(t, s)
	require.ErrorIs(t, err, sentinel)
	require.ErrorContains(t, err, "custom")
	require.EqualValues(t, 1, adapter.calls.Load())
}

func TestServiceStopBeforeStart(t *testing.T) {
	adapter := &countedTransport{}
	s, err := TryNewService(&configpkg.Config{}, newTestLogger(), t.Context(), adapter.deps())
	require.NoError(t, err)
	s.Stop()
	s.Stop()
	require.Error(t, s.Start(t.Context()))
	require.EqualValues(t, 1, adapter.calls.Load())
}

func TestHTTPBindFailureReleasesListeners(t *testing.T) {
	var sockets []*net.TCPListener
	for range 2 {
		ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		require.NoError(t, err)
		defer func() { _ = ln.Close() }()
		sockets = append(sockets, ln)
	}
	port := func(ln *net.TCPListener) int { return ln.Addr().(*net.TCPAddr).Port }
	a, b := sockets[0], sockets[1]
	if port(a) > port(b) {
		a, b = b, a
	}
	require.NoError(t, a.Close())
	adapter := &countedTransport{}
	s, err := TryNewService(&configpkg.Config{HTTPBindHost: "127.0.0.1"}, newTestLogger(), t.Context(), adapter.deps())
	require.NoError(t, err)
	for _, ln := range sockets {
		s.RegisterHTTPHandler(port(ln), "/", http.NotFoundHandler())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	require.ErrorContains(t, s.Start(ctx), b.Addr().String())
	require.EqualValues(t, 1, adapter.calls.Load())
	reused, err := new(net.ListenConfig).Listen(ctx, "tcp4", a.Addr().String())
	require.NoError(t, err)
	require.NoError(t, reused.Close())
	select {
	case <-s.Running():
		t.Fatal("reported readiness on bind failure")
	default:
	}
}

func startTestService(t *testing.T, s *Service) <-chan error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- s.Start(ctx) }()
	select {
	case <-s.Running():
	case err := <-done:
		t.Fatalf("Start ended before readiness: %v", err)
	case <-ctx.Done():
		t.Fatal("router startup timed out")
	}
	return done
}

func stopTestService(t *testing.T, s *Service, done <-chan error) {
	t.Helper()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(s.Stop)
	}
	wg.Wait()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("router did not stop")
	}
	require.Error(t, s.Start(t.Context()))
}

func TestEmptyServiceCanStop(t *testing.T) {
	s, err := TryNewService(&configpkg.Config{}, newTestLogger(), t.Context(), ServiceDependencies{})
	require.NoError(t, err)
	require.Error(t, s.Publish(t.Context(), "a", nil))
	done := startTestService(t, s)
	stopTestService(t, s, done)
}

func handlerSamples(t *testing.T, name string) uint64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() != "protoflow_channel_handler_execution_time_seconds" {
			continue
		}
		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				if label.GetName() == "handler_name" && label.GetValue() == name {
					return metric.GetHistogram().GetSampleCount()
				}
			}
		}
	}
	return 0
}

func TestChannelReadinessMetricsAndRedaction(t *testing.T) {
	var logs bytes.Buffer
	log := loggingpkg.NewSlogServiceLogger(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	const private = "private-canary-for-test"
	s, err := TryNewService(&configpkg.Config{MetricsEnabled: true, NATSURL: "nats://" + private + "@example.org"}, log, t.Context(), ServiceDependencies{})
	require.NoError(t, err)
	received := make(chan string, 1)
	name := fmt.Sprintf("handler-%d", time.Now().UnixNano())
	cfg := MessageHandlerRegistration{Name: name, ConsumeQueue: "test.events", Handler: func(m *message.Message) ([]*message.Message, error) {
		received <- m.UUID
		return nil, nil
	}}
	require.NoError(t, RegisterMessageHandler(s, cfg))
	require.ErrorContains(t, RegisterMessageHandler(s, cfg), "already registered")
	done := startTestService(t, s)
	msg := message.NewMessage("known-id", []byte(private))
	msg.Metadata.Set("Authorization", private)
	require.NoError(t, s.Publish(t.Context(), cfg.ConsumeQueue, msg))
	select {
	case id := <-received:
		require.Equal(t, msg.UUID, id)
	case <-time.After(3 * time.Second):
		t.Fatal("lost first message")
	}
	require.Eventually(t, func() bool { return handlerSamples(t, name) > 0 }, 3*time.Second, 10*time.Millisecond)
	stopTestService(t, s, done)
	require.EqualValues(t, 1, handlerSamples(t, name))
	require.Contains(t, logs.String(), "known-id")
	require.NotContains(t, logs.String(), private)
}

func TestCloudEventStatsAndReadOnlyHandlerList(t *testing.T) {
	s, err := TryNewService(&configpkg.Config{WebUIEnabled: true}, newTestLogger(), t.Context(), ServiceDependencies{})
	require.NoError(t, err)
	defer s.Stop()
	s.StartWebUIServer()
	s.StartWebUIServer()
	get := func(method string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.httpServers[8081].ServeHTTP(rec, httptest.NewRequest(method, "/api/handlers", nil))
		return rec
	}
	require.JSONEq(t, "[]", get("GET").Body.String())
	require.Equal(t, http.StatusMethodNotAllowed, get("POST").Code)
	handle := func(context.Context, ce.Event) error { return nil }
	require.NoError(t, s.ConsumeEvents("orders.created", handle))
	require.Error(t, s.ConsumeEvents("orders.created", handle))
	require.Contains(t, get("GET").Body.String(), "cloudevents-orders.created")
	require.Len(t, s.handlers, 1)
	stats := s.handlers[0].Stats
	h := wrapHandlerWithStats(func(*message.Message) ([]*message.Message, error) { panic("panic") }, stats, defaultErrorClassifier)
	require.Panics(t, func() { _, _ = h(message.NewMessage("event", nil)) })
	require.EqualValues(t, 1, stats.MessagesFailed)
	require.Zero(t, stats.Backlog.InFlight)
}

func TestServiceRetryAndPoisonDefaults(t *testing.T) {
	s := newTestService(t)
	s.Conf = &configpkg.Config{RetryMaxRetries: 2, RetryInitialInterval: time.Millisecond, RetryMaxInterval: time.Millisecond}
	var calls int
	var h message.HandlerFunc = func(*message.Message) ([]*message.Message, error) { calls++; return nil, errors.New("temporary") }
	for _, reg := range DefaultMiddlewares() {
		if reg.Name == "retry" || reg.Name == "poison_queue" {
			mw, err := reg.Builder(s)
			require.NoError(t, err)
			if reg.Name == "poison_queue" {
				require.Nil(t, mw)
				continue
			}
			h = mw(h)
		}
	}
	_, err := h(message.NewMessage("event", nil))
	require.Error(t, err)
	require.Equal(t, 3, calls)
	require.True(t, unprocessable(fmt.Errorf("wrapped: %w", ce.ErrUnprocessable)))
}
