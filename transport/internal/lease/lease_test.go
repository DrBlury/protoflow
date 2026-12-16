package lease

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"
)

func TestRenewalCoversBackpressureAndHandling(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	original := Claim{ID: 8, Until: time.Now().UTC()}
	refreshes := make(chan Claim, 64)
	renew := func(_ context.Context, c Claim) (time.Time, error) {
		c.Until = c.Until.Add(time.Second)
		select {
		case refreshes <- c:
		case <-ctx.Done():
			return time.Time{}, ctx.Err()
		}
		return c.Until, nil
	}
	var finished Claim
	var outcome Result
	finish := func(_ context.Context, c Claim, result Result) error {
		finished, outcome = c, result
		return nil
	}
	deliveries := make(chan *message.Message)
	done := make(chan error, 1)
	go func() {
		done <- original.Deliver(ctx, nil, deliveries, message.NewMessage("id", nil), 120*time.Millisecond, renew, finish)
	}()
	// No receiver yet. Intake itself can be slower than a lease.
	select {
	case <-refreshes:
	case <-ctx.Done():
		t.Fatal("no renewal while blocked on delivery")
	}
	var m *message.Message
	select {
	case m = <-deliveries:
	case <-ctx.Done():
		t.Fatal("delivery did not reach the consumer")
	}
	select {
	case <-refreshes:
	case <-ctx.Done():
		t.Fatal("no renewal during processing")
	}
	m.Ack()
	require.NoError(t, <-done)
	require.Equal(t, Ack, outcome)
	require.Equal(t, original.ID, finished.ID)
	require.GreaterOrEqual(t, finished.Until.Sub(original.Until), 2*time.Second)
}

func TestLostLeaseCancelsOnlyItsDelivery(t *testing.T) {
	for _, cause := range []error{sql.ErrNoRows, errors.New("connection lost")} {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		out := make(chan *message.Message, 1)
		m := message.NewMessage("id", nil)
		err := (Claim{}).Deliver(ctx, nil, out, m, 30*time.Millisecond,
			func(context.Context, Claim) (time.Time, error) { return time.Time{}, cause },
			func(context.Context, Claim, Result) error { t.Fatal("settled a lost claim"); return nil })
		require.NoError(t, ctx.Err())
		require.ErrorIs(t, m.Context().Err(), context.Canceled)
		cancel()
		if cause == sql.ErrNoRows {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, cause)
		}
	}
}
