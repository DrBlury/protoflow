package runtime

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"

	configpkg "github.com/drblury/protoflow/internal/runtime/config"
	loggingpkg "github.com/drblury/protoflow/internal/runtime/logging"
	"github.com/drblury/protoflow/transport"
)

func readerKey() string { return strings.Repeat("read-", 8) }

type replayAudit struct {
	loggingpkg.ServiceLogger
	mu      sync.Mutex
	entries []loggingpkg.LogFields
}

func (a *replayAudit) Info(name string, fields loggingpkg.LogFields) {
	if name == "Dead-letter replay" {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.entries = append(a.entries, fields)
	}
}

func (a *replayAudit) results() []loggingpkg.LogFields {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]loggingpkg.LogFields{}, a.entries...)
}

func TestDeliveryLookupWithheldIdentity(t *testing.T) {
	o := newOperations(operatorKey(), readerKey(), nil)
	for _, entry := range []transport.DeadLetter{
		{ID: 1, MessageID: operatorKey()}, {ID: 2, MessageID: "order", CorrelationID: readerKey()},
		{ID: 3, MessageID: strings.Repeat("a", 257)}, {ID: 4, MessageID: "line\nbreak"},
	} {
		rows := o.projectLetters("jobs", []transport.DeadLetter{entry}, true)
		require.Len(t, rows, 1)
		require.Empty(t, rows[0].Revision)
		data, err := json.Marshal(rows)
		require.NoError(t, err)
		require.NotContains(t, string(data), operatorKey())
		require.NotContains(t, string(data), readerKey())
		require.NotContains(t, string(data), "revision")
	}
}

func TestOlderSummaryCannotAnswerSearch(t *testing.T) {
	// This subscriber offers plain counts and single-topic review only.
	// An accidental fallback to an unfiltered count would call a nil method.
	var legacy struct {
		transport.DLQCounter
		transport.DLQReview
	}
	s := &Service{operations: newOperations("", readerKey(), nil)}
	s.operations.dlq = legacy
	w := httptest.NewRecorder()
	s.serveEvents(w, httptest.NewRequest("GET", "/api/events", nil), false)
	require.Contains(t, w.Body.String(), `"dlq_search":false`)
	require.Contains(t, w.Body.String(), `"dlq_review":true`)
	w = httptest.NewRecorder()
	s.serveDLQSummary(w, httptest.NewRequest("GET", "/api/dlq/summary?correlation_id=parcel-1", nil), false)
	require.Equal(t, http.StatusNotImplemented, w.Code)
	require.NotContains(t, w.Body.String(), "parcel-1")
}

func TestOperationsTokenRoles(t *testing.T) {
	for _, cfg := range []*configpkg.Config{
		{OperationsReadToken: readerKey()},
		{WebUIEnabled: true, OperationsReadToken: operatorKey(), OperationsToken: operatorKey()},
		{WebUIEnabled: true, OperationsReadToken: "weak"},
		{WebUIEnabled: true, OperationsReadToken: readerKey() + "\n", OperationsToken: operatorKey()},
	} {
		err := cfg.Validate()
		require.Error(t, err)
		require.NotContains(t, err.Error(), operatorKey())
		require.NotContains(t, err.Error(), readerKey())
	}
	for _, writer := range []string{"", operatorKey()} {
		t.Run(fmt.Sprintf("replay=%t", writer != ""), func(t *testing.T) {
			cfg := &configpkg.Config{WebUIEnabled: true, PubSubSystem: "sqlite", SQLiteFile: ":memory:", OperationsToken: writer, OperationsReadToken: readerKey()}
			log := &replayAudit{ServiceLogger: newTestLogger()}
			s, err := TryNewService(cfg, log, t.Context(), ServiceDependencies{})
			require.NoError(t, err)
			defer s.Stop()
			require.NoError(t, RegisterMessageHandler(s, MessageHandlerRegistration{
				Name: "jobs", ConsumeQueue: "jobs", Handler: func(*message.Message) ([]*message.Message, error) { return nil, nil },
			}))
			s.StartWebUIServer()
			web := s.httpServers[8081]
			request := func(method, path, key string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, path, nil)
				r.Header.Set("Authorization", "Bearer "+key)
				w := httptest.NewRecorder()
				web.ServeHTTP(w, r)
				require.NotContains(t, w.Body.String(), operatorKey())
				require.NotContains(t, w.Body.String(), readerKey())
				return w
			}
			read := request(http.MethodGet, "/api/events", readerKey())
			require.Equal(t, http.StatusOK, read.Code)
			require.Contains(t, read.Body.String(), `"can_replay":false`)
			require.Contains(t, read.Body.String(), `"dlq_supported":true`)
			require.Equal(t, http.StatusOK, request("GET", "/api/dlq?topic=jobs", readerKey()).Code)
			require.Equal(t, "queues", request("GET", "/api/handlers", "").Header().Get("X-Protoflow-Operations"))
			require.Contains(t, read.Body.String(), `"dlq_summary":true`)
			summary := "/api/dlq/summary"
			require.Equal(t, http.StatusUnauthorized, request("GET", summary, "").Code)
			require.Equal(t, http.StatusMethodNotAllowed, request("POST", summary, readerKey()).Code)
			require.Equal(t, http.StatusBadRequest, request("GET", summary+"?all=true", readerKey()).Code)
			require.JSONEq(t, `{"items":[{"topic":"jobs","count":0}],"total":0}`, request("GET", summary, readerKey()).Body.String())
			require.Contains(t, read.Body.String(), `"dlq_search":true`)
			filtered := request("GET", summary+"?correlation_id=parcel-1", readerKey())
			require.Equal(t, http.StatusOK, filtered.Code)
			require.JSONEq(t, `{"filter":{"correlation_id":"parcel-1"},"items":[{"topic":"jobs","count":0}],"total":0}`, filtered.Body.String())
			for _, q := range []string{
				"?id=0", "?id=01", "?id=9223372036854775808", "?id=1&id=1",
				"?message_id=", "?correlation_id=a%20b", "?id=1&message_id=x",
				"?correlation_id=" + readerKey(), "?topic=jobs", "?limit=1",
			} {
				require.Equal(t, http.StatusBadRequest, request("GET", summary+q, readerKey()).Code)
			}
			if writer == "" {
				require.Equal(t, http.StatusUnauthorized, request("GET", "/api/events", operatorKey()).Code)
			} else {
				require.Contains(t, request("GET", "/api/events", operatorKey()).Body.String(), `"can_replay":true`)
			}
			const replay = "/api/dlq/8/replay?topic=jobs"
			require.Equal(t, http.StatusUnauthorized, request("POST", replay, "").Code)
			require.Equal(t, http.StatusForbidden, request("POST", replay, readerKey()).Code)
			require.Equal(t, http.StatusForbidden, request("POST", "/api/dlq/private/replay?topic="+operatorKey(), readerKey()).Code)
			require.Equal(t, []loggingpkg.LogFields{
				{"topic": "jobs", "queue_id": "8", "result": "Forbidden"},
				{"topic": "", "queue_id": "", "result": "Forbidden"},
			}, log.results())
			require.Empty(t, s.operations.identifier(readerKey()))
			if writer != "" {
				require.Empty(t, s.operations.identifier(writer))
			}
		})
	}
}
