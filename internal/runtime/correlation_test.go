package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/wrapperspb"

	ce "github.com/drblury/protoflow/internal/runtime/cloudevents"
	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
	handlerpkg "github.com/drblury/protoflow/internal/runtime/handlers"
	metadatapkg "github.com/drblury/protoflow/internal/runtime/metadata"
)

func TestPublishCorrelationOverrides(t *testing.T) {
	ctx := ContextWithCorrelationID(t.Context(), "request")
	svc := newTestService(t)
	pub := &recordingPublisher{}
	svc.publisher = pub
	require.Empty(t, CorrelationIDFromContext(t.Context()))
	require.Equal(t, "request", CorrelationIDFromContext(ContextWithCorrelationID(ctx, "")))
	for _, override := range []string{"", "explicit"} {
		id := override
		if id == "" {
			id = "request"
		}
		pub.messages = nil
		headers := metadatapkg.Metadata{handlerpkg.MetadataKeyCorrelationID: override}
		raw := message.NewMessage("raw", nil)
		raw.Metadata = metadatapkg.ToWatermill(headers)
		require.NoError(t, svc.Publish(ctx, "topic", raw))
		require.NoError(t, svc.PublishJSON(ctx, "topic", false, headers))
		require.NoError(t, svc.PublishProto(ctx, "topic", wrapperspb.String("A"), headers))
		require.NoError(t, svc.PublishData(ctx, "topic", "test", false, WithCorrelationID(override)))
		require.NoError(t, svc.PublishData(ctx, "topic", "test", false, WithExtension(handlerpkg.MetadataKeyCorrelationID, override)))
		require.Len(t, pub.messages, 5)
		for _, msg := range pub.messages {
			require.Equal(t, id, msg.Metadata.Get(handlerpkg.MetadataKeyCorrelationID))
			require.Equal(t, id, CorrelationIDFromContext(msg.Context()))
		}
		cloud := pub.messages[3]
		require.Equal(t, id, cloud.Metadata.Get(ce.ExtCorrelationID))
		require.Equal(t, id, ce.GetCorrelationID(tryFromWatermillMessage(cloud)))
		require.Equal(t, override, headers[handlerpkg.MetadataKeyCorrelationID])
		require.Len(t, headers, 1)
		require.Equal(t, "request", CorrelationIDFromContext(ctx))
	}
}

func TestGenerateCorrelationBeforePublishing(t *testing.T) {
	svc := newTestService(t)
	pub := &recordingPublisher{}
	svc.publisher = pub
	ctx := t.Context()
	first, second := message.NewMessage("one", nil), message.NewMessage("two", nil)
	first.Metadata = nil
	require.NoError(t, svc.Publish(ctx, "jobs", first, second))
	require.NoError(t, svc.PublishJSON(ctx, "jobs", false, nil))
	require.NoError(t, svc.PublishProto(ctx, "jobs", wrapperspb.String("A"), nil))
	event := ce.New("jobs", "urn:test", "value")
	require.NoError(t, svc.PublishEvent(ctx, event))
	require.Empty(t, ce.GetCorrelationID(event))
	require.Len(t, pub.messages, 5)
	seen := map[string]bool{}
	for _, m := range pub.messages {
		id := messageCorrelation(m)
		require.NotEmpty(t, id)
		require.Equal(t, id, CorrelationIDFromContext(m.Context()))
		require.False(t, seen[id])
		seen[id] = true
	}
	cloud := pub.messages[4]
	require.Equal(t, messageCorrelation(cloud), ce.GetCorrelationID(tryFromWatermillMessage(cloud)))
	prepared := message.NewMessage("prepared", nil)
	prepared.SetContext(ContextWithCorrelationID(ctx, "upstream"))
	require.NoError(t, svc.Publish(ctx, "jobs", prepared))
	require.Equal(t, "upstream", messageCorrelation(prepared))
	require.Empty(t, CorrelationIDFromContext(ctx))
}

func TestRawOutputCorrelationDoesNotCopyOtherHeaders(t *testing.T) {
	svc := newTestService(t)
	in := message.NewMessage("input", nil)
	in.Metadata = nil
	out := message.NewMessage("inherited", nil)
	out.Metadata = nil
	explicit := message.NewMessage("overridden", nil)
	explicit.Metadata.Set(handlerpkg.MetadataKeyCorrelationID, "manual")
	h := svc.correlationIDMiddleware()(func(m *message.Message) ([]*message.Message, error) {
		require.NotEmpty(t, CorrelationIDFromContext(m.Context()))
		m.Metadata.Set("private", "local")
		return []*message.Message{out, explicit}, nil
	})
	_, err := h(in)
	require.NoError(t, err)
	require.Equal(t, CorrelationIDFromContext(in.Context()), messageCorrelation(out))
	require.Equal(t, messageCorrelation(out), CorrelationIDFromContext(out.Context()))
	require.Empty(t, out.Metadata.Get("private"))
	require.Equal(t, "manual", CorrelationIDFromContext(explicit.Context()))
}

func TestExternalCloudEventCorrelation(t *testing.T) {
	evt := ce.New("created", "store", nil)
	ce.SetCorrelationID(&evt, "sender")
	payload, err := json.Marshal(evt)
	require.NoError(t, err)
	msg := message.NewMessage("external", payload)
	svc := newTestService(t)
	var received string
	h := svc.correlationIDMiddleware()(svc.wrapCloudEventsHandler(CloudEventsHandlerRegistration{
		EventType: evt.Type, Handler: func(ctx context.Context, e ce.Event) error {
			received = CorrelationIDFromContext(ctx)
			require.Equal(t, received, ce.GetCorrelationID(e))
			return nil
		},
	}))
	_, err = h(msg)
	require.NoError(t, err)
	require.Equal(t, "sender", received)
	require.Equal(t, received, messageCorrelation(msg))
}

func TestPublisherValidatesPayloadAndBatches(t *testing.T) {
	svc := newTestService(t)
	pub := &recordingPublisher{}
	svc.publisher = pub
	var typedNil *wrapperspb.StringValue
	require.ErrorIs(t, svc.PublishProto(t.Context(), "test", typedNil, nil), errspkg.ErrEventPayloadRequired)
	for _, value := range []any{nil, typedNil, []string(nil), map[string]any(nil)} {
		require.ErrorIs(t, svc.PublishJSON(t.Context(), "test", value, nil), errspkg.ErrEventPayloadRequired)
	}
	require.Error(t, svc.PublishJSON(t.Context(), "test", make(chan int), nil))
	first := message.NewMessage("first", nil)
	require.Error(t, svc.Publish(ContextWithCorrelationID(t.Context(), "request"), "test", first, nil))
	require.Empty(t, first.Metadata)
	require.Empty(t, pub.messages)
	pub.err = errors.New("publish failed")
	require.ErrorIs(t, svc.PublishJSON(t.Context(), "test", 0, nil), pub.err)
}
