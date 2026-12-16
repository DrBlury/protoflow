package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/drblury/protoflow/transport/postgres"
)

// Decision distinguishes a permanent business rejection from a transient
// processing error. Set exactly one field. Both fields are client-visible.
type Decision struct {
	Outcome   string
	Rejection string
}

// Consume verifies a broker delivery against its SQL admission record and
// applies the next transition under a scope lock. Redelivery of an already
// decided command returns the saved result without invoking decide.
//
// decide must be quick, deterministic and free of external effects. It may
// run again after a rollback. A returned error retries the command. A
// rejection advances the cursor without persisting any state mutations.
func (j *Journal[C, S]) Consume(ctx context.Context, m Message[C], decide func(*S, C) (Decision, error)) (Operation, error) {
	if decide == nil {
		return Operation{}, errors.New("missing command handler")
	}
	if !keyPattern.MatchString(m.ID) || !scopePattern.MatchString(m.Scope) || m.Sequence <= 0 {
		return Operation{}, ErrMismatch
	}
	if j.cfg.PostgresTransactions {
		tx, ok := postgres.Tx(ctx)
		if !ok {
			return Operation{}, errors.New("journal: consume requires a PostgreSQL handler transaction")
		}
		return j.consume(ctx, tx, m, decide)
	}
	tx, err := beginWrite(ctx, j.db, j.cfg.Dialect)
	if err != nil {
		return Operation{}, err
	}
	defer func() { _ = tx.Rollback() }()
	op, err := j.consume(ctx, tx, m, decide)
	if err != nil {
		return Operation{}, err
	}
	if err = tx.Commit(); err != nil {
		return Operation{}, err
	}
	j.signal()
	return op, nil
}

func (j *Journal[C, S]) consume(ctx context.Context, tx postgres.SQL, m Message[C], decide func(*S, C) (Decision, error)) (Operation, error) {
	var cursor int64
	var data string
	// Match admission's lock order. An unknown delivery cannot create a scope.
	err := tx.QueryRowContext(ctx, j.bind(`UPDATE protoflow_command_scopes SET processed=processed
 WHERE topic=? AND scope=? RETURNING processed,projection`), j.cfg.Topic, m.Scope).Scan(&cursor, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return Operation{}, ErrMismatch
	}
	if err != nil {
		return Operation{}, err
	}
	op, err := j.verify(ctx, tx, &m)
	if err != nil {
		return Operation{}, err
	}
	if op.State != Pending {
		return op, nil
	}
	if op.Sequence != cursor+1 {
		return Operation{}, ErrOutOfOrder
	}
	data, err = transition(data, m.Command, decide, &op)
	if err != nil {
		return Operation{}, err
	}
	op.DecidedAtMS = time.Now().UnixMilli()
	if err = j.save(ctx, tx, op, data); err != nil {
		return Operation{}, err
	}
	return op, nil
}

func (j *Journal[C, S]) verify(ctx context.Context, tx postgres.SQL, m *Message[C]) (Operation, error) {
	var stored string
	row := tx.QueryRowContext(ctx, j.bind(`SELECT `+columns+`,payload FROM protoflow_commands
 WHERE topic=? AND id=?`), j.cfg.Topic, m.ID)
	op, err := scan(row, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return Operation{}, ErrMismatch
	}
	if err != nil {
		return Operation{}, err
	}
	body, err := json.Marshal(m.Command)
	if err != nil || op.Scope != m.Scope || op.Sequence != m.Sequence || !equivalent(stored, body) {
		return Operation{}, ErrMismatch
	}
	// Never hand caller-only fields, maps or pointers to a transition.
	var command C
	if err := json.Unmarshal([]byte(stored), &command); err != nil {
		return Operation{}, err
	}
	m.Command = command
	return op, nil
}

func transition[C, S any](data string, command C, decide func(*S, C) (Decision, error), op *Operation) (string, error) {
	var state S
	decoder := json.NewDecoder(strings.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return "", fmt.Errorf("read projection: %w", err)
	}
	decision, err := decide(&state, command)
	if err != nil {
		return "", err
	}
	if (decision.Outcome == "") == (decision.Rejection == "") {
		return "", errors.New("set exactly one of outcome and rejection")
	}
	if decision.Rejection != "" {
		op.State, op.Reason = Rejected, decision.Rejection
		return data, nil
	}
	raw, err := stableJSON(state)
	if err != nil {
		return "", fmt.Errorf("encode projection: %w", err)
	}
	op.State, op.Outcome = Applied, decision.Outcome
	return string(raw), nil
}

func (j *Journal[C, S]) save(ctx context.Context, tx postgres.SQL, op Operation, data string) error {
	var saved int
	err := tx.QueryRowContext(ctx, j.bind(`UPDATE protoflow_command_scopes SET processed=?, projection=?
 WHERE topic=? AND scope=? RETURNING 1`), op.Sequence, data, j.cfg.Topic, op.Scope).Scan(&saved)
	if err != nil {
		return err
	}
	return tx.QueryRowContext(ctx, j.bind(`UPDATE protoflow_commands SET state=?, outcome=?, reason=?,decided_ms=?
 WHERE topic=? AND id=? RETURNING 1`), op.State, op.Outcome, op.Reason, op.DecidedAtMS, j.cfg.Topic, op.ID).Scan(&saved)
}
