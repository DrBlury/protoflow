package handlers

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/ThreeDotsLabs/watermill/message"

	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
	idspkg "github.com/drblury/protoflow/internal/runtime/ids"
	jsoncodec "github.com/drblury/protoflow/internal/runtime/jsoncodec"
	loggingpkg "github.com/drblury/protoflow/internal/runtime/logging"
	metadatapkg "github.com/drblury/protoflow/internal/runtime/metadata"
)

// JSONHandlerRegistration wires a typed JSON handler to the router.
type JSONHandlerRegistration[T any, O any] struct {
	Name         string
	ConsumeQueue string
	PublishQueue string
	Handler      JSONMessageHandler[T, O]
}

// JSONMessageContext exposes the incoming payload and metadata for JSON handlers.
type JSONMessageContext[T any] struct {
	MessageContextBase
	Payload T
}

// JSONMessageOutput represents an event emitted by a JSON handler.
type JSONMessageOutput[T any] struct {
	Message  T
	Metadata metadatapkg.Metadata
}

// JSONMessageHandler processes a JSON payload and returns the events to publish.
type JSONMessageHandler[T any, O any] func(ctx context.Context, event JSONMessageContext[T]) ([]JSONMessageOutput[O], error)

// BuildJSONHandler converts a typed JSON handler into a Watermill handler.
func BuildJSONHandler[T any, O any](handler JSONMessageHandler[T, O], logger loggingpkg.ServiceLogger) (message.HandlerFunc, error) {
	if handler == nil {
		return nil, errspkg.ErrHandlerRequired
	}

	prototypeFactory, err := jsonPrototypeFactory[T]()
	if err != nil {
		return nil, err
	}

	return func(msg *message.Message) ([]*message.Message, error) {
		typed := prototypeFactory()

		if err := decodeJSON(msg.Payload, typed); err != nil {
			return nil, err
		}

		ctx := JSONMessageContext[T]{
			MessageContextBase: MessageContextBase{
				Metadata: metadatapkg.FromWatermill(msg.Metadata),
				Logger:   logger,
			},
			Payload: typed,
		}

		outgoing, err := handler(msg.Context(), ctx)
		if err != nil {
			return nil, err
		}

		return convertJSONOutputs(outgoing, ctx.Metadata)
	}, nil
}

func decodeJSON(data []byte, target any) error {
	if err := jsoncodec.Unmarshal(data, target); err != nil {
		return &errspkg.DecodeError{Format: "JSON", Err: err}
	}
	return nil
}

// JSONInputCheck decodes into a new instance of the handler's input without
// invoking the handler. Keep the decoding path identical to BuildJSONHandler.
func JSONInputCheck[T any]() (func([]byte) error, error) {
	makeInput, err := jsonPrototypeFactory[T]()
	if err != nil {
		return nil, err
	}
	return func(data []byte) error { return decodeJSON(data, makeInput()) }, nil
}

func jsonPrototypeFactory[T any]() (func() T, error) {
	var zero T
	typ := reflect.TypeOf(zero)
	if typ == nil {
		return nil, errspkg.ErrConsumeMessageTypeRequired
	}
	if typ.Kind() != reflect.Pointer {
		return nil, errspkg.ErrConsumeMessagePointerNeeded
	}
	elem := typ.Elem()
	return func() T {
		clone := reflect.New(elem).Interface()
		return clone.(T)
	}, nil
}

func convertJSONOutputs[T any](outputs []JSONMessageOutput[T], fallback metadatapkg.Metadata) ([]*message.Message, error) {
	if len(outputs) == 0 {
		return nil, nil
	}

	result := make([]*message.Message, len(outputs))
	for i, out := range outputs {

		metadata := out.Metadata
		if metadata == nil {
			metadata = fallback
		}
		msg, err := NewMessageFromJSON(out.Message, metadata)
		if errors.Is(err, errspkg.ErrEventPayloadRequired) {
			return nil, errors.New("json handler emitted zero-value message")
		}
		if err != nil {
			return nil, err
		}
		result[i] = msg
	}
	return result, nil
}

// NewMessageFromJSON builds a Watermill message with a fresh ID and its own
// copy of metadata. Valid JSON values include false, 0 and the empty string.
func NewMessageFromJSON(value any, metadata metadatapkg.Metadata) (*message.Message, error) {
	if IsNilPayload(value) {
		return nil, errspkg.ErrEventPayloadRequired
	}
	payload, err := jsoncodec.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal JSON event: %w", err)
	}
	msg := message.NewMessage(idspkg.CreateULID(), payload)
	msg.Metadata = metadatapkg.ToWatermill(metadata)
	msg.Metadata.Set(MetadataKeyEventSchema, fmt.Sprintf("%T", value))
	return msg, nil
}
