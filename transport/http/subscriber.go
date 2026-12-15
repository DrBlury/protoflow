package http

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	wmhttp "github.com/ThreeDotsLabs/watermill-http/v2/pkg/http"
	"github.com/ThreeDotsLabs/watermill/message"

	"github.com/drblury/protoflow/internal/runtime/ids"
)

// The transport binds synchronously. Subscriptions are literal topic paths,
// and can safely be added while requests are in flight.
type subscriber struct {
	server    *http.Server
	unmarshal wmhttp.UnmarshalMessageFunc
	mu        sync.RWMutex
	routes    map[string]*subscription
	done      chan struct{}
	closeOnce sync.Once
	err       error
}

type subscription struct {
	ctx context.Context
	in  chan *message.Message
}

func newSubscriber(addr string, unmarshal wmhttp.UnmarshalMessageFunc, log watermill.LoggerAdapter) (*subscriber, error) {
	ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("http subscriber: %w", err)
	}
	s := &subscriber{unmarshal: unmarshal, routes: make(map[string]*subscription), done: make(chan struct{})}
	s.server = &http.Server{
		Addr: ln.Addr().String(), Handler: s,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 20 * time.Second,
		IdleTimeout: time.Minute,
	}
	go func() {
		if err := s.server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			if log != nil {
				log.Error("HTTP transport failed", err, nil)
			}
			_ = s.Close()
		}
	}()
	return s, nil
}

func (s *subscriber) Close() error {
	s.closeOnce.Do(func() {
		close(s.done)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.err = s.server.Shutdown(ctx)
		if s.err != nil {
			_ = s.server.Close()
		}
	})
	return s.err
}

func (s *subscriber) Subscribe(ctx context.Context, topic string) (<-chan *message.Message, error) {
	key := "/" + strings.TrimLeft(topic, "/")
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.done:
		return nil, http.ErrServerClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	if _, exists := s.routes[key]; exists {
		return nil, fmt.Errorf("http subscriber: topic %q already registered", topic)
	}
	sub := &subscription{ctx: ctx, in: make(chan *message.Message)}
	s.routes[key] = sub
	out := make(chan *message.Message)
	go s.forward(key, sub, out)
	return out, nil
}

// Only the forwarding goroutine can close the subscriber channel. Requests
// never send to a channel that can be closed while they're still using it.
func (s *subscriber) forward(key string, sub *subscription, out chan<- *message.Message) {
	defer close(out)
	defer func() {
		s.mu.Lock()
		delete(s.routes, key)
		s.mu.Unlock()
	}()
	for {
		select {
		case <-s.done:
			return
		case <-sub.ctx.Done():
			return
		case msg := <-sub.in:
			select {
			case out <- msg:
			case <-msg.Context().Done():
			case <-s.done:
				return
			case <-sub.ctx.Done():
				return
			}
		}
	}
}

func (s *subscriber) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	sub := s.routes[r.URL.Path]
	s.mu.RUnlock()
	if sub == nil {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	msg, err := s.unmarshal(r.URL.Path, r)
	if err != nil || msg == nil {
		var overflow *http.MaxBytesError
		if errors.As(err, &overflow) {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if msg.UUID == "" {
		msg.UUID = ids.CreateULID()
	}
	if msg.Metadata == nil {
		msg.Metadata = message.Metadata{}
	}
	msg.SetContext(r.Context())
	w.WriteHeader(s.deliver(r.Context(), sub, msg))
}

func (s *subscriber) deliver(ctx context.Context, sub *subscription, msg *message.Message) int {
	select {
	case sub.in <- msg:
	case <-s.done:
		return http.StatusServiceUnavailable
	case <-sub.ctx.Done():
		return http.StatusServiceUnavailable
	case <-ctx.Done():
		return http.StatusRequestTimeout
	}
	select {
	case <-msg.Acked():
		return wmhttp.StatusCodeFromContext(msg.Context(), http.StatusOK)
	case <-msg.Nacked():
		return wmhttp.StatusCodeFromContext(msg.Context(), http.StatusInternalServerError)
	case <-s.done:
		return http.StatusServiceUnavailable
	case <-sub.ctx.Done():
		return http.StatusServiceUnavailable
	case <-ctx.Done():
		return http.StatusRequestTimeout
	}
}
