<h1 align="center">
  <picture>
    <source media="(prefers-reduced-motion: reduce)" srcset="assets/banner.jpg">
    <img src="assets/banner.gif" width="100%" alt="Protoflow · A folded kingfisher flies alongside a stream of messages">
  </picture>
</h1>

[![Go Reference](https://pkg.go.dev/badge/github.com/drblury/protoflow.svg)](https://pkg.go.dev/github.com/drblury/protoflow)
[![CI](https://github.com/DrBlury/protoflow/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/DrBlury/protoflow/actions/workflows/ci.yml)
[![Coverage](https://codecov.io/gh/DrBlury/protoflow/branch/main/graph/badge.svg)](https://codecov.io/gh/DrBlury/protoflow)
[![Latest Tag](https://img.shields.io/github/v/tag/DrBlury/protoflow?sort=semver&label=latest%20tag)](https://github.com/DrBlury/protoflow/tags)
[![License](https://img.shields.io/github/license/DrBlury/protoflow)](LICENSE)

**Write a typed Go handler for a message and choose how it travels.** Protoflow connects Protobuf and JSON handlers to [Watermill](https://watermill.io/) and manages the router, publishers and subscribers.

[Quick start](#quick-start) · [Watch a parcel](#trace-and-recover-a-parcel) · [Multi-topic handlers](docs/handlers/routing.md) · [HTTP to events](docs/http-to-events.md) · [Transports](#supported-transports) · [Middleware](#default-middleware-stack) · [Examples](#examples)

## Trace and recover a parcel

From a checkout with Go 1.26+, cgo and a C compiler, start the [parcel service](examples/operations/main.go).

```sh
go run ./examples/operations
```

1. Open [the console](http://127.0.0.1:8081/). The demo prints the path of a private token file. If you already set `PROTOFLOW_OPERATIONS_TOKEN`, use that credential.
2. Select **Dead letters**, unlock the console and choose `labels.print`. The first label failed once. The audit handler has already received its copy.
3. Review the message and choose **Replay message**. Under **Live flow**, follow `parcel-1001`. Select a message ID to isolate one delivery or export its metadata. Stop with Ctrl+C to remove the disposable queue.

[![Parcel dispatch timeline showing separate label and audit deliveries and a recovered label](assets/parcel-trace.png)](docs/operations.md)

[Multi-topic handlers](docs/handlers/routing.md) run once per input delivery and publish each result to every output. Each branch has its own delivery ID. Retry a partial fan-out with idempotent downstream effects. The [operator guide](docs/operations.md) covers read-only credentials, the 512-event window and native SQLite and PostgreSQL queue replay.

## Follow an order event

| Stage | What happens |
| --- | --- |
| Subscribe | Bind `orders.created` to a handler for `*models.OrderCreated`. Start with an in-memory channel to try it locally. |
| Process | Read the decoded message from `evt.Payload`. Use the event logger to record the order ID and OpenTelemetry to trace the call. |
| Recover | Retry transient failures with exponential backoff. Route unprocessable protobuf messages to `orders.poison` for inspection. |

[Hatch](https://github.com/DrBlury/hatch) can scaffold a service. [APIWeaver](https://github.com/DrBlury/apiweaver) supplies the HTTP request ID. Protoflow carries it to a worker through broker metadata. [Follow a request](docs/http-to-events.md) from `X-Request-ID` to a saved receipt.

### Handle retries and competing writes

When a client loses a response, a second submission can otherwise reserve the same stock twice. The optional [command journal](docs/command-journal.md) accepts an idempotency key, keeps per-scope order in SQLite or PostgreSQL and retries delivery until a worker commits the decision. [Run the service test](journal/service_test.go) with `go test -race -v ./journal`.

## Quick Start

Run a complete round trip from a checkout with Go 1.26 or later. The [example](examples/simple/main.go) subscribes, publishes an order through an in-memory channel, prints `Receipt created for order-1042` and shuts down.

```sh
go run ./examples/simple
```

Try the [loopback HTTP example](examples/http/main.go) with `go run ./examples/http`. Check the worker from another terminal.

```sh
curl -i http://127.0.0.1:8080/readyz
curl -i -H 'Content-Type: application/json' -d '{"id":"A-1042"}' http://127.0.0.1:8080/orders
```

Look for `204` on the probe and `202` on the order. The worker logs the ID returned in `X-Request-ID`. Stop with Ctrl+C.

To follow the current branch documentation, run `go get github.com/drblury/protoflow@main` and commit the resolved version in your application's module files. The example below uses your generated `models.OrderCreated` type.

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

For a combined API and worker, use `svc.StartContext(workerCtx)` in a goroutine when the host already handles process signals. Use `svc.WaitReady(startupCtx)` before publishing and `svc.Ready(ctx)` for a local readiness probe. Core NATS and JetStream report a temporary disconnection as `ErrTransportDisconnected` and recover readiness after reconnecting. Losing a subscription permanently stops the service and returns `ErrSubscriptionLost`. [Lifecycle guidance](docs/configuration/README.md#service-lifecycle) covers startup failures and shutdown.

### Publish from a request

```go
ctx := protoflow.ContextWithCorrelationID(r.Context(), requestID)
err := svc.PublishJSON(ctx, "orders.created", order, protoflow.NewMetadata("origin", "api"))
if err != nil {
    http.Error(w, "publish failed", http.StatusServiceUnavailable)
    return
}
w.WriteHeader(http.StatusAccepted)
```

Use `RegisterJSONHandler` for this payload. A handler can read the ID from `evt.CorrelationID()` or `protoflow.CorrelationIDFromContext(ctx)`. Passing its context to `PublishProto` or `PublishData` carries the same ID into a protobuf message or CloudEvent. [Compare payload contracts](docs/http-to-events.md#choose-a-payload-contract).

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

## Examples

| Run from the checkout | What to expect |
| --- | --- |
| `go run ./examples/operations` | Web and shop orders, a label printer failure and a live replay console |
| `go run ./examples/simple` | A single delivery over an in-memory channel |
| `go run ./examples/http` | A loopback order API and JSON worker |
| `go run ./examples/sqlite` | Immediate and delayed jobs in an isolated temporary database |
| `go run ./examples/hooks` | Lifecycle hooks with real handler names and retry counts |
| `go run ./examples/dlq_metrics` | A local Prometheus endpoint showing successful poison forwards |
| `go run ./examples/json` | A RabbitMQ worker using `RABBITMQ_URL` |
| `go run ./examples/nats-cloudevents-delayed` | Scheduled CloudEvents on a JetStream server using `NATS_URL` |
| `go run ./examples/full` | A Kafka service with custom middleware and a sample validator |

## Developer guides

- [Handlers](docs/handlers/README.md) covers JSON, protobuf, metadata, logging and error classification.
- [Configuration](docs/configuration/README.md) describes transports, timeouts, retries and custom middleware.
- [Development](docs/development/README.md) lists the Go and Task commands. The [broker suite](scripts/test-brokers.sh) runs with disposable PostgreSQL and NATS containers.
- [Contributing](CONTRIBUTING.md) explains how to test a change, keep credentials out of logs and review delivery guarantees.

- [Draw the kingfisher](tools/banner) explains the 3D model, the custom renderer and the animated banner.

## License

Protoflow is available under the [MIT License](LICENSE).
