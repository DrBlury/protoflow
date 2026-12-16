// Package journal durably queues typed commands and applies them in order per
// scope. A transactional PostgreSQL queue receives one committed handoff.
// Other relays renew the handoff until a consumer commits a decision.
// Delivery can repeat. The state transition commits at most once.
package journal

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/drblury/protoflow/transport/postgres"
)

// Dialect selects the placeholder syntax and locking strategy.
type Dialect string

const (
	SQLite   Dialect = "sqlite"
	Postgres Dialect = "postgres"
)

// Config identifies one command stream. Topic is also the namespace in SQL.
// Keep it stable across restarts. Multiple processes can share the same topic.
type Config struct {
	Dialect Dialect
	Topic   string
	// PostgresTransactions joins dispatch and processing to the native
	// PostgreSQL queue. Run requires a transactional *protoflow.Service
	// pointed at this journal's database and search path. A dead letter
	// pauses only its own scope until it is replayed.
	PostgresTransactions bool
	// RequireSchema verifies pre-applied journal tables without issuing DDL.
	RequireSchema bool
	// PostgresTimeouts bounds admission when PostgresTransactions is enabled.
	// Relay and decision transactions inherit the service's limits.
	PostgresTimeouts postgres.TransactionTimeouts
	// RetryAfter is the lease on a published but undecided command. A slow
	// consumer can see duplicates after the lease expires. Default is 5 seconds.
	// Leave it unset for PostgresTransactions, where the queue owns retries.
	RetryAfter time.Duration
	// OnError is called on the relay goroutine for transient failures.
	// Avoid logging payloads, database credentials and connection strings.
	OnError func(error)
}

// Journal uses a caller-owned connection pool. C and S must support lossless
// JSON round trips. Each new scope begins with the zero value of S.
type Journal[C, S any] struct {
	db   *sql.DB
	cfg  Config
	wake chan struct{}
}

// Message is the broker envelope. ID is stable across delivery attempts.
// A broker delivery ID is not a business idempotency key.
type Message[C any] struct {
	ID       string `json:"id"`
	Scope    string `json:"scope"`
	Sequence int64  `json:"sequence"`
	Command  C      `json:"command"`
}

// Operation describes a queued command without exposing the payload or key.
// Its original correlation ID is preserved on an idempotent resubmission.
type Operation struct {
	ID            string `json:"id"`
	Scope         string `json:"scope"`
	Sequence      int64  `json:"sequence"`
	CorrelationID string `json:"correlation_id"`
	State         string `json:"state"`
	Outcome       string `json:"outcome,omitempty"`
	Reason        string `json:"reason,omitempty"`
	Attempts      int64  `json:"attempts"`
	AcceptedAtMS  int64  `json:"accepted_at_ms"`
	DecidedAtMS   int64  `json:"decided_at_ms,omitempty"`
}

const (
	Pending  = "pending"
	Applied  = "applied"
	Rejected = "rejected"
)

// Snapshot is the last committed projection. Processed counts both applied
// and rejected decisions. Accepted includes pending commands.
type Snapshot[S any] struct {
	Accepted  int64 `json:"accepted"`
	Processed int64 `json:"processed"`
	Data      S     `json:"data"`
}

var (
	ErrInvalid    = errors.New("invalid scope, key or command")
	ErrConflict   = errors.New("idempotency key already used with a different command")
	ErrMismatch   = errors.New("message does not match the stored command")
	ErrOutOfOrder = errors.New("a previous command has not finished")
	scopePattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	topicPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$`)
	keyPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
)

// Open initializes the two tables and returns a journal. With SQLite use a
// busy timeout for pooled writers. Use a file even for recovery tests. A
// canceled transaction can discard a private :memory: connection and all its data.
// Start Run only after registering the command consumer.
func Open[C, S any](ctx context.Context, db *sql.DB, cfg Config) (*Journal[C, S], error) {
	if db == nil || cfg.Dialect != SQLite && cfg.Dialect != Postgres {
		return nil, errors.New("journal requires a SQLite or PostgreSQL database")
	}
	if len(cfg.Topic) > 128 || !topicPattern.MatchString(cfg.Topic) {
		return nil, errors.New("invalid command topic")
	}
	if cfg.PostgresTransactions && (cfg.Dialect != Postgres || cfg.RetryAfter != 0) {
		return nil, errors.New("journal: transactional relay requires PostgreSQL and queue-managed retries (leave RetryAfter unset)")
	}
	if err := cfg.PostgresTimeouts.Validate(); err != nil {
		return nil, err
	}
	if !cfg.PostgresTransactions && cfg.PostgresTimeouts != (postgres.TransactionTimeouts{}) {
		return nil, errors.New("journal: PostgresTimeouts requires PostgreSQL transactions")
	}
	if cfg.RetryAfter == 0 {
		cfg.RetryAfter = 5 * time.Second
	}
	if cfg.RetryAfter < time.Millisecond {
		return nil, errors.New("retry interval must be at least one millisecond")
	}
	if err := prepareSchema(ctx, db, cfg); err != nil {
		return nil, err
	}
	return &Journal[C, S]{db: db, cfg: cfg, wake: make(chan struct{}, 1)}, nil
}

func (j *Journal[C, S]) admission(ctx context.Context) (*sql.Tx, error) {
	if j.cfg.PostgresTransactions {
		return j.cfg.PostgresTimeouts.BeginWrite(ctx, j.db, sql.LevelDefault)
	}
	return beginWrite(ctx, j.db, j.cfg.Dialect)
}

func beginWrite(ctx context.Context, db *sql.DB, dialect Dialect) (*sql.Tx, error) {
	if dialect == Postgres {
		return postgres.BeginWrite(ctx, db, sql.LevelDefault)
	}
	return db.BeginTx(ctx, nil)
}

// SchemaSQL returns the journal bootstrap DDL for use in a versioned
// application migration. Execute on the same search path as Open.
func SchemaSQL() string { return strings.Join(journalDDL(), ";\n") + ";\n" }

func journalDDL() []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS protoflow_command_scopes (
   topic TEXT NOT NULL, scope TEXT NOT NULL,
   accepted BIGINT NOT NULL DEFAULT 0, processed BIGINT NOT NULL DEFAULT 0,
   projection TEXT NOT NULL, PRIMARY KEY(topic,scope)
  )`,
		`CREATE TABLE IF NOT EXISTS protoflow_commands (
   topic TEXT NOT NULL, scope TEXT NOT NULL, position BIGINT NOT NULL,
   id TEXT NOT NULL, key_hash TEXT NOT NULL, payload TEXT NOT NULL,
   correlation_id TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'pending',
   outcome TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL DEFAULT '',
   attempts BIGINT NOT NULL DEFAULT 0, retry_ms BIGINT NOT NULL DEFAULT 0,
   accepted_ms BIGINT NOT NULL, decided_ms BIGINT NOT NULL DEFAULT 0,
   PRIMARY KEY(topic,id), UNIQUE(topic,scope,key_hash), UNIQUE(topic,scope,position),
   FOREIGN KEY(topic,scope) REFERENCES protoflow_command_scopes(topic,scope)
  )`,
		`CREATE INDEX IF NOT EXISTS protoflow_command_due
   ON protoflow_commands(topic,retry_ms,scope) WHERE state='pending'`,
	}
}

func prepareSchema(ctx context.Context, db *sql.DB, cfg Config) error {
	if !cfg.RequireSchema {
		return initSchema(ctx, db, cfg.Dialect)
	}
	for _, stmt := range []string{
		"SELECT topic,scope,accepted,processed,projection FROM protoflow_command_scopes WHERE false",
		"SELECT topic,scope,position,id,key_hash,payload,correlation_id,state,outcome,reason,attempts,retry_ms,accepted_ms,decided_ms FROM protoflow_commands WHERE false",
	} {
		rows, err := db.QueryContext(ctx, stmt)
		if err != nil {
			return errors.New("journal: missing journal schema or access, apply journal.SchemaSQL first")
		}
		if err = rows.Close(); err != nil {
			return err
		}
	}
	return nil
}

func initSchema(ctx context.Context, db *sql.DB, dialect Dialect) error {
	tx, err := beginWrite(ctx, db, dialect)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if dialect == Postgres {
		// IF NOT EXISTS alone can race in pg_type during concurrent first boot.
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(1742026114)`); err != nil {
			return err
		}
	}
	for _, statement := range journalDDL() {
		if _, err = tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Only internal SQL literals are passed to bind. All data uses parameters.
func (j *Journal[C, S]) bind(q string) string {
	if j.cfg.Dialect == SQLite {
		return q
	}
	var b strings.Builder
	count := 0
	for _, c := range q {
		if c == '?' {
			count++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(count))
		} else {
			b.WriteRune(c)
		}
	}
	return b.String()
}

func (j *Journal[C, S]) signal() {
	select {
	case j.wake <- struct{}{}:
	default:
	}
}
