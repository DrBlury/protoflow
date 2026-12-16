package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"

	configpkg "github.com/drblury/protoflow/internal/runtime/config"
	"github.com/drblury/protoflow/internal/runtime/ids"
)

func TestInterruptionConsole(t *testing.T) {
	addr := os.Getenv("PROTOFLOW_TEST_POSTGRES_URL")
	if addr == "" {
		t.Skip("use scripts/test-brokers.sh")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	port, err := getFreePort()
	require.NoError(t, err)
	read := strings.Repeat("read-", 8)
	cfg := &configpkg.Config{
		PubSubSystem: "postgres", PostgresURL: addr, PostgresMaxInterruptions: 1,
		WebUIEnabled: true, WebUIPort: port, HTTPBindHost: "127.0.0.1",
		OperationsToken: operatorKey(), OperationsReadToken: read,
	}
	s, err := TryNewService(cfg, newTestLogger(), ctx, ServiceDependencies{PostgresTransactions: true})
	require.NoError(t, err)
	defer s.Stop()
	topic := "restart." + ids.CreateULID()
	var calls atomic.Int32
	require.NoError(t, RegisterMessageHandler(s, MessageHandlerRegistration{
		Name: "consume", ConsumeQueue: topic, Handler: func(m *message.Message) ([]*message.Message, error) {
			calls.Add(1)
			return nil, nil
		},
	}))
	m := message.NewMessage(ids.CreateULID(), []byte("private-payload"))
	m.Metadata.Set("credential", "private-metadata")
	m.Metadata.Set("correlation_id", read)
	require.NoError(t, s.queue.Publish(topic, m))
	_, err = s.queue.GetDB().ExecContext(ctx, "UPDATE protoflow.messages SET locked_until=statement_timestamp()-interval '1 second' WHERE topic=$1 AND uuid=$2", topic, m.UUID)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- s.StartContext(ctx) }()
	defer stopTestService(t, s, done)
	require.NoError(t, s.WaitReady(ctx))
	h := s.httpServers[port]
	url := "/api/interruptions?topic=" + topic
	var held interruptedDelivery
	require.Eventually(t, func() bool {
		w := operatorRequest(h, "GET", url)
		var page struct {
			Items       []interruptedDelivery
			Total, Held int
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || page.Held != 1 || page.Total != 1 || len(page.Items) != 1 {
			return false
		}
		held = page.Items[0]
		return true
	}, 5*time.Second, 30*time.Millisecond)
	require.Equal(t, m.UUID, held.MessageID)
	require.True(t, held.CanManage)
	require.Empty(t, held.CorrelationID)
	require.Equal(t, "held", held.State)
	require.EqualValues(t, 1, held.Interruptions)
	require.Zero(t, calls.Load())
	metrics := httptest.NewRecorder()
	s.metricsHandler().ServeHTTP(metrics, httptest.NewRequest("GET", "/metrics", nil))
	require.Equal(t, 200, metrics.Code)
	for _, key := range []string{"interrupted_deliveries", "held_deliveries", "max_consecutive_interruptions", "interruption_query_success"} {
		require.Contains(t, metrics.Body.String(), "protoflow_postgres_"+key+" 1")
	}
	require.NotContains(t, metrics.Body.String(), m.UUID)
	request := func(method, path, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	require.Equal(t, 401, request("GET", url, "").Code)
	require.Equal(t, 400, operatorRequest(h, "GET", url+"&limit=101").Code)
	require.Equal(t, 404, operatorRequest(h, "GET", "/api/interruptions?topic=unowned").Code)
	viewer := request("GET", url, read)
	require.Equal(t, 200, viewer.Code)
	require.Contains(t, viewer.Body.String(), `"can_manage":false`)
	for _, value := range []string{"private-payload", "private-metadata", read, operatorKey()} {
		require.NotContains(t, viewer.Body.String(), value)
	}
	prefix := fmt.Sprintf("/api/interruptions/%d/release?topic=%s", held.ID, topic)
	path := prefix + "&revision=" + held.Revision
	require.Equal(t, 403, request("POST", path, read).Code)
	require.Equal(t, 400, operatorRequest(h, "POST", prefix).Code)
	require.Equal(t, 412, operatorRequest(h, "POST", prefix+"&revision="+strings.Repeat("a", 64)).Code)
	require.Equal(t, 400, operatorRequest(h, "POST", path+"&revision="+held.Revision).Code)
	require.Equal(t, 200, operatorRequest(h, "POST", path).Code)
	require.Eventually(t, func() bool {
		n, e := s.queue.GetPendingCount(topic)
		return e == nil && n == 0 && calls.Load() == 1
	}, 5*time.Second, 30*time.Millisecond)
	require.Equal(t, 404, operatorRequest(h, "POST", path).Code)
	require.Equal(t, int32(1), calls.Load())
}
