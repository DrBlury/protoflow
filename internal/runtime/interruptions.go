package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/drblury/protoflow/transport/postgres"
)

func (s *Service) registerInterruptions(port int) {
	ops := s.operations
	s.RegisterHTTPHandler(port, "/api/interruptions", ops.protect(http.MethodGet, s.serveInterruptions))
	for _, action := range []string{"hold", "release"} {
		s.RegisterHTTPHandler(port, "/api/interruptions/{id}/"+action, ops.protect(http.MethodPost,
			func(w http.ResponseWriter, r *http.Request, canReplay bool) {
				s.serveInterruptionDecision(w, r, action, canReplay)
			}))
	}
}

type interruptedDelivery struct {
	postgres.Interruption
	CanManage bool `json:"can_manage"`
}

func (s *Service) serveInterruptions(w http.ResponseWriter, r *http.Request, canReplay bool) {
	if s.queue == nil {
		operationError(w, http.StatusNotImplemented)
		return
	}
	q, ok := operationQuery(r, "topic", "limit", "offset")
	limit, valid := queryNumber(q.Get("limit"), 25, 1, 100)
	offset, inRange := queryNumber(q.Get("offset"), 0, 0, 1_000_000)
	if !ok || !valid || !inRange {
		operationError(w, http.StatusBadRequest)
		return
	}
	topics := operationTopics(r.Context(), s.dlqTopics())
	if topic := q.Get("topic"); topic != "" {
		if !slices.Contains(topics, topic) {
			operationError(w, http.StatusNotFound)
			return
		}
		topics = []string{topic}
	}
	page, err := s.queue.Interruptions(r.Context(), topics, limit, offset)
	if err != nil {
		operationError(w, http.StatusServiceUnavailable)
		return
	}
	items := make([]interruptedDelivery, 0, len(page.Items))
	for _, row := range page.Items {
		row.MessageID = s.operations.identifier(row.MessageID)
		row.CorrelationID = s.operations.identifier(row.CorrelationID)
		items = append(items, interruptedDelivery{row, canReplay && operationWritable(r.Context(), row.Topic)})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": page.Total, "held": page.Held})
}

func (s *Service) serveInterruptionDecision(w http.ResponseWriter, r *http.Request, action string, canReplay bool) {
	if s.queue == nil {
		operationError(w, http.StatusNotImplemented)
		return
	}
	q, valid := operationQuery(r, "topic", "revision")
	topic, rev := q.Get("topic"), q.Get("revision")
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if !valid || topic == "" || err != nil || id < 1 || strconv.FormatInt(id, 10) != raw {
		operationError(w, http.StatusBadRequest)
		return
	}
	if !operationReadable(r.Context(), topic) || s.dlqTopicStatus(topic) != http.StatusOK {
		operationError(w, http.StatusNotFound)
		return
	}
	decision, reviewed := s.operationAudit(r, action, topic, id, rev)
	var state string
	var status int
	switch {
	case !canReplay || !operationWritable(r.Context(), topic):
		status = http.StatusForbidden
	case !reviewed || rev == "":
		status = http.StatusBadRequest
	case s.Ready(r.Context()) != nil:
		status = http.StatusServiceUnavailable
	default:
		state, status = s.decideInterruption(r.Context(), decision)
	}
	if status != http.StatusOK {
		s.auditFailure(r.Context(), decision, status)
		operationError(w, status)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"id": raw, "topic": topic, "state": state})
}

func (s *Service) decideInterruption(ctx context.Context, decision postgres.OperationAudit) (string, int) {
	state, err := s.queue.ReviewInterruption(ctx, decision)
	switch {
	case err == nil:
		return state, http.StatusOK
	case errors.Is(err, postgres.ErrInterruptionChanged):
		return "", http.StatusPreconditionFailed
	case errors.Is(err, postgres.ErrHoldConflict):
		return "", http.StatusConflict
	case err == sql.ErrNoRows:
		return "", http.StatusNotFound
	default:
		return "", http.StatusServiceUnavailable
	}
}
