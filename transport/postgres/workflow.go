package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
)

const workflowDDL = `CREATE TABLE IF NOT EXISTS %[1]s.workflows (
 scope text NOT NULL,
 workflow_id text NOT NULL,
 kind text NOT NULL CHECK (kind IN ('timer','join')),
 state text NOT NULL CHECK (state IN ('active','completed','expired','cancelled')),
 definition bytea NOT NULL,
 revision bigint NOT NULL CHECK (revision>0),
 due_at timestamptz NOT NULL,
 period_us bigint NOT NULL DEFAULT 0 CHECK(period_us>=0),
 fired bigint NOT NULL DEFAULT 0,
 output_topic text NOT NULL,
 expiry_topic text NOT NULL,
 payload bytea NOT NULL,
 expected text[] NOT NULL,
 parts jsonb NOT NULL DEFAULT '{}',
 wake_id text UNIQUE,
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(scope,workflow_id)
);
CREATE INDEX IF NOT EXISTS idx_workflows_active ON %[1]s.workflows(scope,due_at) WHERE state='active';`

const clockPrefix = "pf.clock."

var (
	ErrWorkflowMissing  = errors.New("postgres: workflow not found")
	ErrWorkflowStale    = errors.New("postgres: workflow is no longer active at this revision")
	ErrWorkflowConflict = errors.New("postgres: workflow identity reused with different input")
	workflowID          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,159}$`)
)

// Workflows uses the same inbox, transaction and queue as the worker.
// Construct it with Service.RegisterWorkflows before starting the service.
// Calls in a handler or PostgresRequest join that transaction. Standalone
// calls commit their own transaction.
type Workflows struct {
	inbox   *Inbox
	scope   string
	publish func(context.Context, string, ...*message.Message) error
}

// Timer emits Payload on Topic once at DueAt, or repeatedly at a fixed
// interval. If the worker was down, one firing covers all missed intervals.
type Timer struct {
	ID      string
	Topic   string
	Payload []byte
	DueAt   time.Time
	Every   time.Duration
}

// JoinPlan waits for one JSON value per named input. The first deadline or
// completion commits exactly one JoinResult to its corresponding topic.
type JoinPlan struct {
	ID         string
	Inputs     []string
	Deadline   time.Time
	OnComplete string
	OnExpire   string
}

// JoinResult includes only the parts that committed before the deadline.
// Missing is sorted, and empty on completion.
type JoinResult struct {
	ID       string                     `json:"id"`
	State    string                     `json:"state"`
	Deadline time.Time                  `json:"deadline"`
	Parts    map[string]json.RawMessage `json:"parts"`
	Missing  []string                   `json:"missing"`
}

// WorkflowStatus deliberately excludes input and output payloads.
type WorkflowStatus struct {
	ID       string        `json:"id"`
	Kind     string        `json:"kind"`
	State    string        `json:"state"`
	Revision int64         `json:"revision"`
	DueAt    time.Time     `json:"dueAt"`
	Every    time.Duration `json:"intervalNs,omitempty"`
	Fired    int64         `json:"fired"`
	Received []string      `json:"received,omitempty"`
	Missing  []string      `json:"missing,omitempty"`
}

type workflowRow struct {
	WorkflowStatus
	def                 []byte
	wake, topic, expiry string
	payload             []byte
	expected            []string
	parts               map[string][]byte
}

func (r *workflowRow) status() WorkflowStatus {
	s := r.WorkflowStatus
	for _, part := range r.expected {
		if _, ok := r.parts[part]; ok {
			s.Received = append(s.Received, part)
		} else {
			s.Missing = append(s.Missing, part)
		}
	}
	return s
}

// ClockTopic returns the private, delayed input to monitor for a scope.
// Only the clock handler may consume it. Never publish to it.
func ClockTopic(scope string) (string, error) {
	if !subscriptionPattern.MatchString(scope) || scope == "pfsub" {
		return "", errors.New("postgres: use a lowercase workflow scope of 1–63 letters, digits, hyphens or underscores, starting with a letter. The name pfsub is reserved")
	}
	return clockPrefix + scope, nil
}

// IsClockTopic reports whether an address is reserved for scheduling.
func IsClockTopic(topic string) bool { return strings.HasPrefix(topic, clockPrefix) }

// Workflows binds a clock to a transactional publisher. The service runtime
// registers the returned handler on ClockTopic. Application code should use
// Service.RegisterWorkflows instead.
func (i *Inbox) Workflows(scope string, publish func(context.Context, string, ...*message.Message) error) (*Workflows, message.HandlerFunc, error) {
	if i == nil || publish == nil {
		return nil, nil, errors.New("postgres: workflows require a transactional publisher")
	}
	if _, err := ClockTopic(scope); err != nil {
		return nil, nil, err
	}
	f := &Workflows{inbox: i, scope: scope, publish: publish}
	return f, f.tick, nil
}

func checkDue(at time.Time, every time.Duration) (time.Time, error) {
	if at.Year() < 1970 || at.Year() > 2199 || every != 0 && (every < time.Second || every > 366*24*time.Hour || every%time.Microsecond != 0) {
		return time.Time{}, errors.New("postgres: use a 1970–2199 deadline and a whole-microsecond interval of 1 second to 366 days, or zero to fire once")
	}
	// PostgreSQL timestamps are precise to microseconds. Never round early.
	return at.UTC().Add(time.Microsecond - time.Nanosecond).Truncate(time.Microsecond), nil
}

func validOutput(topic string) bool {
	return len(topic) <= 255 && sourcePattern.MatchString(topic) && !IsClockTopic(topic) && !strings.Contains(topic+".", subscriptionSegment)
}

func newWorkflow(id, kind, topic string, at time.Time) *workflowRow {
	return &workflowRow{WorkflowStatus: WorkflowStatus{ID: id, Kind: kind, State: "active", DueAt: at, Revision: 1}, topic: topic, expected: []string{}, parts: map[string][]byte{}, payload: []byte{}}
}

// Schedule is idempotent on a stable ID and original timer definition.
// An identical retry observes the latest state, including cancellation.
func (f *Workflows) Schedule(ctx context.Context, spec Timer) (WorkflowStatus, error) {
	at, err := checkDue(spec.DueAt, spec.Every)
	if err != nil {
		return WorkflowStatus{}, err
	}
	if !validOutput(spec.Topic) || len(spec.Payload) > 1<<20 {
		return WorkflowStatus{}, errors.New("postgres: timer requires a public output topic and at most 1 MiB of payload")
	}
	r := newWorkflow(spec.ID, "timer", spec.Topic, at)
	r.Every = spec.Every
	r.payload = append(r.payload, spec.Payload...)
	return f.start(ctx, r)
}

// StartJoin records the deadline and expected inputs before dispatching
// work. Publish the requests in the same transaction to avoid early replies.
func (f *Workflows) StartJoin(ctx context.Context, spec JoinPlan) (WorkflowStatus, error) {
	at, err := checkDue(spec.Deadline, 0)
	if err != nil {
		return WorkflowStatus{}, err
	}
	if !validOutput(spec.OnComplete) || !validOutput(spec.OnExpire) || len(spec.Inputs) < 2 || len(spec.Inputs) > 64 {
		return WorkflowStatus{}, errors.New("postgres: a join requires two public output topics and 2–64 named inputs")
	}
	r := newWorkflow(spec.ID, "join", spec.OnComplete, at)
	r.expiry = spec.OnExpire
	r.expected = slices.Clone(spec.Inputs)
	slices.Sort(r.expected)
	for i, name := range r.expected {
		if !subscriptionPattern.MatchString(name) || i > 0 && r.expected[i-1] == name {
			return WorkflowStatus{}, errors.New("postgres: join inputs must have distinct lowercase names (1–63 letters, digits, hyphens or underscores, starting with a letter)")
		}
	}
	return f.start(ctx, r)
}

func (f *Workflows) start(ctx context.Context, r *workflowRow) (WorkflowStatus, error) {
	digest := sha256.Sum256(fmt.Appendf(nil, "pf/workflow/v1/%q/%q/%q/%d/%d/%q/%q", r.Kind, r.topic, r.expiry, r.DueAt.UnixMicro(), r.Every, r.expected, r.payload))
	r.def = digest[:]
	return f.transaction(ctx, r.ID, func(ctx context.Context, tx SQL) (WorkflowStatus, error) {
		return f.create(ctx, tx, r)
	})
}

func (f *Workflows) transaction(ctx context.Context, id string, action func(context.Context, SQL) (WorkflowStatus, error)) (WorkflowStatus, error) {
	if !workflowID.MatchString(id) {
		return WorkflowStatus{}, errors.New("postgres: use a stable workflow ID of 1–160 letters, digits, dots, colons, hyphens or underscores, starting with a letter or digit")
	}
	if w, _ := ctx.Value(transactionKey{}).(*work); w != nil {
		if w.owner != f.inbox.queue {
			return WorkflowStatus{}, errors.New("postgres: cannot join another workflow database")
		}
		result, err := action(ctx, executor{w.tx})
		if err != nil && !errors.Is(err, ErrWorkflowStale) && !errors.Is(err, ErrWorkflowMissing) && !errors.Is(err, ErrWorkflowConflict) {
			w.failed.CompareAndSwap(nil, &err)
		}
		return result, err
	}
	var status WorkflowStatus
	err := f.inbox.Transact(ctx, func(ctx context.Context) error {
		tx, _ := Tx(ctx)
		var err error
		status, err = action(ctx, tx)
		return err
	})
	if err != nil {
		return WorkflowStatus{}, err
	}
	return status, nil
}

// Status returns the current revision for a later conditional change.
func (f *Workflows) Status(ctx context.Context, id string) (WorkflowStatus, error) {
	return f.transaction(ctx, id, func(ctx context.Context, tx SQL) (WorkflowStatus, error) {
		r, err := f.find(ctx, tx, id, false, false)
		if errors.Is(err, sql.ErrNoRows) {
			return WorkflowStatus{}, ErrWorkflowMissing
		}
		if err != nil {
			return WorkflowStatus{}, err
		}
		return r.status(), nil
	})
}
