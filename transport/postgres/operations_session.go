package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// StoreOperatorSession stores a digest of a random browser handle, bound to
// this exact service and authorization policy. An empty subject denotes a
// one-use login challenge. Reap expired entries in bounded batches.
func (t *Transport) StoreOperatorSession(ctx context.Context, digest, scope [32]byte, subject string, memberships []string, expires time.Time) error {
	if memberships == nil {
		memberships = []string{}
	}
	// #nosec G201 -- newTransport validates the schema. All fields are bound.
	stmt := fmt.Sprintf(`WITH expired AS (
  DELETE FROM %[1]s.operations_sessions WHERE digest IN (
   SELECT digest FROM %[1]s.operations_sessions WHERE expires_at <= clock_timestamp()
   ORDER BY expires_at LIMIT 128 FOR UPDATE SKIP LOCKED
  )
 )
 INSERT INTO %[1]s.operations_sessions(digest,scope,subject,memberships,expires_at)
 VALUES($1,$2,$3,$4,$5) RETURNING 1`, t.config.SchemaName)
	var stored int
	return t.db.QueryRowContext(ctx, stmt, digest[:], scope[:], subject, pq.Array(memberships), expires).Scan(&stored)
}

// ConsumeOperatorChallenge binds the corresponding login attempt to exactly
// one callback, even when two API replicas receive it at the same time.
func (t *Transport) ConsumeOperatorChallenge(ctx context.Context, digest, scope [32]byte) error {
	// #nosec G201 -- newTransport validates the schema. All fields are bound.
	stmt := fmt.Sprintf(`DELETE FROM %s.operations_sessions
 WHERE digest=$1 AND scope=$2 AND subject='' AND expires_at>clock_timestamp() RETURNING 1`, t.config.SchemaName)
	var consumed int
	return t.db.QueryRowContext(ctx, stmt, digest[:], scope[:]).Scan(&consumed)
}

// OperatorSession never returns a pending challenge or expired credentials.
func (t *Transport) OperatorSession(ctx context.Context, digest, scope [32]byte) (string, []string, time.Time, error) {
	// #nosec G201 -- newTransport validates the schema. All fields are bound.
	stmt := fmt.Sprintf(`SELECT subject,memberships,expires_at FROM %s.operations_sessions
 WHERE digest=$1 AND scope=$2 AND subject<>'' AND expires_at>clock_timestamp()`, t.config.SchemaName)
	var subject string
	var groups []string
	var expires time.Time
	err := t.db.QueryRowContext(ctx, stmt, digest[:], scope[:]).Scan(&subject, pq.Array(&groups), &expires)
	return subject, groups, expires, err
}

// RevokeOperatorSession removes the handle for all API replicas.
func (t *Transport) RevokeOperatorSession(ctx context.Context, digest, scope [32]byte) error {
	// #nosec G201 -- newTransport validates the schema. All fields are bound.
	stmt := fmt.Sprintf(`DELETE FROM %s.operations_sessions
 WHERE digest=$1 AND scope=$2 AND subject<>''`, t.config.SchemaName)
	_, err := t.db.ExecContext(ctx, stmt, digest[:], scope[:])
	return err
}
