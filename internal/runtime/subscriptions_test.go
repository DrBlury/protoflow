package runtime

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"

	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
)

type scriptedSubscription struct {
	messages     chan *message.Message
	subscribeErr error
	closeErr     error
	closes       atomic.Int32
}

func (s *scriptedSubscription) Subscribe(context.Context, string) (<-chan *message.Message, error) {
	return s.messages, s.subscribeErr
}
func (s *scriptedSubscription) Close() error {
	s.closes.Add(1)
	return s.closeErr
}

func subscribeFixture(t *testing.T, svc *Service, name string, sub *scriptedSubscription, observations chan<- string) {
	t.Helper()
	require.NoError(t, RegisterMessageHandler(svc, MessageHandlerRegistration{
		Name: name, ConsumeQueue: "orders." + name, Subscriber: sub,
		Handler: func(m *message.Message) ([]*message.Message, error) {
			observations <- m.UUID
			return nil, nil
		},
	}))
}

func TestPartialStartupNeverRunsHandlersOrLeavesWaiters(t *testing.T) {
	// synctest catches a blocked Watermill watcher surviving failed startup.
	synctest.Test(t, func(t *testing.T) {
		for range 4 {
			svc := newTestService(t)
			observed := make(chan string, 1)
			input := message.NewMessage("already-queued", nil)
			first := &scriptedSubscription{messages: make(chan *message.Message, 1)}
			first.messages <- input
			second := &scriptedSubscription{subscribeErr: errors.New("cannot subscribe"), closeErr: errors.New("close failed")}
			subscribeFixture(t, svc, "created", first, observed)
			subscribeFixture(t, svc, "priced", second, observed)
			err := svc.StartContext(t.Context())
			require.ErrorIs(t, err, second.subscribeErr)
			require.ErrorIs(t, err, second.closeErr)
			require.ErrorIs(t, svc.WaitReady(t.Context()), second.subscribeErr)
			require.Empty(t, observed)
			select {
			case <-input.Nacked():
			default:
				t.Fatal("pending message left unacknowledged on failed startup")
			}
			select {
			case <-svc.Running():
				t.Fatal("failed startup reported ready")
			default:
			}
			svc.Stop()
			require.EqualValues(t, 1, first.closes.Load())
			require.EqualValues(t, 1, second.closes.Load())
		}
	})
}

func TestRejectUnavailableSubscription(t *testing.T) {
	closed := make(chan *message.Message)
	close(closed)
	for _, stream := range []chan *message.Message{nil, closed} {
		svc := newTestService(t)
		subscribeFixture(t, svc, "closed", &scriptedSubscription{messages: stream}, nil)
		err := svc.StartContext(t.Context())
		require.ErrorIs(t, err, errspkg.ErrSubscriptionLost)
		require.ErrorContains(t, err, "orders.closed")
		require.ErrorIs(t, svc.Ready(t.Context()), errspkg.ErrServiceStopped)
	}
}

func TestSubscriptionLossFailsWholeService(t *testing.T) {
	for _, single := range []bool{false, true} {
		svc := newTestService(t)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		observed := make(chan string, 2)
		source := &scriptedSubscription{messages: make(chan *message.Message, 1)}
		source.messages <- message.NewMessage("first", nil)
		subscribeFixture(t, svc, "created", source, observed)
		if !single {
			subscribeFixture(t, svc, "priced", &scriptedSubscription{messages: make(chan *message.Message)}, observed)
		}
		done := make(chan error, 1)
		go func() { done <- svc.StartContext(ctx) }()
		require.NoError(t, svc.WaitReady(ctx))
		select {
		case id := <-observed:
			require.Equal(t, "first", id)
		case <-ctx.Done():
			t.Fatal("queued first message lost")
		}
		close(source.messages)
		select {
		case err := <-done:
			require.ErrorIs(t, err, errspkg.ErrSubscriptionLost)
			require.ErrorContains(t, err, "orders.created")
		case <-ctx.Done():
			t.Fatal("did not stop after losing a subscription")
		}
		require.ErrorIs(t, svc.Ready(ctx), errspkg.ErrSubscriptionLost)
		require.ErrorIs(t, svc.WaitReady(ctx), errspkg.ErrServiceStopped)
		require.ErrorIs(t, svc.PublishJSON(ctx, "orders.created", 42, nil), errspkg.ErrServiceStopped)
		require.EqualValues(t, 1, source.closes.Load())
		cancel()
	}
}

func TestStartContextCancellationIsNormalShutdown(t *testing.T) {
	svc := newTestService(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sub := &scriptedSubscription{messages: make(chan *message.Message)}
	subscribeFixture(t, svc, "created", sub, nil)
	done := make(chan error, 1)
	go func() { done <- svc.StartContext(ctx) }()
	require.NoError(t, svc.WaitReady(t.Context()))
	cancel()
	require.ErrorIs(t, svc.Ready(t.Context()), errspkg.ErrServiceStopped)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation failed to stop the service")
	}
	require.EqualValues(t, 1, sub.closes.Load())
}
