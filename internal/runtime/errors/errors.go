package errors

import sterrors "errors"

var (
	ErrUnprocessable               = sterrors.New("protoflow: unprocessable message")
	ErrSubscriptionLost            = sterrors.New("protoflow: subscription lost")
	ErrServiceNotReady             = sterrors.New("protoflow: service is not ready")
	ErrTransportDisconnected       = sterrors.New("protoflow: transport disconnected")
	ErrServiceStopped              = sterrors.New("protoflow: service stopped")
	ErrServiceStarted              = sterrors.New("protoflow: service already started")
	ErrSubscriberRequired          = sterrors.New("protoflow: subscriber is required")
	ErrServiceRequired             = sterrors.New("protoflow: event service is required")
	ErrHandlerRequired             = sterrors.New("protoflow: handler function is required")
	ErrConsumeQueueRequired        = sterrors.New("protoflow: consume queue is required")
	ErrHandlerNameRequired         = sterrors.New("protoflow: handler name is required")
	ErrConsumeMessageTypeRequired  = sterrors.New("protoflow: consume message type is required")
	ErrConsumeMessagePointerNeeded = sterrors.New("protoflow: consume message type must be a pointer")
	ErrPublisherRequired           = sterrors.New("protoflow: publisher is required")
	ErrTopicRequired               = sterrors.New("protoflow: topic is required")
	ErrConfigRequired              = sterrors.New("protoflow: configuration is required")
	ErrLoggerRequired              = sterrors.New("protoflow: logger is required")
	ErrEventPayloadRequired        = sterrors.New("protoflow: event payload is required")
)

// ConfigValidationError wraps configuration validation errors with additional context.
type ConfigValidationError struct {
	Err error
}

func (e ConfigValidationError) Error() string {
	return "protoflow: invalid configuration: " + e.Err.Error()
}

func (e ConfigValidationError) Unwrap() error {
	return e.Err
}

// NewConfigValidationError creates a configuration validation error.
func NewConfigValidationError(err error) error {
	if err == nil {
		return nil
	}
	return ConfigValidationError{Err: err}
}

// DecodeError keeps payload fragments out of logs and poison headers while
// preserving the codec error for callers using errors.As.
type DecodeError struct {
	Format string
	Err    error
}

func (e *DecodeError) Error() string        { return "protoflow: failed to decode " + e.Format + " payload" }
func (e *DecodeError) Unwrap() error        { return e.Err }
func (e *DecodeError) Is(target error) bool { return target == ErrUnprocessable }
