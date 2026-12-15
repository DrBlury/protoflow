// Package protoflow connects typed JSON, protobuf and CloudEvents handlers to
// Watermill. Importing the package registers the built-in transports.
//
// # Service lifecycle
//
// Create a service with TryNewService. Register all handlers before calling
// Service.Start. For an HTTP API that also publishes events, start the worker
// in another goroutine and call Service.WaitReady with a deadline. Use
// Service.Ready for a local readiness probe. Use Service.StartContext when
// the host owns process signals. A lost subscription stops the service with
// ErrSubscriptionLost. Request shutdown with Service.Stop
// or cancel the parent context, then collect the result of Service.Start.
//
// # Request correlation
//
// Call ContextWithCorrelationID to carry an HTTP request ID into PublishJSON,
// PublishProto, PublishData or Publish. The default middleware restores the ID
// from broker metadata and exposes it through CorrelationIDFromContext. An
// explicit message ID in MetadataKeyCorrelationID takes precedence over an
// inherited correlation ID.
//
// # Delivery
//
// Return output messages from a typed handler or use a publisher directly.
// Handlers should tolerate redelivery. The default middleware retries transient
// errors. Configure a poison queue for invalid typed messages. A forwarded
// poison message carries its source UUID in MetadataKeyOriginalUUID. CloudEvents
// use the event type plus the .dead suffix for dead letters.
package protoflow
