package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Migration describes a forward-only PostgreSQL schema change. SQL and
// connection details are deliberately absent from the serializable plan.
type Migration struct {
	Version int    `json:"version"`
	Name    string `json:"name"`
	SHA256  string `json:"sha256"`
}

// SchemaPlan lists unapplied migrations. An unknown revision, a gap or an
// edited migration fails inspection rather than attempting an implicit repair.
type SchemaPlan struct {
	Current int         `json:"current"`
	Latest  int         `json:"latest"`
	Pending []Migration `json:"pending"`
}

type schemaStep struct{ name, ddl string }

var migrations = []schemaStep{
	{"queue, dead letters, inbox and activity", baselineDDL},
	{"recover interrupted deliveries", interruptionDDL},
	{"operator sessions and audit", operationsDDL},
	{"independent subscriptions", subscriptionDDL},
	{"joins and recurring timers", workflowDDL},
	{"distinguish inbox records for retention review", retentionDDL},
}

// The hash covers the template, so the same migration is recognizable across
// schemas, platforms and builds. Append steps instead of editing released SQL.
func migrationAt(n int) Migration {
	step := migrations[n-1]
	digest := sha256.Sum256([]byte(strings.ReplaceAll(step.ddl, "\r\n", "\n")))
	return Migration{Version: n, Name: step.name, SHA256: fmt.Sprintf("%x", digest)}
}

func checkedSchema(schema string) (string, error) {
	if schema == "" {
		schema = "protoflow"
	}
	if len(schema) > 63 || !schemaIdentifier.MatchString(schema) {
		return "", errors.New("postgres: invalid schema identifier")
	}
	return schema, nil
}

// InspectSchema is read-only. An empty schema or a pre-migration installation
// starts at version zero. Create or upgrade only with Migrate.
func InspectSchema(ctx context.Context, db SQL, schema string) (SchemaPlan, error) {
	name, err := checkedSchema(schema)
	if err != nil {
		return SchemaPlan{}, err
	}
	plan := SchemaPlan{Latest: len(migrations), Pending: []Migration{}}
	var present bool
	if err = db.QueryRowContext(ctx, "SELECT pg_catalog.to_regclass($1) IS NOT NULL", name+".schema_migrations").Scan(&present); err != nil {
		return plan, err
	}
	if present {
		plan.Current, err = readRevisions(ctx, db, name)
		if err != nil {
			return plan, err
		}
	}
	for n := plan.Current + 1; n <= plan.Latest; n++ {
		plan.Pending = append(plan.Pending, migrationAt(n))
	}
	return plan, nil
}

func readRevisions(ctx context.Context, db SQL, name string) (int, error) {
	// #nosec G201 -- name is checked by checkedSchema.
	rows, err := db.QueryContext(ctx, fmt.Sprintf("SELECT version,name,sha256 FROM %s.schema_migrations ORDER BY version", name))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	current := 0
	for rows.Next() {
		var rec Migration
		if err := rows.Scan(&rec.Version, &rec.Name, &rec.SHA256); err != nil {
			return 0, err
		}
		if rec.Version != current+1 || rec.Version > len(migrations) || rec != migrationAt(rec.Version) {
			return 0, fmt.Errorf("postgres: incompatible or changed schema revision %d", rec.Version)
		}
		current++
	}
	return current, rows.Err()
}

// Migrate applies all outstanding queue changes under the startup advisory
// lock and in one transaction. Run with a deadline, after restoring a backup
// in staging and draining older workers. No rows are expired by this API.
func Migrate(ctx context.Context, db *sql.DB, schema string) error {
	tx, err := (TransactionTimeouts{}).BeginWrite(ctx, db, sql.LevelReadCommitted)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = MigrateTx(ctx, tx, schema); err != nil {
		return err
	}
	return tx.Commit()
}

// MigrateTx applies queue migrations within an existing READ COMMITTED
// writer transaction, so application tables can upgrade atomically too.
// Roll back the whole transaction on any error.
func MigrateTx(ctx context.Context, tx *sql.Tx, schema string) error {
	name, err := checkedSchema(schema)
	if err != nil {
		return err
	}
	var isolation string
	if err = tx.QueryRowContext(ctx, "SHOW transaction_isolation").Scan(&isolation); err != nil {
		return err
	}
	if isolation != "read committed" {
		return errors.New("postgres: migration requires READ COMMITTED")
	}
	if _, err = tx.ExecContext(ctx, "SELECT pg_catalog.pg_advisory_xact_lock(713611904,pg_catalog.hashtext(lower($1)))", name); err != nil {
		return err
	}
	plan, err := InspectSchema(ctx, tx, name)
	if err != nil {
		return err
	}
	for _, step := range plan.Pending {
		if err = applyMigration(ctx, tx, name, step); err != nil {
			return fmt.Errorf("postgres: migration %d: %w", step.Version, err)
		}
	}
	return verifyQueueTables(ctx, tx, name)
}

func applyMigration(ctx context.Context, tx *sql.Tx, name string, step Migration) error {
	// SQL comes exclusively from the in-package migration list. All identifiers
	// are validated. Keep the statements in one transaction with the marker.
	ddl := strings.ReplaceAll(migrations[step.Version-1].ddl, "%[1]s", name)
	if _, err := tx.ExecContext(ctx, ddl); err != nil {
		return err
	}
	// #nosec G201 -- checked schema and bound values.
	q := fmt.Sprintf("INSERT INTO %s.schema_migrations(version,name,sha256) VALUES($1,$2,$3) RETURNING version", name)
	var stored int
	if err := tx.QueryRowContext(ctx, q, step.Version, step.Name, step.SHA256).Scan(&stored); err != nil {
		return err
	}
	if stored != step.Version {
		return errors.New("unexpected migration marker")
	}
	return nil
}

func (t *Transport) initSchema(ctx context.Context) error {
	if !t.config.RequireSchema {
		return Migrate(ctx, t.db, t.config.SchemaName)
	}
	if err := t.CheckWritable(ctx); err != nil {
		return err
	}
	plan, err := InspectSchema(ctx, t.db, t.config.SchemaName)
	if err != nil {
		return err
	}
	if len(plan.Pending) > 0 {
		return fmt.Errorf("postgres: run migrations first (current %d, required %d)", plan.Current, plan.Latest)
	}
	return verifyQueueTables(ctx, t.db, t.config.SchemaName)
}

const baselineDDL = `CREATE SCHEMA IF NOT EXISTS %[1]s;
CREATE TABLE IF NOT EXISTS %[1]s.messages (
    id BIGSERIAL PRIMARY KEY,
    uuid TEXT NOT NULL UNIQUE,
    topic TEXT NOT NULL,
    payload BYTEA NOT NULL,
    metadata JSONB DEFAULT '{}',
    created_at TIMESTAMPTZ DEFAULT NOW(),
    available_at TIMESTAMPTZ DEFAULT NOW(),
    locked_until TIMESTAMPTZ,
    retry_count INTEGER DEFAULT 0,
    status TEXT DEFAULT 'pending'
);

CREATE INDEX IF NOT EXISTS idx_messages_ready
    ON %[1]s.messages(topic, available_at, id)
    WHERE status = 'pending';

CREATE INDEX IF NOT EXISTS idx_messages_uuid ON %[1]s.messages(uuid);
CREATE INDEX IF NOT EXISTS idx_messages_locked_until ON %[1]s.messages(locked_until)
    WHERE locked_until IS NOT NULL;

CREATE TABLE IF NOT EXISTS %[1]s.dead_letter_queue (
    id BIGSERIAL PRIMARY KEY,
    uuid TEXT NOT NULL,
    original_topic TEXT NOT NULL,
    payload BYTEA NOT NULL,
    metadata JSONB DEFAULT '{}',
    error_message TEXT,
    failed_at TIMESTAMPTZ DEFAULT NOW(),
    retry_count INTEGER DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_dlq_topic ON %[1]s.dead_letter_queue(original_topic);
CREATE INDEX IF NOT EXISTS idx_dlq_failed_at ON %[1]s.dead_letter_queue(failed_at);

CREATE TABLE IF NOT EXISTS %[1]s.inbox (
  identity_hash BYTEA PRIMARY KEY,
  input_hash BYTEA NOT NULL,
  result BYTEA,
  created_at TIMESTAMPTZ NOT NULL DEFAULT statement_timestamp()
);
CREATE INDEX IF NOT EXISTS idx_inbox_created ON %[1]s.inbox(created_at);

CREATE TABLE IF NOT EXISTS %[1]s.activity (
  id BIGSERIAL PRIMARY KEY,
  at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  kind VARCHAR(32) NOT NULL,
  instance VARCHAR(256) NOT NULL,
  handler VARCHAR(256) NOT NULL,
  topic VARCHAR(256) NOT NULL,
  message_id VARCHAR(256) NOT NULL,
  correlation_id VARCHAR(256) NOT NULL,
  duration_ms DOUBLE PRECISION NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_activity_request ON %[1]s.activity(correlation_id,id);

CREATE TABLE IF NOT EXISTS %[1]s.schema_migrations (
  version INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  sha256 TEXT NOT NULL,
  applied_at TIMESTAMPTZ NOT NULL DEFAULT statement_timestamp()
);`

const interruptionDDL = `ALTER TABLE %[1]s.messages
 ADD COLUMN claim_generation BIGINT NOT NULL DEFAULT 0,
 ADD COLUMN interruptions BIGINT NOT NULL DEFAULT 0,
 ADD COLUMN consecutive_interruptions BIGINT NOT NULL DEFAULT 0,
 ADD COLUMN recent_interruptions TIMESTAMPTZ[] NOT NULL DEFAULT '{}',
 ADD COLUMN hold_requested BOOLEAN NOT NULL DEFAULT false,
 ADD COLUMN review_generation BIGINT NOT NULL DEFAULT 0;

CREATE INDEX idx_messages_interrupted
 ON %[1]s.messages(topic,id)
 WHERE interruptions > 0;`
