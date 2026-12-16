package runtime

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	"github.com/ThreeDotsLabs/watermill/message"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
	handlerpkg "github.com/drblury/protoflow/internal/runtime/handlers"
	idspkg "github.com/drblury/protoflow/internal/runtime/ids"
	metadatapkg "github.com/drblury/protoflow/internal/runtime/metadata"
)

var protoJSONMarshalOptions = protojson.MarshalOptions{
	EmitUnpopulated: true,
}

// Producer emits proto-based events onto the configured transport.
type Producer interface {
	PublishProto(ctx context.Context, topic string, event proto.Message, metadata metadatapkg.Metadata) error
}

// NewMessageFromProto converts the provided proto message into a Watermill message with
// the standard metadata required by the event pipeline.
func NewMessageFromProto(event proto.Message, metadata metadatapkg.Metadata) (*message.Message, error) {
	if handlerpkg.IsNilPayload(event) {
		return nil, errspkg.ErrEventPayloadRequired
	}

	payload, err := protoJSONMarshalOptions.Marshal(event)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal event payload: %w", err)
	}

	msg := message.NewMessage(idspkg.CreateULID(), payload)
	msg.Metadata = metadatapkg.ToWatermill(metadata)
	msg.Metadata[handlerpkg.MetadataKeyEventSchema] = fmt.Sprintf("%T", event)
	return msg, nil
}

// PublishProto marshals the proto payload and publishes it to the provided topic.
func PublishProto(ctx context.Context, publisher message.Publisher, topic string, event proto.Message, metadata metadatapkg.Metadata) error {
	if publisher == nil {
		return errspkg.ErrPublisherRequired
	}
	if topic == "" {
		return errspkg.ErrTopicRequired
	}

	msg, err := NewMessageFromProto(event, metadata)
	if err != nil {
		return err
	}

	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	attachPublishContext(ctx, msg)

	return publisher.Publish(topic, msg)
}

// PublishProto emits the event using the Service publisher so HTTP handlers can
// create events without touching the internal Watermill APIs directly.
func (s *Service) PublishProto(ctx context.Context, topic string, event proto.Message, metadata metadatapkg.Metadata) error {
	if s == nil {
		return errspkg.ErrServiceRequired
	}
	msg, err := NewMessageFromProto(event, metadata)
	if err != nil {
		return err
	}
	return s.Publish(ctx, topic, msg)
}

// JSONProducer emits plain JSON payloads without a CloudEvents envelope.
type JSONProducer interface {
	PublishJSON(ctx context.Context, topic string, value any, metadata metadatapkg.Metadata) error
}

// CheckedJSONProducer offers opt-in, local type checking at the point of
// publication without adding a method to existing JSONProducer implementations.
type CheckedJSONProducer interface {
	PublishCheckedJSON(ctx context.Context, topic string, value any, metadata metadatapkg.Metadata) error
}

// PublishCheckedJSON checks the exact bytes about to be published against
// every JSON and Protobuf input registered here for topic. A DecodeError stops
// the publish before transport I/O. It does not invoke handlers, middleware or
// business validators. Use side-effect-free JSON codecs.
// Topics without a local typed input publish normally. Register before use.
func (s *Service) PublishCheckedJSON(ctx context.Context, topic string, value any, metadata metadatapkg.Metadata) error {
	if err := s.publishError(ctx, topic); err != nil {
		return err
	}
	msg, err := handlerpkg.NewMessageFromJSON(value, metadata)
	if err != nil {
		return err
	}
	s.handlersMu.RLock()
	checks := slices.Clone(s.inputChecks[topic])
	s.handlersMu.RUnlock()
	for _, check := range checks {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		// Isolate custom unmarshallers from one another and the actual message.
		if err := check(bytes.Clone(msg.Payload)); err != nil {
			return err
		}
	}
	return s.Publish(ctx, topic, msg)
}

// PublishJSON sends a JSON message for RegisterJSONHandler. A correlation ID
// in metadata takes priority over an ID attached to ctx.
func (s *Service) PublishJSON(ctx context.Context, topic string, value any, metadata metadatapkg.Metadata) error {
	if s == nil {
		return errspkg.ErrServiceRequired
	}
	msg, err := handlerpkg.NewMessageFromJSON(value, metadata)
	if err != nil {
		return err
	}
	return s.Publish(ctx, topic, msg)
}
