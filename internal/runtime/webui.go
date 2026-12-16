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
		if s.operations != nil {
			s.registerOperations(port)
		}
	})
}

func (s *Service) handleGetHandlers(w http.ResponseWriter, r *http.Request) {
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
	if s.operations != nil {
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
