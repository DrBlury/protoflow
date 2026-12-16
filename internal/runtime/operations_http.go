package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	loggingpkg "github.com/drblury/protoflow/internal/runtime/logging"
	"github.com/drblury/protoflow/transport"
)

func (s *Service) registerOperations(port int) {
	ops := s.operations
	s.RegisterHTTPHandler(port, "/api/events", ops.protect(http.MethodGet, s.serveEvents))
	s.RegisterHTTPHandler(port, "/api/dlq", ops.protect(http.MethodGet, s.serveDeadLetters))
	s.RegisterHTTPHandler(port, "/api/dlq/summary", ops.protect(http.MethodGet, s.serveDLQSummary))
	s.RegisterHTTPHandler(port, "/api/dlq/{id}/replay", ops.protect(http.MethodPost, s.serveReplay))
}

// The public handler summary's CORS allowlist never grants operations access.
// A TLS-terminating reverse proxy must preserve the original Host.
func sameOriginRequest(r *http.Request) bool {
	sites := r.Header.Values("Sec-Fetch-Site")
	if len(sites) > 1 || len(sites) == 1 && sites[0] != "same-origin" && sites[0] != "none" {
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true // API clients need no browser headers.
	}
	if len(origins) != 1 || r.Host == "" {
		return false
	}
	return strings.EqualFold(origins[0], "https://"+r.Host) ||
		r.TLS == nil && strings.EqualFold(origins[0], "http://"+r.Host)
}

func (o *operations) protect(method string, next func(http.ResponseWriter, *http.Request, bool)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		authorized, canReplay := o.access(token)
		switch {
		case len(r.Header.Values("Authorization")) != 1 || !strings.EqualFold(scheme, "Bearer") || !authorized:
			w.Header().Set("WWW-Authenticate", `Bearer realm="protoflow-operations"`)
			operationError(w, http.StatusUnauthorized)
		case !sameOriginRequest(r):
			operationError(w, http.StatusForbidden)
		case r.Method != method:
			w.Header().Set("Allow", method)
			operationError(w, http.StatusMethodNotAllowed)
		default:
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			next(w, r.WithContext(ctx), canReplay)
		}
	}
}

// Never reflect rejected parameters, publisher errors or database details.
func operationError(w http.ResponseWriter, status int) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": http.StatusText(status)})
}

func operationQuery(r *http.Request, allowed ...string) (url.Values, bool) {
	if r.ContentLength != 0 || len(r.TransferEncoding) > 0 || len(r.URL.RawQuery) > 4096 {
		return nil, false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, false
	}
	for key, values := range q {
		if !slices.Contains(allowed, key) || len(values) != 1 || values[0] == "" {
			return nil, false
		}
	}
	return q, true
}

func queryNumber(raw string, fallback, minValue, maxValue int) (int, bool) {
	if raw == "" {
		return fallback, true
	}
	n, err := strconv.Atoi(raw)
	return n, err == nil && n >= minValue && n <= maxValue
}

// Only the service's own SQL subscriber can be managed. A handler with a
// custom subscriber does not grant access to the same topic in another store.
func (s *Service) dlqTopics() []string {
	var topics = []string{}
	if s.operations.dlq == nil {
		return topics
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	for _, sub := range s.subscriptions {
		if _, shared := sub.source.(ownedSubscriber); shared && s.operations.identifier(sub.topic) != "" {
			topics = append(topics, sub.topic)
		}
	}
	slices.Sort(topics)
	return slices.Compact(topics)
}

func (s *Service) serveEvents(w http.ResponseWriter, r *http.Request, canReplay bool) {
	q, ok := operationQuery(r, "limit", "correlation_id")
	limit, valid := queryNumber(q.Get("limit"), 100, 1, traceCapacity)
	correlation := q.Get("correlation_id")
	if !ok || !valid || s.operations.identifier(correlation) != correlation {
		operationError(w, http.StatusBadRequest)
		return
	}
	_, summary := s.operations.dlq.(transport.DLQCounter)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"dlq_summary": summary,
		"items":       s.operations.recent(limit, correlation), "capacity": traceCapacity,
		"dlq_supported": s.operations.dlq != nil, "dlq_topics": s.dlqTopics(),
		"can_replay": canReplay && s.operations.dlq != nil,
	})
}

func (s *Service) dlqTopicStatus(topic string) int {
	switch {
	case s.operations.dlq == nil:
		return http.StatusNotImplemented
	case topic == "":
		return http.StatusBadRequest
	case !slices.Contains(s.dlqTopics(), topic):
		return http.StatusNotFound
	default:
		return http.StatusOK
	}
}

// Both roles may see queue sizes. Project the result back onto the
// subscription set, even when a custom transport returns additional rows.
func (s *Service) serveDLQSummary(w http.ResponseWriter, r *http.Request, _ bool) {
	if _, ok := operationQuery(r); !ok {
		operationError(w, http.StatusBadRequest)
		return
	}
	counter, ok := s.operations.dlq.(transport.DLQCounter)
	if !ok {
		operationError(w, http.StatusNotImplemented)
		return
	}
	topics := s.dlqTopics()
	counts, err := counter.DeadLetterCounts(r.Context(), slices.Clone(topics))
	if err != nil {
		operationError(w, http.StatusServiceUnavailable)
		return
	}
	type queue struct {
		Topic string `json:"topic"`
		Count int64  `json:"count"`
	}
	items := make([]queue, 0, len(topics))
	var total int64
	for _, topic := range topics {
		n := counts[topic]
		if n < 0 || n > math.MaxInt64-total {
			operationError(w, http.StatusServiceUnavailable)
			return
		}
		items = append(items, queue{topic, n})
		total += n
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": total})
}

func (s *Service) serveDeadLetters(w http.ResponseWriter, r *http.Request, _ bool) {
	q, ok := operationQuery(r, "topic", "limit", "offset")
	limit, validLimit := queryNumber(q.Get("limit"), 25, 1, 100)
	offset, validOffset := queryNumber(q.Get("offset"), 0, 0, 1_000_000)
	if !ok || !validLimit || !validOffset {
		operationError(w, http.StatusBadRequest)
		return
	}
	topic := q.Get("topic")
	if status := s.dlqTopicStatus(topic); status != http.StatusOK {
		operationError(w, status)
		return
	}
	items, total, err := s.operations.dlq.ListDeadLetters(r.Context(), topic, limit, offset)
	if err != nil {
		operationError(w, http.StatusServiceUnavailable)
		return
	}
	for i := range items {
		items[i].MessageID = s.operations.identifier(items[i].MessageID)
		items[i].CorrelationID = s.operations.identifier(items[i].CorrelationID)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "topic": topic, "total": total})
}

func (s *Service) serveReplay(w http.ResponseWriter, r *http.Request, canReplay bool) {
	q, ok := operationQuery(r, "topic")
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	topic := q.Get("topic")
	status := s.dlqTopicStatus(topic)
	// Log only registered topics and canonical numeric IDs. Malformed input,
	// credentials, message contents and SQL errors never enter the audit row.
	if status != http.StatusOK {
		topic = ""
	}
	if !ok || err != nil || id < 1 || strconv.FormatInt(id, 10) != raw {
		raw, status = "", http.StatusBadRequest
	}
	if !canReplay {
		status = http.StatusForbidden
	} else if status == http.StatusOK {
		status = s.replay(r.Context(), topic, id)
	}
	result := http.StatusText(status)
	if status == http.StatusOK {
		result = "replayed"
	}
	s.Logger.Info("Dead-letter replay", loggingpkg.LogFields{"topic": topic, "queue_id": raw, "result": result})
	if status != http.StatusOK {
		operationError(w, status)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"id": raw, "topic": topic, "state": result})
}

func (s *Service) replay(ctx context.Context, topic string, id int64) int {
	if s.Ready(ctx) != nil {
		return http.StatusServiceUnavailable
	}
	started := time.Now()
	entry, err := s.operations.dlq.ReplayDeadLetter(ctx, topic, id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return http.StatusNotFound
	case errors.Is(err, transport.ErrDeliveryActive):
		return http.StatusConflict
	case err != nil:
		return http.StatusServiceUnavailable
	default:
		s.operations.record(operationEvent{
			Kind: "replayed", Topic: strings.Clone(topic), MessageID: s.operations.identifier(entry.MessageID),
			CorrelationID: s.operations.identifier(entry.CorrelationID),
		}, started)
		return http.StatusOK
	}
}
