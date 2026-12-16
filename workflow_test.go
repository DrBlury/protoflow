package protoflow_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/drblury/protoflow"
)

type order struct {
	Reference string `json:"reference"`
}

type stringValidator struct{ calls atomic.Int32 }

func (v *stringValidator) Validate(payload any) error {
	v.calls.Add(1)
	if _, ok := payload.(*wrapperspb.StringValue); !ok {
		return fmt.Errorf("unexpected validation target %T", payload)
	}
	return nil
}

// The Go context cannot survive the database hop. Each receiver must recover
// the request ID from the wire independently of payload format or validation.
func TestRequestToEventWorkflow(t *testing.T) {
	for _, system := range []string{"channel", "sqlite", "postgres"} {
		t.Run(system, func(t *testing.T) {
			cfg := &protoflow.Config{
				PubSubSystem: system, SQLiteFile: filepath.Join(t.TempDir(), "workflow.db"),
				PostgresURL: os.Getenv("PROTOFLOW_TEST_POSTGRES_URL"),
			}
			if system == "postgres" && cfg.PostgresURL == "" {
				t.Skip("set PROTOFLOW_TEST_POSTGRES_URL to a disposable database")
			}
			checkWorkflow(t, cfg)
		})
	}
}

func checkWorkflow(t *testing.T, cfg *protoflow.Config) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	log := protoflow.NewSlogServiceLogger(slog.New(slog.DiscardHandler))
	validator := &stringValidator{}
	svc, err := protoflow.TryNewService(cfg, log, ctx, protoflow.ServiceDependencies{Validator: validator})
	require.NoError(t, err)
	defer svc.Stop()
	prefix := "orders." + protoflow.NewEventID()
	type observation struct {
		format, body, contextID, metadataID, origin, private string
	}
	results := make(chan observation, 8)
	err = protoflow.RegisterJSONHandler(svc, protoflow.JSONHandlerRegistration[*order, string]{
		Name: "accept", ConsumeQueue: prefix + ".new", PublishQueue: prefix + ".ready",
		Handler: func(ctx context.Context, event protoflow.JSONMessageContext[*order]) ([]protoflow.JSONMessageOutput[string], error) {
			results <- observation{"json", event.Payload.Reference, protoflow.CorrelationIDFromContext(ctx), event.CorrelationID(), event.Get("origin"), event.Get("local")}
			return []protoflow.JSONMessageOutput[string]{{Message: event.Payload.Reference, Metadata: protoflow.NewMetadata("origin", "accept")}}, nil
		},
	})
	require.NoError(t, err)
	err = protoflow.RegisterProtoHandler(svc, protoflow.ProtoHandlerRegistration[*wrapperspb.StringValue]{
		Name: "confirm", ConsumeQueue: prefix + ".ready",
		Handler: func(ctx context.Context, event protoflow.ProtoMessageContext[*wrapperspb.StringValue]) ([]protoflow.ProtoMessageOutput, error) {
			results <- observation{"protobuf", event.Payload.Value, protoflow.CorrelationIDFromContext(ctx), event.CorrelationID(), event.Get("origin"), event.Get("local")}
			return nil, svc.PublishData(ctx, prefix+".confirmed", "worker", event.Payload.Value)
		},
	})
	require.NoError(t, err)
	require.NoError(t, svc.ConsumeEvents(prefix+".confirmed", func(ctx context.Context, evt protoflow.Event) error {
		results <- observation{"cloudevent", fmt.Sprint(evt.Data), protoflow.CorrelationIDFromContext(ctx), protoflow.GetCorrelationID(evt), evt.Source, ""}
		return nil
	}))
	done := make(chan error, 1)
	go func() { done <- svc.Start(ctx) }()
	require.NoError(t, svc.WaitReady(ctx))

	request := protoflow.ContextWithCorrelationID(ctx, "request-24")
	headers := protoflow.NewMetadata("origin", "api", "local", "only-at-ingress")
	var publisher protoflow.CheckedJSONProducer = svc
	require.ErrorIs(t, publisher.PublishCheckedJSON(request, prefix+".ready", 42, headers), protoflow.ErrUnprocessable)
	require.ErrorIs(t, publisher.PublishCheckedJSON(request, prefix+".new", "wrong shape", headers), protoflow.ErrUnprocessable)
	require.NoError(t, publisher.PublishCheckedJSON(request, prefix+".new", order{"A-93"}, headers))
	require.Len(t, headers, 2)
	for _, want := range []observation{
		{"json", "A-93", "request-24", "request-24", "api", "only-at-ingress"},
		{"protobuf", "A-93", "request-24", "request-24", "accept", ""},
		{"cloudevent", "A-93", "request-24", "request-24", "worker", ""},
	} {
		select {
		case got := <-results:
			require.Equal(t, want, got)
		case <-ctx.Done():
			t.Fatalf("no %s delivery: %v", want.format, ctx.Err())
		}
	}
	require.EqualValues(t, 1, validator.calls.Load())
	svc.Stop()
	require.NoError(t, <-done)
	require.ErrorIs(t, svc.Ready(ctx), protoflow.ErrServiceStopped)
}
