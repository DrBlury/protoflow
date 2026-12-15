package protoflow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/drblury/protoflow"
)

// Exercise the public API across an in-memory and a durable transport. The
// SQLite hop drops Go context and cannot reuse a transport ID across branches.
func TestRoutedDeliveries(t *testing.T) {
	for _, transport := range []string{"channel", "sqlite"} {
		for _, kind := range []string{"json", "proto", "raw", "cloud"} {
			t.Run(transport+"/"+kind, func(t *testing.T) {
				checkRoute(t, transport, kind)
			})
		}
	}
}

func checkRoute(t *testing.T, transport, kind string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cfg := &protoflow.Config{PubSubSystem: transport, SQLiteFile: filepath.Join(t.TempDir(), "routes.db")}
	logger := protoflow.NewSlogServiceLogger(slog.New(slog.DiscardHandler))
	svc, err := protoflow.TryNewService(cfg, logger, ctx, protoflow.ServiceDependencies{})
	require.NoError(t, err)
	defer svc.Stop()
	routes := protoflow.Routes{Inputs: []string{"web", "shop"}, Outputs: []string{"stock", "audit"}}
	seen := make(chan string, 8)
	registerTestRoute(t, svc, kind, routes, seen)
	type delivery struct {
		topic, correlation, key, id string
		body                        []byte
	}
	got := make(chan delivery, 8)
	err = protoflow.RegisterMessageRoutes(svc, protoflow.Routes{Inputs: routes.Outputs}, protoflow.MessageHandlerRegistration{
		Name: "sink",
		Handler: func(m *message.Message) ([]*message.Message, error) {
			got <- delivery{
				protoflow.InputTopic(m.Context()), protoflow.CorrelationIDFromContext(m.Context()),
				m.Metadata.Get(protoflow.MetadataKeyRouteID), m.UUID, m.Payload,
			}
			return nil, nil
		},
	})
	require.NoError(t, err)
	// Configuration is copied at registration, even before StartContext.
	routes.Inputs[0], routes.Outputs[0] = "changed", "elsewhere"
	done := make(chan error, 1)
	go func() { done <- svc.StartContext(ctx) }()
	require.NoError(t, svc.WaitReady(ctx))
	ids, keys := map[string]bool{}, map[string]bool{}
	for _, input := range []string{"web", "shop"} {
		request := protoflow.ContextWithCorrelationID(ctx, "request-"+input)
		switch kind {
		case "json":
			err = svc.PublishJSON(request, input, order{Reference: input}, nil)
		case "proto":
			err = svc.PublishProto(request, input, wrapperspb.String(input), nil)
		case "raw":
			err = svc.Publish(request, input, message.NewMessage(protoflow.NewEventID(), []byte(input)))
		case "cloud":
			err = svc.PublishData(request, input, "urn:test", input, protoflow.WithSubject("order"), protoflow.WithTracing("trace", "parent"))
		}
		require.NoError(t, err)
		// The first input must complete before we send the second one.
		select {
		case source := <-seen:
			require.Equal(t, input, source)
		case <-ctx.Done():
			t.Fatal("no source delivery")
		}
		var topics []string
		for range 2 {
			select {
			case d := <-got:
				require.Equal(t, "request-"+input, d.correlation)
				require.NotEmpty(t, d.id)
				require.NotEmpty(t, d.key)
				require.False(t, ids[d.id] || keys[d.key], "reused a branch ID or key")
				ids[d.id], keys[d.key] = true, true
				topics = append(topics, d.topic)
				switch kind {
				case "cloud":
					var event protoflow.Event
					require.NoError(t, json.Unmarshal(d.body, &event))
					require.Equal(t, d.topic, event.Type)
					require.Equal(t, d.id, event.ID)
					require.Equal(t, d.key, event.GetExtensionString(protoflow.MetadataKeyRouteID))
					require.Equal(t, "trace", protoflow.GetTraceID(event))
					require.Equal(t, "urn:test", event.Source)
					require.Equal(t, "order", *event.Subject)
					require.Equal(t, input, event.Data)
					require.Zero(t, protoflow.GetAttempt(event))
				case "raw":
					require.Equal(t, input, string(d.body))
				default:
					var value string
					require.NoError(t, json.Unmarshal(d.body, &value))
					require.Equal(t, input, value)
				}
			case <-ctx.Done():
				t.Fatalf("missing output for %s", input)
			}
		}
		require.ElementsMatch(t, []string{"stock", "audit"}, topics)
	}
	svc.Stop()
	require.NoError(t, <-done)
	require.Empty(t, seen)
	require.Empty(t, got)
}

func registerTestRoute(t *testing.T, svc *protoflow.Service, kind string, routes protoflow.Routes, seen chan<- string) {
	t.Helper()
	switch kind {
	case "json":
		require.NoError(t, protoflow.RegisterJSONRoutes(svc, routes, protoflow.JSONHandlerRegistration[*order, string]{
			Name: "process",
			Handler: func(ctx context.Context, event protoflow.JSONMessageContext[*order]) ([]protoflow.JSONMessageOutput[string], error) {
				seen <- protoflow.InputTopic(ctx)
				return []protoflow.JSONMessageOutput[string]{{Message: event.Payload.Reference}}, nil
			},
		}))
	case "proto":
		require.NoError(t, protoflow.RegisterProtoRoutes(svc, routes, protoflow.ProtoHandlerRegistration[*wrapperspb.StringValue]{
			Name: "process", ValidateOutgoing: true,
			Handler: func(ctx context.Context, event protoflow.ProtoMessageContext[*wrapperspb.StringValue]) ([]protoflow.ProtoMessageOutput, error) {
				seen <- protoflow.InputTopic(ctx)
				return []protoflow.ProtoMessageOutput{{Message: event.Payload}}, nil
			},
		}))
	case "raw":
		require.NoError(t, protoflow.RegisterMessageRoutes(svc, routes, protoflow.MessageHandlerRegistration{
			Name: "process",
			Handler: func(m *message.Message) ([]*message.Message, error) {
				seen <- protoflow.InputTopic(m.Context())
				return []*message.Message{m.Copy()}, nil
			},
		}))
	case "cloud":
		require.NoError(t, protoflow.RegisterCloudEventsRoutes(svc, routes, protoflow.CloudEventsHandlerRegistration{
			Name: "process",
			Handler: func(ctx context.Context, event protoflow.Event) error {
				seen <- protoflow.InputTopic(ctx)
				if event.Type != protoflow.InputTopic(ctx) {
					return fmt.Errorf("unexpected CloudEvent type %s", event.Type)
				}
				return nil
			},
		}))
	}
}
