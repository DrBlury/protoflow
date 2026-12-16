package runtime

import (
	"cmp"
	"context"

	"github.com/ThreeDotsLabs/watermill/message"

	ce "github.com/drblury/protoflow/internal/runtime/cloudevents"
	handlerpkg "github.com/drblury/protoflow/internal/runtime/handlers"
	idspkg "github.com/drblury/protoflow/internal/runtime/ids"
)

type correlationKey struct{}

// ContextWithCorrelationID associates a request or workflow ID with ctx.
// An empty ID leaves the parent unchanged. Only the ID is serialized.
func ContextWithCorrelationID(ctx context.Context, id string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if id == "" || id == CorrelationIDFromContext(ctx) {
		return ctx
	}
	return context.WithValue(ctx, correlationKey{}, id)
}

// CorrelationIDFromContext returns the current ID or an empty string.
func CorrelationIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(correlationKey{}).(string)
	return id
}

func messageCorrelation(msg *message.Message) string {
	return cmp.Or(msg.Metadata.Get(handlerpkg.MetadataKeyCorrelationID), msg.Metadata.Get(ce.ExtCorrelationID))
}

// restoreCorrelation keeps metadata and context consistent across transports.
// The broker may discard the entire Go context between deliveries.
func restoreCorrelation(msg *message.Message, ctx context.Context, id string) {
	if msg.Metadata == nil {
		msg.Metadata = message.Metadata{}
	}
	if id != "" {
		msg.Metadata.Set(handlerpkg.MetadataKeyCorrelationID, id)
		ctx = ContextWithCorrelationID(ctx, id)
	}
	msg.SetContext(ctx)
}

func attachPublishContext(ctx context.Context, msg *message.Message) {
	if ctx == nil {
		ctx = msg.Context()
	}
	id := cmp.Or(messageCorrelation(msg), CorrelationIDFromContext(ctx), CorrelationIDFromContext(msg.Context()))
	// Choose the ID before tracing and persistence. Middleware may run much
	// later on a different worker, after a retry or a native SQL replay.
	if id == "" {
		id = idspkg.CreateULID()
	}
	restoreCorrelation(msg, ctx, id)
}

func (s *Service) correlationIDMiddleware() message.HandlerMiddleware {
	return func(next message.HandlerFunc) message.HandlerFunc {
		return func(msg *message.Message) ([]*message.Message, error) {
			id := cmp.Or(messageCorrelation(msg), CorrelationIDFromContext(msg.Context()))
			if id == "" {
				id = idspkg.CreateULID()
			}
			restoreCorrelation(msg, msg.Context(), id)
			outputs, err := next(msg)
			for _, out := range outputs {
				if out != nil {
					// Preserve explicit overrides and pass only the correlation
					// ID when the handler chose its own outgoing metadata.
					outgoingID := cmp.Or(messageCorrelation(out), CorrelationIDFromContext(out.Context()), id)
					restoreCorrelation(out, out.Context(), outgoingID)
				}
			}
			return outputs, err
		}
	}
}

// Normalize both names for the ID before encoding, without modifying an
// extension map that may belong to a caller reusing the event.
func eventWithCorrelation(ctx context.Context, evt ce.Event) ce.Event {
	ext := ce.GetCorrelationID(evt)
	header := evt.GetExtensionString(handlerpkg.MetadataKeyCorrelationID)
	id := cmp.Or(ext, header, CorrelationIDFromContext(ctx))
	if id == "" {
		id = idspkg.CreateULID()
	}
	if id != ext || (header != "" && header != id) {
		evt = evt.Clone()
		ce.SetCorrelationID(&evt, id)
		if header != "" {
			evt.Extensions[handlerpkg.MetadataKeyCorrelationID] = id
		}
	}
	return evt
}

// A structured CloudEvent can arrive without broker headers. Prefer its
// explicit extension over the ID generated on receipt by the middleware.
func restoreEventCorrelation(msg *message.Message, evt *ce.Event) context.Context {
	id := cmp.Or(ce.GetCorrelationID(*evt), evt.GetExtensionString(handlerpkg.MetadataKeyCorrelationID), messageCorrelation(msg), CorrelationIDFromContext(msg.Context()))
	if id != "" {
		ce.SetCorrelationID(evt, id)
		restoreCorrelation(msg, msg.Context(), id)
	}
	return msg.Context()
}
