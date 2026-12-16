package postgres

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
)

// Only the validated transport schema is substituted. IDs, topics, input
// names and payloads are always bound parameters.
func (f *Workflows) stmt(query string) string {
	return strings.ReplaceAll(query, "{schema}", f.inbox.queue.config.SchemaName)
}

func (f *Workflows) find(ctx context.Context, tx SQL, key string, wake, lock bool) (*workflowRow, error) {
	query := `SELECT workflow_id,kind,state,definition,revision,due_at,period_us,fired,output_topic,
   expiry_topic,payload,expected,parts,coalesce(wake_id,'') FROM {schema}.workflows WHERE scope=$1 AND `
	if wake {
		query += "wake_id=$2"
	} else {
		query += "workflow_id=$2"
	}
	if lock {
		query += " FOR UPDATE"
	}
	var parts []byte
	var micros int64
	r := &workflowRow{}
	err := tx.QueryRowContext(ctx, f.stmt(query), f.scope, key).Scan(&r.ID, &r.Kind, &r.State, &r.def, &r.Revision, &r.DueAt,
		&micros, &r.Fired, &r.topic, &r.expiry, &r.payload, pq.Array(&r.expected), &parts, &r.wake)
	if err != nil {
		return nil, err
	}
	r.DueAt = r.DueAt.UTC()
	r.Every = time.Duration(micros) * time.Microsecond
	if err = json.Unmarshal(parts, &r.parts); err != nil || r.parts == nil || micros < 0 || micros > int64(366*24*time.Hour/time.Microsecond) {
		return nil, errors.New("postgres: invalid stored workflow state")
	}
	return r, nil
}

func (f *Workflows) create(ctx context.Context, tx SQL, r *workflowRow) (WorkflowStatus, error) {
	q := f.stmt(`INSERT INTO {schema}.workflows(scope,workflow_id,kind,state,definition,revision,due_at,
   period_us,output_topic,expiry_topic,payload,expected,wake_id)
   VALUES($1,$2,$3,'active',$4,1,$5,$6,$7,$8,$9,$10,$11)
   ON CONFLICT(scope,workflow_id) DO NOTHING RETURNING revision`)
	r.wake = newWakeID()
	var stored int64
	err := tx.QueryRowContext(ctx, q, f.scope, r.ID, r.Kind, r.def, r.DueAt, r.Every.Microseconds(), r.topic, r.expiry, r.payload, pq.Array(r.expected), r.wake).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		existing, getErr := f.find(ctx, tx, r.ID, false, false)
		if getErr != nil {
			return WorkflowStatus{}, getErr
		}
		if !bytes.Equal(existing.def, r.def) {
			return WorkflowStatus{}, ErrWorkflowConflict
		}
		return existing.status(), nil
	}
	if err != nil {
		return WorkflowStatus{}, err
	}
	if err = f.arm(ctx, tx, r); err != nil {
		return WorkflowStatus{}, err
	}
	return r.status(), nil
}

func newWakeID() string { return "pfw1_" + rand.Text() }

// Only the unguessable wake ID links a delayed, payload-free marker to
// its locked row. The business payload stays out of the clock queue.
func (f *Workflows) arm(ctx context.Context, tx SQL, r *workflowRow) error {
	q := f.stmt(`INSERT INTO {schema}.messages(uuid,topic,payload,metadata,available_at)
   VALUES($1,$2,$3,'{}',$4) RETURNING id`)
	var id int64
	return tx.QueryRowContext(ctx, q, r.wake, clockPrefix+f.scope, []byte("{}"), r.DueAt).Scan(&id)
}

// A running, held or dead-lettered marker may outlive cancellation. Its
// identity no longer matches an active row, so delivery is a harmless no-op.
func (f *Workflows) disarm(ctx context.Context, tx SQL, r *workflowRow) error {
	q := f.stmt(`DELETE FROM {schema}.messages WHERE uuid=$1 AND topic=$2 AND status='pending'
   AND locked_until IS NULL AND NOT hold_requested AND interruptions=0 AND retry_count=0`)
	_, err := tx.ExecContext(ctx, q, r.wake, clockPrefix+f.scope)
	return err
}

func (f *Workflows) save(ctx context.Context, tx SQL, r *workflowRow) error {
	parts, err := json.Marshal(r.parts)
	if err != nil {
		return err
	}
	q := f.stmt(`UPDATE {schema}.workflows SET revision=revision+1,state=$4,due_at=$5,
    period_us=$6,fired=$7,parts=$8,wake_id=nullif($9,''),updated_at=clock_timestamp()
    WHERE scope=$1 AND workflow_id=$2 AND revision=$3 RETURNING revision`)
	prior := r.Revision
	if err = tx.QueryRowContext(ctx, q, f.scope, r.ID, prior, r.State, r.DueAt, r.Every.Microseconds(), r.Fired, string(parts), r.wake).Scan(&r.Revision); err != nil {
		return fmt.Errorf("postgres: save workflow: %w", err)
	}
	if r.Revision != prior+1 {
		return errors.New("postgres: invalid workflow revision")
	}
	return nil
}

// Sample the clock only after acquiring the row lock, including after a
// wait for another transaction. Transaction timestamps can be stale.
func dbTime(ctx context.Context, tx SQL) (time.Time, error) {
	var now time.Time
	err := tx.QueryRowContext(ctx, "SELECT pg_catalog.clock_timestamp()").Scan(&now)
	return now.UTC(), err
}

func (f *Workflows) change(ctx context.Context, id string, action func(context.Context, SQL, *workflowRow) error) (WorkflowStatus, error) {
	return f.transaction(ctx, id, func(ctx context.Context, tx SQL) (WorkflowStatus, error) {
		r, err := f.find(ctx, tx, id, false, true)
		if errors.Is(err, sql.ErrNoRows) {
			return WorkflowStatus{}, ErrWorkflowMissing
		}
		if err != nil {
			return WorkflowStatus{}, err
		}
		if err = action(ctx, tx, r); err != nil {
			return WorkflowStatus{}, err
		}
		return r.status(), nil
	})
}

// Cancel fences the reviewed revision. A firing that already committed
// remains a normal delivery. A stale cancellation cannot consume a new tick.
func (f *Workflows) Cancel(ctx context.Context, id string, revision int64) (WorkflowStatus, error) {
	return f.change(ctx, id, func(ctx context.Context, tx SQL, r *workflowRow) error {
		if r.State != "active" || r.Revision != revision {
			return ErrWorkflowStale
		}
		if err := f.disarm(ctx, tx, r); err != nil {
			return err
		}
		r.State = "cancelled"
		r.wake = ""
		return f.save(ctx, tx, r)
	})
}

// Reschedule moves a timer or join deadline. A join cannot repeat.
// Changes race the clock under one lock and require the current revision.
func (f *Workflows) Reschedule(ctx context.Context, id string, revision int64, due time.Time, every time.Duration) (WorkflowStatus, error) {
	at, err := checkDue(due, every)
	if err != nil {
		return WorkflowStatus{}, err
	}
	return f.change(ctx, id, func(ctx context.Context, tx SQL, r *workflowRow) error {
		if r.State != "active" || r.Revision != revision {
			return ErrWorkflowStale
		}
		if r.Kind == "join" && every != 0 {
			return errors.New("postgres: join deadlines cannot repeat")
		}
		if err := f.disarm(ctx, tx, r); err != nil {
			return err
		}
		r.DueAt = at
		r.Every = every
		r.wake = newWakeID()
		if err := f.arm(ctx, tx, r); err != nil {
			return err
		}
		return f.save(ctx, tx, r)
	})
}
