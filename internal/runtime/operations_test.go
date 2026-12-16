package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"

	ce "github.com/drblury/protoflow/internal/runtime/cloudevents"
	configpkg "github.com/drblury/protoflow/internal/runtime/config"
)

func operatorKey() string { return strings.Repeat("test-", 8) }

func operatorRequest(h http.Handler, method, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Authorization", "Bearer "+operatorKey())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestOperationsOptInAndDashboard(t *testing.T) {
	dashboard := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	s, err := TryNewService(&configpkg.Config{WebUIEnabled: true}, newTestLogger(), t.Context(), ServiceDependencies{Dashboard: dashboard})
	require.NoError(t, err)
	defer s.Stop()
	s.StartWebUIServer()
	s.StartWebUIServer()
	require.Nil(t, s.operations)
	web := s.httpServers[8081]
	require.Equal(t, 204, operatorRequest(web, "GET", "/").Code)
	require.Equal(t, 200, operatorRequest(web, "GET", "/api/handlers").Code)
	for _, path := range []string{"/api/events", "/api/dlq", "/api/dlq/summary", "/api/dlq/1/replay", "/extra"} {
		require.Equal(t, 404, operatorRequest(web, "GET", path).Code)
	}
	s.RegisterHTTPHandler(8081, "/custom", dashboard)
	require.Equal(t, 204, operatorRequest(web, "GET", "/custom").Code)

	for _, bad := range []string{"short", operatorKey() + " ", operatorKey() + "\n", strings.Repeat("a", 257)} {
		_, err := TryNewService(&configpkg.Config{WebUIEnabled: true, OperationsToken: bad}, newTestLogger(), t.Context(), ServiceDependencies{})
		require.Error(t, err)
		require.NotContains(t, err.Error(), bad)
	}
	_, err = TryNewService(&configpkg.Config{OperationsToken: operatorKey()}, newTestLogger(), t.Context(), ServiceDependencies{})
	require.ErrorContains(t, err, "WebUIEnabled")
}

func TestOperationsConflictingRouteFailsBeforeServing(t *testing.T) {
	adapter := &countedTransport{}
	cfg := &configpkg.Config{WebUIEnabled: true, OperationsToken: operatorKey()}
	s, err := TryNewService(cfg, newTestLogger(), t.Context(), adapter.deps())
	require.NoError(t, err)
	s.RegisterHTTPHandler(8081, "/api/events", http.NotFoundHandler())
	require.ErrorContains(t, s.StartContext(t.Context()), "conflicting WebUI")
	require.Empty(t, s.runningServers)
	require.EqualValues(t, 1, adapter.calls.Load())
}

func TestOperationsRedaction(t *testing.T) {
	cfg := &configpkg.Config{WebUIEnabled: true, OperationsToken: operatorKey(), OperationsReadToken: readerKey()}
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	var logs bytes.Buffer
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("service", "cfg", cfg)
	for _, output := range []string{fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg), string(raw), logs.String()} {
		require.NotContains(t, output, operatorKey())
		require.NotContains(t, output, readerKey())
	}
	stats := &HandlerStats{
		Errors:       ErrorBreakdown{Other: 3, LastError: "private failure detail"},
		Dependencies: []DependencyHealth{{Name: "queue", Status: "degraded", Details: "private credential"}},
	}
	s := &Service{handlers: []*HandlerInfo{{Name: "demo", Stats: stats}}}
	w := operatorRequest(http.HandlerFunc(s.handleGetHandlers), "GET", "/api/handlers")
	require.Equal(t, 200, w.Code)
	require.NotContains(t, w.Body.String(), "private")
	require.Contains(t, w.Body.String(), `"other":3`)
	require.Contains(t, w.Body.String(), `"status":"degraded"`)
	require.NotEmpty(t, stats.Errors.LastError)
	require.NotEmpty(t, stats.Dependencies[0].Details)
}

func TestOperationsAuthorizationAndInput(t *testing.T) {
	cfg := &configpkg.Config{WebUIEnabled: true, OperationsToken: operatorKey(), WebUICORSAllowedOrigins: []string{"*"}}
	s, err := TryNewService(cfg, newTestLogger(), t.Context(), ServiceDependencies{})
	require.NoError(t, err)
	defer s.Stop()
	s.StartWebUIServer()
	web := s.httpServers[8081]
	require.Equal(t, "flow", operatorRequest(web, "GET", "/api/handlers").Header().Get("X-Protoflow-Operations"))
	auth := "Bearer " + operatorKey()
	for _, path := range []string{"/api/events", "/api/dlq", "/api/dlq/summary", "/api/dlq/1/replay"} {
		for _, values := range [][]string{nil, {"Bearer wrong"}, {auth, auth}, {"Basic " + operatorKey()}} {
			r := httptest.NewRequest("GET", path+"?token="+operatorKey(), nil)
			r.Header["Authorization"] = values
			w := httptest.NewRecorder()
			web.ServeHTTP(w, r)
			require.Equal(t, 401, w.Code)
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			require.NotContains(t, w.Body.String(), operatorKey())
		}
	}
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", "/api/events", "", 200},
		{"POST", "/api/events", "", 405},
		{"GET", "/api/events?limit=513", "", 400},
		{"GET", "/api/events?limit=0", "", 400},
		{"GET", "/api/events?correlation_id=private&correlation_id=other", "", 400},
		{"GET", "/api/events?correlation_id=private%0a", "", 400},
		{"GET", "/api/events?limit=%zz", "", 400},
		{"GET", "/api/events?private=1", "", 400},
		{"GET", "/api/dlq?topic=jobs", "", 501},
		{"GET", "/api/dlq/summary", "", 501},
		{"GET", "/api/dlq?limit=101", "", 400},
		{"GET", "/api/dlq?offset=-1", "", 400},
		{"POST", "/api/dlq/1/replay?topic=jobs", "", 501},
		{"POST", "/api/dlq/1/replay?topic=jobs", "private", 400},
		{"POST", "/api/dlq/0/replay?topic=jobs", "", 400},
		{"POST", "/api/dlq/01/replay?topic=jobs", "", 400},
		{"POST", "/api/dlq/1/replay?topic=jobs&topic=other", "", 400},
		{"GET", "/api/dlq/1/replay?topic=jobs", "", 405},
	} {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		r.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		web.ServeHTTP(w, r)
		require.Equal(t, tc.status, w.Code, tc.path)
		require.NotContains(t, w.Body.String(), "private")
		require.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
	}
	for _, tc := range []struct {
		origin, site string
		status       int
	}{
		{"https://example.com", "same-origin", 200},
		{"http://example.com", "same-origin", 200},
		{"https://example.com", "cross-site", 403},
		{"http://example.com:9999", "", 403},
		{"https://elsewhere.invalid", "", 403},
		{"null", "", 403},
	} {
		r := httptest.NewRequest("GET", "/api/events", nil)
		r.Header.Set("Authorization", auth)
		r.Header.Set("Origin", tc.origin)
		if tc.site != "" {
			r.Header.Set("Sec-Fetch-Site", tc.site)
		}
		w := httptest.NewRecorder()
		web.ServeHTTP(w, r)
		require.Equal(t, tc.status, w.Code)
		require.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
	}
}

func TestOperationsBoundedHistory(t *testing.T) {
	o := newOperations(operatorKey(), "", nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for i := range 256 {
				o.record(operationEvent{CorrelationID: "id"}, time.Now())
				_ = o.recent(3, "id")
				if i%2 == 0 {
					_ = o.recent(1, "unknown")
				}
			}
		})
	}
	wg.Wait()
	events := o.recent(traceCapacity, "id")
	require.Len(t, events, traceCapacity)
	for i, event := range events {
		require.Equal(t, strconv.Itoa(2048-i), event.ID)
		require.False(t, event.At.IsZero())
	}
	for _, value := range []string{operatorKey(), "private data", strings.Repeat("x", 257), "private\nvalue"} {
		require.Empty(t, o.identifier(value))
	}
	m := message.NewMessage("bad", []byte("private"))
	err := o.wrapPublisher(&testPublisher{err: errors.New("private")}).Publish("topic", m)
	require.Error(t, err)
	require.Equal(t, "failed", o.recent(1, "")[0].Kind)
}

func TestOperationsTraceMatchesActualHandlerOutcomes(t *testing.T) {
	port, err := getFreePort()
	require.NoError(t, err)
	cfg := &configpkg.Config{WebUIEnabled: true, WebUIPort: port, HTTPBindHost: "127.0.0.1", OperationsToken: operatorKey(), PoisonQueue: "quarantine"}
	s, err := TryNewService(cfg, newTestLogger(), t.Context(), ServiceDependencies{
		DisableDefaultMiddlewares: true,
		Middlewares:               []MiddlewareRegistration{CorrelationIDMiddleware(), PoisonQueueMiddleware(func(error) bool { return true })},
	})
	require.NoError(t, err)
	require.NoError(t, RegisterMessageHandler(s, MessageHandlerRegistration{
		Name: "forward", ConsumeQueue: "in", PublishQueue: "out",
		Handler: func(*message.Message) ([]*message.Message, error) {
			return []*message.Message{message.NewMessage("next", []byte("private"))}, nil
		},
	}))
	require.NoError(t, RegisterMessageHandler(s, MessageHandlerRegistration{
		Name: "finish", ConsumeQueue: "out",
		Handler: func(*message.Message) ([]*message.Message, error) { return nil, errors.New("private rejection") },
	}))
	done := startTestService(t, s)
	defer stopTestService(t, s, done)
	ctx := ContextWithCorrelationID(t.Context(), "request")
	msg := message.NewMessage("first", []byte("private message"))
	msg.Metadata.Set("Authorization", "private token")
	require.NoError(t, s.Publish(ctx, "in", msg))
	require.Eventually(t, func() bool { return len(s.operations.recent(10, "request")) >= 4 }, 3*time.Second, 10*time.Millisecond)
	web := s.httpServers[port]
	response := operatorRequest(web, "GET", "/api/events?correlation_id=request")
	require.Equal(t, 200, response.Code)
	require.NotContains(t, response.Body.String(), "private")
	var result struct {
		Items    []operationEvent
		Capacity int
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
	require.Equal(t, traceCapacity, result.Capacity)
	var summaries []string
	for _, e := range result.Items {
		require.Equal(t, "request", e.CorrelationID)
		summaries = append(summaries, e.Kind+":"+e.Topic+":"+e.MessageID)
	}
	require.ElementsMatch(t, []string{"published:in:first", "processed:in:first", "published:out:next", "poisoned:out:next"}, summaries)
	require.Empty(t, s.operations.recent(1, "other"))
	require.Len(t, s.operations.recent(2, "request"), 2)
}

func TestOperationsTraceRoutedDestinations(t *testing.T) {
	port, err := getFreePort()
	require.NoError(t, err)
	cfg := &configpkg.Config{WebUIEnabled: true, WebUIPort: port, HTTPBindHost: "127.0.0.1", OperationsToken: operatorKey()}
	s, err := TryNewService(cfg, newTestLogger(), t.Context(), ServiceDependencies{
		DisableDefaultMiddlewares: true, Middlewares: []MiddlewareRegistration{CorrelationIDMiddleware()},
	})
	require.NoError(t, err)
	require.NoError(t, RegisterMessageRoutes(s, Routes{
		Inputs: []string{"web", "shop"}, Outputs: []string{"stock", "audit"},
	}, MessageHandlerRegistration{
		Name: "relay",
		Handler: func(*message.Message) ([]*message.Message, error) {
			return []*message.Message{message.NewMessage("logical", []byte("private"))}, nil
		},
	}))
	require.NoError(t, RegisterCloudEventsHandler(s, CloudEventsHandlerRegistration{
		Name: "reject", EventType: "cloud", MaxAttempts: 1,
		Handler: func(context.Context, ce.Event) error { return errors.New("private rejection") },
	}))
	done := startTestService(t, s)
	defer stopTestService(t, s, done)
	for _, topic := range []string{"web", "shop"} {
		ctx := ContextWithCorrelationID(t.Context(), "request-"+topic)
		require.NoError(t, s.Publish(ctx, topic, message.NewMessage("source-"+topic, nil)))
		require.Eventually(t, func() bool { return len(s.operations.recent(10, "request-"+topic)) >= 4 }, 3*time.Second, 10*time.Millisecond)
		var targets, ids []string
		for _, e := range s.operations.recent(10, "request-"+topic) {
			if e.Kind == "published" && e.Topic != topic {
				targets = append(targets, e.Topic)
				ids = append(ids, e.MessageID)
			}
			if e.Kind == "processed" {
				require.Equal(t, "relay@"+topic, e.Handler)
			}
		}
		require.ElementsMatch(t, []string{"stock", "audit"}, targets)
		require.NotEqual(t, ids[0], ids[1])
		require.NotContains(t, ids, "logical")
	}
	require.NoError(t, s.PublishData(ContextWithCorrelationID(t.Context(), "cloud-request"), "cloud", "urn:test", "private"))
	require.Eventually(t, func() bool {
		for _, e := range s.operations.recent(10, "cloud-request") {
			if e.Kind == "poisoned" && e.Topic == "cloud" {
				return true
			}
		}
		return false
	}, 3*time.Second, 10*time.Millisecond)
}
