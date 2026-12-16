// Package lease keeps a SQL queue claim alive while a delivery is in flight.
package lease

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
)

// Claim uses the exact locked_until value as a fencing token. A subsequent
// claimant can only acquire an expired lease by writing a later timestamp.
// Check both ID and Until on every write, including shutdown and retries.
type Claim struct {
	ID         int64
	Until      time.Time
	RetryCount int
	// Generation is stable across renewals on transports with commit fencing.
	Generation int64
}

type Result int

const (
	Release Result = iota
	Ack
	Nack
)

type Renew func(context.Context, Claim) (time.Time, error)
type Finish func(context.Context, Claim, Result) error

// Deliver serializes renewal and settlement on the polling goroutine. Start
// renewal before the send, since a subscriber can block intake for longer
// than one lease. Losing ownership cancels only this delivery's context.
func (c Claim) Deliver(ctx context.Context, closed <-chan struct{}, out chan<- *message.Message, msg *message.Message,
	duration time.Duration, renew Renew, finish Finish,
) error {
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	msg.SetContext(work)
	period := max(time.Nanosecond, duration/3)
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	var ack, nack <-chan struct{}
	var result Result
wait:
	for {
		select {
		case out <- msg:
			out = nil
			ack, nack = msg.Acked(), msg.Nacked()
		case <-ack:
			result = Ack
			break wait
		case <-nack:
			result = Nack
			break wait
		case <-ctx.Done():
			break wait
		case <-closed:
			break wait
		case <-ticker.C:
			refresh, stop := context.WithTimeout(ctx, min(5*time.Second, period))
			until, err := renew(refresh, c)
			stop()
			if errors.Is(err, sql.ErrNoRows) {
				return nil // someone else owns the delivery
			}
			if err != nil {
				if ctx.Err() != nil {
					break wait
				}
				return err // unknown ownership, leave the row for lease recovery
			}
			c.Until = until
		}
	}
	cancel()
	// A shutting-down subscriber still has to release its own claim.
	settle, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	return finish(settle, c, result)
}
