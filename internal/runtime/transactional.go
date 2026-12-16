package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/drblury/protoflow/transport/postgres"
)

func (s *Service) validateWithoutInbox(deps ServiceDependencies) error {
	if len(deps.PostgresSubscriptions) != 0 {
		return errors.New("protoflow: PostgresSubscriptions requires PostgreSQL transactions")
	}
	if s.Conf.PostgresMaxInterruptions != 0 || s.Conf.PostgresRequireSchema {
		return errors.New("protoflow: PostgresMaxInterruptions and PostgresRequireSchema require PostgreSQL transactions")
	}
	if s.Conf.PostgresTimeouts != (postgres.TransactionTimeouts{}) {
		return errors.New("protoflow: PostgresTimeouts requires PostgreSQL transactions")
	}
	if deps.PublishOnly {
		return errors.New("protoflow: publish-only registration requires PostgreSQL transactions")
	}
	return nil
}

// Require one native queue for both directions. Combining this guarantee
// with an external outbox or a poison publisher would reopen the dual write.
func (s *Service) configureInbox(ctx context.Context, deps ServiceDependencies) error {
	if !deps.PostgresTransactions {
		return s.validateWithoutInbox(deps)
	}
	t, ok := s.publisher.(*postgres.Transport)
	if !ok || t == nil || s.subscriber != t || deps.Outbox != nil || s.Conf.PoisonQueue != "" {
		return errors.New("protoflow: transactional handlers require one native PostgreSQL transport, native dead letters and no separate outbox")
	}
	inbox, err := t.OpenInboxWithTimeouts(ctx, s.Conf.PostgresTimeouts)
	if err != nil {
		return err
	}
	if err := inbox.SetInterruptionLimit(s.Conf.PostgresMaxInterruptions); err != nil {
		return err
	}
	if err := t.EnsureSubscriptions(ctx, deps.PostgresSubscriptions); err != nil {
		return err
	}
	s.namedSources = make(map[string]bool, len(deps.PostgresSubscriptions))
	for topic := range deps.PostgresSubscriptions {
		s.namedSources[topic] = true
	}
	s.inbox = inbox
	s.queue = t
	s.publishOnly = deps.PublishOnly
	if s.operationsRequested(deps) {
		return t.EnableHistory(ctx)
	}
	return nil
}

// PostgresTransactionsEnabled reports whether the service was constructed
// with a transactional PostgreSQL transport in both directions.
func (s *Service) PostgresTransactionsEnabled() bool { return s != nil && s.inbox != nil }

// PostgresWritable checks both lifecycle readiness and a live connection
// from the transactional queue pool. Apply a short deadline. This probe
// cannot guarantee a later commit and must stay out of liveness checks.
func (s *Service) PostgresWritable(ctx context.Context) error {
	if !s.PostgresTransactionsEnabled() {
		return errors.New("protoflow: enable PostgreSQL transactions to probe the queue")
	}
	if err := s.Ready(ctx); err != nil {
		return err
	}
	return s.queue.CheckWritable(ctx)
}

// PostgresTransaction groups SQL and publications for an existing durable
// claim. This has no automatic deduplication. Use PostgresRequest for ingress.
func (s *Service) PostgresTransaction(ctx context.Context, fn func(context.Context) error) error {
	if !s.PostgresTransactionsEnabled() {
		return errors.New("protoflow: PostgresTransaction requires PostgreSQL transactions")
	}
	if err := s.Ready(ctx); err != nil {
		return err
	}
	return s.inbox.Transact(ctx, fn)
}

// PostgresRequest commits an idempotency record, the callback's SQL writes
// and publications in one transaction. Run only after authenticating the
// caller. Scope the key to the caller and operation, and fingerprint all
// effective inputs. Retry the original key on an ambiguous commit error.
func (s *Service) PostgresRequest(ctx context.Context, scope, key string, input []byte, fn func(context.Context) ([]byte, error)) ([]byte, bool, error) {
	if !s.PostgresTransactionsEnabled() {
		return nil, false, errors.New("protoflow: enable PostgreSQL transactions to use PostgresRequest")
	}
	if err := s.Ready(ctx); err != nil {
		return nil, false, err
	}
	return s.inbox.Request(ctx, scope, key, input, fn)
}

// Drain stops new PostgreSQL claims and waits for active handlers, including
// their acknowledgements. Stop HTTP admission first. Cancel StartContext
// afterwards, including when a drain times out. Drain cannot be reversed.
func (s *Service) Drain(ctx context.Context) error {
	if s == nil || s.queue == nil {
		return errors.New("protoflow: drain requires PostgreSQL transactions")
	}
	s.draining.Store(true)
	return s.queue.Drain(ctx)
}

// The typed handler and route expansion run inside the same transaction.
// Return no messages to Watermill. They are already durably queued when
// the handler returns, including every individual fan-out destination.
func (s *Service) transactional(cfg handlerRegistration) message.HandlerFunc {
	return func(m *message.Message) ([]*message.Message, error) {
		started := time.Now()
		original := m.Context()
		_, err := s.inbox.Consume(original, cfg.ConsumeQueue, m, func(ctx context.Context) error {
			// A raw callback must never be able to acknowledge the broker's
			// input while business writes are uncommitted. Isolate payload and
			// metadata too so a failed attempt cannot mutate its retry.
			input := m.Copy()
			input.Payload = bytes.Clone(m.Payload)
			input.SetContext(ctx)
			out, err := cfg.Handler(input)
			if err != nil {
				return err
			}
			if err = checkSettlement(input); err != nil {
				return err
			}
			for _, next := range out {
				topic, err := outputTopic(cfg, next)
				if err != nil {
					return err
				}
				restoreCorrelation(next, ctx, firstCorrelation(next, input))
				if err = s.Publish(ctx, topic, next); err != nil {
					return err
				}
			}
			return s.track(ctx, "processed", cfg.ConsumeQueue, input, started)
		})
		return nil, err
	}
}

func checkSettlement(m *message.Message) error {
	select {
	case <-m.Acked():
		return errors.New("protoflow: return success instead of acknowledging a transactional message")
	case <-m.Nacked():
		return errors.New("protoflow: return an error instead of rejecting a transactional message")
	default:
		return nil
	}
}

func firstCorrelation(out, in *message.Message) string {
	if v := messageCorrelation(out); v != "" {
		return v
	}
	if v := CorrelationIDFromContext(out.Context()); v != "" {
		return v
	}
	return messageCorrelation(in)
}

func outputTopic(cfg handlerRegistration, m *message.Message) (string, error) {
	if m == nil {
		return "", errors.New("protoflow: nil transactional handler output")
	}
	if cfg.routes != nil {
		i, ok := m.Context().Value(routeDestination{}).(int)
		if !ok || i < 0 || i >= len(cfg.routes.Outputs) {
			return "", errors.New("protoflow: missing transactional route destination")
		}
		return cfg.routes.Outputs[i], nil
	}
	if cfg.PublishQueue == "" {
		return "", fmt.Errorf("protoflow: handler %q returned messages without an output", cfg.Name)
	}
	return cfg.PublishQueue, nil
}

func (s *Service) track(ctx context.Context, kind, topic string, m *message.Message, started time.Time) error {
	if s.operations == nil {
		return nil
	}
	item := s.operations.event(topic, m)
	item.Kind = kind
	item.DurationMS = float64(time.Since(started)) / float64(time.Millisecond)
	return s.queue.RecordActivity(ctx, item)
}

func (s *Service) enqueue(ctx context.Context, topic string, msgs []*message.Message) error {
	started := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.queue.PublishContext(ctx, topic, msgs...); err != nil {
		return err
	}
	// A failed observation after a standalone publication must not turn a
	// committed delivery into a publish error. In a transaction it rolls back.
	_, atomic := postgres.Tx(ctx)
	for _, m := range msgs {
		if err := s.track(ctx, "published", topic, m, started); err != nil && atomic {
			return err
		}
	}
	return nil
}
