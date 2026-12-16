package runtime

import (
	"context"
	"errors"

	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
	"github.com/drblury/protoflow/transport"
)

// Ready checks whether Start has established the handler subscriptions and
// shutdown has not begun. If a transport reports a lost connection, Ready
// returns ErrTransportDisconnected until it recovers. No broker round trip
// is performed. Transports without ConnectionStatus report lifecycle only.
func (s *Service) Ready(ctx context.Context) error {
	if s == nil || s.router == nil {
		return errspkg.ErrServiceRequired
	}
	if s.draining.Load() {
		return errspkg.ErrServiceStopped
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.lifecycleMu.Lock()
	stopped := s.stoppedError()
	s.lifecycleMu.Unlock()
	if stopped != nil {
		return stopped
	}
	select {
	case <-s.Running():
		// Never call a user-provided transport under the lifecycle lock.
		if publisher, ok := s.publisher.(transport.ConnectionStatus); ok && !publisher.TransportConnected() {
			return errspkg.ErrTransportDisconnected
		}
		if subscriber, ok := s.subscriber.(transport.ConnectionStatus); ok && !subscriber.TransportConnected() {
			return errspkg.ErrTransportDisconnected
		}
		return nil
	default:
		return errspkg.ErrServiceNotReady
	}
}

// WaitReady waits for subscriptions, a startup failure, shutdown or ctx
// cancellation. Start must run in another goroutine. Use a deadline and
// always collect the return value of Start for the final shutdown result.
// Once started, a known disconnection returns ErrTransportDisconnected
// immediately. A subsequent call can succeed after automatic reconnect.
func (s *Service) WaitReady(ctx context.Context) error {
	if err := s.Ready(ctx); err != errspkg.ErrServiceNotReady {
		return err
	}
	s.lifecycleMu.Lock()
	if err := s.stoppedError(); err != nil {
		s.lifecycleMu.Unlock()
		return err
	}
	if s.stoppedCh == nil {
		s.stoppedCh = make(chan struct{})
	}
	stopped := s.stoppedCh
	s.lifecycleMu.Unlock()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-stopped:
	case <-s.Running():
	}
	return s.Ready(ctx)
}

// Call with lifecycleMu held. A cancelled Start context precedes Stop
// while Watermill drains the remaining deliveries.
func (s *Service) stoppedError() error {
	if s.stopped {
		if s.stopCause != nil {
			return errors.Join(errspkg.ErrServiceStopped, s.stopCause)
		}
		return errspkg.ErrServiceStopped
	}
	if s.httpCtx != nil && s.httpCtx.Err() != nil {
		return errors.Join(errspkg.ErrServiceStopped, context.Cause(s.httpCtx))
	}
	return nil
}

// Call with lifecycleMu held to serialize registration against Start.
func (s *Service) registrationError() error {
	if err := s.stoppedError(); err != nil {
		return err
	}
	if s.httpCancel != nil {
		return errspkg.ErrServiceStarted
	}
	return nil
}
