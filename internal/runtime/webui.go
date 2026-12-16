package runtime

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

func (s *Service) StartWebUIServer() {
	if !s.Conf.WebUIEnabled {
		return
	}

	port := s.Conf.WebUIPort
	if port == 0 {
		port = 8081
	}

	s.webUIOnce.Do(func() {
		// ServeMux panics on a conflicting path. Treat a collision with
		// an application route as a startup error before serving any port.
		defer func() {
			if recover() != nil {
				s.webUIErr = errors.New("protoflow: conflicting WebUI route")
			}
		}()
		s.RegisterHTTPHandler(port, "/api/handlers", http.HandlerFunc(s.handleGetHandlers))
		if s.dashboard != nil {
			s.RegisterHTTPHandler(port, "GET /{$}", s.dashboard)
		}
		if s.operations.enabled() {
			s.registerOperations(port)
			s.registerInterruptions(port)
		}
	})
}

func (s *Service) handleGetHandlers(w http.ResponseWriter, r *http.Request) {
	if s.operations != nil && s.operations.oidc != nil {
		s.handleOperatorOverview(w, r)
		return
	}
	s.handlersMu.RLock()
	defer s.handlersMu.RUnlock()

	w.Header().Set("Content-Type", "application/json")

	// Set CORS headers based on configuration
	if s.Conf != nil && len(s.Conf.WebUICORSAllowedOrigins) > 0 {
		origin := r.Header.Get("Origin")
		allowedOrigin := s.getAllowedCORSOrigin(origin)
		if allowedOrigin != "" {
			w.Header().Add("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Origin", allowedOrigin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		}
	}

	// Handle preflight requests
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD, OPTIONS")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Public capability hints let the console explain which views are
	// available before asking for a token. Never expose a role or a count.
	mode := "off"
	if s.operations.enabled() {
		mode = "flow"
		if s.operations.dlq != nil {
			mode = "queues"
		}
	}
	w.Header().Set("X-Protoflow-Operations", mode)
	rows := s.handlers
	if rows == nil {
		rows = []*HandlerInfo{}
	}
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(rows); err != nil {
		s.Logger.Error("Failed to encode handlers", err, nil)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}
}

// With OIDC, an anonymous request only discovers how to sign in. The public
// summary CORS allowlist never grants access to scoped handler statistics.
func (s *Service) handleOperatorOverview(w http.ResponseWriter, r *http.Request) {
	o := s.operations
	w.Header().Set("X-Protoflow-Operations", "queues")
	login := "oidc"
	if o.tokens {
		login = "oidc-token"
	}
	w.Header().Set("X-Protoflow-Login", login)
	if len(r.Header.Values("Authorization")) == 0 && len(r.Header.Values(operatorHeader)) == 0 {
		operatorHeaders(w)
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			operationError(w, http.StatusMethodNotAllowed)
			return
		}
		_ = json.NewEncoder(w).Encode([]HandlerInfo{})
		return
	}
	o.protect(http.MethodGet, s.scopedHandlers)(w, r)
}

func (s *Service) scopedHandlers(w http.ResponseWriter, r *http.Request, _ bool) {
	user, _ := OperationAccess(r.Context())
	s.handlersMu.RLock()
	defer s.handlersMu.RUnlock()
	list := make([]HandlerInfo, 0, len(s.handlers))
	for _, h := range s.handlers {
		if !user.CanRead(h.ConsumeQueue) || s.operations.identifier(h.ConsumeQueue) == "" {
			continue
		}
		item := *h
		item.Name = s.operations.identifier(item.Name)
		if !user.CanRead(h.PublishQueue) || s.operations.identifier(h.PublishQueue) == "" {
			item.PublishQueue = ""
		}
		item.Stats = scopedStats(h.Stats)
		list = append(list, item)
	}
	_ = json.NewEncoder(w).Encode(list)
}

// Dependencies name downstream queues, and process-wide resources may
// include unrelated work. Return only counters for the authorized input.
func scopedStats(stats *HandlerStats) *HandlerStats {
	if stats == nil {
		return nil
	}
	stats.mu.Lock()
	defer stats.mu.Unlock()
	summary := stats.Errors
	summary.LastError = ""
	return &HandlerStats{
		MessagesProcessed: stats.MessagesProcessed, MessagesFailed: stats.MessagesFailed,
		TotalProcessingTime: stats.TotalProcessingTime, LastProcessedAt: stats.LastProcessedAt,
		Latency: stats.Latency, Throughput: stats.Throughput, Errors: summary, Backlog: stats.Backlog,
	}
}

// getAllowedCORSOrigin checks if the request origin is allowed and returns the appropriate
// Access-Control-Allow-Origin value.
func (s *Service) getAllowedCORSOrigin(requestOrigin string) string {
	if s.Conf == nil {
		return ""
	}
	for _, allowed := range s.Conf.WebUICORSAllowedOrigins {
		if allowed == "*" {
			return "*"
		}
		if strings.EqualFold(allowed, requestOrigin) {
			return requestOrigin
		}
	}
	return ""
}
