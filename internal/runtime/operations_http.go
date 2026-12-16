package runtime

import (
	"context"
	"database/sql"
	"encoding/hex"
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
	"github.com/drblury/protoflow/transport/postgres"
)

func (s *Service) registerOperations(port int) {
	ops := s.operations
	s.RegisterHTTPHandler(port, "/api/events", ops.protect(http.MethodGet, s.serveEvents))
	s.RegisterHTTPHandler(port, "/api/dlq", ops.protect(http.MethodGet, s.serveDeadLetters))
	s.RegisterHTTPHandler(port, "/api/dlq/summary", ops.protect(http.MethodGet, s.serveDLQSummary))
	s.RegisterHTTPHandler(port, "/api/dlq/{id}/replay", ops.protect(http.MethodPost, s.serveReplay))
	if ops.audit != nil {
		s.RegisterHTTPHandler(port, "/api/audit", ops.protect(http.MethodGet, s.serveAudit))
	}
	if ops.oidc != nil {
		s.registerOperatorLogin(port)
	}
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
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		identity, status := o.authenticate(r.WithContext(ctx))
		switch {
		case status != http.StatusOK:
			if status == http.StatusUnauthorized && o.tokens {
				w.Header().Set("WWW-Authenticate", `Bearer realm="protoflow-operations"`)
			}
			operationError(w, status)
		case !sameOriginRequest(r):
			operationError(w, http.StatusForbidden)
		case r.Method != method:
			w.Header().Set("Allow", method)
			operationError(w, http.StatusMethodNotAllowed)
		default:
			if !identity.token {
				w.Header().Set(operatorBinding, identity.binding)
				w.Header().Set("X-Protoflow-TTL", strconv.Itoa(int(time.Until(identity.expires)/time.Second)))
			}
			ctx = context.WithValue(ctx, operationsKey{}, identity)
			next(w, r.WithContext(ctx), identity.allowWrites())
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
	items := s.operations.recent(limit, correlation)
	shared := s.operations.history != nil
	if shared {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		var err error
		items, err = s.operations.sharedEvents(ctx, limit, correlation)
		if err != nil {
			operationError(w, http.StatusServiceUnavailable)
			return
		}
		// A past identifier can become sensitive after key rotation.
		for j := range items {
			item := &items[j]
			item.Instance = s.operations.identifier(item.Instance)
			item.MessageID = s.operations.identifier(item.MessageID)
			item.CorrelationID = s.operations.identifier(item.CorrelationID)
			item.Handler = s.operations.identifier(item.Handler)
			item.Topic = s.operations.identifier(item.Topic)
		}
	}
	_, summary := s.operations.dlq.(transport.DLQCounter)
	_, review := s.operations.dlq.(transport.DLQReview)
	_, search := s.operations.dlq.(transport.DLQSearch)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"dlq_summary": summary, "dlq_review": review, "dlq_search": search,
		"items": items, "capacity": traceCapacity, "shared": shared,
		"dlq_supported": s.operations.dlq != nil, "dlq_topics": operationTopics(r.Context(), s.dlqTopics()),
		"replay_topics": s.writableTopics(r.Context()), "audit": s.operations.audit != nil,
		"interruptions": s.queue != nil, "identity": s.operations.publicIdentity(r.Context()),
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
	q, ok := operationQuery(r, "id", "message_id", "correlation_id")
	filter, valid := s.operations.lookup(q)
	if !ok || !valid {
		operationError(w, http.StatusBadRequest)
		return
	}
	counter, ok := s.operations.dlq.(transport.DLQCounter)
	if !ok {
		operationError(w, http.StatusNotImplemented)
		return
	}
	topics := operationTopics(r.Context(), s.dlqTopics())
	var counts map[string]int64
	var err error
	if len(q) == 0 {
		counts, err = counter.DeadLetterCounts(r.Context(), slices.Clone(topics))
	} else {
		search, ok := counter.(transport.DLQSearch)
		if !ok {
			operationError(w, http.StatusNotImplemented)
			return
		}
		counts, err = search.CountMatchingDeadLetters(r.Context(), slices.Clone(topics), filter)
	}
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
	reply := map[string]any{"items": items, "total": total}
	// Echo the validated filter on a search so clients can reject an
	// unfiltered answer from an older dashboard or intermediate cache.
	for key, values := range q {
		reply["filter"] = map[string]string{key: values[0]}
	}
	_ = json.NewEncoder(w).Encode(reply)
}

// Both the grouped summary and a single queue use one exact identifier.
// A lookup cannot supply a pattern or combine different filters.
func (o *operations) lookup(q url.Values) (transport.DeadLetterFilter, bool) {
	f := transport.DeadLetterFilter{MessageID: q.Get("message_id"), CorrelationID: q.Get("correlation_id")}
	if raw := q.Get("id"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 || strconv.FormatInt(n, 10) != raw {
			return f, false
		}
		f.ID = n
	}
	return f, f.Valid() && o.identifier(f.MessageID) == f.MessageID && o.identifier(f.CorrelationID) == f.CorrelationID
}

type reviewedDelivery struct {
	transport.DeadLetter
	Revision string `json:"revision,omitempty"`
}

// Only offer a revision for an identity the operator can actually inspect.
// Never expose even a hash of a credential or a truncated identifier.
func (o *operations) projectLetters(topic string, items []transport.DeadLetter, review bool) []reviewedDelivery {
	out := make([]reviewedDelivery, 0, len(items))
	for _, entry := range items {
		item := reviewedDelivery{DeadLetter: entry}
		item.MessageID = o.identifier(entry.MessageID)
		item.CorrelationID = o.identifier(entry.CorrelationID)
		if review && item.MessageID != "" && item.MessageID == entry.MessageID && item.CorrelationID == entry.CorrelationID {
			item.Revision = entry.Revision(topic)
		}
		out = append(out, item)
	}
	return out
}

func (s *Service) serveDeadLetters(w http.ResponseWriter, r *http.Request, _ bool) {
	q, ok := operationQuery(r, "topic", "limit", "offset", "id", "message_id", "correlation_id")
	limit, validLimit := queryNumber(q.Get("limit"), 25, 1, 100)
	offset, validOffset := queryNumber(q.Get("offset"), 0, 0, 1_000_000)
	filter, valid := s.operations.lookup(q)
	if !ok || !valid || !validLimit || !validOffset {
		operationError(w, http.StatusBadRequest)
		return
	}
	topic := q.Get("topic")
	if topic != "" && !operationReadable(r.Context(), topic) {
		operationError(w, http.StatusNotFound)
		return
	}
	if status := s.dlqTopicStatus(topic); status != http.StatusOK {
		operationError(w, status)
		return
	}
	reviewer, supported := s.operations.dlq.(transport.DLQReview)
	var items []transport.DeadLetter
	var total int64
	var err error
	switch {
	case supported:
		items, total, err = reviewer.FindDeadLetters(r.Context(), topic, filter, limit, offset)
	case filter != (transport.DeadLetterFilter{}):
		operationError(w, http.StatusNotImplemented)
		return
	default:
		items, total, err = s.operations.dlq.ListDeadLetters(r.Context(), topic, limit, offset)
	}
	if err != nil {
		operationError(w, http.StatusServiceUnavailable)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"items": s.operations.projectLetters(topic, items, supported), "topic": topic, "total": total})
}

func validRevision(value string) bool {
	if value == "" {
		return true
	}
	if len(value) != 64 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func (s *Service) serveReplay(w http.ResponseWriter, r *http.Request, canReplay bool) {
	q, ok := operationQuery(r, "topic", "revision")
	revision := q.Get("revision")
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
		raw, id, status = "", 0, http.StatusBadRequest
	}
	if !validRevision(revision) {
		status = http.StatusBadRequest
	}
	decision, valid := s.operationAudit(r, "replay", topic, id, revision)
	if !canReplay || q.Get("topic") != "" && !operationWritable(r.Context(), q.Get("topic")) {
		status = http.StatusForbidden
	} else if !valid && status == http.StatusOK {
		status = http.StatusBadRequest
	} else if status == http.StatusOK {
		status = s.replay(r.Context(), topic, id, revision, decision)
	}
	result := http.StatusText(status)
	if status == http.StatusOK {
		result = "replayed"
	}
	s.Logger.Info("Dead-letter replay", loggingpkg.LogFields{"topic": topic, "queue_id": raw, "result": result})
	if status != http.StatusOK {
		s.auditFailure(r.Context(), decision, status)
		operationError(w, status)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"id": raw, "topic": topic, "state": result})
}

func (s *Service) replay(ctx context.Context, topic string, id int64, revision string, decision postgres.OperationAudit) int {
	if s.Ready(ctx) != nil {
		return http.StatusServiceUnavailable
	}
	started := time.Now()
	var entry transport.DeadLetter
	var err error
	if s.operations.audit != nil {
		entry, err = s.operations.audit.ReplayAuditedDeadLetter(ctx, decision)
	} else if revision != "" {
		reviewer, ok := s.operations.dlq.(transport.DLQReview)
		if !ok {
			return http.StatusNotImplemented
		}
		entry, err = reviewer.ReplayReviewedDeadLetter(ctx, topic, id, revision)
	} else {
		entry, err = s.operations.dlq.ReplayDeadLetter(ctx, topic, id)
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return http.StatusNotFound
	case errors.Is(err, transport.ErrDeadLetterChanged):
		return http.StatusPreconditionFailed
	case errors.Is(err, transport.ErrDeliveryActive):
		return http.StatusConflict
	case err != nil:
		return http.StatusServiceUnavailable
	default:
		event := operationEvent{
			Instance: s.operations.instance, Kind: "replayed", Topic: strings.Clone(topic), MessageID: s.operations.identifier(entry.MessageID),
			CorrelationID: s.operations.identifier(entry.CorrelationID),
		}
		s.operations.record(event, started)
		if s.operations.history != nil {
			event.DurationMS = float64(time.Since(started)) / float64(time.Millisecond)
			write, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_ = s.operations.history.RecordActivity(write, event)
		}
		return http.StatusOK
	}
}
