package runtime

import (
	"context"
	"errors"

	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
)

// Ready checks whether Start has established the handler subscriptions and
// shutdown has not begun. Suitable for a readiness probe. This is a local
// lifecycle check and does not contact the broker.
func (s *Service) Ready(ctx context.Context) error {
	if s == nil || s.router == nil {
		return errspkg.ErrServiceRequired
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if err := s.stoppedError(); err != nil {
		return err
	}
	select {
	case <-s.Running():
		return nil
	default:
		return errspkg.ErrServiceNotReady
	}
}

// WaitReady waits for subscriptions, a startup failure, shutdown or ctx
// cancellation. Start must run in another goroutine. Use a deadline and
// always collect the return value of Start for the final shutdown result.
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
