# Configuration Guide

Protoflow centralizes broker wiring, middleware, and dependencies via `protoflow.Config` and `protoflow.ServiceDependencies`.

## Transport Selection

All ten built-in transports are registered on import of `github.com/drblury/protoflow`. Set `Config.PubSubSystem` to choose one. An empty value selects `channel`. The aliases `gochannel` and `postgresql` also work.

### Go Channel (`"channel"`)

In-memory transport for testing and local development. No configuration needed.

```go
cfg := &protoflow.Config{
    PubSubSystem: "channel",
    PoisonQueue:  "failed.messages",
}
```

### Kafka (`"kafka"`)

| Field | Purpose |
|:------|:--------|
| `KafkaBrokers` | List of brokers (e.g., `[]string{"localhost:9092"}`) |
| `KafkaConsumerGroup` | Consumer group name |
| `KafkaClientID` | Shared producer and consumer identifier |
| `KafkaInitialOffset` | `oldest` or `newest` for a group without committed offsets. Empty uses the driver default. |

```go
cfg := &protoflow.Config{
    PubSubSystem:       "kafka",
    KafkaBrokers:       []string{"localhost:9092"},
    KafkaConsumerGroup: "my-service",
    PoisonQueue:        "failed.messages",
}
```

### RabbitMQ (`"rabbitmq"`)

| Field | Purpose |
|:------|:--------|
| `RabbitMQURL` | Connection URL (e.g., `amqp://user:pass@host:5672/vhost`) |

```go
cfg := &protoflow.Config{
    PubSubSystem: "rabbitmq",
    RabbitMQURL:  "amqp://guest:guest@localhost:5672/",
    PoisonQueue:  "failed.messages",
}
```

Startup logs omit connection settings. `Config.String` and structured `slog` output redact URL credentials and query strings. Review application error logs separately.

### AWS SNS/SQS (`"aws"`)

| Field | Purpose |
|:------|:--------|
| `AWSRegion` | AWS Region (required) |
| `AWSAccountID` | Account ID for ARNs |
| `AWSEndpoint` | Custom endpoint for LocalStack |
| `AWSAccessKeyID` | Explicit credentials (optional) |
| `AWSSecretAccessKey` | Explicit credentials (optional) |

```go
cfg := &protoflow.Config{
    PubSubSystem: "aws",
    AWSRegion:    "us-east-1",
    AWSAccountID: "123456789012",
    AWSEndpoint:  "http://localhost:4566", // LocalStack
    PoisonQueue:  "failed-messages",
}
```

### NATS (`"nats"`)

| Field | Purpose |
|:------|:--------|
| `NATSURL` | Connection URL (e.g., `nats://localhost:4222`) |

```go
cfg := &protoflow.Config{
    PubSubSystem: "nats",
    NATSURL:      "nats://localhost:4222",
    PoisonQueue:  "failed.messages",
}
```

Core NATS works without JetStream. Set `NATSConsumerGroup` to distribute deliveries across replicas. Leave it empty for broadcast. Startup waits for broker confirmation of each subscription.

### NATS JetStream (`"nats-jetstream"`)

```go
cfg := &protoflow.Config{
    PubSubSystem:      "nats-jetstream",
    NATSURL:           os.Getenv("NATS_URL"),
    NATSStreamName:    "ORDERS",
    NATSConsumerGroup: "receipts",
    NATSMaxDeliver:    5,
    NATSAckWait:       45 * time.Second,
}
```

The stream defaults to `PROTOFLOW`, with subjects under `PROTOFLOW.>`. Dotted topics work directly. A group shares one durable per topic across replicas. A different group gets an independent durable. Leave the group empty to keep previous durable names for simple topics. New durables default to three deliveries and a 30-second acknowledgement window. Choose a window long enough to finish in-process retries.

An existing stream keeps its storage and retention settings. It must cover the selected namespace. Change an incompatible durable through your broker tooling or use a new group. A new durable starts at the beginning of retained history.

### HTTP (`"http"`)

| Field | Purpose |
|:------|:--------|
| `HTTPServerAddress` | Server address for receiving messages |
| `HTTPPublisherURL` | Base URL for publishing messages |
| `HTTPMaxMessageBytes` | Maximum request size, 8 MiB by default. Larger requests receive HTTP 413. |

```go
cfg := &protoflow.Config{
    PubSubSystem:      "http",
    HTTPServerAddress: "127.0.0.1:8080",
    HTTPPublisherURL:  "http://localhost:8080",
    PoisonQueue:       "failed.messages",
}
```

### File I/O (`"io"`)

| Field | Purpose |
|:------|:--------|
| `IOFile` | File path for message persistence (default: `messages.log`) |

```go
cfg := &protoflow.Config{
    PubSubSystem: "io",
    IOFile:       "/var/log/messages.log",
    PoisonQueue:  "failed.messages",
}
```

### SQLite (`"sqlite"`)

Embedded database transport with delayed message support and built-in DLQ management.

| Field | Purpose |
|:------|:--------|
| `SQLiteFile` | Path to SQLite database file (use `:memory:` for in-memory) |

```go
cfg := &protoflow.Config{
    PubSubSystem: "sqlite",
    SQLiteFile:   "/var/lib/myapp/queue.db",
    PoisonQueue:  "failed.messages",
}
```

**Delayed Messages:** SQLite supports scheduling messages for future processing:

```go
msg := message.NewMessage(protoflow.CreateULID(), payload)
msg.Metadata.Set("protoflow_delay", "30s")  // Process after 30 seconds
msg.Metadata.Set("protoflow_delay", "5m")   // Process after 5 minutes
```

**Note:** See [Transport Comparison Guide](../transports/README.md) for detailed feature comparison.

### PostgreSQL (`"postgres"`)

Set `PostgresURL` to a PostgreSQL connection string. Protoflow creates its queue tables in the `protoflow` schema. The database role must be able to create that schema and the tables on initial startup.

`Config.PostgresMaxOpenConns` bounds the queue pool per process. Zero selects ten. Allow at least three, and reserve room for any separate application pool and replicas during rolling updates. In transactional mode, two slots stay outside the callback concurrency limit for claiming, renewal and settlement.

### SQL delivery limits

`Config.SQLMaxDeliver` counts **total native deliveries**, including the initial delivery. For the built-in SQLite and PostgreSQL transports, set it to 1 through 16. Zero retains the transport default. The limit applies when the subscriber returns a negative acknowledgement. A [PostgreSQL lease takeover](../transactional-workers.md#operate-replicas) can repeat an attempt after process loss without recording a failure. A successful poison forward takes a separate path. Leave `PoisonQueue` empty to use native dead letters.

| Setting | SQLite | PostgreSQL |
| --- | --- | --- |
| `0` or omitted | 1 delivery | 4 deliveries |
| `1` | Move on first failed delivery | Move on first failed delivery |
| `2` | Retry once after a second | Retry once after a second |

```go
cfg := &protoflow.Config{
    PubSubSystem:    "sqlite",
    SQLiteFile:     "queue.db",
    SQLMaxDeliver:  2,
    RetryMaxRetries: 1,
}
```

With the default middleware and a retryable error, this example can call a persistently failing handler four times. Each of the two deliveries gets its first call and one retry. The trace records two failures. The dead letter has `retry_count: 1` because it counts native redeliveries. SQLite waits 1, 2, 3 seconds and so on. PostgreSQL waits 1, 2, 4 seconds and so on. Polling and processing can increase the elapsed time.

Setting `RetryMaxRetries` to zero in Protoflow’s default chain selects the library default of five retries. For a single handler invocation on each delivery, install a custom chain without retry middleware. Configure every worker sharing the queue consistently. Lease expiry, a worker crash or a manual replay can cause additional work. Keep side effects idempotent and [verify replay by message ID](../operations.md#recover-a-delivery).

## PostgreSQL transactions

Transactional work uses [database-side timeouts](../transactional-workers.md#a-frozen-worker-can-still-hold-locks). `Config.PostgresTimeouts.Statement` and `Config.PostgresTimeouts.Idle` default to 15 seconds each. They bound one SQL command and the gap between commands in a transaction. Use a separate context deadline for the whole operation.

Set `ServiceDependencies.PostgresTransactions` to commit handler writes through `postgres.Tx(ctx)` with the inbox and output queues. Set `PublishOnly` on the API replicas only. `Instance` adds a replica label to protected activity. [Read the crash matrix, setup and shutdown sequence](../transactional-workers.md) before enabling this mode. It uses native SQL retries and dead letters for all handler formats, including CloudEvents.

## Service lifecycle

Use `TryNewService` for configuration, transport and middleware construction errors. The HTTP message transport binds during construction. Register handlers, HTTP routes and middleware before `Start`. Check every registration error. Handler names must be unique. Dispose of an unused service with `Stop` if registration fails.

For a dedicated worker, return `svc.Start(ctx)`. This method handles SIGINT and SIGTERM. If the application manages its own signals, run `svc.StartContext(workerCtx)` instead. It uses only context cancellation and `Stop()` to request shutdown. For a service that also publishes or serves HTTP, run the worker in a separate goroutine. The [standalone example](../../examples/simple/main.go) demonstrates the full startup and shutdown path.

```go
done := make(chan error, 1)
go func() { done <- svc.Start(ctx) }()
startup, cancel := context.WithTimeout(ctx, 10*time.Second)
err := svc.WaitReady(startup)
cancel()
if err != nil {
    svc.Stop()
    return errors.Join(err, <-done)
}
// Begin serving. Monitor done for unexpected exits.
// After draining requests, call svc.Stop() and collect <-done once.
```

| API | Meaning |
| --- | --- |
| `WaitReady(ctx)` | Blocks until subscription, startup failure, shutdown or the caller's deadline |
| `Ready(ctx)` | Returns immediately. Suitable for a local readiness probe. No broker round trip |
| `Running()` | One-time signal that subscriptions succeeded. It stays closed after shutdown and can remain open on failed startup |
| `Stop()` | Requests shutdown. Safe to repeat, including before startup |

Use `errors.Is` to distinguish `ErrServiceNotReady`, `ErrTransportDisconnected`, `ErrServiceStopped` and the caller's context errors. A failed startup can expose the underlying cause through `WaitReady`. The result of `Start` also reports shutdown errors. Starting the same service twice or registering handlers while it is running returns `ErrServiceStarted`.

Core NATS and JetStream expose the client’s connection state. When either side is disconnected, `Ready` and an already-started `WaitReady` return `ErrTransportDisconnected` immediately. Keep the service running during a temporary outage. A later check succeeds when the clients reconnect. Hatch uses this signal to return HTTP 503 on `/readyz` while keeping `/healthz` available. The check is local. It cannot detect an outage before the client notices it, verify permissions or guarantee the next write.

Other adapters report lifecycle readiness unless their publisher or subscriber implements `protoflow.TransportConnectionStatus`. Implement `TransportConnected() bool` using a concurrency-safe local state read. Avoid network calls in this method. Use separate, bounded probes when a remote round trip is required.

All registered subscriptions must open before any handler processes a delivery. If an input closes unexpectedly, including just one branch of a multi-step workflow, the service stops. Check `errors.Is(err, protoflow.ErrSubscriptionLost)` on the worker result to distinguish this failure from intentional shutdown. The error identifies the affected handler and topic. Rebuild the service before restarting it.

JetStream reports a deleted durable or stream as `ErrSubscriptionLost`. If a pull has no responders, the fetch loop makes a bounded consumer lookup to confirm deletion. Transient disconnects and leadership changes remain retryable. Check retention before restarting because a replacement durable can replay earlier messages.

For a host-managed shutdown, mark the API unavailable first. Drain outstanding requests with a bounded HTTP shutdown while the worker context remains live. Then cancel the worker context or call `Stop()` and collect the worker result before releasing dependencies. A custom subscriber should stop forwarding and close its output when its subscription context is cancelled. Always check individual publish errors. A ready local process can still lose its broker connection.

## Common Configuration

| Field | Description |
|:------|:------------|
| `PoisonQueue` | Optional queue for unprocessable messages. Empty disables the default poison middleware. |
| `HTTPBindHost` | Numeric IPv4 or IPv6 address for the dashboard and HTTP handlers. Empty listens on all interfaces. |
| `MetricsBindHost` | Optional address for a separate metrics listener. Shared dashboard and metrics ports require the same address. |
| `RetryMaxRetries` | Additional attempts in one delivery for the default retry middleware. Zero uses five. |
| `SQLMaxDeliver` | [Total native SQL deliveries](#sql-delivery-limits) before moving a negatively acknowledged row to dead letters. |
| `RetryInitialInterval` | Initial retry delay (default: 1s) |
| `RetryMaxInterval` | Max retry backoff (default: 16s) |
| `MetricsEnabled` | Enable Prometheus metrics |
| `MetricsPort` | Port for `/metrics` endpoint |
| `WebUIEnabled` | Enable handler introspection API |
| `WebUIPort` | Port for WebUI API (default: 8081) |
| `OperationsToken` | Optional dedicated 32–256 character bearer token for [event traces and SQL dead-letter replay](../operations.md). Requires `WebUIEnabled`. |
| `OperationsReadToken` | Optional distinct token for read-only inspection. Set it alone to disable all replay access. It follows the same format as `OperationsToken`. |
| `WebUICORSAllowedOrigins` | Allowed origins for the public handler summary (e.g., `["*"]` or `["https://example.com"]`) |

The metrics and handler endpoints have no built-in authentication. Set `HTTPBindHost: "127.0.0.1"` for private development. `WebUIEnabled` exposes the read-only `/api/handlers` endpoint. Supply `ServiceDependencies.Dashboard` to mount a page at `/`. The operations routes require a separate token and same-origin browser requests.

CloudEvents preserve the event ID across retries. `RegisterCloudEventsHandler` accepts a display name and a positive `MaxAttempts` override. The default is three total attempts, including the first delivery. Size the retry budget to cover the intended attempts. Outside PostgreSQL transactional mode, failed events are forwarded to `<event-type>.dead` with their original type and source. If forwarding fails, the router gets an error. Broker redelivery depends on the selected transport. SQLite, PostgreSQL and JetStream support the `PublishEventAfter` delay field.

## Configuration Validation

Protoflow validates configuration at service creation:

```go
// Panics on invalid config
svc := protoflow.NewService(cfg, logger, ctx, deps)

// Returns error on invalid config
svc, err := protoflow.TryNewService(cfg, logger, ctx, deps)
if err != nil {
    var validationErr protoflow.ConfigValidationError
    if errors.As(err, &validationErr) {
        // Handle validation error
    }
}
```

You can also validate manually:

```go
if err := protoflow.ValidateConfig(cfg); err != nil {
    log.Fatal(err)
}
```

## Service Dependencies

`protoflow.ServiceDependencies` injects custom behavior:

```go
svc := protoflow.NewService(cfg, logger, ctx, protoflow.ServiceDependencies{
    Validator:                 myProtoValidator,
    Outbox:                    myOutboxStore,
    Middlewares:               []protoflow.MiddlewareRegistration{...},
    DisableDefaultMiddlewares: false,
    TransportFactory:          myCustomFactory,
    ErrorClassifier:           myErrorClassifier,
})
```

### Available Dependencies

| Field | Type | Purpose |
|:------|:-----|:--------|
| `Validator` | `ProtoValidator` | Custom protobuf validation |
| `Outbox` | `OutboxStore` | Persist events before publishing |
| `Middlewares` | `[]MiddlewareRegistration` | Additional middleware |
| `DisableDefaultMiddlewares` | `bool` | Skip default middleware stack |
| `TransportFactory` | `TransportFactory` | Custom transport implementation |
| `ErrorClassifier` | `ErrorClassifier` | Classify errors in handler statistics |

## Custom Transports

Implement `TransportFactory` to add your own transport:

```go
type gcpPubSubFactory struct {
    client *pubsub.Client
}

func (f *gcpPubSubFactory) Build(ctx context.Context, conf *protoflow.Config, logger watermill.LoggerAdapter) (protoflow.Transport, error) {
    pub := newGCPPublisher(f.client, logger)
    sub := newGCPSubscriber(f.client, conf, logger)
    return protoflow.Transport{Publisher: pub, Subscriber: sub}, nil
}

svc := protoflow.NewService(cfg, logger, ctx, protoflow.ServiceDependencies{
    TransportFactory: &gcpPubSubFactory{client: client},
})
```

## Default Middleware Order

1. Correlation ID injector
2. Message ID and size logging
3. OpenTelemetry tracing
4. Prometheus metrics
5. Optional poison queue forwarder
6. Protobuf validation
7. Retry with exponential backoff
8. Outbox persistence
9. Panic recoverer

Override by setting `DisableDefaultMiddlewares: true` and providing your own `Middlewares` slice.
