package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/drblury/protoflow/transport/postgres"
)

// Keep the reason list closed. A free-text field could put a credential,
// private support conversation or the message itself into durable history.
func operationReason(raw string) bool {
	switch raw {
	case "fault-fixed", "dependency-restored", "duplicate-checked", "investigation", "unsafe-delivery", "release-approved":
		return true
	}
	return false
}

func (s *Service) operationAudit(r *http.Request, action, topic string, id int64, revision string) (postgres.OperationAudit, bool) {
	user, ok := OperationAccess(r.Context())
	if !ok || id <= 0 || topic == "" || s.operations.identifier(topic) != topic {
		return postgres.OperationAudit{}, false
	}
	entry := postgres.OperationAudit{
		Service: user.Service, Issuer: user.Issuer, Actor: user.Actor, Action: action, Topic: topic, QueueID: id,
		Reason: "unspecified",
	}
	if !validRevision(revision) || s.operations.isSecret(revision) {
		return entry, false
	}
	entry.Revision = revision
	reasons := r.Header.Values("X-Protoflow-Reason")
	if len(reasons) == 1 && operationReason(reasons[0]) {
		entry.Reason = reasons[0]
	} else if len(reasons) > 0 {
		return entry, false
	}
	// Browser sessions must consciously review a revision and supply a reason.
	// Existing bearer tools can still omit either field.
	if !user.token && (entry.Reason == "unspecified" || revision == "") {
		return entry, false
	}
	return entry, true
}

func (s *Service) auditFailure(ctx context.Context, entry postgres.OperationAudit, status int) {
	if s.operations.audit == nil || entry.Topic == "" || entry.QueueID <= 0 {
		return
	}
	result := "unconfirmed"
	switch status {
	case http.StatusBadRequest:
		result = "invalid"
	case http.StatusForbidden:
		result = "denied"
	case http.StatusNotFound:
		result = "gone"
	case http.StatusConflict:
		result = "conflict"
	case http.StatusPreconditionFailed:
		result = "stale"
	}
	// A failed request has no live mutation transaction. If the database is
	// unreachable report no more than an unsuccessful audit attempt to logs.
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if err := s.operations.audit.RecordAudit(write, nil, entry, result); err != nil {
		s.Logger.Info("Could not record an unsuccessful operator request", nil)
	}
}

func (s *Service) serveAudit(w http.ResponseWriter, r *http.Request, _ bool) {
	q, ok := operationQuery(r, "topic", "before", "limit")
	beforeRaw := q.Get("before")
	before, err := strconv.ParseInt(beforeRaw, 10, 64)
	limit, valid := queryNumber(q.Get("limit"), 25, 1, 100)
	if !ok || !valid || beforeRaw != "" && (err != nil || before <= 0 || beforeRaw != strconv.FormatInt(before, 10)) {
		operationError(w, http.StatusBadRequest)
		return
	}
	topics := operationTopics(r.Context(), s.dlqTopics())
	if topic := q.Get("topic"); topic != "" {
		if !operationReadable(r.Context(), topic) || s.dlqTopicStatus(topic) != http.StatusOK {
			operationError(w, http.StatusNotFound)
			return
		}
		topics = []string{topic}
	}
	items, err := s.operations.audit.OperationsAudit(r.Context(), s.operations.service, topics, before, limit)
	if err != nil {
		operationError(w, http.StatusServiceUnavailable)
		return
	}
	for j := range items {
		// Preserve the history while withholding identifiers that became secrets.
		item := &items[j]
		if s.operations.isSecret(item.Actor) {
			item.Actor = ""
		}
		if s.operations.isSecret(item.Issuer) {
			item.Issuer = ""
		}
		if s.operations.isSecret(item.Revision) {
			item.Revision = ""
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
}
