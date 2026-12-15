package runtime

import (
	"errors"
	"fmt"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/ThreeDotsLabs/watermill/message/router/middleware"

	ce "github.com/drblury/protoflow/internal/runtime/cloudevents"
	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
	handlerpkg "github.com/drblury/protoflow/internal/runtime/handlers"
	idspkg "github.com/drblury/protoflow/internal/runtime/ids"
)

// PoisonQueueMiddleware forwards rejected messages matching filter. A nil
// filter selects permanently malformed or unprocessable messages.
func PoisonQueueMiddleware(filter func(error) bool) MiddlewareRegistration {
	return PoisonQueueWithMetrics(filter, nil)
}

// PoisonQueueWithMetrics records successful poison deliveries by source topic
// and handler. Use this in place of PoisonQueueMiddleware in a custom chain.
func PoisonQueueWithMetrics(filter func(error) bool, metrics *DLQMetrics) MiddlewareRegistration {
	return MiddlewareRegistration{
		Name: "poison_queue",
		Builder: func(s *Service) (message.HandlerMiddleware, error) {
			return s.poisonMiddlewareWithFilter(filter, metrics)
		},
	}
}

func (s *Service) poisonMiddlewareWithFilter(filter func(error) bool, metrics *DLQMetrics) (message.HandlerMiddleware, error) {
	if s.Conf == nil {
		return nil, errspkg.ErrConfigRequired
	}
	if s.publisher == nil {
		return nil, errspkg.ErrPublisherRequired
	}
	topic := s.Conf.PoisonQueue
	if topic == "" {
		return nil, middleware.ErrInvalidPoisonQueueTopic
	}
	if filter == nil {
		filter = unprocessable
	}

	return func(next message.HandlerFunc) message.HandlerFunc {
		return func(msg *message.Message) ([]*message.Message, error) {
			started := time.Now()
			out, err := next(msg)
			if err == nil || !filter(err) || message.SubscribeTopicFromCtx(msg.Context()) == topic {
				return out, err
			}
			if pubErr := s.publisher.Publish(topic, poisonDelivery(msg, err)); pubErr != nil {
				// Preserve both causes so the caller can see the failed forward.
				return nil, errors.Join(err, fmt.Errorf("publish to poison queue: %w", pubErr))
			}
			markPoisoned(msg.Context())
			if metrics != nil {
				ctx := msg.Context()
				retries, _ := ctx.Value(retryAttemptKey{}).(int)
				metrics.RecordMessageToDLQ(message.SubscribeTopicFromCtx(ctx), message.HandlerNameFromCtx(ctx), retries, time.Since(started))
			}
			// Only acknowledge the input once forwarding succeeded. Never
			// publish partial outputs from a handler that failed.
			return nil, nil
		}
	}, nil
}

// SQL queues require unique UUIDs. The input is still present until its
// acknowledgement, so create a new delivery and retain the original UUID.
func poisonDelivery(msg *message.Message, cause error) *message.Message {
	out := msg.CopyWithContext()
	out.UUID = idspkg.CreateULID()
	out.Metadata.Set(handlerpkg.MetadataKeyOriginalUUID, msg.UUID)
	out.Metadata.Set(middleware.ReasonForPoisonedKey, cause.Error())
	out.Metadata.Set(middleware.PoisonedTopicKey, message.SubscribeTopicFromCtx(msg.Context()))
	out.Metadata.Set(middleware.PoisonedHandlerKey, message.HandlerNameFromCtx(msg.Context()))
	out.Metadata.Set(middleware.PoisonedSubscriberKey, message.SubscriberNameFromCtx(msg.Context()))
	delete(out.Metadata, "protoflow_delay")
	delete(out.Metadata, ce.ExtDelayMs)
	delete(out.Metadata, ce.ExtNextAttemptAt)
	return out
}
