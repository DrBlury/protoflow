package postgres

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/ThreeDotsLabs/watermill/message"
)

// Arrive supplies a JSON value for one input. Repeated inputs are compared
// after compacting JSON whitespace. A conflicting value is never substituted.
// After expiry or cancellation, a missing part stays missing.
func (f *Workflows) Arrive(ctx context.Context, id, part string, value json.RawMessage) (WorkflowStatus, error) {
	var compact bytes.Buffer
	if len(value) > 64<<10 || !utf8.Valid(value) || json.Compact(&compact, value) != nil {
		return WorkflowStatus{}, errors.New("postgres: use one JSON value of at most 64 KiB per join input")
	}
	return f.change(ctx, id, func(ctx context.Context, tx SQL, r *workflowRow) error {
		if r.Kind != "join" || !slices.Contains(r.expected, part) {
			return errors.New("postgres: unknown join input")
		}
		if prev, ok := r.parts[part]; ok && !bytes.Equal(prev, compact.Bytes()) {
			return ErrWorkflowConflict
		}
		if r.State != "active" {
			return nil
		}
		now, err := dbTime(ctx, tx)
		if err != nil {
			return err
		}
		if !now.Before(r.DueAt) {
			return f.finishJoin(ctx, tx, r, "expired")
		}
		if _, ok := r.parts[part]; ok {
			return nil
		}
		r.parts[part] = compact.Bytes()
		if len(r.parts) == len(r.expected) {
			return f.finishJoin(ctx, tx, r, "completed")
		}
		return f.save(ctx, tx, r)
	})
}

func (f *Workflows) finishJoin(ctx context.Context, tx SQL, r *workflowRow, state string) error {
	if err := f.disarm(ctx, tx, r); err != nil {
		return err
	}
	r.State = state
	out := JoinResult{ID: r.ID, State: state, Deadline: r.DueAt, Parts: map[string]json.RawMessage{}, Missing: []string{}}
	for _, part := range r.expected {
		if value, ok := r.parts[part]; ok {
			out.Parts[part] = value
		} else {
			out.Missing = append(out.Missing, part)
		}
	}
	data, err := json.Marshal(out)
	if err != nil {
		return err
	}
	topic := r.topic
	if state == "expired" {
		topic = r.expiry
	}
	if err = f.emit(ctx, r, topic, data); err != nil {
		return err
	}
	r.wake = ""
	return f.save(ctx, tx, r)
}

func (f *Workflows) emit(ctx context.Context, r *workflowRow, topic string, value []byte) error {
	r.Fired++
	m := message.NewMessage("pfout1_"+r.wake, value)
	m.Metadata.Set("pf_workflow_scope", f.scope)
	m.Metadata.Set("pf_workflow_id", r.ID)
	m.Metadata.Set("pf_workflow_tick", strconv.FormatInt(r.Fired, 10))
	m.Metadata.Set("pf_workflow_due", r.DueAt.Format(time.RFC3339Nano))
	return f.publish(ctx, topic, m)
}

func (f *Workflows) tick(m *message.Message) ([]*message.Message, error) {
	ctx := m.Context()
	tx, ok := Tx(ctx)
	if !ok {
		return nil, errors.New("postgres: clock delivery requires an inbox transaction")
	}
	r, err := f.find(ctx, tx, m.UUID, true, true)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if r.State != "active" || r.wake != m.UUID {
		return nil, errors.New("postgres: inconsistent workflow marker")
	}
	now, err := dbTime(ctx, tx)
	if err != nil {
		return nil, err
	}
	if now.Before(r.DueAt) {
		// The writer's clock moved backwards after the claim. Re-arm at the
		// original deadline with a fresh identity instead of firing early.
		r.wake = newWakeID()
		if err = f.arm(ctx, tx, r); err != nil {
			return nil, err
		}
		return nil, f.save(ctx, tx, r)
	}
	if r.Kind == "join" {
		return nil, f.finishJoin(ctx, tx, r, "expired")
	}
	return nil, f.fireTimer(ctx, tx, r, now)
}

func (f *Workflows) fireTimer(ctx context.Context, tx SQL, r *workflowRow, now time.Time) error {
	if err := f.emit(ctx, r, r.topic, r.payload); err != nil {
		return err
	}
	if r.Every == 0 {
		r.State = "completed"
		r.wake = ""
	} else {
		// Fixed rate, skipping every missed occurrence. Next is strictly after
		// the database time observed under the lock, not relative to the pod.
		r.DueAt = now.Add(r.Every - now.Sub(r.DueAt)%r.Every)
		r.wake = newWakeID()
		if err := f.arm(ctx, tx, r); err != nil {
			return err
		}
	}
	return f.save(ctx, tx, r)
}
