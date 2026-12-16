package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/drblury/protoflow/transport/internal/lease"
	"github.com/stretchr/testify/require"
)

func workflowForTest(t *testing.T, q *Transport) (*Workflows, message.HandlerFunc) {
	t.Helper()
	i, err := q.OpenInbox(t.Context())
	require.NoError(t, err)
	w, tick, err := i.Workflows("escrow", q.PublishContext)
	require.NoError(t, err)
	return w, tick
}

func TestWorkflowInputs(t *testing.T) {
	for _, scope := range []string{"", "!", "x.y", "Team", "pfsub"} {
		_, err := ClockTopic(scope)
		require.Error(t, err)
	}
	_, err := SubscriptionTopic("pf.clock.escrow", "charge")
	require.Error(t, err)
	var f Workflows
	now := time.Now()
	for _, s := range []Timer{
		{ID: "abc", Topic: "pf.clock.escrow", DueAt: now},
		{ID: "abc", Topic: "a.pfsub.b", DueAt: now},
		{ID: "abc", Topic: "ok", DueAt: now, Every: time.Second + time.Nanosecond},
		{ID: "abc", Topic: "ok", DueAt: now, Every: -time.Second},
		{ID: "abc", Topic: "ok", DueAt: now, Every: time.Millisecond},
		{ID: "abc", Topic: "ok"},
		{ID: "a/b", Topic: "done", DueAt: now},
	} {
		_, err = f.Schedule(t.Context(), s)
		require.Error(t, err)
	}
	for _, inputs := range [][]string{{}, {"a"}, {"a", "a"}, {"a", "Bad"}} {
		_, err = f.StartJoin(t.Context(), JoinPlan{ID: "abc", Inputs: inputs, Deadline: now, OnComplete: "yes", OnExpire: "no"})
		require.Error(t, err)
	}
	due, err := checkDue(time.Unix(1, 1), time.Second)
	require.NoError(t, err)
	require.Equal(t, int64(1000), int64(due.Nanosecond()))
}

func TestWorkflowJoinReplies(t *testing.T) {
	a, b := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	first, _ := workflowForTest(t, a)
	second, _ := workflowForTest(t, b)
	spec := JoinPlan{ID: "tenant:17", Inputs: []string{"billing", "stock"}, Deadline: time.Now().Add(time.Hour), OnComplete: "order.ship", OnExpire: "order.expire"}
	// Creating a join and dispatching work is a single transaction.
	abort := errors.New("fail after starting join")
	err := first.inbox.Transact(ctx, func(ctx context.Context) error {
		if _, err := first.StartJoin(ctx, spec); err != nil {
			return err
		}
		if err := a.PublishContext(ctx, "started", message.NewMessage("dispatch-1", []byte("body"))); err != nil {
			return err
		}
		return abort
	})
	require.ErrorIs(t, err, abort)
	_, err = second.Status(ctx, spec.ID)
	require.ErrorIs(t, err, ErrWorkflowMissing)
	count := func(topic string, want int64) {
		n, e := a.GetPendingCount(topic)
		require.NoError(t, e)
		require.Equal(t, want, n, topic)
	}
	count("pf.clock.escrow", 0)
	count("started", 0)
	s, err := first.StartJoin(ctx, spec)
	require.NoError(t, err)
	require.Equal(t, []string{"billing", "stock"}, s.Missing)
	count("pf.clock.escrow", 1)
	spec.Inputs = []string{"stock", "billing"}
	_, err = second.StartJoin(ctx, spec)
	require.NoError(t, err)
	spec.OnExpire = "another"
	_, err = first.StartJoin(ctx, spec)
	require.ErrorIs(t, err, ErrWorkflowConflict)
	s, err = second.Arrive(ctx, spec.ID, "stock", json.RawMessage(`{"sku":1}`))
	require.NoError(t, err)
	require.EqualValues(t, 2, s.Revision)
	s, err = first.Arrive(ctx, spec.ID, "stock", json.RawMessage(`{ "sku" : 1 }`))
	require.NoError(t, err)
	require.EqualValues(t, 2, s.Revision)
	_, err = second.Arrive(ctx, spec.ID, "stock", json.RawMessage(`{"sku":2}`))
	require.ErrorIs(t, err, ErrWorkflowConflict)
	_, err = first.Arrive(ctx, spec.ID, "unknown", json.RawMessage(`true`))
	require.Error(t, err)
	count("order.ship", 0)
	// A failed terminal transaction leaves the original deadline armed.
	err = first.inbox.Transact(ctx, func(ctx context.Context) error {
		if _, err := first.Arrive(ctx, spec.ID, "billing", json.RawMessage(`true`)); err != nil {
			return err
		}
		return abort
	})
	require.ErrorIs(t, err, abort)
	count("order.ship", 0)
	count("pf.clock.escrow", 1)
	replies := make(chan error, 16)
	var group sync.WaitGroup
	for i := range cap(replies) {
		w := []*Workflows{first, second}[i%2]
		group.Go(func() {
			status, e := w.Arrive(ctx, spec.ID, "billing", json.RawMessage(`true`))
			if e == nil && (status.State != "completed" || status.Fired != 1 || status.Revision != 3) {
				e = errors.New("join did not converge")
			}
			replies <- e
		})
	}
	group.Wait()
	close(replies)
	for e := range replies {
		require.NoError(t, e)
	}
	count("order.ship", 1)
	count("order.expire", 0)
	count("pf.clock.escrow", 0)
	_, m, err := a.fetchAndLockMessage(ctx, "order.ship")
	require.NoError(t, err)
	var out JoinResult
	require.NoError(t, json.Unmarshal(m.Payload, &out))
	require.Equal(t, []string{}, out.Missing)
	require.JSONEq(t, `{"sku":1}`, string(out.Parts["stock"]))
	require.JSONEq(t, `true`, string(out.Parts["billing"]))
	require.Equal(t, spec.ID, m.Metadata.Get("pf_workflow_id"))
}

func TestWorkflowDeadlineRace(t *testing.T) {
	a, b := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	first, _ := workflowForTest(t, a)
	second, tick := workflowForTest(t, b)
	spec := JoinPlan{ID: "order-19", Inputs: []string{"billing", "stock"}, Deadline: time.Now().Add(time.Hour), OnComplete: "order.ship", OnExpire: "order.expire"}
	s, err := first.StartJoin(ctx, spec)
	require.NoError(t, err)
	s, err = second.Arrive(ctx, s.ID, "billing", json.RawMessage(`true`))
	require.NoError(t, err)
	_, err = first.Cancel(ctx, s.ID, 1)
	require.ErrorIs(t, err, ErrWorkflowStale)
	s, err = first.Reschedule(ctx, s.ID, s.Revision, time.Now().Add(-time.Hour), 0)
	require.NoError(t, err)
	const topic = "pf.clock.escrow"
	claim, m, err := b.fetchAndLockMessage(ctx, topic)
	require.NoError(t, err)
	replies := make(chan error, 2)
	go func() {
		status, e := first.Arrive(ctx, s.ID, "stock", json.RawMessage(`true`))
		if e == nil && status.State != "expired" {
			e = errors.New("accepted late reply")
		}
		replies <- e
	}()
	go func() {
		_, e := second.inbox.Consume(ctx, topic, m, func(ctx context.Context) error {
			m.SetContext(ctx)
			_, e := tick(m)
			return e
		})
		replies <- e
	}()
	require.NoError(t, <-replies)
	require.NoError(t, <-replies)
	require.NoError(t, b.finish(ctx, claim, lease.Ack))
	s, err = second.Status(ctx, s.ID)
	require.NoError(t, err)
	require.EqualValues(t, 1, s.Fired)
	require.Equal(t, []string{"stock"}, s.Missing)
	n, err := a.GetPendingCount("order.expire")
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	n, err = a.GetPendingCount("order.ship")
	require.NoError(t, err)
	require.Zero(t, n)
}

func TestWorkflowTimerFencing(t *testing.T) {
	a, b := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	pub, _ := workflowForTest(t, a)
	worker, tick := workflowForTest(t, b)
	const topic = "pf.clock.escrow"
	spec := Timer{ID: "report", Topic: "report.ready", Payload: []byte("abc"), DueAt: time.Now().Add(-2 * time.Hour), Every: time.Hour}
	s, err := pub.Schedule(ctx, spec)
	require.NoError(t, err)
	old, stale, err := b.fetchAndLockMessage(ctx, topic)
	require.NoError(t, err)
	// A worker with an in-flight marker cannot undo a replacement schedule.
	s, err = pub.Reschedule(ctx, s.ID, s.Revision, s.DueAt.Add(-time.Hour), time.Hour)
	require.NoError(t, err)
	_, err = pub.Cancel(ctx, s.ID, 1)
	require.ErrorIs(t, err, ErrWorkflowStale)
	process := func(m *message.Message) bool {
		replay, e := worker.inbox.Consume(ctx, topic, m, func(ctx context.Context) error {
			m.SetContext(ctx)
			_, tickErr := tick(m)
			return tickErr
		})
		require.NoError(t, e)
		return replay
	}
	require.False(t, process(stale))
	require.NoError(t, b.finish(ctx, old, lease.Ack))
	n, err := a.GetPendingCount(spec.Topic)
	require.NoError(t, err)
	require.Zero(t, n)
	live, m, err := b.fetchAndLockMessage(ctx, topic)
	require.NoError(t, err)
	require.False(t, process(m))
	require.True(t, process(m))
	require.NoError(t, b.finish(ctx, live, lease.Ack))
	next, err := pub.Schedule(ctx, spec)
	require.NoError(t, err)
	require.EqualValues(t, 1, next.Fired)
	require.Equal(t, s.DueAt.Add(4*time.Hour), next.DueAt)
	_, _, err = b.fetchAndLockMessage(ctx, topic)
	require.ErrorIs(t, err, sql.ErrNoRows)
	n, err = a.GetPendingCount(spec.Topic)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	s, err = worker.Cancel(ctx, s.ID, next.Revision)
	require.NoError(t, err)
	require.Equal(t, "cancelled", s.State)
	n, err = a.GetPendingCount(topic)
	require.NoError(t, err)
	require.Zero(t, n)
	_, err = pub.Reschedule(ctx, s.ID, s.Revision, s.DueAt, 0)
	require.ErrorIs(t, err, ErrWorkflowStale)
	require.Error(t, a.PublishContext(ctx, topic, message.NewMessage("spoof", []byte("x"))))
}
