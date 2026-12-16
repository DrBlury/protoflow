package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// Audit rows and the queue share the same durability boundary. Session
// entries contain opaque handles hashed before insertion, never OAuth tokens.
const operationsDDL = `
 CREATE TABLE IF NOT EXISTS %[1]s.operations_audit (
  id BIGSERIAL PRIMARY KEY,
  at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
  service VARCHAR(128) NOT NULL,
  issuer VARCHAR(1024) NOT NULL,
  actor VARCHAR(255) NOT NULL,
  action VARCHAR(16) NOT NULL,
  topic VARCHAR(256) NOT NULL,
  queue_id BIGINT NOT NULL CHECK (queue_id > 0),
  revision VARCHAR(64) NOT NULL,
  reason VARCHAR(32) NOT NULL,
  result VARCHAR(32) NOT NULL
 );
 CREATE INDEX IF NOT EXISTS idx_operations_audit_service ON %[1]s.operations_audit(service,topic,id);
 CREATE TABLE IF NOT EXISTS %[1]s.operations_sessions (
  digest BYTEA PRIMARY KEY CHECK (octet_length(digest)=32),
  scope BYTEA NOT NULL CHECK (octet_length(scope)=32),
  subject VARCHAR(255) NOT NULL,
  memberships TEXT[] NOT NULL,
  expires_at TIMESTAMPTZ NOT NULL
 );
 CREATE INDEX IF NOT EXISTS idx_operations_sessions_expiry ON %[1]s.operations_sessions(expires_at);
`

// OperationAudit describes one authenticated decision. The HTTP layer supplies
// identifiers from the authenticated identity and the subscribed topic set.
// Reason is a predefined code. Never use payloads, free text or access keys.
type OperationAudit struct {
	Service  string `json:"service"`
	Issuer   string `json:"issuer"`
	Actor    string `json:"actor"`
	Action   string `json:"action"`
	Topic    string `json:"topic"`
	QueueID  int64  `json:"queue_id,string"`
	Revision string `json:"revision"`
	Reason   string `json:"reason"`
}

// RecordedOperation is one immutable-by-API audit record.
type RecordedOperation struct {
	OperationAudit
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
	Result string    `json:"result"`
}

// RecordAudit requires a transaction for successful actions. Callers must
// abort that transaction if the insert fails or a trigger skips the row.
// A nil tx permits recording a rejected request after rolling back.
func (t *Transport) RecordAudit(ctx context.Context, tx *sql.Tx, a OperationAudit, result string) error {
	var q SQL = t.db
	if tx != nil {
		q = tx
	} else {
		switch result {
		case "denied", "gone", "conflict", "stale", "invalid", "unconfirmed":
		default:
			return errors.New("postgres: successful actions require a transaction")
		}
	}
	// #nosec G201 -- newTransport validates the schema. All fields are bound.
	stmt := fmt.Sprintf(`INSERT INTO %s.operations_audit
  (service,issuer,actor,action,topic,queue_id,revision,reason,result)
  VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`, t.config.SchemaName)
	var id int64
	if err := q.QueryRowContext(ctx, stmt, a.Service, a.Issuer, a.Actor, a.Action, a.Topic, a.QueueID, a.Revision, a.Reason, result).Scan(&id); err != nil {
		return errors.New("postgres: cannot record operation")
	}
	return nil
}

// OperationsAudit returns a page of actions filtered by service and the
// caller's exact topics. Supply the previous page's last ID as before.
func (t *Transport) OperationsAudit(ctx context.Context, service string, topics []string, before int64, limit int) ([]RecordedOperation, error) {
	if before < 0 || limit < 1 || limit > 100 {
		return nil, errors.New("postgres: invalid audit page")
	}
	entries := make([]RecordedOperation, 0, limit)
	if service == "" || len(topics) == 0 {
		return entries, nil
	}
	// #nosec G201 -- newTransport validates the schema. All fields are bound.
	stmt := fmt.Sprintf(`SELECT id,at,service,issuer,actor,action,topic,queue_id,revision,reason,result
 FROM %s.operations_audit WHERE service=$1 AND topic=ANY($2) AND ($3::BIGINT=0 OR id<$3)
 ORDER BY id DESC LIMIT $4`, t.config.SchemaName)
	rows, err := t.db.QueryContext(ctx, stmt, service, pq.Array(topics), before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a RecordedOperation
		if err := rows.Scan(&a.ID, &a.At, &a.Service, &a.Issuer, &a.Actor, &a.Action, &a.Topic, &a.QueueID, &a.Revision, &a.Reason, &a.Result); err != nil {
			return nil, err
		}
		a.At = a.At.UTC()
		entries = append(entries, a)
	}
	return entries, rows.Err()
}
