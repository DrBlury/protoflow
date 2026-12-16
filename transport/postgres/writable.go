package postgres

import (
	"context"
	"database/sql"
	"errors"
)

// ErrReadOnly identifies a connection in recovery or configured to default
// to read-only work. Retry on a writable endpoint with the original identity.
var ErrReadOnly = errors.New("postgres: a writable primary is required")

// CheckWritable checks one PostgreSQL connection. Use a short deadline on
// readiness probes. A probe cannot promise a later commit or check grants.
// The transaction check below also evaluates the session default because
// a driver can explicitly begin READ WRITE on a read-only-by-default role.
func CheckWritable(ctx context.Context, conn SQL) error {
	var writable bool
	const check = `SELECT NOT pg_catalog.pg_is_in_recovery()
   AND pg_catalog.current_setting('transaction_read_only') = 'off'
   AND pg_catalog.current_setting('default_transaction_read_only') = 'off'`
	if err := conn.QueryRowContext(ctx, check).Scan(&writable); err != nil {
		return err
	}
	if !writable {
		return ErrReadOnly
	}
	return nil
}

// BeginWrite starts a PostgreSQL transaction and checks its own connection
// before any callback, DDL, or write can run. The caller must commit or roll
// back a successful result. A connection error can still occur during commit.
func BeginWrite(ctx context.Context, db *sql.DB, isolation sql.IsolationLevel) (*sql.Tx, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: isolation})
	if err != nil {
		return nil, err
	}
	if err = CheckWritable(ctx, tx); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

// CheckWritable checks a connection from the queue pool.
func (t *Transport) CheckWritable(ctx context.Context) error { return CheckWritable(ctx, t.db) }
