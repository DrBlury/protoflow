package runtime

import (
	"context"
	"fmt"
	"sync"

	"github.com/ThreeDotsLabs/watermill/message"

	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
)

// A subscription is opened before the Watermill router starts. Watermill
// starts handlers one by one and waits for every registered handler to exit.
// Returning a subscription error halfway through that loop otherwise leaves
// a waiter behind and permits early consumers to run against a partial graph.
type subscription struct {
	name, topic string
	outputs     []string
	routed      bool
	source      message.Subscriber
	deliveries  chan *message.Message
	closeSource func() error
}

func (s *Service) registerSubscription(cfg handlerRegistration) *subscription {
	sub := &subscription{
		name: cfg.Name, topic: cfg.ConsumeQueue, source: cfg.Subscriber,
		outputs: cfg.destinations(), routed: cfg.routes != nil,
		closeSource: sync.OnceValue(cfg.Subscriber.Close),
	}
	s.subscriptions = append(s.subscriptions, sub)
	return sub
}

// Subscribe supplies the already-open stream to Watermill's decorators.
func (sub *subscription) Subscribe(context.Context, string) (<-chan *message.Message, error) {
	return sub.deliveries, nil
}

func (sub *subscription) Close() error { return sub.closeSource() }

func (s *Service) openSubscriptions(ctx context.Context, fail context.CancelCauseFunc) error {
	if s.publishOnly {
		return nil
	}
	for _, sub := range s.subscriptions {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		stream, err := sub.source.Subscribe(ctx, sub.topic)
		if err != nil {
			return fmt.Errorf("protoflow: subscribe handler %q to %q: %w", sub.name, sub.topic, err)
		}
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if stream == nil {
			return sub.lost()
		}

		// Detect an immediately closed stream before reporting readiness.
		// Keep a pending first delivery until the entire graph is connected.
		var first *message.Message
		select {
		case first = <-stream:
			if first == nil {
				return sub.lost()
			}
		default:
		}
		sub.deliveries = make(chan *message.Message)
		s.subscriptionWG.Go(func() { sub.forward(ctx, fail, stream, first) })
	}
	return context.Cause(ctx)
}

func (sub *subscription) lost() error {
	return fmt.Errorf("%w: handler %q on %q", errspkg.ErrSubscriptionLost, sub.name, sub.topic)
}

// A closed input terminates the whole service. Continuing to accept work
// after just one required downstream handler disappears can lose messages.
func (sub *subscription) forward(ctx context.Context, fail context.CancelCauseFunc, stream <-chan *message.Message, pending *message.Message) {
	defer close(sub.deliveries)
	for {
		if pending == nil {
			select {
			case <-ctx.Done():
				return
			case pending = <-stream:
			}
			if pending == nil {
				fail(sub.lost())
				return
			}
		}
		if ctx.Err() != nil {
			pending.Nack()
			return
		}
		select {
		case <-ctx.Done():
			pending.Nack()
			return
		case sub.deliveries <- pending:
			pending = nil
		}
	}
}
