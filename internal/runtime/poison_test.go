package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/wrapperspb"

	ce "github.com/drblury/protoflow/internal/runtime/cloudevents"
	configpkg "github.com/drblury/protoflow/internal/runtime/config"
	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
	handlerpkg "github.com/drblury/protoflow/internal/runtime/handlers"
)

func TestInvalidEventHasStablePublicCategory(t *testing.T) {
	err := &UnprocessableEventError{}
	require.ErrorIs(t, err, ce.ErrUnprocessable)
	require.Equal(t, ce.ErrUnprocessable.Error(), err.Error())
}

func TestPoisonForwardFailurePreservesCause(t *testing.T) {
	svc := newTestService(t)
	svc.Conf.PoisonQueue = "poison"
	unavailable := errors.New("unavailable")
	pub := &recordingPublisher{err: unavailable}
	svc.publisher = pub
	metrics := NewDLQMetrics(nil)
	mw, err := PoisonQueueWithMetrics(nil, metrics).Builder(svc)
	require.NoError(t, err)
	h := mw(func(msg *message.Message) ([]*message.Message, error) {
		return []*message.Message{msg}, ce.ErrUnprocessable
	})
	in := message.NewMessage("input", nil)
	out, err := h(in)
	require.ErrorIs(t, err, unavailable)
	require.ErrorIs(t, err, ce.ErrUnprocessable)
	require.Empty(t, out)
	require.Empty(t, in.Metadata)
	require.Zero(t, metrics.GetSnapshot().TotalMessages)
	pub.err = nil
	out, err = h(in)
	require.NoError(t, err)
	require.Empty(t, out)
	require.Len(t, pub.messages, 1)
	require.EqualValues(t, 1, metrics.GetSnapshot().TotalMessages)
	require.Equal(t, "input", pub.messages[0].Metadata.Get(handlerpkg.MetadataKeyOriginalUUID))
}

func TestMalformedTypedInputsBypassRetry(t *testing.T) {
	svc := newTestService(t)
	rejectJSON, err := handlerpkg.BuildJSONHandler(func(context.Context, handlerpkg.JSONMessageContext[*struct{}]) ([]handlerpkg.JSONMessageOutput[string], error) {
		t.Fatal("malformed input reached handler")
		return nil, nil
	}, svc.Logger)
	require.NoError(t, err)
	rejectProto, err := handlerpkg.BuildProtoHandler(&wrapperspb.StringValue{}, func(context.Context, handlerpkg.ProtoMessageContext[*wrapperspb.StringValue]) ([]handlerpkg.ProtoMessageOutput, error) {
		t.Fatal("malformed input reached handler")
		return nil, nil
	}, nil, NewMessageFromProto, svc.Logger)
	require.NoError(t, err)
	for _, h := range []message.HandlerFunc{rejectJSON, rejectProto} {
		_, err := h(message.NewMessage("invalid", []byte(`{"private":bad-data`)))
		require.ErrorIs(t, err, ce.ErrUnprocessable)
		var decode *errspkg.DecodeError
		require.ErrorAs(t, err, &decode)
		require.NotContains(t, err.Error(), "private")
		require.Equal(t, ErrorCategoryValidation, defaultErrorClassifier(err))
	}
}

func TestHooksObserveActualAttemptsAndRoute(t *testing.T) {
	type invocation struct {
		handler, topic, correlation string
		retry                       int
	}
	calls := make(chan invocation, 4)
	hooks := JobHooks{OnJobStart: func(job JobContext) {
		calls <- invocation{job.HandlerName, job.Topic, CorrelationIDFromContext(job.Context), job.RetryCount}
	}}
	svc, err := TryNewService(&configpkg.Config{RetryInitialInterval: time.Millisecond, RetryMaxInterval: time.Millisecond}, newTestLogger(), t.Context(), ServiceDependencies{
		Middlewares: []MiddlewareRegistration{JobHooksMiddleware(hooks)},
	})
	require.NoError(t, err)
	defer svc.Stop()
	count := 0
	require.NoError(t, RegisterMessageHandler(svc, MessageHandlerRegistration{
		Name: "receipt", ConsumeQueue: "orders",
		Handler: func(*message.Message) ([]*message.Message, error) {
			count++
			if count < 3 {
				return nil, ce.ErrRetry
			}
			return nil, nil
		},
	}))
	done := startTestService(t, svc)
	msg := message.NewMessage("message-ID", nil)
	msg.Metadata.Set("protoflow_handler", "spoofed")
	msg.Metadata.Set("protoflow_topic", "spoofed")
	require.NoError(t, svc.Publish(ContextWithCorrelationID(t.Context(), "request-7"), "orders", msg))
	for retry := range 3 {
		select {
		case got := <-calls:
			require.Equal(t, invocation{"receipt", "orders", "request-7", retry}, got)
		case <-time.After(2 * time.Second):
			t.Fatal("missing job hook")
		}
	}
	stopTestService(t, svc, done)
}
