package runtime

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"

	ce "github.com/drblury/protoflow/internal/runtime/cloudevents"
	configpkg "github.com/drblury/protoflow/internal/runtime/config"
	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
)

func TestReadinessTracksLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	svc, err := TryNewService(&configpkg.Config{}, newTestLogger(), ctx, ServiceDependencies{})
	require.NoError(t, err)
	defer svc.Stop()
	require.ErrorIs(t, svc.Ready(ctx), errspkg.ErrServiceNotReady)

	stopped, stop := context.WithCancel(ctx)
	stop()
	require.ErrorIs(t, svc.WaitReady(stopped), context.Canceled)
	require.ErrorIs(t, svc.Ready(stopped), context.Canceled)
	require.ErrorIs(t, svc.PublishJSON(stopped, "orders", false, nil), context.Canceled)

	done := make(chan error, 1)
	go func() { done <- svc.Start(ctx) }()
	require.NoError(t, svc.WaitReady(ctx))
	require.NoError(t, svc.Ready(ctx))
	require.ErrorIs(t, svc.Start(ctx), errspkg.ErrServiceStarted)
	require.ErrorIs(t, svc.ConsumeEvents("late", func(context.Context, ce.Event) error { return nil }), errspkg.ErrServiceStarted)
	require.ErrorIs(t, svc.RegisterMiddleware(RecovererMiddleware()), errspkg.ErrServiceStarted)
	svc.Stop()
	require.ErrorIs(t, svc.Ready(ctx), errspkg.ErrServiceStopped)
	require.ErrorIs(t, svc.WaitReady(ctx), errspkg.ErrServiceStopped)
	require.ErrorIs(t, svc.PublishJSON(ctx, "orders", 0, nil), errspkg.ErrServiceStopped)
	require.ErrorIs(t, svc.Start(ctx), errspkg.ErrServiceStopped)
	require.NoError(t, <-done)
}

func TestWaitReadySurfacesSubscriptionFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	cause := errors.New("subscription unavailable")
	svc := newTestService(t)
	svc.subscriber = &testSubscriber{err: cause}
	require.NoError(t, svc.ConsumeEvents("orders", func(context.Context, ce.Event) error { return nil }))
	done := make(chan error, 1)
	go func() { done <- svc.Start(ctx) }()
	err := svc.WaitReady(ctx)
	require.ErrorIs(t, err, errspkg.ErrServiceStopped)
	require.ErrorIs(t, err, cause)
	require.ErrorIs(t, <-done, cause)
}

func TestStopBeforeStartUnblocksWaiters(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	svc := newTestService(t)
	var waiters sync.WaitGroup
	for range 24 {
		waiters.Go(func() {
			if err := svc.WaitReady(ctx); !errors.Is(err, errspkg.ErrServiceStopped) {
				t.Errorf("WaitReady returned %v", err)
			}
		})
	}
	svc.Stop()
	waiters.Wait()
	require.ErrorIs(t, svc.RegisterMiddleware(RecovererMiddleware()), errspkg.ErrServiceStopped)
	var nilService *Service
	require.ErrorIs(t, nilService.WaitReady(ctx), errspkg.ErrServiceRequired)
	require.ErrorIs(t, nilService.Ready(ctx), errspkg.ErrServiceRequired)
}

func TestRejectIncompleteHandlerDependencies(t *testing.T) {
	svc := newTestService(t)
	cfg := MessageHandlerRegistration{
		Name: "orders", ConsumeQueue: "orders", PublishQueue: "receipts",
		Handler: func(*message.Message) ([]*message.Message, error) { return nil, nil },
	}
	svc.publisher = nil
	require.ErrorIs(t, RegisterMessageHandler(svc, cfg), errspkg.ErrPublisherRequired)
	svc.subscriber = nil
	require.ErrorIs(t, RegisterMessageHandler(svc, cfg), errspkg.ErrSubscriberRequired)
	require.Empty(t, svc.handlers)
}

type connectedPublisher struct {
	message.Publisher
	connected atomic.Bool
}

func (p *connectedPublisher) TransportConnected() bool { return p.connected.Load() }

type connectedSubscriber struct {
	message.Subscriber
	connected atomic.Bool
}

func (s *connectedSubscriber) TransportConnected() bool { return s.connected.Load() }

func TestReadinessTracksConnectionRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	svc := newTestService(t)
	pub := &connectedPublisher{Publisher: svc.publisher}
	sub := &connectedSubscriber{Subscriber: svc.subscriber}
	svc.publisher, svc.subscriber = pub, sub
	require.ErrorIs(t, svc.Ready(ctx), errspkg.ErrServiceNotReady)
	done := make(chan error, 1)
	go func() { done <- svc.StartContext(ctx) }()
	defer svc.Stop()
	require.ErrorIs(t, svc.WaitReady(ctx), errspkg.ErrTransportDisconnected)
	for _, state := range []struct{ publish, subscribe bool }{
		{true, false}, {false, true}, {true, true}, {false, false}, {true, true},
	} {
		pub.connected.Store(state.publish)
		sub.connected.Store(state.subscribe)
		if state.publish && state.subscribe {
			require.NoError(t, svc.Ready(ctx))
			require.NoError(t, svc.WaitReady(ctx))
		} else {
			require.ErrorIs(t, svc.Ready(ctx), errspkg.ErrTransportDisconnected)
			require.ErrorIs(t, svc.WaitReady(ctx), errspkg.ErrTransportDisconnected)
		}
	}
	pub.connected.Store(false)
	svc.Stop()
	require.ErrorIs(t, svc.Ready(ctx), errspkg.ErrServiceStopped)
	require.NoError(t, <-done)
}
