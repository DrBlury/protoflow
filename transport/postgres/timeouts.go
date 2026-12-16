package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// TransactionTimeouts bounds one SQL statement (including lock waits) and
// one idle period in an open transaction. A stopped node cannot run client
// cancellation, so both clocks must run on PostgreSQL. These are not limits
// on total callback duration. Zero selects 15 seconds for each setting.
// A stricter limit already set by the database is never relaxed.
type TransactionTimeouts struct {
	Statement time.Duration
	Idle      time.Duration
}

const defaultTimeout = 15 * time.Second

// Validate accepts zero or whole milliseconds through one day.
func (limits TransactionTimeouts) Validate() error {
	for _, d := range []time.Duration{limits.Statement, limits.Idle} {
		if d < 0 || d > 24*time.Hour || d%time.Millisecond != 0 {
			return errors.New("postgres: use zero (15s) or whole milliseconds from 1ms to 24h for transaction timeouts")
		}
	}
	return nil
}

// BeginWrite additionally bounds locks held by an abandoned transaction.
// Transaction-local settings revert on commit or rollback and never change
// the database, role, or the next user of a pooled session.
func (limits TransactionTimeouts) BeginWrite(ctx context.Context, db *sql.DB, isolation sql.IsolationLevel) (*sql.Tx, error) {
	if err := limits.Validate(); err != nil {
		return nil, err
	}
	tx, err := BeginWrite(ctx, db, isolation)
	if err != nil {
		return nil, err
	}
	if err = limits.apply(ctx, tx); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func (limits TransactionTimeouts) apply(ctx context.Context, tx *sql.Tx) error {
	milliseconds := func(d time.Duration) int64 {
		if d == 0 {
			return defaultTimeout.Milliseconds()
		}
		return d.Milliseconds()
	}
	// PostgreSQL reports durations in units such as ms, s or min. Compare
	// intervals instead of parsing those strings in the application. A zero
	// setting means unlimited. Use a single round trip for both settings.
	const bound = `SELECT
 CASE WHEN pg_catalog.current_setting('statement_timeout')::interval
           NOT BETWEEN interval '1 millisecond' AND $1::int * interval '1 millisecond'
      THEN pg_catalog.set_config('statement_timeout', $1::int::text, true) END,
 CASE WHEN pg_catalog.current_setting('idle_in_transaction_session_timeout')::interval
           NOT BETWEEN interval '1 millisecond' AND $2::int * interval '1 millisecond'
      THEN pg_catalog.set_config('idle_in_transaction_session_timeout', $2::int::text, true) END`
	_, err := tx.ExecContext(ctx, bound, milliseconds(limits.Statement), milliseconds(limits.Idle))
	return err
}
