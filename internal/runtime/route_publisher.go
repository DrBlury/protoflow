package runtime

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/message"

	ce "github.com/drblury/protoflow/internal/runtime/cloudevents"
)

const MetadataKeyRouteID = "protoflow_route_id"

// Keep destination selection local to the handler. Neither caller-controlled
// metadata nor a broker header can redirect publication to a new topic.
type routeDestination struct{}

type routePublisher struct {
	message.Publisher
	topics []string
	stats  *HandlerStats
}

func (p *routePublisher) deliveryKey(input, topic string, index int) string {
	// Quote each segment to avoid ambiguities in topic names and opaque IDs.
	body := fmt.Appendf(nil, "%q/%q/%q/%q/%d", input, p.stats.handlerName, p.stats.consumeQueue, topic, index)
	return fmt.Sprintf("%x", sha256.Sum256(body))
}

// Expand before returning to middleware. The outbox and tracing middleware
// must see the real outbound messages, including each distinct delivery ID.
func (p *routePublisher) forward(handler message.HandlerFunc) message.HandlerFunc {
	return func(in *message.Message) ([]*message.Message, error) {
		out, err := handler(in)
		if err != nil || len(out) == 0 {
			return nil, err
		}
		if len(p.topics) == 0 {
			return nil, errors.New("protoflow: routed handler returned messages without any outputs")
		}
		id := cmp.Or(in.Metadata.Get(MetadataKeyRouteID), in.UUID)
		if id == "" {
			id = NewEventID()
		}
		messages := make([]*message.Message, 0, len(out)*len(p.topics))
		for i, topic := range p.topics {
			for j, original := range out {
				if original == nil {
					return nil, errors.New("protoflow: routed handler returned a nil message")
				}
				m := original.Copy()
				m.Payload = bytes.Clone(original.Payload)
				m.UUID = NewEventID()
				m.Metadata.Set(MetadataKeyRouteID, p.deliveryKey(id, topic, j))
				ctx := original.Context()
				if ctx == context.Background() {
					ctx = in.Context()
				}
				correlation := cmp.Or(messageCorrelation(m), CorrelationIDFromContext(ctx),
					messageCorrelation(in), CorrelationIDFromContext(in.Context()))
				restoreCorrelation(m, context.WithValue(ctx, routeDestination{}, i), correlation)
				messages = append(messages, m)
			}
		}
		return messages, nil
	}
}

func (p *routePublisher) forwardEvent(ctx context.Context, in ce.Event) ([]*message.Message, error) {
	id := cmp.Or(in.GetExtensionString(MetadataKeyRouteID), fmt.Sprintf("%q/%q", in.Source, in.ID))
	messages := make([]*message.Message, 0, len(p.topics))
	for i, topic := range p.topics {
		// Attempt counters, delays and dead-letter flags describe the input
		// only. Forward descriptive attributes in a fresh event per output.
		event := ce.New(topic, in.Source, in.Data)
		event.Subject, event.DataSchema = in.Subject, in.DataSchema
		event.DataContentType, event.DataBase64 = in.DataContentType, in.DataBase64
		ce.CopyTracingContext(in, &event)
		event.Extensions[MetadataKeyRouteID] = p.deliveryKey(id, topic, 0)
		m, err := toWatermillMessage(eventWithCorrelation(ctx, event))
		if err != nil {
			return nil, err
		}
		attachPublishContext(context.WithValue(ctx, routeDestination{}, i), m)
		messages = append(messages, m)
	}
	return messages, nil
}

// Publish only to configured topics. Group after middleware has run, then
// stop on the first failure so Watermill can nack the input delivery.
func (p *routePublisher) Publish(_ string, messages ...*message.Message) error {
	batches := make([][]*message.Message, len(p.topics))
	for _, m := range messages {
		if m == nil {
			return errors.New("protoflow: cannot route a nil message")
		}
		i, ok := m.Context().Value(routeDestination{}).(int)
		if !ok || i < 0 || i >= len(batches) {
			return errors.New("protoflow: middleware lost the routed message context")
		}
		batches[i] = append(batches[i], m)
	}
	for i, batch := range batches {
		if len(batch) == 0 {
			continue
		}
		for _, m := range batch {
			if err := m.Context().Err(); err != nil {
				return err
			}
		}
		topic := p.topics[i]
		err := p.Publisher.Publish(topic, batch...)
		status, detail := DependencyStatusHealthy, ""
		if err != nil {
			status, detail = DependencyStatusDegraded, "publication failed"
		}
		p.stats.mu.Lock()
		p.stats.setDependencyStatusLocked("publisher:"+topic, status, detail)
		p.stats.mu.Unlock()
		if err != nil {
			return fmt.Errorf("protoflow: publishing to %q: %w", topic, err)
		}
	}
	return nil
}
