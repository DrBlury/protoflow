package runtime

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	conf "github.com/drblury/protoflow/internal/runtime/config"
	"github.com/drblury/protoflow/transport/postgres"
)

func TestWorkflowsRequirePostgres(t *testing.T) {
	svc, err := TryNewService(&conf.Config{PubSubSystem: "channel"}, newTestLogger(), t.Context(), ServiceDependencies{})
	require.NoError(t, err)
	defer svc.Stop()
	_, err = svc.RegisterWorkflows("orders")
	require.ErrorContains(t, err, "PostgreSQL transactions")
}

// The parent kills this binary at one of two explicit barriers. The
// pre-commit publisher wrapper is confined to the test process.
func TestPostgresDeadlineChild(t *testing.T) {
	schema := os.Getenv("PF_TEST_DEADLINE_SCHEMA")
	if schema == "" {
		t.Skip("run TestPostgresDeadlineRecovery")
	}
	stage, marker := os.Getenv("PF_TEST_DEADLINE_STAGE"), os.Getenv("PF_TEST_DEADLINE_MARKER")
	svc := openCrashService(t, schema, stage, marker)
	if stage == "after-commit" {
		_, err := svc.RegisterWorkflows("escrow")
		require.NoError(t, err)
	} else {
		gated := func(ctx context.Context, topic string, m ...*message.Message) error {
			if err := svc.Publish(ctx, topic, m...); err != nil {
				return err
			}
			if err := os.WriteFile(marker, []byte(stage), 0600); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(30 * time.Second):
				return errors.New("waiting for parent")
			}
		}
		_, tick, err := svc.inbox.Workflows("escrow", gated)
		require.NoError(t, err)
		require.NoError(t, svc.registerHandler(handlerRegistration{Name: "clock", ConsumeQueue: "pf.clock.escrow", Handler: tick, workflowClock: true}))
	}
	require.NoError(t, svc.StartContext(t.Context()))
}

func runDeadlineService(t *testing.T, schema, role string) (*Service, *postgres.Workflows) {
	t.Helper()
	svc := openCrashService(t, schema, role, "")
	_, err := svc.RegisterWorkflows("bad.name")
	require.Error(t, err)
	require.ErrorContains(t, RegisterMessageHandler(svc, MessageHandlerRegistration{Name: "clock-collision", ConsumeQueue: "pf.clock.escrow", Handler: func(*message.Message) ([]*message.Message, error) { return nil, nil }}), "reserved")
	flow, err := svc.RegisterWorkflows("escrow")
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- svc.StartContext(t.Context()) }()
	t.Cleanup(func() { stopTestService(t, svc, done) })
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	require.NoError(t, svc.WaitReady(ctx))
	return svc, flow
}

func TestPostgresDeadlineRecovery(t *testing.T) {
	url := os.Getenv("PROTOFLOW_TEST_POSTGRES_URL")
	if url == "" {
		t.Skip("use scripts/test-brokers.sh")
	}
	for _, stage := range []string{"before-commit", "after-commit"} {
		t.Run(stage, func(t *testing.T) {
			db, err := sql.Open("postgres", url)
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			schema := "deadline_" + strings.ToLower(rand.Text())
			prefix := pq.QuoteIdentifier(schema)
			_, err = db.Exec("CREATE SCHEMA " + prefix)
			require.NoError(t, err)
			t.Cleanup(func() { _, e := db.Exec("DROP SCHEMA " + prefix + " CASCADE"); require.NoError(t, e) })
			ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
			defer cancel()
			pub, w := runDeadlineService(t, schema, "publisher")
			spec := postgres.JoinPlan{ID: "order-1337", Inputs: []string{"billing", "stock"}, Deadline: time.Now().Add(time.Hour), OnComplete: "order.ship", OnExpire: "order.expire"}
			s, err := w.StartJoin(ctx, spec)
			require.NoError(t, err)
			for range 2 {
				s, err = w.Arrive(ctx, s.ID, "stock", []byte(`"reserved"`))
				require.NoError(t, err)
			}
			s, err = w.Reschedule(ctx, s.ID, s.Revision, time.Now().Add(-time.Hour), 0)
			require.NoError(t, err)
			bin, err := os.Executable()
			require.NoError(t, err)
			marker := filepath.Join(t.TempDir(), "gate")
			child := exec.CommandContext(ctx, bin, "-test.run=^TestPostgresDeadlineChild$")
			child.Env = append(os.Environ(), "PF_TEST_DEADLINE_SCHEMA="+schema, "PF_TEST_DEADLINE_STAGE="+stage, "PF_TEST_DEADLINE_MARKER="+marker)
			child.Stdout, child.Stderr = os.Stdout, os.Stderr
			require.NoError(t, child.Start())
			defer func() {
				if child.ProcessState == nil {
					_ = child.Process.Kill()
					_ = child.Wait()
				}
			}()
			require.Eventually(t, func() bool { data, _ := os.ReadFile(marker); return string(data) == stage }, 15*time.Second, 10*time.Millisecond)
			count := func(topic string) int64 { n, e := pub.queue.GetPendingCount(topic); require.NoError(t, e); return n }
			require.EqualValues(t, 1, count("pf.clock.escrow"))
			want := 0
			if stage == "after-commit" {
				want = 1
			}
			require.EqualValues(t, want, count("order.expire"))
			require.NoError(t, child.Process.Kill())
			require.Error(t, child.Wait())
			t.Logf("killed %s while deadline marker was leased, %d terminal results visible", stage, want)
			_, replacement := runDeadlineService(t, schema, "replacement")
			require.Eventually(t, func() bool { n, e := pub.queue.GetPendingCount("pf.clock.escrow"); return e == nil && n == 0 }, 10*time.Second, 40*time.Millisecond)
			final, err := replacement.Arrive(ctx, s.ID, "billing", []byte(`"late approval"`))
			require.NoError(t, err)
			require.Equal(t, "expired", final.State)
			require.Equal(t, []string{"billing"}, final.Missing)
			require.EqualValues(t, 1, final.Fired)
			require.EqualValues(t, 1, count("order.expire"))
			require.EqualValues(t, 0, count("order.ship"))
			timer, err := w.Schedule(ctx, postgres.Timer{ID: "once", Topic: "one.ready", Payload: []byte("ok"), DueAt: time.Now().Add(-time.Hour)})
			require.NoError(t, err)
			require.Eventually(t, func() bool { n, e := pub.queue.GetPendingCount("one.ready"); return e == nil && n == 1 }, 6*time.Second, 30*time.Millisecond)
			timer, err = replacement.Status(ctx, timer.ID)
			require.NoError(t, err)
			require.Equal(t, "completed", timer.State)
			require.EqualValues(t, 1, timer.Fired)
		})
	}
}
