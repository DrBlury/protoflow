package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"

	configpkg "github.com/drblury/protoflow/internal/runtime/config"
	"github.com/drblury/protoflow/internal/runtime/ids"
	"github.com/drblury/protoflow/transport"
)

// Exercise the actual subscriber, Nack, durable move, operator HTTP surface,
// concurrent claims and final acknowledgement on both SQL transports.
func TestOperationsNativeDLQ(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			cfg := &configpkg.Config{
				PubSubSystem: backend, WebUIEnabled: true, HTTPBindHost: "127.0.0.1", OperationsToken: operatorKey(),
				SQLiteFile: filepath.Join(t.TempDir(), "queue.db"),
			}
			if backend == "postgres" {
				cfg.PostgresURL = os.Getenv("PROTOFLOW_TEST_POSTGRES_URL")
				if cfg.PostgresURL == "" {
					t.Skip("use scripts/test-brokers.sh for disposable PostgreSQL")
				}
			}
			for _, test := range []struct {
				name, supplied string
				limit, retries int
			}{
				{"supplied", "req-57", 0, 0}, {"generated", "", 0, 0},
				{"first_failure", "one", 1, 0}, {"retry_once", "twice", 2, 0},
				{"handler_and_queue", "layered", 2, 1},
			} {
				t.Run(test.name, func(t *testing.T) {
					instance := *cfg
					instance.SQLMaxDeliver = test.limit
					instance.RetryMaxRetries = test.retries
					checkNativeDLQ(t, &instance, test.supplied)
				})
			}
		})
	}
}

func checkNativeDLQ(t *testing.T, cfg *configpkg.Config, supplied string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	port, err := getFreePort()
	require.NoError(t, err)
	cfg.WebUIPort = port
	audit := &replayAudit{ServiceLogger: newTestLogger()}
	chain := []MiddlewareRegistration{CorrelationIDMiddleware()}
	if cfg.RetryMaxRetries > 0 {
		chain = append(chain, RetryMiddleware(RetryMiddlewareConfig{MaxRetries: cfg.RetryMaxRetries, InitialInterval: time.Millisecond, MaxInterval: time.Millisecond}))
	}
	s, err := TryNewService(cfg, audit, ctx, ServiceDependencies{
		DisableDefaultMiddlewares: true, Middlewares: chain,
	})
	require.NoError(t, err)
	defer s.Stop()
	topic := "jobs." + ids.CreateULID()
	var failedCalls atomic.Int32
	var recovered atomic.Bool
	deliveries := make(chan *message.Message, 2)
	require.NoError(t, RegisterMessageHandler(s, MessageHandlerRegistration{
		Name: "jobs", ConsumeQueue: topic,
		Handler: func(m *message.Message) ([]*message.Message, error) {
			if !recovered.Load() {
				failedCalls.Add(1)
				return nil, errors.New("private business error")
			}
			deliveries <- m.CopyWithContext()
			return nil, nil
		},
	}))
	release := make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	require.NoError(t, RegisterMessageHandler(s, MessageHandlerRegistration{
		Name: "other", ConsumeQueue: topic + ".other",
		Handler: func(*message.Message) ([]*message.Message, error) {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil, nil
		},
	}))
	done := make(chan error, 1)
	go func() { done <- s.StartContext(ctx) }()
	defer stopTestService(t, s, done)
	defer finish()
	require.NoError(t, s.WaitReady(ctx))
	web := s.httpServers[port]
	checkLiveTrace(t, port, topic)
	list := "/api/dlq?topic=" + url.QueryEscape(topic)
	require.Equal(t, 404, operatorRequest(web, "GET", "/api/dlq?topic=unregistered").Code)
	require.Equal(t, 400, operatorRequest(web, "GET", "/api/dlq").Code)
	original := message.NewMessage(ids.CreateULID(), []byte("private payload"))
	original.Metadata.Set("credential", "private metadata")
	require.NoError(t, s.Publish(ContextWithCorrelationID(ctx, supplied), topic, original))
	correlation := messageCorrelation(original)
	require.NotEmpty(t, correlation)
	if supplied != "" {
		require.Equal(t, supplied, correlation)
	}
	var page struct {
		Items []transport.DeadLetter `json:"items"`
		Topic string                 `json:"topic"`
		Total int64                  `json:"total"`
	}
	require.Eventually(t, func() bool {
		w := operatorRequest(web, "GET", list)
		return w.Code == 200 && json.Unmarshal(w.Body.Bytes(), &page) == nil && len(page.Items) == 1
	}, 18*time.Second, 70*time.Millisecond)
	require.Equal(t, topic, page.Topic)
	require.EqualValues(t, 1, page.Total)
	checkCounts := func(n int) {
		t.Helper()
		w := operatorRequest(web, "GET", "/api/dlq/summary")
		require.Equal(t, http.StatusOK, w.Code)
		require.JSONEq(t, fmt.Sprintf(`{"items":[{"topic":%q,"count":%d},{"topic":%q,"count":0}],"total":%d}`, topic, n, topic+".other", n), w.Body.String())
	}
	checkCounts(1)
	entry := page.Items[0]
	checkSearch := func(key, value string, n int) {
		t.Helper()
		w := operatorRequest(web, "GET", "/api/dlq/summary?"+key+"="+url.QueryEscape(value))
		require.Equal(t, http.StatusOK, w.Code)
		require.JSONEq(t, fmt.Sprintf(`{"filter":{%q:%q},"items":[{"topic":%q,"count":%d},{"topic":%q,"count":0}],"total":%d}`, key, value, topic, n, topic+".other", n), w.Body.String())
	}
	checkSearch("id", strconv.FormatInt(entry.ID, 10), 1)
	checkSearch("message_id", original.UUID, 1)
	checkSearch("correlation_id", correlation, 1)
	checkSearch("correlation_id", correlation+"X", 0)
	require.Positive(t, entry.ID)
	require.Equal(t, original.UUID, entry.MessageID)
	require.Equal(t, correlation, entry.CorrelationID)
	require.False(t, entry.FailedAt.IsZero())
	expected := cfg.SQLMaxDeliver
	if expected == 0 {
		expected = 1
		if cfg.PubSubSystem == "postgres" {
			expected = 4
		}
	}
	require.Equal(t, expected-1, entry.RetryCount)
	require.EqualValues(t, expected*(cfg.RetryMaxRetries+1), failedCalls.Load())
	require.NotContains(t, operatorRequest(web, "GET", list).Body.String(), "private")
	require.NotContains(t, operatorRequest(web, "GET", "/api/handlers").Body.String(), "private")

	replay := fmt.Sprintf("/api/dlq/%d/replay?topic=%s", entry.ID, topic)
	require.Equal(t, 404, operatorRequest(web, "POST", replay+".other").Code)
	// A live message with the same identity must not be overwritten. Both
	// transports must preserve the dead letter until the conflict clears.
	require.NoError(t, s.Publish(ctx, topic+".other", message.NewMessage(original.UUID, []byte("active"))))
	require.Equal(t, 409, operatorRequest(web, "POST", replay).Code)
	require.Contains(t, operatorRequest(web, "GET", list).Body.String(), original.UUID)
	finish()
	queue := s.subscriber.(transport.QueueIntrospector)
	require.Eventually(t, func() bool {
		n, err := queue.GetPendingCount(topic + ".other")
		return err == nil && n == 0
	}, 3*time.Second, 20*time.Millisecond)
	recovered.Store(true)
	reviewed := checkDeliveryLookup(t, web, list, replay, topic, entry)
	checkReplayRace(t, web, reviewed, topic, entry.ID)
	checkCounts(0)
	checkSearch("correlation_id", correlation, 0)
	var successes, scrubbed int
	for _, row := range audit.results() {
		require.Len(t, row, 3)
		if row["queue_id"] == "" {
			// Duplicate or empty query parameters discard the entire query.
			require.Equal(t, http.StatusText(http.StatusBadRequest), row["result"])
			require.Empty(t, row["topic"])
			scrubbed++
		} else {
			require.Equal(t, strconv.FormatInt(entry.ID, 10), row["queue_id"])
		}
		require.NotContains(t, fmt.Sprint(row), "private")
		if row["result"] == "replayed" {
			require.Equal(t, topic, row["topic"])
			successes++
		}
	}
	require.Equal(t, 2, scrubbed)
	require.Equal(t, 1, successes)
	select {
	case delivered := <-deliveries:
		require.Equal(t, original.UUID, delivered.UUID)
		require.Equal(t, original.Payload, delivered.Payload)
		require.Equal(t, "private metadata", delivered.Metadata.Get("credential"))
		require.Equal(t, correlation, messageCorrelation(delivered))
	case <-time.After(4 * time.Second):
		t.Fatal("replayed delivery never reached the handler")
	}
	require.JSONEq(t, fmt.Sprintf(`{"topic":%q,"items":[],"total":0}`, topic), operatorRequest(web, "GET", list).Body.String())
	require.Equal(t, 404, operatorRequest(web, "POST", replay).Code)
	require.Eventually(t, func() bool {
		counts := map[string]int{}
		for _, e := range s.operations.recent(traceCapacity, correlation) {
			counts[e.Kind]++
		}
		return counts["published"] == 1 && counts["failed"] == expected && counts["replayed"] == 1 && counts["processed"] == 1
	}, time.Second, 10*time.Millisecond)
	require.NotContains(t, operatorRequest(web, "GET", "/api/events").Body.String(), "private")
}

// Check identifiers on the original failed delivery, including a stale
// operator review. Only the matching revision may return to the queue.
func checkDeliveryLookup(t *testing.T, web http.Handler, list, replay, topic string, entry transport.DeadLetter) string {
	t.Helper()
	id := strconv.FormatInt(entry.ID, 10)
	for _, q := range []string{"&id=" + id, "&message_id=" + url.QueryEscape(entry.MessageID), "&correlation_id=" + url.QueryEscape(entry.CorrelationID)} {
		page := operatorRequest(web, "GET", list+q)
		require.Equal(t, 200, page.Code, q)
		require.JSONEq(t, operatorRequest(web, "GET", list).Body.String(), page.Body.String())
	}
	for _, q := range []string{"&id=9007199254740993", "&message_id=missing", "&correlation_id=missing"} {
		page := operatorRequest(web, "GET", list+q)
		require.Equal(t, 200, page.Code)
		require.JSONEq(t, fmt.Sprintf(`{"topic":%q,"items":[],"total":0}`, topic), page.Body.String())
	}
	for _, q := range []string{"&id=0", "&id=01", "&id=-1", "&id=9223372036854775808", "&message_id=a&correlation_id=b", "&id=1&message_id=a", "&message_id=a%20b", "&correlation_id=" + url.QueryEscape(operatorKey())} {
		require.Equal(t, 400, operatorRequest(web, "GET", list+q).Code)
	}
	var page struct {
		Items []struct {
			Revision string `json:"revision"`
		}
	}
	require.NoError(t, json.Unmarshal(operatorRequest(web, "GET", list).Body.Bytes(), &page))
	require.Len(t, page.Items, 1)
	revision := page.Items[0].Revision
	require.Regexp(t, "^[0-9a-f]{64}$", revision)
	for _, q := range []string{"&revision=abc", "&revision=", "&revision=" + revision + "&revision=" + revision} {
		require.Equal(t, 400, operatorRequest(web, "POST", replay+q).Code)
	}
	require.Equal(t, 412, operatorRequest(web, "POST", replay+"&revision="+strings.Repeat("a", 64)).Code)
	require.Contains(t, operatorRequest(web, "GET", list).Body.String(), entry.MessageID)
	return replay + "&revision=" + revision
}

func checkReplayRace(t *testing.T, web http.Handler, path, topic string, id int64) {
	t.Helper()
	var wg sync.WaitGroup
	const callers = 8
	results := make(chan int, callers)
	start := make(chan struct{})
	for range callers {
		wg.Go(func() {
			<-start
			w := operatorRequest(web, "POST", path)
			if w.Code == 200 {
				var response map[string]string
				if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response["topic"] != topic ||
					response["id"] != strconv.FormatInt(id, 10) || response["state"] != "replayed" {
					t.Error("invalid replay acknowledgement")
				}
			}
			results <- w.Code
		})
	}
	close(start)
	wg.Wait()
	close(results)
	counts := map[int]int{}
	for code := range results {
		counts[code]++
	}
	require.Equal(t, map[int]int{200: 1, 404: callers - 1}, counts)
}

func checkLiveTrace(t *testing.T, port int, topic string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "GET", fmt.Sprintf("http://127.0.0.1:%d/api/events", port), nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+operatorKey())
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	res, err := client.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.Equal(t, 200, res.StatusCode)
	var feed struct {
		Review    bool     `json:"dlq_review"`
		Search    bool     `json:"dlq_search"`
		Supported bool     `json:"dlq_supported"`
		Topics    []string `json:"dlq_topics"`
	}
	require.NoError(t, json.Unmarshal(body, &feed))
	require.True(t, feed.Review)
	require.True(t, feed.Search)
	require.True(t, feed.Supported)
	require.Equal(t, []string{topic, topic + ".other"}, feed.Topics)
}
