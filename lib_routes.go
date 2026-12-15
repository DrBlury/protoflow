package protoflow

import (
	"context"

	"github.com/ThreeDotsLabs/watermill/message"
	"google.golang.org/protobuf/proto"

	runtimepkg "github.com/drblury/protoflow/internal/runtime"
)

// Routes connects one handler to independent input topics. Every returned
// message is published to each output, in declaration order. Leave the
// registration's single ConsumeQueue, PublishQueue or EventType fields empty.
type Routes = runtimepkg.Routes

// MetadataKeyRouteID is a per-destination idempotency key. It is stable for
// the same input ID, handler, source, destination and returned message index.
// The transport UUID remains unique for every delivery attempt.
const MetadataKeyRouteID = runtimepkg.MetadataKeyRouteID

// InputTopic returns the subscription that triggered a handler. The value
// is local to the current delivery and is not taken from message metadata.
func InputTopic(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	return message.SubscribeTopicFromCtx(ctx)
}

// RegisterJSONRoutes runs the same typed JSON handler once per delivery
// from any input. The output payloads are encoded before any fan-out.
func RegisterJSONRoutes[T, O any](svc *Service, routes Routes, cfg JSONHandlerRegistration[T, O]) error {
	return runtimepkg.RegisterJSONRoutes(svc, routes, cfg)
}

// RegisterProtoRoutes uses the same protobuf decoding, validation and
// output type registration as RegisterProtoHandler.
func RegisterProtoRoutes[T proto.Message](svc *Service, routes Routes, cfg ProtoHandlerRegistration[T]) error {
	return runtimepkg.RegisterProtoRoutes(svc, routes, cfg)
}

// RegisterMessageRoutes fans out independent copies of raw Watermill messages.
// Each copy owns its payload, metadata and acknowledgement state.
func RegisterMessageRoutes(svc *Service, routes Routes, cfg MessageHandlerRegistration) error {
	return runtimepkg.RegisterMessageRoutes(svc, routes, cfg)
}

// RegisterCloudEventsRoutes forwards successful events to each output type
// with fresh IDs, retaining the source, data, subject, schema and tracing.
// Skipped, retried and dead-lettered events produce no routed copies.
func RegisterCloudEventsRoutes(svc *Service, routes Routes, cfg CloudEventsHandlerRegistration) error {
	return runtimepkg.RegisterCloudEventsRoutes(svc, routes, cfg)
}
