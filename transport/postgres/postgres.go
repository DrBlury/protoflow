// Package postgres provides a PostgreSQL-based transport for protoflow.
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/message"
	_ "github.com/lib/pq" // PostgreSQL driver

	"github.com/drblury/protoflow/transport"
	"github.com/drblury/protoflow/transport/internal/lease"
)

// TransportName is the name used to register this transport.
const TransportName = "postgres"

const (
	// DefaultPollInterval is the default interval for polling new messages.
	DefaultPollInterval = 100 * time.Millisecond
	// DefaultMaxRetries is the default number of retries before moving to DLQ.
	DefaultMaxRetries = 3
	// DefaultLockTimeout is the default duration a message is locked during processing.
	DefaultLockTimeout = 30 * time.Second
)

// Register registers the PostgreSQL transport with the default registry.
// This should be called from an init() function in an importing package,
// or explicitly before using the transport.
func Register() {
	transport.RegisterWithCapabilities(TransportName, Build, transport.PostgresCapabilities)
	transport.RegisterWithCapabilities("postgresql", Build, transport.PostgresCapabilities) // Alias
}

// Build creates a new PostgreSQL transport.
func Build(ctx context.Context, cfg transport.Config, logger watermill.LoggerAdapter) (transport.Transport, error) {
	size, err := transport.PostgresPoolSize(cfg)
	if err != nil {
		return transport.Transport{}, err
	}
	config := Config{
		ConnectionString: cfg.GetPostgresURL(),
		MaxOpenConns:     size,
	}

	if opt, ok := cfg.(interface{ GetPostgresRequireSchema() bool }); ok {
		config.RequireSchema = opt.GetPostgresRequireSchema()
	}

	maxDeliver, err := transport.SQLDeliveryLimit(cfg)
	if err != nil {
		return transport.Transport{}, err
	}
	t, err := newTransport(ctx, config, logger, maxDeliver)
	if err != nil {
		return transport.Transport{}, err
	}

	return transport.Transport{
		Publisher:  t,
		Subscriber: t,
	}, nil
}

// Capabilities returns the capabilities of this transport.
func Capabilities() transport.Capabilities {
	return transport.PostgresCapabilities
}

// Config holds PostgreSQL-specific configuration.
type Config struct {
	// ConnectionString is the PostgreSQL connection string.
	ConnectionString string
	// PollInterval is the interval for polling new messages.
	PollInterval time.Duration
	// MaxRetries is the number of times to retry a message before moving to DLQ.
	MaxRetries int
	// LockTimeout is how long a message stays locked during processing.
	LockTimeout time.Duration
	// SchemaName is the schema to use for tables. Defaults to "protoflow".
	SchemaName string
	// RequireSchema disables automatic migrations. Check the installed version on startup.
	RequireSchema bool
	// MaxOpenConns sets the maximum number of open connections to the database.
	MaxOpenConns int
	// MaxIdleConns sets the maximum number of idle connections.
	MaxIdleConns int
}

func (c Config) withDefaults() Config {
	if c.PollInterval <= 0 {
		c.PollInterval = DefaultPollInterval
	}
	if c.MaxRetries <= 0 {
		c.MaxRetries = DefaultMaxRetries
	}
	if c.LockTimeout <= 0 {
		c.LockTimeout = DefaultLockTimeout
	}
	if c.SchemaName == "" {
		c.SchemaName = "protoflow"
	}
	if c.MaxOpenConns <= 0 {
		c.MaxOpenConns = 10
	}
	if c.MaxIdleConns <= 0 {
		c.MaxIdleConns = 5
	}
	return c
}

// Transport implements both Publisher and Subscriber interfaces for PostgreSQL.
type Transport struct {
	db     *sql.DB
	config Config
	logger watermill.LoggerAdapter

	subscriptions map[string]chan *message.Message
	subMu         sync.RWMutex

	closed            bool
	closedMu          sync.RWMutex
	closedChan        chan struct{}
	slots             chan struct{}
	interruptionLimit atomic.Int64
	intake            sync.Mutex
	draining          chan struct{}
	inFlight          int
	wg                sync.WaitGroup
}

// A schema is interpolated as an unquoted SQL identifier, never as a value.
var schemaIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]{0,62}$`)

// New creates a new PostgreSQL-based transport.
func New(cfg Config, logger watermill.LoggerAdapter) (*Transport, error) {
	return newTransport(context.Background(), cfg, logger, 0)
}

func newTransport(parent context.Context, cfg Config, logger watermill.LoggerAdapter, maxDeliver int) (*Transport, error) {
	if cfg.ConnectionString == "" {
		return nil, fmt.Errorf("PostgreSQL connection string is required")
	}

	cfg = cfg.withDefaults()
	if maxDeliver > 0 {
		cfg.MaxRetries = maxDeliver - 1
	}
	if !schemaIdentifier.MatchString(cfg.SchemaName) {
		return nil, fmt.Errorf("invalid PostgreSQL schema identifier")
	}

	db, err := sql.Open("postgres", cfg.ConnectionString)
	if err != nil {
		return nil, fmt.Errorf("failed to open PostgreSQL database: %w", err)
	}

	db.SetMaxOpenConns(cfg.MaxOpenConns)
	db.SetMaxIdleConns(cfg.MaxIdleConns)
	db.SetConnMaxLifetime(5 * time.Minute)

	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to connect to PostgreSQL: %w", err)
	}

	t := &Transport{
		db:            db,
		config:        cfg,
		logger:        logger,
		subscriptions: make(map[string]chan *message.Message),
		closedChan:    make(chan struct{}),
		// Keep capacity for renewals and acknowledgement under heavy workloads.
		slots: make(chan struct{}, max(1, cfg.MaxOpenConns-2)),
	}

	if err := t.initSchema(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to initialize schema: %w", err)
	}

	return t, nil
}

// Publish publishes messages to the specified topic.
func (t *Transport) Publish(topic string, messages ...*message.Message) error {
	t.closedMu.RLock()
	if t.closed {
		t.closedMu.RUnlock()
		return fmt.Errorf("transport is closed")
	}
	t.closedMu.RUnlock()

	return t.PublishContext(context.Background(), topic, messages...)
}

func (t *Transport) enqueue(ctx context.Context, tx *sql.Tx, topic string, messages []*message.Message) error {
	if len(messages) == 0 {
		return nil
	}
	targets, err := t.targets(ctx, tx, topic)
	if err != nil {
		return err
	}
	for _, d := range targets {
		if err = t.enqueueTarget(ctx, tx, topic, d, messages); err != nil {
			return err
		}
	}
	return nil
}

func (t *Transport) enqueueTarget(ctx context.Context, tx *sql.Tx, topic string, d destination, messages []*message.Message) error {
	// #nosec G201 -- newTransport validates the schema. Use RETURNING to detect suppressed inserts.
	stmt := fmt.Sprintf(`
  INSERT INTO %s.messages (uuid, topic, payload, metadata, available_at)
  VALUES ($1, $2, $3, $4, statement_timestamp() + $5 * INTERVAL '1 microsecond')
  RETURNING id
 `, t.config.SchemaName)
	for _, msg := range messages {
		if msg == nil || msg.UUID == "" {
			return fmt.Errorf("postgres: publication needs a stable message ID")
		}
		msg = d.delivery(topic, msg)
		metadata, err := json.Marshal(msg.Metadata)
		if err != nil {
			return fmt.Errorf("failed to marshal metadata: %w", err)
		}

		// The same database clock drives publication, polling and renewal.
		// An application clock ahead of PostgreSQL can otherwise leave even a
		// newly committed, immediate delivery in the future. Round positive
		// sub-microsecond delays up to PostgreSQL timestamp precision.
		var delayMicros int64
		if raw := msg.Metadata.Get("protoflow_delay"); raw != "" {
			if delay, err := time.ParseDuration(raw); err == nil {
				delayMicros = delay.Microseconds()
				if delay%time.Microsecond > 0 {
					delayMicros++
				}
			}
		}

		var id int64
		err = tx.QueryRowContext(ctx, stmt, msg.UUID, d.queue, msg.Payload, metadata, delayMicros).Scan(&id)
		if err != nil {
			return fmt.Errorf("failed to insert message: %w", err)
		}
	}

	return nil
}

// Subscribe subscribes to messages from the specified topic.
func (t *Transport) Subscribe(ctx context.Context, topic string) (<-chan *message.Message, error) {
	t.closedMu.RLock()
	if t.closed {
		t.closedMu.RUnlock()
		return nil, fmt.Errorf("transport is closed")
	}
	// Keep Close from clearing subscriptions or waiting on an empty
	// WaitGroup before the poller has been added.
	defer t.closedMu.RUnlock()

	if err := t.validateInput(ctx, topic); err != nil {
		return nil, err
	}
	msgChan := make(chan *message.Message)

	t.subMu.Lock()
	t.subscriptions[topic] = msgChan
	t.subMu.Unlock()

	t.wg.Add(1)
	go t.pollMessages(ctx, topic, msgChan)

	return msgChan, nil
}

func (t *Transport) pollMessages(ctx context.Context, topic string, msgChan chan *message.Message) {
	defer t.wg.Done()
	defer close(msgChan)

	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.closedChan:
			return
		case <-timer.C:
			// Back off only when idle or unhealthy. A busy queue should not be
			// throttled to one delivery per polling interval.
			delay := t.config.PollInterval
			if t.processAvailableMessages(ctx, topic, msgChan) {
				delay = 0
			}
			timer.Reset(delay)
		}
	}
}

func (t *Transport) fetchAndLockMessage(ctx context.Context, topic string) (lease.Claim, *message.Message, error) {
	// Use the database clock across replicas. The generation stays fixed
	// during renewals and fences the inbox commit if another owner takes over.
	// #nosec G201 -- newTransport validates the schema identifier.
	query := fmt.Sprintf(`
  UPDATE %[1]s.messages SET `+recordExpiry+`,
   claim_generation = claim_generation+1,
   locked_until = statement_timestamp() + $1 * INTERVAL '1 microsecond'
  WHERE id = (
   SELECT id FROM %[1]s.messages
   WHERE topic = $2 AND status = 'pending'
   AND available_at <= statement_timestamp()
   AND (locked_until IS NULL OR locked_until < statement_timestamp())
   ORDER BY available_at, id
   FOR UPDATE SKIP LOCKED
   LIMIT 1
  )
  RETURNING id, locked_until, coalesce(retry_count,0), uuid, payload, metadata,
   claim_generation,consecutive_interruptions,hold_requested
 `, t.config.SchemaName)
	var claim lease.Claim
	var uuid string
	var payload, metadata []byte
	var consecutive int64
	var requested bool
	err := t.db.QueryRowContext(ctx, query, max(1, t.config.LockTimeout.Microseconds()), topic).
		Scan(&claim.ID, &claim.Until, &claim.RetryCount, &uuid, &payload, &metadata, &claim.Generation, &consecutive, &requested)
	if err != nil {
		return claim, nil, err
	}
	if n := t.interruptionLimit.Load(); requested || (n > 0 && consecutive >= n) {
		if err := t.checkHold(ctx, claim, topic, uuid, payload); err != nil {
			return claim, nil, err
		}
	}
	msg := message.NewMessage(uuid, payload)
	if len(metadata) > 0 {
		if err := json.Unmarshal(metadata, &msg.Metadata); err != nil && t.logger != nil {
			t.logger.Error("failed to unmarshal metadata", err, nil)
		}
	}
	return claim, msg, nil
}

func (t *Transport) processAvailableMessages(ctx context.Context, topic string, msgChan chan *message.Message) bool {
	if !t.enter() {
		return false
	}
	defer t.leave()
	claim, msg, err := t.fetchAndLockMessage(ctx, topic)
	if err == nil {
		ctx = context.WithValue(ctx, claimKey{}, ownerClaim{transport: t, id: claim.ID, generation: claim.Generation})
		err = claim.Deliver(ctx, t.closedChan, msgChan, msg, t.config.LockTimeout, t.renew, t.finish)
	}
	if err == errHeld {
		return true
	}
	if err != nil && err != sql.ErrNoRows && ctx.Err() == nil && t.logger != nil {
		t.logger.Error("PostgreSQL delivery failed", err, nil)
	}
	return err == nil
}

func (t *Transport) renew(ctx context.Context, claim lease.Claim) (time.Time, error) {
	// #nosec G201 -- New validates the schema identifier.
	query := fmt.Sprintf(`UPDATE %s.messages
		SET locked_until = statement_timestamp() + $3 * INTERVAL '1 microsecond'
		WHERE id = $1 AND locked_until = $2 RETURNING locked_until`, t.config.SchemaName)
	var until time.Time
	err := t.db.QueryRowContext(ctx, query, claim.ID, claim.Until, max(1, t.config.LockTimeout.Microseconds())).Scan(&until)
	return until, err
}

func (t *Transport) finish(ctx context.Context, claim lease.Claim, result lease.Result) error {
	args := []any{claim.ID, claim.Until}
	var query string
	switch {
	case result == lease.Ack:
		query = `DELETE FROM %s.messages WHERE id = $1 AND locked_until = $2`
	case result == lease.Release:
		query = `UPDATE %s.messages SET locked_until = NULL WHERE id = $1 AND locked_until = $2`
	case claim.RetryCount >= t.config.MaxRetries:
		return t.moveToDLQ(ctx, claim)
	default:
		query = `UPDATE %s.messages SET retry_count = retry_count + 1, locked_until = NULL, consecutive_interruptions = 0,
			available_at = statement_timestamp() + $3 * INTERVAL '1 second'
			WHERE id = $1 AND locked_until = $2`
		args = append(args, 1<<claim.RetryCount)
	}
	// #nosec G201 -- Queries are fixed above. New validates the schema identifier.
	res, err := t.db.ExecContext(ctx, fmt.Sprintf(query, t.config.SchemaName), args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return err
}

// A suppressed insertion must also roll back removal of the delivery. As
// with replay, commit only after the destination confirms the new row.
func (t *Transport) moveToDLQ(ctx context.Context, claim lease.Claim) error {
	// #nosec G201 -- New validates the schema identifier.
	query := fmt.Sprintf(`WITH moved AS (
		DELETE FROM %[1]s.messages WHERE id = $1 AND locked_until = $2
		RETURNING uuid, topic, payload, metadata, retry_count
	)
	INSERT INTO %[1]s.dead_letter_queue (uuid, original_topic, payload, metadata, error_message, retry_count)
	SELECT uuid, topic, payload, metadata, 'max retries exceeded', retry_count FROM moved
	RETURNING id`, t.config.SchemaName)
	tx, err := BeginWrite(ctx, t.db, sql.LevelDefault)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var id int64
	if err := tx.QueryRowContext(ctx, query, claim.ID, claim.Until).Scan(&id); err != nil {
		return err
	}
	return tx.Commit()
}

// Close closes the transport and releases resources.
func (t *Transport) Close() error {
	t.closedMu.Lock()
	if t.closed {
		t.closedMu.Unlock()
		return nil
	}
	t.closed = true
	close(t.closedChan)
	t.closedMu.Unlock()

	t.wg.Wait()

	t.subMu.Lock()
	t.subscriptions = nil
	t.subMu.Unlock()

	return t.db.Close()
}

// GetCapabilities returns the capabilities of this transport instance.
func (t *Transport) GetCapabilities() transport.Capabilities {
	return transport.PostgresCapabilities
}

// GetDB returns the underlying database connection for advanced use cases.
func (t *Transport) GetDB() *sql.DB {
	return t.db
}

// GetPendingCount returns the number of pending messages for a topic.
func (t *Transport) GetPendingCount(topic string) (int64, error) {
	var count int64
	// #nosec G201 - schema name is validated/sanitized via withDefaults()
	query := fmt.Sprintf(`
		SELECT COUNT(*) FROM %s.messages
		WHERE topic = $1 AND status = 'pending'
	`, t.config.SchemaName)
	err := t.db.QueryRow(query, topic).Scan(&count)
	return count, err
}

// GetDLQCount returns the number of messages in the dead letter queue for a topic.
func (t *Transport) GetDLQCount(topic string) (int64, error) {
	var count int64
	// #nosec G201 - schema name is validated/sanitized via withDefaults()
	query := fmt.Sprintf(`
		SELECT COUNT(*) FROM %s.dead_letter_queue
		WHERE original_topic = $1
	`, t.config.SchemaName)
	err := t.db.QueryRow(query, topic).Scan(&count)
	return count, err
}

// ReplayDLQMessage moves a message from DLQ back to the main queue.
func (t *Transport) ReplayDLQMessage(dlqID int64) error {
	tx, err := BeginWrite(context.Background(), t.db, sql.LevelDefault)
	if err != nil {
		return err
	}
	defer func() {
		if err := tx.Rollback(); err != nil && err != sql.ErrTxDone {
			if t.logger != nil {
				t.logger.Error("failed to rollback transaction", err, nil)
			}
		}
	}()

	// #nosec G201 - schema name is validated/sanitized via withDefaults()
	query := fmt.Sprintf(`
		WITH replayed AS (
			DELETE FROM %[1]s.dead_letter_queue WHERE id = $1
			RETURNING uuid, original_topic, payload, metadata
		)
		INSERT INTO %[1]s.messages (uuid, topic, payload, metadata, retry_count)
		SELECT uuid, original_topic, payload, metadata, 0
		FROM replayed
	`, t.config.SchemaName)

	result, err := tx.Exec(query, dlqID)
	if err != nil {
		return err
	}

	rowsAffected, _ := result.RowsAffected()
	if rowsAffected == 0 {
		return fmt.Errorf("DLQ message with id %d not found", dlqID)
	}

	return tx.Commit()
}

// ReplayAllDLQ moves all messages from DLQ back to the main queue for a topic.
func (t *Transport) ReplayAllDLQ(topic string) (int64, error) {
	tx, err := BeginWrite(context.Background(), t.db, sql.LevelDefault)
	if err != nil {
		return 0, err
	}
	defer func() {
		if err := tx.Rollback(); err != nil && err != sql.ErrTxDone {
			if t.logger != nil {
				t.logger.Error("failed to rollback transaction", err, nil)
			}
		}
	}()

	// #nosec G201 - schema name is validated/sanitized via withDefaults()
	query := fmt.Sprintf(`
		WITH replayed AS (
			DELETE FROM %[1]s.dead_letter_queue WHERE original_topic = $1
			RETURNING uuid, original_topic, payload, metadata
		)
		INSERT INTO %[1]s.messages (uuid, topic, payload, metadata, retry_count)
		SELECT uuid, original_topic, payload, metadata, 0
		FROM replayed
	`, t.config.SchemaName)

	result, err := tx.Exec(query, topic)
	if err != nil {
		return 0, err
	}

	affected, _ := result.RowsAffected()
	return affected, tx.Commit()
}

// PurgeDLQ removes all messages from the dead letter queue for a topic.
func (t *Transport) PurgeDLQ(topic string) (int64, error) {
	// #nosec G201 - schema name is validated/sanitized via withDefaults()
	query := fmt.Sprintf(`DELETE FROM %s.dead_letter_queue WHERE original_topic = $1`, t.config.SchemaName)
	result, err := t.db.Exec(query, topic)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// ListDLQMessages returns messages from the dead letter queue with pagination.
func (t *Transport) ListDLQMessages(topic string, limit, offset int) ([]transport.DLQMessage, error) {
	// #nosec G201 - schema name is validated/sanitized via withDefaults()
	query := fmt.Sprintf(`
		SELECT id, uuid, original_topic, payload, metadata, error_message, failed_at, retry_count
		FROM %s.dead_letter_queue
		WHERE original_topic = $1
		ORDER BY failed_at DESC
		LIMIT $2 OFFSET $3
	`, t.config.SchemaName)

	rows, err := t.db.Query(query, topic, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var messages []transport.DLQMessage
	for rows.Next() {
		var msg transport.DLQMessage
		var metadataJSON []byte
		if err := rows.Scan(&msg.ID, &msg.UUID, &msg.OriginalTopic, &msg.Payload, &metadataJSON, &msg.ErrorMessage, &msg.FailedAt, &msg.RetryCount); err != nil {
			return nil, err
		}
		if len(metadataJSON) > 0 {
			if err := json.Unmarshal(metadataJSON, &msg.Metadata); err != nil {
				if t.logger != nil {
					t.logger.Error("failed to unmarshal metadata", err, nil)
				}
			}
		}
		messages = append(messages, msg)
	}
	return messages, rows.Err()
}

// CleanupExpiredLocks unlocks messages that have been locked longer than the lock timeout.
func (t *Transport) CleanupExpiredLocks() (int64, error) {
	// #nosec G201 - schema name is validated/sanitized via withDefaults()
	query := fmt.Sprintf(`
		UPDATE %s.messages
		SET `+recordExpiry+`, locked_until = NULL
  WHERE status='pending' AND locked_until IS NOT NULL AND locked_until < statement_timestamp()
	`, t.config.SchemaName)
	result, err := t.db.Exec(query)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// VacuumTables runs VACUUM on the message tables to reclaim space.
func (t *Transport) VacuumTables() error {
	if _, err := t.db.Exec(fmt.Sprintf(`VACUUM %s.messages`, t.config.SchemaName)); err != nil {
		return err
	}
	if _, err := t.db.Exec(fmt.Sprintf(`VACUUM %s.dead_letter_queue`, t.config.SchemaName)); err != nil {
		return err
	}
	return nil
}
