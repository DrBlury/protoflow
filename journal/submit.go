package journal

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/drblury/protoflow"
)

// Submit commits a command to SQL before returning. Reusing the same key in
// this scope returns the original operation and replay=true. A different
// JSON payload under an existing key returns ErrConflict. Validate business
// input before calling Submit. A successful return does not imply delivery.
func (j *Journal[C, S]) Submit(ctx context.Context, scope, key string, command C) (Operation, bool, error) {
	cid := protoflow.CorrelationIDFromContext(ctx)
	if !scopePattern.MatchString(scope) || !keyPattern.MatchString(key) || (cid != "" && !keyPattern.MatchString(cid)) {
		return Operation{}, false, ErrInvalid
	}
	payload, err := stableJSON(command)
	if err != nil {
		return Operation{}, false, fmt.Errorf("%w: cannot encode command", ErrInvalid)
	}
	hash := sha256.Sum256([]byte(key))
	digest := hex.EncodeToString(hash[:])
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return Operation{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = j.lockScope(ctx, tx, scope); err != nil {
		return Operation{}, false, err
	}
	row := tx.QueryRowContext(ctx, j.bind(`SELECT `+columns+`,payload FROM protoflow_commands
 WHERE topic=? AND scope=? AND key_hash=?`), j.cfg.Topic, scope, digest)
	var stored string
	op, err := scan(row, &stored)
	if err == nil {
		if !equivalent(stored, payload) {
			return Operation{}, false, ErrConflict
		}
		return op, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Operation{}, false, err
	}
	op, err = j.insert(ctx, tx, scope, digest, string(payload))
	if err != nil {
		return Operation{}, false, err
	}
	if err = tx.Commit(); err != nil {
		return Operation{}, false, err
	}
	j.signal()
	return op, false, nil
}

func (j *Journal[C, S]) lockScope(ctx context.Context, tx *sql.Tx, scope string) error {
	var initial S
	raw, err := stableJSON(initial)
	if err != nil {
		return fmt.Errorf("encode initial projection: %w", err)
	}
	// Acquire a write lock before reading either table, including on SQLite.
	// No network I/O or business code runs inside this admission transaction.
	_, err = tx.ExecContext(ctx, j.bind(`INSERT INTO protoflow_command_scopes(topic,scope,projection)
 VALUES(?,?,?) ON CONFLICT(topic,scope) DO UPDATE SET scope=excluded.scope`), j.cfg.Topic, scope, string(raw))
	return err
}

func (j *Journal[C, S]) insert(ctx context.Context, tx *sql.Tx, scope, digest, payload string) (Operation, error) {
	op := Operation{ID: protoflow.NewEventID(), Scope: scope, State: Pending,
		AcceptedAtMS: time.Now().UnixMilli(), CorrelationID: protoflow.CorrelationIDFromContext(ctx)}
	if op.CorrelationID == "" {
		op.CorrelationID = protoflow.NewEventID()
	}
	err := tx.QueryRowContext(ctx, j.bind(`UPDATE protoflow_command_scopes SET accepted=accepted+1
 WHERE topic=? AND scope=? RETURNING accepted`), j.cfg.Topic, scope).Scan(&op.Sequence)
	if err != nil {
		return Operation{}, err
	}
	_, err = tx.ExecContext(ctx, j.bind(`INSERT INTO protoflow_commands(topic,scope,position,id,key_hash,payload,correlation_id,retry_ms,accepted_ms)
 VALUES(?,?,?,?,?,?,?,?,?)`), j.cfg.Topic, scope, op.Sequence, op.ID, digest, payload, op.CorrelationID, op.AcceptedAtMS, op.AcceptedAtMS)
	return op, err
}

const columns = "id,scope,position,correlation_id,state,outcome,reason,attempts,accepted_ms,decided_ms"

type scanner interface{ Scan(...any) error }

func scan(row scanner, extra ...any) (Operation, error) {
	var op Operation
	args := []any{&op.ID, &op.Scope, &op.Sequence, &op.CorrelationID, &op.State, &op.Outcome, &op.Reason, &op.Attempts, &op.AcceptedAtMS, &op.DecidedAtMS}
	err := row.Scan(append(args, extra...)...)
	return op, err
}

// Lookup returns sql.ErrNoRows for an unknown operation.
func (j *Journal[C, S]) Lookup(ctx context.Context, id string) (Operation, error) {
	if !keyPattern.MatchString(id) {
		return Operation{}, ErrInvalid
	}
	return scan(j.db.QueryRowContext(ctx, j.bind(`SELECT `+columns+` FROM protoflow_commands WHERE topic=? AND id=?`), j.cfg.Topic, id))
}

// Snapshot returns sql.ErrNoRows until the first command is accepted.
func (j *Journal[C, S]) Snapshot(ctx context.Context, scope string) (Snapshot[S], error) {
	if !scopePattern.MatchString(scope) {
		return Snapshot[S]{}, ErrInvalid
	}
	var s Snapshot[S]
	var raw string
	err := j.db.QueryRowContext(ctx, j.bind(`SELECT accepted,processed,projection FROM protoflow_command_scopes
 WHERE topic=? AND scope=?`), j.cfg.Topic, scope).Scan(&s.Accepted, &s.Processed, &raw)
	if err != nil {
		return Snapshot[S]{}, err
	}
	if err = json.Unmarshal([]byte(raw), &s.Data); err != nil {
		return Snapshot[S]{}, err
	}
	return s, nil
}

// History returns up to limit decisions and pending commands in acceptance
// order after a sequence cursor. An empty scope returns an empty page.
func (j *Journal[C, S]) History(ctx context.Context, scope string, after int64, limit int) ([]Operation, error) {
	if !scopePattern.MatchString(scope) {
		return nil, ErrInvalid
	}
	if after < 0 || limit < 1 || limit > 100 {
		return nil, errors.New("use a non-negative cursor and a limit between 1 and 100")
	}
	rows, err := j.db.QueryContext(ctx, j.bind(`SELECT `+columns+` FROM protoflow_commands WHERE topic=? AND scope=? AND position>? ORDER BY position LIMIT ?`), j.cfg.Topic, scope, after, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	page := make([]Operation, 0, limit)
	for rows.Next() {
		op, err := scan(rows)
		if err != nil {
			return nil, err
		}
		page = append(page, op)
	}
	return page, rows.Err()
}

// Reject non-round-tripping values before admitting a head command that
// the worker could never match. In particular, decoding JSON through any
// can silently round integers above 2^53.
func stableJSON[T any](value T) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var roundTrip T
	if err = json.Unmarshal(raw, &roundTrip); err != nil {
		return nil, err
	}
	check, err := json.Marshal(roundTrip)
	if err != nil {
		return nil, err
	}
	if !equivalent(string(raw), check) {
		return nil, errors.New("value changes during a typed JSON round trip")
	}
	return raw, nil
}

// Go field declaration order can change during a rolling upgrade. Compare
// object members without erasing array order or rounding large numbers.
func equivalent(stored string, encoded []byte) bool {
	if stored == string(encoded) {
		return true
	}
	read := func(raw []byte) (any, bool) {
		if !json.Valid(raw) {
			return nil, false
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var value any
		err := decoder.Decode(&value)
		return value, err == nil
	}
	a, ok := read([]byte(stored))
	b, valid := read(encoded)
	return ok && valid && reflect.DeepEqual(a, b)
}
