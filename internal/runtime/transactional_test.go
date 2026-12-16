package runtime

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	conf "github.com/drblury/protoflow/internal/runtime/config"
	wm "github.com/drblury/protoflow/internal/runtime/transport"
	"github.com/drblury/protoflow/transport/postgres"
)

type crashFactory struct{ schema string }

func (f crashFactory) Build(_ context.Context, c *conf.Config, log watermill.LoggerAdapter) (wm.Transport, error) {
	queue, err := postgres.New(postgres.Config{ConnectionString: c.PostgresURL, SchemaName: f.schema, LockTimeout: 1200 * time.Millisecond, PollInterval: 30 * time.Millisecond}, log)
	if err != nil {
		return wm.Transport{}, err
	}
	return wm.Transport{Publisher: queue, Subscriber: queue}, nil
}

func openCrashService(t *testing.T, schema, stage, marker string) *Service {
	t.Helper()
	url := os.Getenv("PROTOFLOW_TEST_POSTGRES_URL")
	port, err := getFreePort()
	require.NoError(t, err)
	cfg := &conf.Config{PubSubSystem: "postgres", PostgresURL: url, WebUIEnabled: true, WebUIPort: port, HTTPBindHost: "127.0.0.1", OperationsToken: operatorKey()}
	// Only this test binary has the barriers. No sleeps, timing windows or
	// test switches in the production service decide where it is killed.
	block := func(ctx context.Context, where string) error {
		if where != stage {
			return nil
		}
		if err := os.WriteFile(marker, []byte(where), 0600); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(30 * time.Second):
			return errors.New("parent did not kill worker")
		}
	}
	barrier := func(next message.HandlerFunc) message.HandlerFunc {
		return func(m *message.Message) ([]*message.Message, error) {
			out, err := next(m)
			if err == nil {
				err = block(m.Context(), "after-commit")
			}
			return out, err
		}
	}
	svc, err := TryNewService(cfg, newTestLogger(), t.Context(), ServiceDependencies{
		Instance: "pod-" + stage, TransportFactory: crashFactory{schema}, PostgresTransactions: true, PublishOnly: stage == "publisher",
		DisableDefaultMiddlewares: true, Middlewares: []MiddlewareRegistration{CorrelationIDMiddleware(), {Name: "barrier", Middleware: barrier}},
	})
	require.NoError(t, err)
	require.NoError(t, RegisterMessageRoutes(svc, Routes{Inputs: []string{"orders", "returns"}, Outputs: []string{"paid", "audit"}}, MessageHandlerRegistration{
		Name: "apply", Handler: func(m *message.Message) ([]*message.Message, error) {
			ctx := m.Context()
			tx, ok := postgres.Tx(ctx)
			if !ok {
				return nil, errors.New("missing transaction")
			}
			// Deliberately non-idempotent. Running this twice doubles the business effect.
			if _, err := tx.ExecContext(ctx, "UPDATE "+pq.QuoteIdentifier(schema)+".balance SET cents=cents+700"); err != nil {
				return nil, err
			}
			if err := block(ctx, "before-commit"); err != nil {
				return nil, err
			}
			return []*message.Message{message.NewMessage(rand.Text(), m.Payload)}, nil
		},
	}))
	return svc
}

// This test runs as a separate OS process. The parent waits until the
// transaction is on the requested side of COMMIT and then calls Process.Kill.
func TestPostgresCrashChild(t *testing.T) {
	schema := os.Getenv("PF_TEST_CRASH_SCHEMA")
	if schema == "" {
		t.Skip("run TestPostgresWorkerDeath")
	}
	svc := openCrashService(t, schema, os.Getenv("PF_TEST_CRASH_STAGE"), os.Getenv("PF_TEST_CRASH_MARKER"))
	require.NoError(t, svc.StartContext(t.Context()))
}

func TestPostgresWorkerDeath(t *testing.T) {
	url := os.Getenv("PROTOFLOW_TEST_POSTGRES_URL")
	if url == "" {
		t.Skip("use scripts/test-brokers.sh")
	}
	for _, stage := range []string{"before-commit", "after-commit"} {
		t.Run(stage, func(t *testing.T) {
			db, err := sql.Open("postgres", url)
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			schema := "crash_" + strings.ToLower(rand.Text())
			prefix := pq.QuoteIdentifier(schema)
			_, err = db.Exec("CREATE SCHEMA " + prefix)
			require.NoError(t, err)
			t.Cleanup(func() { _, err := db.Exec("DROP SCHEMA " + prefix + " CASCADE"); require.NoError(t, err) })
			_, err = db.Exec("CREATE TABLE " + prefix + ".balance (cents INTEGER); INSERT INTO " + prefix + ".balance VALUES (0)")
			require.NoError(t, err)
			start := func(role string) *Service {
				svc := openCrashService(t, schema, role, "")
				done := make(chan error, 1)
				go func() { done <- svc.StartContext(t.Context()) }()
				t.Cleanup(func() { stopTestService(t, svc, done) })
				ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
				defer cancel()
				require.NoError(t, svc.WaitReady(ctx))
				return svc
			}
			pub := start("publisher")
			ctx := ContextWithCorrelationID(t.Context(), "tracked")
			_, replayed, err := pub.PostgresRequest(ctx, "orders", "key", []byte("original"), func(req context.Context) ([]byte, error) {
				return []byte("receipt"), pub.Publish(req, "orders", message.NewMessage("id-1", []byte("private")))
			})
			require.NoError(t, err)
			require.False(t, replayed)
			bin, err := os.Executable()
			require.NoError(t, err)
			marker := filepath.Join(t.TempDir(), "gate")
			child := exec.CommandContext(t.Context(), bin, "-test.run=^TestPostgresCrashChild$")
			child.Env = append(os.Environ(), "PF_TEST_CRASH_SCHEMA="+schema, "PF_TEST_CRASH_STAGE="+stage, "PF_TEST_CRASH_MARKER="+marker)
			child.Stdout = os.Stdout
			child.Stderr = os.Stderr
			require.NoError(t, child.Start())
			defer func() {
				if child.ProcessState == nil {
					_ = child.Process.Kill()
					_ = child.Wait()
				}
			}()
			require.Eventually(t, func() bool { data, _ := os.ReadFile(marker); return string(data) == stage }, 12*time.Second, 10*time.Millisecond)
			count := func(sql string) int {
				var n int
				require.NoError(t, db.QueryRow(fmt.Sprintf(sql, prefix)).Scan(&n))
				return n
			}
			require.Equal(t, 1, count("SELECT COUNT(*) FROM %s.messages WHERE topic='orders' AND locked_until IS NOT NULL"))
			balance := "SELECT cents FROM %s.balance"
			want := 0
			if stage == "after-commit" {
				want = 700
			}
			require.Equal(t, want, count(balance))
			require.NoError(t, child.Process.Kill())
			require.Error(t, child.Wait())
			t.Logf("killed worker %s with %d cents visible and input still leased", stage, want)
			start("replacement")
			start("competitor")
			require.Eventually(t, func() bool {
				n, err := pub.queue.GetPendingCount("orders")
				return err == nil && n == 0
			}, 10*time.Second, 25*time.Millisecond)
			require.Equal(t, 700, count(balance))
			require.Equal(t, 2, count("SELECT COUNT(*) FROM %s.inbox"))
			require.Equal(t, 0, count("SELECT COUNT(*) FROM %s.dead_letter_queue"))
			for _, topic := range []string{"paid", "audit"} {
				n, err := pub.queue.GetPendingCount(topic)
				require.NoError(t, err)
				require.EqualValues(t, 1, n)
			}
			// The HTTP-only replica sees both worker outputs after the worker died.
			result, dup, err := pub.PostgresRequest(ctx, "orders", "key", []byte("original"), func(context.Context) ([]byte, error) { return nil, errors.New("unexpected retry") })
			require.NoError(t, err)
			require.True(t, dup)
			require.Equal(t, "receipt", string(result))
			web := pub.httpServers[pub.Conf.WebUIPort]
			page := operatorRequest(web, "GET", "/api/events?correlation_id=tracked")
			require.Equal(t, 200, page.Code)
			body := page.Body.String()
			require.Contains(t, body, `"shared":true`)
			require.Equal(t, 3, strings.Count(body, `"kind":"published"`), body)
			require.Equal(t, 1, strings.Count(body, `"kind":"processed"`), body)
			require.NotContains(t, body, "private")
			require.Contains(t, body, "pod-publisher")
			if stage == "after-commit" {
				require.Contains(t, body, "pod-after-commit")
			}
			t.Log("recovered one effect, two outputs, one durable completion and zero dead letters")
		})
	}
}

func TestTimeoutsRequireInbox(t *testing.T) {
	cfg := &conf.Config{PubSubSystem: "channel", PostgresTimeouts: postgres.TransactionTimeouts{Statement: time.Second}}
	_, err := TryNewService(cfg, newTestLogger(), t.Context(), ServiceDependencies{})
	require.ErrorContains(t, err, "PostgresTimeouts")
}

func TestTransactionalRequirements(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	for _, deps := range []ServiceDependencies{{PublishOnly: true}, {PostgresTransactions: true}} {
		_, err := TryNewService(&conf.Config{PubSubSystem: "channel"}, newTestLogger(), ctx, deps)
		require.ErrorContains(t, err, "PostgreSQL")
	}
	if os.Getenv("PROTOFLOW_TEST_POSTGRES_URL") == "" {
		t.Skip("use scripts/test-brokers.sh")
	}
	schema := "raw_" + strings.ToLower(rand.Text())
	svc := openCrashService(t, schema, "receiver", "")
	db, err := sql.Open("postgres", os.Getenv("PROTOFLOW_TEST_POSTGRES_URL"))
	require.NoError(t, err)
	defer db.Close()
	defer func() {
		_, err := db.Exec("DROP SCHEMA " + pq.QuoteIdentifier(schema) + " CASCADE")
		require.NoError(t, err)
	}()
	defer svc.Stop()
	require.ErrorContains(t, RegisterMessageHandler(svc, MessageHandlerRegistration{
		Name: "unsafe", ConsumeQueue: "test", Handler: func(*message.Message) ([]*message.Message, error) { return nil, nil }, Publisher: svc.publisher,
	}), "service transport")
	for _, action := range []string{"ack", "nack", "error", "nil", "missing", "success"} {
		same := message.NewMessage("raw-identity", []byte("original"))
		h := svc.transactional(handlerRegistration{Name: "raw", ConsumeQueue: "raw.in", Handler: func(m *message.Message) ([]*message.Message, error) {
			m.Payload[0] = '?'
			switch action {
			case "ack":
				m.Ack()
			case "nack":
				m.Nack()
			case "error":
				return nil, errors.New("fail")
			case "nil":
				return []*message.Message{nil}, nil
			case "missing":
				return []*message.Message{m}, nil
			}
			return nil, nil
		}})
		same.SetContext(ctx)
		_, err = h(same)
		if action == "success" {
			require.NoError(t, err)
		} else {
			require.Error(t, err)
		}
		require.Equal(t, "original", string(same.Payload))
		require.NoError(t, checkSettlement(same))
	}
}

func TestTransactionalDrain(t *testing.T) {
	if os.Getenv("PROTOFLOW_TEST_POSTGRES_URL") == "" {
		t.Skip("use scripts/test-brokers.sh")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	schema := "drain_" + strings.ToLower(rand.Text())
	svc := openCrashService(t, schema, "receiver", "")
	db, err := sql.Open("postgres", os.Getenv("PROTOFLOW_TEST_POSTGRES_URL"))
	require.NoError(t, err)
	defer db.Close()
	defer func() {
		_, err := db.Exec("DROP SCHEMA " + pq.QuoteIdentifier(schema) + " CASCADE")
		require.NoError(t, err)
	}()
	done := make(chan error, 1)
	go func() { done <- svc.StartContext(ctx) }()
	defer stopTestService(t, svc, done)
	require.NoError(t, svc.WaitReady(ctx))
	require.NoError(t, svc.PostgresWritable(ctx))
	require.NoError(t, svc.Drain(ctx))
	require.Error(t, svc.PostgresWritable(ctx))
	require.Error(t, svc.Ready(ctx))
	_, _, err = svc.PostgresRequest(ctx, "orders", "key", nil, func(context.Context) ([]byte, error) { return nil, nil })
	require.Error(t, err)
}
