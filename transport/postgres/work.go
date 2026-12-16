package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/ThreeDotsLabs/watermill/message"
)

// ErrConflict means an identity already committed with different input bytes.
var ErrConflict = errors.New("postgres: idempotency key already used for different input")

// SQL exposes statements without giving handlers control of the transaction's lifetime.
type SQL interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// DeliveryKey derives a stable idempotency key for one external action
// from the delivery's topic and transport UUID. Use a constant action name
// scoped to the service, tenant, recipient and operation. Never use a pod
// name, attempt counter, timestamp or correlation ID. A recipient must
// atomically deduplicate this key with its own effect through the retry window.
// A newly published message with a different UUID is a new delivery.
func DeliveryKey(ctx context.Context, action string) (string, error) {
	if ctx == nil || strings.TrimSpace(action) == "" {
		return "", errors.New("postgres: delivery context and stable action are required")
	}
	id, ok := ctx.Value(deliveryIdentity{}).([sha256.Size]byte)
	if !ok {
		return "", errors.New("postgres: delivery key requires a transactional consumer")
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "protoflow/v1/%x/%q", id, action))
	return fmt.Sprintf("pf1_%x", sum), nil
}

type deliveryIdentity struct{}
type transactionKey struct{}
type work struct {
	owner *Transport
	tx    *sql.Tx
}

// Tx returns the current PostgreSQL transaction inside a transactional handler
// or request, or inside Transact. Use the supplied context for all writes.
// Do not retain it after return.
func Tx(ctx context.Context) (SQL, bool) {
	w, ok := ctx.Value(transactionKey{}).(*work)
	if !ok {
		return nil, false
	}
	return executor{w.tx}, true
}

type executor struct{ SQL }

// Inbox records committed deliveries and HTTP submissions. A row is invisible
// until the handler, its SQL effects and all outgoing messages commit together.
type Inbox struct {
	queue  *Transport
	limits TransactionTimeouts
}

// OpenInbox initializes an inbox in the same schema and database as the queue.
// The queue is the transactional outbox. Its normal pollers deliver committed
// rows, so no dual write or second forwarding daemon is needed.
func (t *Transport) OpenInbox(ctx context.Context) (*Inbox, error) {
	return t.OpenInboxWithTimeouts(ctx, TransactionTimeouts{})
}

// OpenInboxWithTimeouts sets server-side bounds for every request,
// delivery and explicit transaction begun by the returned inbox.
func (t *Transport) OpenInboxWithTimeouts(ctx context.Context, limits TransactionTimeouts) (*Inbox, error) {
	if err := limits.Validate(); err != nil {
		return nil, err
	}
	if t.config.MaxOpenConns < 3 {
		return nil, errors.New("postgres: transactional work requires at least three open connections")
	}

	// #nosec G201 -- newTransport validates the identifier.
	ddl := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %[1]s.inbox (
  identity_hash BYTEA PRIMARY KEY,
  input_hash BYTEA NOT NULL,
  result BYTEA,
  created_at TIMESTAMPTZ NOT NULL DEFAULT statement_timestamp()
 );
 CREATE INDEX IF NOT EXISTS idx_inbox_created ON %[1]s.inbox(created_at)`, t.config.SchemaName)
	if err := t.install(ctx, ddl); err != nil {
		return nil, fmt.Errorf("postgres: initialize inbox: %w", err)
	}
	return &Inbox{queue: t, limits: limits}, nil
}

// Serialize concurrent first starts. IF NOT EXISTS alone can race during
// PostgreSQL catalog insertion. Release the advisory lock on commit or rollback.
func (t *Transport) install(ctx context.Context, ddl string) error {
	tx, err := BeginWrite(ctx, t.db, sql.LevelDefault)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(713611904,hashtext(lower($1)))", t.config.SchemaName); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, ddl); err != nil {
		return err
	}
	return tx.Commit()
}

// Request returns the original successful result on a retry. The callback
// may run again after a rollback. A committed result remains replayable until
// the operator explicitly expires the key. Keys and inputs are stored as hashes.
func (i *Inbox) Request(ctx context.Context, scope, key string, input []byte, fn func(context.Context) ([]byte, error)) ([]byte, bool, error) {
	return i.apply(ctx, "request", scope, key, input, fn)
}

// Consume gives each queue and stable message ID at most one committed effect.
// It deliberately does not key on the name of a pod, version or handler.
func (i *Inbox) Consume(ctx context.Context, topic string, msg *message.Message, fn func(context.Context) error) (bool, error) {
	if msg == nil || fn == nil {
		return false, errors.New("postgres: missing delivery or handler")
	}
	_, replay, err := i.apply(ctx, "delivery", topic, msg.UUID, msg.Payload, func(ctx context.Context) ([]byte, error) { return nil, fn(ctx) })
	return replay, err
}

func (i *Inbox) apply(ctx context.Context, kind, scope, key string, input []byte, fn func(context.Context) ([]byte, error)) ([]byte, bool, error) {
	if scope == "" || key == "" || fn == nil {
		return nil, false, errors.New("postgres: missing scope, key or callback")
	}
	id := sha256.Sum256(fmt.Appendf(nil, "%q/%q/%q", kind, scope, key))
	hash := sha256.Sum256(input)
	if kind == "delivery" {
		ctx = context.WithValue(ctx, deliveryIdentity{}, id)
	}
	var result []byte
	var replay bool
	err := i.Transact(ctx, func(ctx context.Context) error {
		tx, _ := Tx(ctx)
		var err error
		result, replay, err = i.record(ctx, tx, id[:], hash[:], fn)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return result, replay, nil
}

// Transact joins SQL statements and queue inserts in a single transaction.
// It supplies no idempotency key. Only use this for participants that lock
// and update their own durable record, such as a command journal relay.
func (i *Inbox) Transact(ctx context.Context, fn func(context.Context) error) error {
	if fn == nil {
		return errors.New("postgres: missing transaction callback")
	}
	if _, ok := Tx(ctx); ok {
		return errors.New("postgres: nested inbox transactions are not supported")
	}
	select {
	case i.queue.slots <- struct{}{}:
		defer func() { <-i.queue.slots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	tx, err := i.limits.BeginWrite(ctx, i.queue.db, sql.LevelReadCommitted)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(context.WithValue(ctx, transactionKey{}, &work{owner: i.queue, tx: tx})); err != nil {
		return err
	}
	return tx.Commit()
}

func (i *Inbox) record(ctx context.Context, tx SQL, id, hash []byte, fn func(context.Context) ([]byte, error)) ([]byte, bool, error) {
	// A competing insert waits for the winner. READ COMMITTED gives the
	// subsequent SELECT a fresh snapshot after that transaction finishes.
	// #nosec G201 -- validated schema, values bound below.
	claim := fmt.Sprintf("INSERT INTO %s.inbox (identity_hash,input_hash) VALUES ($1,$2) ON CONFLICT DO NOTHING RETURNING 1", i.queue.config.SchemaName)
	var inserted int
	err := tx.QueryRowContext(ctx, claim, id, hash).Scan(&inserted)
	if errors.Is(err, sql.ErrNoRows) {
		return i.previous(ctx, tx, id, hash)
	}
	if err != nil {
		return nil, false, err
	}
	result, err := fn(ctx)
	if err != nil {
		return nil, false, err
	}
	if result != nil {
		// #nosec G201 -- schema identifier validated when opening the transport.
		stmt := fmt.Sprintf("UPDATE %s.inbox SET result=$2 WHERE identity_hash=$1 RETURNING 1", i.queue.config.SchemaName)
		if err = tx.QueryRowContext(ctx, stmt, id, result).Scan(&inserted); err != nil {
			return nil, false, err
		}
	}
	return result, false, nil
}

func (i *Inbox) previous(ctx context.Context, tx SQL, id, hash []byte) ([]byte, bool, error) {
	var old, result []byte
	// #nosec G201 -- validated schema, key bound separately.
	q := fmt.Sprintf("SELECT input_hash,result FROM %s.inbox WHERE identity_hash=$1", i.queue.config.SchemaName)
	if err := tx.QueryRowContext(ctx, q, id).Scan(&old, &result); err != nil {
		return nil, false, err
	}
	if !bytes.Equal(old, hash) {
		return nil, false, ErrConflict
	}
	return result, true, nil
}

// PublishContext joins the caller's inbox transaction when present. Crossing
// transport instances would silently decouple work from the commit, so fail.
func (t *Transport) PublishContext(ctx context.Context, topic string, msgs ...*message.Message) error {
	if topic == "" {
		return errors.New("postgres: empty topic")
	}
	if w, ok := ctx.Value(transactionKey{}).(*work); ok {
		if w.owner != t {
			return errors.New("postgres: transaction belongs to a different transport")
		}
		return t.enqueue(ctx, w.tx, topic, msgs)
	}
	tx, err := BeginWrite(ctx, t.db, sql.LevelDefault)
	if err != nil {
		return fmt.Errorf("postgres: open publish transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err = t.enqueue(ctx, tx, topic, msgs); err != nil {
		return err
	}
	return tx.Commit()
}

// Drain permanently stops new claims and waits for active deliveries to settle.
// If the deadline expires cancel the service context to release remaining claims.
func (t *Transport) Drain(ctx context.Context) error {
	t.intake.Lock()
	if t.draining == nil {
		t.draining = make(chan struct{})
		if t.inFlight == 0 {
			close(t.draining)
		}
	}
	done := t.draining
	t.intake.Unlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *Transport) enter() bool {
	t.intake.Lock()
	defer t.intake.Unlock()
	if t.draining != nil {
		return false
	}
	t.inFlight++
	return true
}

func (t *Transport) leave() {
	t.intake.Lock()
	defer t.intake.Unlock()
	t.inFlight--
	if t.draining != nil && t.inFlight == 0 {
		close(t.draining)
	}
}
