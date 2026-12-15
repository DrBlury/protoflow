package runtime

import (
	"errors"
	"reflect"
	"sync"

	"github.com/ThreeDotsLabs/watermill/message"
	transportpkg "github.com/drblury/protoflow/internal/runtime/transport"
)

// Watermill closes components per handler. A service shares the default
// transport across handlers, and several transports use one object for both
// directions. Defer publisher shutdown until the router has drained handlers.
// Subscribers must honor their subscription context on shutdown.
type ownedPublisher struct{ message.Publisher }

func (ownedPublisher) Close() error { return nil }

type ownedSubscriber struct {
	message.Subscriber
	close func() error
}

func (s ownedSubscriber) Close() error {
	if s.close == nil {
		return nil
	}
	return s.close()
}

func (s *Service) ownTransport(t transportpkg.Transport) {
	s.publisher, s.subscriber = t.Publisher, t.Subscriber
	if s.publisher != nil {
		s.closePublisher = sync.OnceValue(s.publisher.Close)
	}
	if s.subscriber != nil {
		s.closeSubscriber = sync.OnceValue(s.subscriber.Close)
		// Compare pointer identity without comparing uncomparable adapter values.
		if reflect.ValueOf(s.publisher) == reflect.ValueOf(s.subscriber) {
			s.closeSubscriber = nil
		}
	}
}

func (s *Service) releaseTransport() error {
	var err error
	// A handler-specific subscriber can have opened before another one
	// failed. The router never ran in that case, so close it here as well.
	for _, sub := range s.subscriptions {
		if _, shared := sub.source.(ownedSubscriber); !shared {
			err = errors.Join(err, sub.Close())
		}
	}
	if s.closeSubscriber != nil {
		err = errors.Join(err, s.closeSubscriber())
	}
	if s.closePublisher != nil {
		err = errors.Join(err, s.closePublisher())
	}
	return err
}
