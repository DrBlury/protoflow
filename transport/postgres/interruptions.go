package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/drblury/protoflow/transport/internal/lease"
)

// An expired lease records a lost owner, not a reported handler failure.
// Keep the last eight deadline timestamps without retaining another payload.
const recordExpiry = `interruptions = interruptions + (locked_until IS NOT NULL)::int,
  consecutive_interruptions = consecutive_interruptions + (locked_until IS NOT NULL)::int,
  recent_interruptions = CASE WHEN locked_until IS NOT NULL
    THEN array_prepend(locked_until,recent_interruptions[1:7]) ELSE recent_interruptions END`

var (
	errHeld = errors.New("postgres: delivery placed on hold")
	// ErrLeaseLost means another owner took this delivery before commit.
	ErrLeaseLost = errors.New("postgres: no longer owns delivery")
	// ErrInterruptionChanged means the reviewed delivery must be reloaded.
	ErrInterruptionChanged = errors.New("postgres: interrupted delivery changed")
	// ErrHoldConflict prevents an invalid transition or holding a committed result.
	ErrHoldConflict = errors.New("postgres: delivery has committed or cannot change state")
)

type claimKey struct{}
type ownerClaim struct {
	transport      *Transport
	id, generation int64
}

// SetInterruptionLimit configures the entire queue instance. Configure every
// consuming replica alike. Zero tracks interruptions but never auto-holds.
// A negative acknowledgement or explicit release of a hold resets the streak.
func (i *Inbox) SetInterruptionLimit(maximum int) error {
	if maximum < 0 || maximum > 1_000_000 {
		return errors.New("postgres: PostgresMaxInterruptions must be 0 through 1000000")
	}
	i.queue.interruptionLimit.Store(int64(maximum))
	return nil
}

// Lock only at the end of the callback so renewals can continue during
// processing. Once the lock is held, no other owner can be selected before
// commit. A paused former owner cannot finish business work after takeover.
func (t *Transport) fenceCommit(ctx context.Context, tx SQL, topic, uuid string) error {
	owner, ok := ctx.Value(claimKey{}).(ownerClaim)
	if !ok {
		return nil
	} // Inbox.Consume may also be used for separately sourced events.
	if owner.transport != t {
		return ErrLeaseLost
	}
	// #nosec G201 -- newTransport validates the schema.
	q := fmt.Sprintf(`SELECT 1 FROM %s.messages
 WHERE id=$1 AND claim_generation=$2 AND topic=$3 AND uuid=$4
 AND status='pending' AND locked_until IS NOT NULL FOR UPDATE`, t.config.SchemaName)
	var one int
	err := tx.QueryRowContext(ctx, q, owner.id, owner.generation, topic, uuid).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrLeaseLost
	}
	return err
}

// The caller owns a lock on the delivery row. Verify an existing result in
// a separate READ COMMITTED statement, after any previous owner has finished.
func (t *Transport) deliveryCommitted(ctx context.Context, tx *sql.Tx, topic, uuid string, payload []byte) (bool, error) {
	id := inboxID("delivery", topic, uuid)
	hash := sha256.Sum256(payload)
	var saved []byte
	// #nosec G201 -- newTransport validates the schema.
	q := fmt.Sprintf("SELECT input_hash FROM %s.inbox WHERE identity_hash=$1", t.config.SchemaName)
	err := tx.QueryRowContext(ctx, q, id[:]).Scan(&saved)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return bytes.Equal(saved, hash[:]), err
}

// checkHold runs before a delivery is presented to a handler. If only the
// acknowledgement was lost, let the inbox short-circuit the callback as usual.
func (t *Transport) checkHold(ctx context.Context, claim lease.Claim, topic, uuid string, payload []byte) error {
	tx, err := (TransactionTimeouts{}).BeginWrite(ctx, t.db, sql.LevelReadCommitted)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// #nosec G201 -- newTransport validates the schema.
	q := fmt.Sprintf(`SELECT hold_requested,consecutive_interruptions FROM %s.messages
 WHERE id=$1 AND locked_until=$2 AND claim_generation=$3 AND status='pending' FOR UPDATE`, t.config.SchemaName)
	var requested bool
	var streak int64
	if err = tx.QueryRowContext(ctx, q, claim.ID, claim.Until, claim.Generation).Scan(&requested, &streak); err != nil {
		return err
	}
	if n := t.interruptionLimit.Load(); !requested && (n == 0 || streak < n) {
		return nil
	}
	committed, err := t.deliveryCommitted(ctx, tx, topic, uuid, payload)
	if err != nil || committed {
		return err
	}
	if err = t.setInterruption(ctx, tx, claim.ID, "held", false); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return errHeld
}

// Interruption summarizes one unsettled delivery. No payload, raw metadata or
// handler error is returned. The last eight lost lease deadlines are newest first.
type Interruption struct {
	ID                  int64       `json:"id,string"`
	Topic               string      `json:"topic"`
	MessageID           string      `json:"message_id"`
	CorrelationID       string      `json:"correlation_id"`
	State               string      `json:"state"`
	CreatedAt           time.Time   `json:"created_at"`
	LastInterruptedAt   time.Time   `json:"last_interrupted_at"`
	RecentInterruptions []time.Time `json:"recent_interruptions"`
	Interruptions       int64       `json:"interruptions"`
	Consecutive         int64       `json:"consecutive"`
	RetryCount          int         `json:"retry_count"`
	Revision            string      `json:"revision"`
}

// InterruptionPage counts only the caller's registered, authorized topics.
type InterruptionPage struct {
	Items []Interruption `json:"items"`
	Total int64          `json:"total"`
	Held  int64          `json:"held"`
}

const interruptionProjection = `SELECT id,topic,left(uuid,257),left(` + correlation + `,257),
 CASE WHEN status='held' THEN 'held' WHEN hold_requested THEN 'hold_requested'
 WHEN locked_until>=statement_timestamp() THEN 'leased' ELSE 'available' END,
 created_at,array_to_json(recent_interruptions),interruptions,consecutive_interruptions,
 coalesce(retry_count,0),claim_generation,review_generation,pg_catalog.sha256(payload),
 pg_catalog.sha256(pg_catalog.convert_to(coalesce(metadata::text,''),'UTF8')) `

type scannedInterruption struct {
	Interruption
	fingerprint []byte
}

func scanInterruption(row interface{ Scan(...any) error }) (scannedInterruption, error) {
	var d scannedInterruption
	var times, metadata []byte
	var generation, review int64
	if err := row.Scan(&d.ID, &d.Topic, &d.MessageID, &d.CorrelationID, &d.State, &d.CreatedAt, &times,
		&d.Interruptions, &d.Consecutive, &d.RetryCount, &generation, &review, &d.fingerprint, &metadata); err != nil {
		return d, err
	}
	if err := json.Unmarshal(times, &d.RecentInterruptions); err != nil {
		return d, err
	}
	if len(d.RecentInterruptions) == 0 || len(d.RecentInterruptions) > 8 {
		return d, errors.New("postgres: invalid interruption history")
	}
	for j := range d.RecentInterruptions {
		d.RecentInterruptions[j] = d.RecentInterruptions[j].UTC()
	}
	d.LastInterruptedAt = d.RecentInterruptions[0]
	d.CreatedAt = d.CreatedAt.UTC()
	// The renewable timestamp is deliberately excluded. A new owner or review
	// does change the generation, so even a hold/release/hold race is stale.
	encoded, err := json.Marshal(d.Interruption)
	if err != nil {
		return d, err
	}
	sum := sha256.Sum256(fmt.Appendf(encoded, "/%d/%d/%x/%x", generation, review, d.fingerprint, metadata))
	d.Revision = fmt.Sprintf("%x", sum)
	return d, nil
}

// Interruptions lists lost claims and holds, including pending retries.
// Settled deliveries disappear. Held rows remain in the queue, outside intake.
func (t *Transport) Interruptions(ctx context.Context, topics []string, limit, offset int) (InterruptionPage, error) {
	page := InterruptionPage{Items: []Interruption{}}
	if limit < 1 || limit > 100 || offset < 0 || offset > 1_000_000 {
		return page, errors.New("postgres: invalid interruption page")
	}
	if len(topics) == 0 {
		return page, nil
	}
	tx, err := t.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return page, err
	}
	defer func() { _ = tx.Rollback() }()
	// #nosec G201 -- schema verified at startup. Topic list is a single bound array.
	from := fmt.Sprintf(` FROM %s.messages WHERE interruptions>0 AND topic=ANY($1) AND status IN ('pending','held')`, t.config.SchemaName)
	if err = tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE status='held')`+from, pq.Array(topics)).Scan(&page.Total, &page.Held); err != nil {
		return page, err
	}
	// #nosec G202 -- projection and ordering are constants, from uses a validated schema.
	q := interruptionProjection + from + ` ORDER BY (status='held') DESC,hold_requested DESC,interruptions DESC,id LIMIT $2 OFFSET $3`
	rows, err := tx.QueryContext(ctx, q, pq.Array(topics), limit, offset)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		d, err := scanInterruption(rows)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, d.Interruption)
	}
	if err = rows.Err(); err != nil {
		return page, err
	}
	return page, tx.Commit()
}

// ReviewInterruption changes one reviewed delivery. A live handler gets to
// finish. A pending hold takes effect only at a subsequent claim boundary.
// Release retains the UUID, body, retry count, schedule and total loss count.
func (t *Transport) ReviewInterruption(ctx context.Context, decision OperationAudit) (string, error) {
	if decision.Action != "hold" && decision.Action != "release" || decision.QueueID < 1 || decision.Topic == "" ||
		len(decision.Revision) != 64 || decision.Actor == "" || decision.Service == "" || decision.Reason == "" {
		return "", errors.New("postgres: invalid interruption decision")
	}
	tx, err := (TransactionTimeouts{}).BeginWrite(ctx, t.db, sql.LevelReadCommitted)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	// #nosec G201 -- schema verified at startup. Lock the exact reviewed row.
	q := fmt.Sprintf(interruptionProjection+` FROM %s.messages WHERE id=$1 AND topic=$2
  AND interruptions>0 AND status IN ('pending','held') FOR UPDATE`, t.config.SchemaName)
	row, err := scanInterruption(tx.QueryRowContext(ctx, q, decision.QueueID, decision.Topic))
	if err != nil {
		return "", err
	}
	if row.Revision != decision.Revision {
		return "", ErrInterruptionChanged
	}
	next, err := t.reviewTransition(ctx, tx, row, decision.Action)
	if err != nil {
		return "", err
	}
	if err = t.setInterruption(ctx, tx, row.ID, next, row.State == "available"); err != nil {
		return "", err
	}
	if err = t.RecordAudit(ctx, tx, decision, next); err != nil {
		return "", err
	}
	return next, tx.Commit()
}

func (t *Transport) reviewTransition(ctx context.Context, tx *sql.Tx, row scannedInterruption, action string) (string, error) {
	onHold := row.State == "held" || row.State == "hold_requested"
	if action == "release" && onHold {
		return "released", nil
	}
	if action != "hold" || onHold {
		return "", ErrHoldConflict
	}
	// Use the entire identity, never an abbreviated operator-facing ID.
	var uuid string
	// #nosec G201 -- newTransport validates the schema.
	if err := tx.QueryRowContext(ctx, fmt.Sprintf("SELECT uuid FROM %s.messages WHERE id=$1", t.config.SchemaName), row.ID).Scan(&uuid); err != nil {
		return "", err
	}
	id := inboxID("delivery", row.Topic, uuid)
	// #nosec G201 -- identifier validated at startup.
	q := fmt.Sprintf("SELECT EXISTS(SELECT 1 FROM %s.inbox WHERE identity_hash=$1 AND input_hash=$2)", t.config.SchemaName)
	var committed bool
	if err := tx.QueryRowContext(ctx, q, id[:], row.fingerprint).Scan(&committed); err != nil {
		return "", err
	}
	if committed {
		return "", ErrHoldConflict
	}
	if row.State == "leased" {
		return "hold_requested", nil
	}
	return "held", nil
}

func (t *Transport) setInterruption(ctx context.Context, tx *sql.Tx, id int64, state string, countExpired bool) error {
	// #nosec G201 -- the row is locked by the decision and the schema is validated.
	q := fmt.Sprintf(`UPDATE %s.messages SET
  review_generation=review_generation+1, hold_requested=$2='hold_requested',
  status=CASE WHEN $2='held' THEN 'held' ELSE 'pending' END,
  locked_until=CASE WHEN $2='held' THEN NULL ELSE locked_until END,
  interruptions=interruptions+(locked_until IS NOT NULL AND $3)::int,
  recent_interruptions=CASE WHEN locked_until IS NOT NULL AND $3
    THEN array_prepend(locked_until,recent_interruptions[1:7]) ELSE recent_interruptions END,
  consecutive_interruptions=CASE WHEN $2='released' THEN 0
    WHEN locked_until IS NOT NULL AND $3 THEN consecutive_interruptions+1 ELSE consecutive_interruptions END
 WHERE id=$1 RETURNING id`, t.config.SchemaName)
	var stored int64
	if err := tx.QueryRowContext(ctx, q, id, state, countExpired).Scan(&stored); err != nil {
		return err
	}
	if stored != id {
		return errors.New("postgres: hold applied to unexpected row")
	}
	return nil
}
