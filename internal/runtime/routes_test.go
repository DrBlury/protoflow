package runtime

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/wrapperspb"

	ce "github.com/drblury/protoflow/internal/runtime/cloudevents"
	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
	handlerpkg "github.com/drblury/protoflow/internal/runtime/handlers"
)

func TestRouteRegistration(t *testing.T) {
	handler := MessageHandlerRegistration{
		Name: "relay",
		Handler: func(*message.Message) ([]*message.Message, error) {
			return nil, nil
		},
	}
	routes := Routes{Inputs: []string{"a", "b"}, Outputs: []string{"c", "d"}}
	s := newTestService(t)
	require.ErrorIs(t, RegisterMessageRoutes(nil, routes, handler), errspkg.ErrServiceRequired)
	require.ErrorIs(t, RegisterCloudEventsRoutes(nil, routes, CloudEventsHandlerRegistration{}), errspkg.ErrServiceRequired)
	require.ErrorIs(t, RegisterCloudEventsRoutes(s, routes, CloudEventsHandlerRegistration{}), errspkg.ErrHandlerRequired)
	for _, invalid := range []Routes{
		{}, {Inputs: []string{""}}, {Inputs: []string{"x", " x"}},
		{Inputs: []string{"a", "a"}}, {Inputs: []string{"a"}, Outputs: []string{"b", "b"}},
		{Inputs: []string{"a", "b"}, Outputs: []string{"c", "a"}},
	} {
		require.Error(t, RegisterMessageRoutes(s, invalid, handler))
	}
	mixed := handler
	mixed.PublishQueue = "c"
	require.Error(t, RegisterMessageRoutes(s, routes, mixed))
	require.Empty(t, s.handlers)
	require.Empty(t, s.subscriptions)
	// A conflict in a later branch must leave the earlier one unregistered.
	existing := handler
	existing.Name, existing.ConsumeQueue = "relay@b", "elsewhere"
	require.NoError(t, RegisterMessageHandler(s, existing))
	require.ErrorContains(t, RegisterMessageRoutes(s, routes, handler), "already registered")
	require.Len(t, s.handlers, 1)
	require.Len(t, s.subscriptions, 1)
	require.NotContains(t, s.router.Handlers(), "relay@a")
}

func TestRoutedCycleAcrossSingleTopicHandlers(t *testing.T) {
	raw := func(*message.Message) ([]*message.Message, error) { return nil, nil }
	s := newTestService(t)
	require.NoError(t, RegisterMessageHandler(s, MessageHandlerRegistration{
		Name: "legacy", ConsumeQueue: "stock", PublishQueue: "packed", Handler: raw,
	}))
	require.NoError(t, RegisterMessageRoutes(s, Routes{
		Inputs: []string{"web", "shop"}, Outputs: []string{"audit", "stock"},
	}, MessageHandlerRegistration{Name: "route", Handler: raw}))
	require.ErrorContains(t, RegisterMessageHandler(s, MessageHandlerRegistration{
		Name: "loop", ConsumeQueue: "packed", PublishQueue: "shop", Handler: raw,
	}), "loop")
	require.ErrorContains(t, RegisterMessageRoutes(s, Routes{
		Inputs: []string{"unrelated", "packed"}, Outputs: []string{"side", "web"},
	}, MessageHandlerRegistration{Name: "loop", Handler: raw}), "loop")
	require.Len(t, s.handlers, 3)
	// Parallel branches converging downstream do not form a cycle.
	require.NoError(t, RegisterMessageRoutes(s, Routes{
		Inputs: []string{"audit", "packed"}, Outputs: []string{"done"},
	}, MessageHandlerRegistration{Name: "finish", Handler: raw}))
}

type routeComponent struct{ closed int }

func (c *routeComponent) Close() error {
	c.closed++
	return nil
}
func (*routeComponent) Subscribe(context.Context, string) (<-chan *message.Message, error) {
	return nil, nil
}
func (*routeComponent) Publish(string, ...*message.Message) error { return nil }

func TestRouteSharedTransportLifetime(t *testing.T) {
	for _, both := range []bool{false, true} {
		sub, pub := &routeComponent{}, &routeComponent{}
		if both {
			pub = sub
		}
		cfg := handlerRegistration{Subscriber: sub, Publisher: pub}
		cfg.shareComponents(2)
		require.NoError(t, cfg.Publisher.Close())
		require.Zero(t, pub.closed)
		require.NoError(t, cfg.Subscriber.Close())
		require.NoError(t, cfg.Subscriber.Close())
		require.NoError(t, cfg.Publisher.Close())
		require.Equal(t, 1, sub.closed)
		require.Equal(t, 1, pub.closed)
	}
}

type branchRecorder struct {
	topics  []string
	failure error
}

func (r *branchRecorder) Close() error { return nil }
func (r *branchRecorder) Publish(topic string, _ ...*message.Message) error {
	r.topics = append(r.topics, topic)
	if topic == "billing" {
		return r.failure
	}
	return nil
}

func TestRoutePartialPublication(t *testing.T) {
	failed := errors.New("broker unavailable")
	rec := &branchRecorder{failure: failed}
	stats := newHandlerStats("merge", "web", "", nil)
	p := routePublisher{Publisher: rec, topics: []string{"stock", "billing", "audit"}, stats: stats}
	src := message.NewMessage("original", []byte("order"))
	src.SetContext(ContextWithCorrelationID(t.Context(), "request-24"))
	output := message.NewMessage("same", []byte("one"))
	output.Metadata.Set("key", "value")
	handler := p.forward(func(*message.Message) ([]*message.Message, error) {
		return []*message.Message{output, output}, nil
	})
	batch, err := handler(src)
	require.NoError(t, err)
	require.Len(t, batch, 6)
	for i, m := range batch {
		require.Equal(t, "request-24", CorrelationIDFromContext(m.Context()))
		require.Equal(t, "request-24", messageCorrelation(m))
		require.NotEqual(t, output.UUID, m.UUID)
		for _, other := range batch[:i] {
			require.NotEqual(t, m.UUID, other.UUID)
			require.NotEqual(t, m.Metadata.Get(MetadataKeyRouteID), other.Metadata.Get(MetadataKeyRouteID))
		}
	}
	batch[0].Payload[0] = 'X'
	batch[0].Metadata.Set("key", "changed")
	for _, m := range []*message.Message{batch[1], batch[2], output} {
		require.Equal(t, "one", string(m.Payload))
		require.Equal(t, "value", m.Metadata.Get("key"))
	}
	require.ErrorIs(t, p.Publish("ignored", batch...), failed)
	require.Equal(t, []string{"stock", "billing"}, rec.topics)
	require.Equal(t, DependencyStatusHealthy, stats.Dependencies[1].Status)
	require.Equal(t, DependencyStatusDegraded, stats.Dependencies[2].Status)
	// A retry may repeat already accepted writes. IDs distinguish deliveries
	// while the per-branch keys let a durable consumer suppress duplicates.
	rec.failure = nil
	retried, err := handler(src)
	require.NoError(t, err)
	for i, m := range retried {
		require.NotEqual(t, batch[i].UUID, m.UUID)
		require.Equal(t, batch[i].Metadata.Get(MetadataKeyRouteID), m.Metadata.Get(MetadataKeyRouteID))
	}
	require.NoError(t, p.Publish("", retried...))
	require.Equal(t, []string{"stock", "billing", "stock", "billing", "audit"}, rec.topics)
	require.Equal(t, DependencyStatusHealthy, stats.Dependencies[2].Status)
}

func TestRouteFailureBeforePublication(t *testing.T) {
	transport := &testPublisher{}
	p := routePublisher{Publisher: transport, topics: []string{"one", "two"}, stats: newHandlerStats("relay", "in", "", nil)}
	input := message.NewMessage("id", nil)
	ctx, cancel := context.WithCancel(t.Context())
	input.SetContext(ctx)
	raw := func(in *message.Message) ([]*message.Message, error) { return []*message.Message{in}, nil }
	prepared, err := p.forward(raw)(input)
	require.NoError(t, err)
	cancel()
	require.ErrorIs(t, p.Publish("", prepared...), context.Canceled)
	require.Error(t, p.Publish("", prepared[0], prepared[1].Copy()))
	require.Error(t, p.Publish("", nil))
	require.Empty(t, transport.Topics())
	p.topics = nil
	_, err = p.forward(raw)(input)
	require.Error(t, err)
}

func TestRouteHandlerMiddleware(t *testing.T) {
	s := newTestService(t)
	box := &testOutbox{}
	s.outbox = box
	routes := Routes{Inputs: []string{"web", "shop"}, Outputs: []string{"stock", "audit"}}
	err := RegisterJSONRoutes(s, routes, handlerpkg.JSONHandlerRegistration[*string, string]{
		Name: "relay",
		Handler: func(_ context.Context, event handlerpkg.JSONMessageContext[*string]) ([]handlerpkg.JSONMessageOutput[string], error) {
			return []handlerpkg.JSONMessageOutput[string]{{Message: *event.Payload}}, nil
		},
	})
	require.NoError(t, err)
	handled := s.router.Handlers()["relay@shop"]
	out, err := s.outboxMiddleware()(handled)(message.NewMessage("in", []byte(`"sale"`)))
	require.NoError(t, err)
	require.Len(t, out, 2)
	records := box.Records()
	require.Len(t, records, 2)
	for i, r := range records {
		require.Equal(t, out[i].UUID, r.uuid)
	}
	require.EqualValues(t, 0, s.handlers[0].Stats.MessagesProcessed)
	require.EqualValues(t, 1, s.handlers[1].Stats.MessagesProcessed)
	deps := s.handlers[1].Stats.Dependencies
	for _, want := range []string{"publisher:stock", "publisher:audit"} {
		require.True(t, slices.ContainsFunc(deps, func(d DependencyHealth) bool { return d.Name == want }))
	}
}

func TestRouteValidationAndSkipping(t *testing.T) {
	s := newTestService(t)
	failed := errors.New("invalid outgoing protobuf")
	s.validator = &testValidator{err: failed}
	routes := Routes{Inputs: []string{"a", "b"}, Outputs: []string{"c", "d"}}
	err := RegisterProtoRoutes(s, routes, handlerpkg.ProtoHandlerRegistration[*wrapperspb.StringValue]{
		Name: "encode", ValidateOutgoing: true,
		Handler: func(_ context.Context, evt handlerpkg.ProtoMessageContext[*wrapperspb.StringValue]) ([]handlerpkg.ProtoMessageOutput, error) {
			return []handlerpkg.ProtoMessageOutput{{Message: evt.Payload}}, nil
		},
	})
	require.NoError(t, err)
	for _, name := range []string{"encode@a", "encode@b"} {
		require.NotNil(t, s.handlerPrototypes[name])
		out, err := s.router.Handlers()[name](message.NewMessage("src", []byte(`"hello"`)))
		require.ErrorIs(t, err, failed)
		require.Empty(t, out)
	}
	err = RegisterCloudEventsRoutes(s, routes, CloudEventsHandlerRegistration{
		Name: "skip", Handler: func(context.Context, ce.Event) error { return ce.ErrSkip },
	})
	require.NoError(t, err)
	msg, err := toWatermillMessage(ce.New("a", "urn:test", "value"))
	require.NoError(t, err)
	out, err := s.router.Handlers()["skip@a"](msg)
	require.NoError(t, err)
	require.Empty(t, out)
}
