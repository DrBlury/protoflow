package postgres

import (
	"context"
	"errors"
	"strings"
	"time"
)

const retentionDDL = `ALTER TABLE %[1]s.inbox ADD COLUMN entry_kind VARCHAR(8) NOT NULL DEFAULT 'legacy'
 CHECK(entry_kind IN ('legacy','request','delivery'));`

// RetentionPreview is an inventory, never a deletion authorization. The
// queue cannot know about all retries, restored backups, clients or sinks.
// Legacy identities do not reveal the original kind and remain protected.
type RetentionPreview struct {
	Before            time.Time `json:"before"`
	Inbox             int64     `json:"inbox"`
	OlderRequests     int64     `json:"older_requests"`
	OlderDeliveries   int64     `json:"older_deliveries"`
	OlderUnknown      int64     `json:"older_unknown"`
	Pending           int64     `json:"pending"`
	Held              int64     `json:"held_or_requested"`
	DeadLetters       int64     `json:"dead_letters"`
	ActiveWorkflows   int64     `json:"active_workflows"`
	FinishedWorkflows int64     `json:"terminal_workflows"`
	Audit             int64     `json:"operator_audit"`
	Deletions         int64     `json:"deletions"`
}

// PreviewRetention counts in one snapshot. It never reads payloads or
// keys into the client and never expires any data. Use a query deadline.
func PreviewRetention(ctx context.Context, db SQL, schema string, before time.Time) (RetentionPreview, error) {
	name, err := checkedSchema(schema)
	if err != nil {
		return RetentionPreview{}, err
	}
	if before.IsZero() {
		return RetentionPreview{}, errors.New("postgres: retention preview needs an explicit cutoff")
	}
	p := RetentionPreview{Before: before.UTC()}
	q := strings.ReplaceAll(`SELECT count(*),
  count(*) FILTER(WHERE created_at<$1 AND entry_kind='request'),
  count(*) FILTER(WHERE created_at<$1 AND entry_kind='delivery'),
  count(*) FILTER(WHERE created_at<$1 AND entry_kind='legacy'),
  (SELECT count(*) FROM {s}.messages WHERE status='pending' AND NOT hold_requested),
  (SELECT count(*) FROM {s}.messages WHERE status='held' OR hold_requested),
  (SELECT count(*) FROM {s}.dead_letter_queue),
  (SELECT count(*) FROM {s}.workflows WHERE state='active'),
  (SELECT count(*) FROM {s}.workflows WHERE state<>'active'),
  (SELECT count(*) FROM {s}.operations_audit)
 FROM {s}.inbox`, "{s}", name)
	err = db.QueryRowContext(ctx, q, p.Before).Scan(&p.Inbox, &p.OlderRequests, &p.OlderDeliveries, &p.OlderUnknown, &p.Pending, &p.Held, &p.DeadLetters, &p.ActiveWorkflows, &p.FinishedWorkflows, &p.Audit)
	return p, err
}
