package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/drblury/protoflow/transport/internal/lease"
	"github.com/stretchr/testify/require"
)

func expireDelivery(t *testing.T, q *Transport, id int64) {
	t.Helper()
	// #nosec G201 -- schema is private to the test.
	stmt := fmt.Sprintf("UPDATE %s.messages SET locked_until=statement_timestamp()-interval '1 second' WHERE id=$1 AND locked_until IS NOT NULL", q.config.SchemaName)
	n, err := q.db.ExecContext(t.Context(), stmt, id)
	require.NoError(t, err)
	affected, err := n.RowsAffected()
	require.NoError(t, err)
	require.EqualValues(t, 1, affected)
}

func oneInterruption(t *testing.T, q *Transport, topic string, held int64) Interruption {
	t.Helper()
	page, err := q.Interruptions(t.Context(), []string{topic}, 10, 0)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.EqualValues(t, 1, page.Total)
	require.Equal(t, held, page.Held)
	d := page.Items[0]
	require.Len(t, d.Revision, 64)
	require.Equal(t, d.RecentInterruptions[0], d.LastInterruptedAt)
	return d
}
func decisionFor(d Interruption, action string) OperationAudit {
	return OperationAudit{Service: "shop", Issuer: "token", Actor: "operator", Action: action, Topic: d.Topic, QueueID: d.ID, Revision: d.Revision, Reason: "investigation"}
}

func TestManualHoldOnExpiredClaim(t *testing.T) {
	a, b := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const topic = "payment"
	require.NoError(t, a.Publish(topic, message.NewMessage("x", []byte("body"))))
	for range 2 {
		c, _, err := a.fetchAndLockMessage(ctx, topic)
		require.NoError(t, err)
		expireDelivery(t, b, c.ID)
	}
	before := oneInterruption(t, a, topic, 0)
	require.EqualValues(t, 1, before.Interruptions)
	require.Equal(t, "available", before.State)
	actual, err := b.ReviewInterruption(ctx, decisionFor(before, "hold"))
	require.NoError(t, err)
	require.Equal(t, "held", actual)
	held := oneInterruption(t, a, topic, 1)
	require.EqualValues(t, 2, held.Interruptions)
	require.EqualValues(t, 2, held.Consecutive)
	require.Len(t, held.RecentInterruptions, 2)
}

func TestInterruptedClaimsAndReviewedRelease(t *testing.T) {
	a, b := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	i, err := b.OpenInbox(ctx)
	require.NoError(t, err)
	require.Error(t, i.SetInterruptionLimit(-1))
	require.Error(t, i.SetInterruptionLimit(1_000_001))
	topic := "receipts"
	msg := message.NewMessage("payment-7", []byte("charge"))
	msg.Metadata.Set("correlation_id", "checkout-9")
	require.NoError(t, a.Publish(topic, msg))
	first, _, err := a.fetchAndLockMessage(ctx, topic)
	require.NoError(t, err)
	// A graceful shutdown releases immediately and does not count as a crash.
	require.NoError(t, a.finish(ctx, first, lease.Release))
	first, _, err = a.fetchAndLockMessage(ctx, topic)
	require.NoError(t, err)
	page, err := b.Interruptions(ctx, []string{topic}, 25, 0)
	require.NoError(t, err)
	require.Zero(t, page.Total)
	// Tracking is on with no automatic hold by default.
	for range 10 {
		expireDelivery(t, b, first.ID)
		first, _, err = b.fetchAndLockMessage(ctx, topic)
		require.NoError(t, err)
	}
	d := oneInterruption(t, b, topic, 0)
	require.EqualValues(t, 10, d.Interruptions)
	require.Equal(t, d.Interruptions, d.Consecutive)
	require.Equal(t, 0, d.RetryCount)
	require.Equal(t, "checkout-9", d.CorrelationID)
	require.Len(t, d.RecentInterruptions, 8)
	require.Equal(t, "leased", d.State)
	stage := decisionFor(d, "hold")
	s, err := b.ReviewInterruption(ctx, stage)
	require.NoError(t, err)
	require.Equal(t, "hold_requested", s)
	_, err = a.ReviewInterruption(ctx, stage)
	require.ErrorIs(t, err, ErrInterruptionChanged)
	require.Equal(t, "hold_requested", oneInterruption(t, a, topic, 0).State)
	expireDelivery(t, b, first.ID)
	_, _, err = b.fetchAndLockMessage(ctx, topic)
	require.ErrorIs(t, err, errHeld)
	_, _, err = a.fetchAndLockMessage(ctx, topic)
	require.ErrorIs(t, err, sql.ErrNoRows)
	held := oneInterruption(t, a, topic, 1)
	require.Equal(t, "held", held.State)
	require.EqualValues(t, 11, held.Interruptions)
	_, err = b.ReviewInterruption(ctx, decisionFor(held, "hold"))
	require.ErrorIs(t, err, ErrHoldConflict)
	// The same reviewed release sent concurrently to two pods succeeds once.
	done := make(chan error, 2)
	for _, queue := range []*Transport{a, b} {
		go func() { _, e := queue.ReviewInterruption(ctx, decisionFor(held, "release")); done <- e }()
	}
	left, right := <-done, <-done
	require.True(t, left == nil && errors.Is(right, ErrInterruptionChanged) || right == nil && errors.Is(left, ErrInterruptionChanged), "%v, %v", left, right)
	d = oneInterruption(t, a, topic, 0)
	require.Zero(t, d.Consecutive)
	require.EqualValues(t, 11, d.Interruptions)
	require.Equal(t, "available", d.State)
	records, err := a.OperationsAudit(ctx, "shop", []string{topic}, 0, 10)
	require.NoError(t, err)
	require.Len(t, records, 2)
	require.Equal(t, "released", records[0].Result)
	require.Equal(t, "hold_requested", records[1].Result)
	claim, released, err := a.fetchAndLockMessage(ctx, topic)
	require.NoError(t, err)
	require.Equal(t, msg.UUID, released.UUID)
	require.Equal(t, msg.Payload, released.Payload)
	require.Equal(t, msg.Metadata, released.Metadata)
	require.NoError(t, a.finish(ctx, claim, lease.Ack))
	page, err = b.Interruptions(ctx, []string{topic}, 25, 0)
	require.NoError(t, err)
	require.Zero(t, page.Total)
}

func TestAutomaticHoldFencesOldCommitAndProtectsAck(t *testing.T) {
	a, b := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	old, err := a.OpenInbox(ctx)
	require.NoError(t, err)
	fresh, err := b.OpenInbox(ctx)
	require.NoError(t, err)
	require.NoError(t, fresh.SetInterruptionLimit(1))
	topic := "sales"
	original := message.NewMessage("receipt", []byte("three"))
	require.NoError(t, a.Publish(topic, original))
	// Simulate a live handler whose renewal goroutine disappeared. It already
	// inserted an inbox row and an outgoing effect, both still invisible.
	deliveries := make(chan *message.Message, 1)
	returned := make(chan bool, 1)
	go func() { returned <- a.processAvailableMessages(ctx, topic, deliveries) }()
	var active *message.Message
	select {
	case active = <-deliveries:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	owner, ok := active.Context().Value(claimKey{}).(ownerClaim)
	require.True(t, ok)
	started := make(chan struct{})
	resume := make(chan struct{})
	stale := make(chan error, 1)
	go func() {
		_, err := old.Consume(active.Context(), topic, active, func(ctx context.Context) error {
			if err := a.PublishContext(ctx, "effects", message.NewMessage("sale", []byte("+3"))); err != nil {
				return err
			}
			close(started)
			select {
			case <-resume:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		stale <- err
	}()
	select {
	case <-started:
	case err := <-stale:
		t.Fatalf("handler: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	expireDelivery(t, b, owner.id)
	_, _, err = b.fetchAndLockMessage(ctx, topic)
	require.ErrorIs(t, err, errHeld)
	held := oneInterruption(t, b, topic, 1)
	close(resume)
	require.ErrorIs(t, <-stale, ErrLeaseLost)
	active.Nack()
	require.False(t, <-returned)
	n, err := a.GetPendingCount("effects")
	require.NoError(t, err)
	require.Zero(t, n)
	// Healthy traffic on this topic still progresses.
	require.NoError(t, b.Publish(topic, message.NewMessage("healthy", []byte("two"))))
	healthy, m, err := b.fetchAndLockMessage(ctx, topic)
	require.NoError(t, err)
	require.Equal(t, "healthy", m.UUID)
	require.NoError(t, b.finish(ctx, healthy, lease.Ack))
	_, err = a.ReviewInterruption(ctx, decisionFor(held, "release"))
	require.NoError(t, err)
	retry, msg, err := b.fetchAndLockMessage(ctx, topic)
	require.NoError(t, err)
	apply := func(ctx context.Context) error {
		return b.PublishContext(ctx, "effects", message.NewMessage("sale", []byte("+3")))
	}
	replay, err := fresh.Consume(ctx, topic, msg, apply)
	require.NoError(t, err)
	require.False(t, replay)
	// Every re-acquisition after this point must bypass automatic hold. No
	// manual action can hold a committed delivery awaiting acknowledgement.
	for range 2 {
		expireDelivery(t, a, retry.ID)
		retry, msg, err = b.fetchAndLockMessage(ctx, topic)
		require.NoError(t, err)
		row := oneInterruption(t, a, topic, 0)
		_, err = a.ReviewInterruption(ctx, decisionFor(row, "hold"))
		require.ErrorIs(t, err, ErrHoldConflict)
		replay, err = fresh.Consume(ctx, topic, msg, apply)
		require.NoError(t, err)
		require.True(t, replay)
	}
	require.NoError(t, b.finish(ctx, retry, lease.Ack))
	n, err = a.GetPendingCount("effects")
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
}

func TestInterruptionAbortedAuditAndCleanup(t *testing.T) {
	a, b := transientQueues(t)
	ctx := t.Context()
	require.NoError(t, a.Publish("one", message.NewMessage("id", []byte("data"))))
	claim, _, err := a.fetchAndLockMessage(ctx, "one")
	require.NoError(t, err)
	expireDelivery(t, b, claim.ID)
	n, err := b.CleanupExpiredLocks()
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	d := oneInterruption(t, b, "one", 0)
	require.Equal(t, "available", d.State)
	// #nosec G201 -- identifier set by transientQueues.
	_, err = b.db.ExecContext(ctx, fmt.Sprintf(`CREATE FUNCTION %[1]s.skip_audit() RETURNS trigger LANGUAGE plpgsql
 AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER skip_audit BEFORE INSERT ON %[1]s.operations_audit FOR EACH ROW EXECUTE FUNCTION %[1]s.skip_audit()`, a.config.SchemaName))
	require.NoError(t, err)
	_, err = a.ReviewInterruption(ctx, decisionFor(d, "hold"))
	require.Error(t, err)
	require.Equal(t, d.Revision, oneInterruption(t, a, "one", 0).Revision)
	// #nosec G201 -- identifier set by transientQueues.
	_, err = b.db.ExecContext(ctx, fmt.Sprintf("UPDATE %s.messages SET payload='different'", b.config.SchemaName))
	require.NoError(t, err)
	require.NotEqual(t, d.Revision, oneInterruption(t, b, "one", 0).Revision)
	_, err = a.ReviewInterruption(ctx, decisionFor(d, "hold"))
	require.ErrorIs(t, err, ErrInterruptionChanged)
	page, err := a.Interruptions(ctx, []string{"other"}, 1, 0)
	require.NoError(t, err)
	require.Zero(t, page.Total)
}

func TestVersionedUpgradeOfLegacyQueue(t *testing.T) {
	a, b := transientQueues(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	schema := a.config.SchemaName
	// Model an existing installation with a pending delivery and an inbox
	// result. Only the test schema is modified.
	require.NoError(t, a.Publish("jobs", message.NewMessage("stable", []byte("task"))))
	tx, err := a.OpenInbox(ctx)
	require.NoError(t, err)
	_, _, err = tx.Request(ctx, "requests", "known", nil, func(context.Context) ([]byte, error) { return []byte("receipt"), nil })
	require.NoError(t, err)
	// #nosec G201 -- test schema generated and validated by transientQueues.
	_, err = b.db.ExecContext(ctx, fmt.Sprintf(`DROP TABLE %[1]s.schema_migrations;
 ALTER TABLE %[1]s.inbox DROP COLUMN entry_kind;
 ALTER TABLE %[1]s.messages DROP COLUMN claim_generation,DROP COLUMN interruptions,
 DROP COLUMN consecutive_interruptions,DROP COLUMN recent_interruptions,
 DROP COLUMN hold_requested,DROP COLUMN review_generation;`, schema))
	require.NoError(t, err)
	plan, err := InspectSchema(ctx, b.db, schema)
	require.NoError(t, err)
	require.Zero(t, plan.Current)
	require.GreaterOrEqual(t, len(plan.Pending), 3)
	cfg := a.config
	cfg.RequireSchema = true
	_, err = New(cfg, nil)
	require.ErrorContains(t, err, "run migrations first")
	plan, err = InspectSchema(ctx, b.db, schema)
	require.NoError(t, err)
	require.Zero(t, plan.Current)
	errs := make(chan error, 6)
	var group sync.WaitGroup
	for range 6 {
		group.Go(func() { errs <- Migrate(ctx, a.db, schema) })
	}
	group.Wait()
	close(errs)
	for e := range errs {
		require.NoError(t, e)
	}
	q, err := New(cfg, nil)
	require.NoError(t, err)
	defer q.Close()
	plan, err = InspectSchema(ctx, q.db, schema)
	require.NoError(t, err)
	require.Empty(t, plan.Pending)
	require.Equal(t, plan.Current, plan.Latest)
	_, msg, err := q.fetchAndLockMessage(ctx, "jobs")
	require.NoError(t, err)
	require.Equal(t, "stable", msg.UUID)
	got, dup, err := tx.Request(ctx, "requests", "known", nil, func(context.Context) ([]byte, error) { return nil, errors.New("ran twice") })
	require.NoError(t, err)
	require.True(t, dup)
	require.Equal(t, "receipt", string(got))
	require.Error(t, Migrate(ctx, a.db, "invalid name"))
	// #nosec G201 -- identifier set by transientQueues.
	_, err = b.db.ExecContext(ctx, fmt.Sprintf("UPDATE %s.schema_migrations SET sha256=$1 WHERE version=1", schema), strings.Repeat("a", 64))
	require.NoError(t, err)
	require.ErrorContains(t, Migrate(ctx, b.db, schema), "changed schema revision")
}
