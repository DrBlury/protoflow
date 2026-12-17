// Package runtime implements the service exposed by the public protoflow package.
//
// Register handlers before starting the service. StartContext runs until
// cancellation, shutdown or a service error. WaitReady checks startup.
// Readiness is distinct from the health of every remote dependency.
//
// DefaultMiddlewares defines the order of correlation, message logging,
// tracing, optional metrics, poison routing, validation and retries. The
// logging middleware records identifiers and sizes. Supplying an OutboxStore
// lets the application store outgoing messages. It does not join arbitrary
// database writes to a broker transaction.
//
// Transactional PostgreSQL handlers use the inbox and the provided SQL
// transaction. Receipt, participating writes and outputs can commit together.
// A redelivery can run code again. Remote effects need their own retry policy.
//
// The operations HTTP endpoints expose queue inspection and recovery where
// supported by the transport. Keep the listener and public statistics behind
// appropriate network controls even with operator access configured.
package runtime
