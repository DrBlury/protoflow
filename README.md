# ![Protoflow](assets/banner.jpg)

[![Go Reference](https://pkg.go.dev/badge/github.com/drblury/protoflow.svg)](https://pkg.go.dev/github.com/drblury/protoflow)
[![CI](https://github.com/DrBlury/protoflow/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/DrBlury/protoflow/actions/workflows/ci.yml)
[![Coverage](https://codecov.io/gh/DrBlury/protoflow/branch/main/graph/badge.svg)](https://codecov.io/gh/DrBlury/protoflow)
[![Latest Tag](https://img.shields.io/github/v/tag/DrBlury/protoflow?sort=semver&label=latest%20tag)](https://github.com/DrBlury/protoflow/tags)
[![License](https://img.shields.io/github/license/DrBlury/protoflow)](LICENSE)

**Write a typed Go handler for a message and choose how it travels.** Protoflow connects Protobuf and JSON handlers to [Watermill](https://watermill.io/) and manages the router, publishers and subscribers.

[Quick start](#quick-start) · [Transports](#supported-transports) · [Middleware](#default-middleware-stack) · [Examples](#examples)

## Follow an order event

| Stage | What happens |
| --- | --- |
| Subscribe | Bind `orders.created` to a handler for `*models.OrderCreated`. Start with an in-memory channel to try it locally. |
| Process | Read the decoded message from `evt.Payload`. Use the event logger to record the order ID and OpenTelemetry to trace the call. |
| Recover | Retry transient failures with exponential backoff. Route unprocessable protobuf messages to `orders.poison` for inspection. |

Use [Hatch](https://github.com/DrBlury/hatch) to scaffold a service, or add Protoflow to an existing Go module below.

## Quick Start

Run a complete round trip from a checkout with Go 1.26 or later. The [example](examples/simple/main.go) subscribes, publishes an order through an in-memory channel, prints `Receipt created for order-1042` and shuts down.

```sh
go run ./examples/simple
```

To add Protoflow to a service, run `go get github.com/drblury/protoflow`. The following example uses your generated `models.OrderCreated` type.

```go
// 1. Choose a built-in transport. No registration import is needed.
cfg := &protoflow.Config{
    PubSubSystem: "channel", // Use in-memory channel for testing
    PoisonQueue:  "orders.poison",
}

// 2. Use your preferred logger (slog, logrus, zerolog, etc.)
logger := protoflow.NewSlogServiceLogger(slog.Default())
svc, err := protoflow.TryNewService(cfg, logger, ctx, protoflow.ServiceDependencies{})
if err != nil {
    return err
}
defer svc.Stop()

// 3. Register a strongly-typed handler
if err := protoflow.RegisterProtoHandler(svc, protoflow.ProtoHandlerRegistration[*models.OrderCreated]{
    Name:         "orders-created",
    ConsumeQueue: "orders.created",
    Handler: func(ctx context.Context, evt protoflow.ProtoMessageContext[*models.OrderCreated]) ([]protoflow.ProtoMessageOutput, error) {
        evt.Logger.Info("Order received", protoflow.LogFields{"id": evt.Payload.OrderId})
        return nil, nil
    },
}); err != nil {
    return err
}

// 4. Run until cancellation or a shutdown signal.
return svc.Start(ctx)
```

When publishing in the same process, run `Start` in a goroutine and select between `svc.Running()`, the result of `Start` and your context. The example shows how to avoid losing the first message and how to handle a failed startup.

Want to emit events? Need metadata handling? Check out the [Handlers Guide](docs/handlers/README.md).

## Supported Transports

| Transport | Config Value | Use Case |
|-----------|--------------|----------|
| Go Channels | `"channel"` | Testing, local development |
| Kafka | `"kafka"` | High-throughput streaming |
| RabbitMQ | `"rabbitmq"` | Traditional message queuing |
| AWS SNS/SQS | `"aws"` | Cloud-native pub/sub |
| Core NATS | `"nats"` | Live fan-out or queue groups |
| NATS JetStream | `"nats-jetstream"` | Durable subscriptions and delayed delivery |
| SQLite | `"sqlite"` | Embedded persistent queues |
| PostgreSQL | `"postgres"` | Shared SQL queues |
| HTTP | `"http"` | Request/response patterns |
| File I/O | `"io"` | Simple message persistence |

## Default Middleware Stack

The default chain adds correlation IDs, logs message IDs and sizes, starts OpenTelemetry spans and records Prometheus metrics when enabled. An optional poison queue wraps protobuf validation and handling. Transient errors use exponential backoff. Outgoing messages go through the configured outbox. The innermost middleware converts handler panics into errors.

CloudEvents use `<event-type>.dead` for dead letters. Forwarded events retain their original ID and type. Each forwarded delivery has its own transport ID. A failed forward returns an error to the router.

See [configuration and delivery settings](docs/configuration/README.md) for retry limits, listener addresses, JetStream durability and custom middleware.

## Logging

`protoflow.ServiceLogger` unifies logging across the router, middleware, and transports. Wrap your favorite logger and pass it to `NewService`:

- **`protoflow.NewSlogServiceLogger`**: Adapts `log/slog` (standard library).
- **`protoflow.NewEntryServiceLogger`**: Adapts structured loggers (logrus, zerolog) via `EntryLoggerAdapter[T]`.

```go
svc := protoflow.NewService(cfg,
    protoflow.NewEntryServiceLogger(myLogrusEntry),
    ctx,
    protoflow.ServiceDependencies{},
)
```

## Error Handling

Protoflow provides `TryNewService` for error-returning service creation:

```go
svc, err := protoflow.TryNewService(cfg, logger, ctx, deps)
if err != nil {
    // Handle protoflow.ConfigValidationError, etc.
}
```

## Documentation

- [**Handlers Guide**](docs/handlers/README.md): Typed handlers, metadata, and publishing.
- [**Configuration Guide**](docs/configuration/README.md): Transports, middleware, and dependency injection.
- [**Development Guide**](docs/development/README.md): Local development, testing, and Taskfile workflow.

## Examples

Check out `examples/` for runnable code:

- `simple`: Basic Protoflow usage with Go Channels.
- `json`: Typed JSON handlers with metadata enrichment.
- `proto`: Protobuf handlers with generated models.
- `full`: Comprehensive example with custom middleware, validators, and outbox.

Run them with: `go run ./examples/<name>`

## Development Workflow

We use `task` (Taskfile) to manage development:

- `task lint`: Run golangci-lint
- `task test`: Run full test suite

See the [Development Guide](docs/development/README.md) for details.

## Contributing

1. Fork the repo and branch from `main`.
2. Run `task lint` and `task test` before opening a PR.
3. Add or update docs in `docs/` for new features.
4. Keep commits focused with context in PR descriptions.

## License

Protoflow is available under the [MIT License](LICENSE).
