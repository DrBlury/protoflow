# Configure a service

Choose one [transport](../transports/README.md) per service. Use `protoflow.Config` for connection and delivery settings. Put application hooks and optional features in `protoflow.ServiceDependencies`. Check the return values from construction, handler registration, startup and publication.

## Transport selection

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

The service creation message omits connection settings. `Config.String` and structured `slog` output redact URL passwords and query strings. Host names, paths and some usernames may remain visible. Review driver and application error logs separately.

### AWS SNS/SQS (`"aws"`)

| Field | Purpose |
|:------|:--------|
| `AWSRegion` | AWS Region (required) |
| `AWSAccountID` | Required for generated topic ARNs on AWS. Supply your test account ID for a local endpoint. |
| `AWSEndpoint` | An explicit endpoint overrides the SDK setting for both SNS and SQS. Check both destinations before sending anything. |
| `AWSAccessKeyID` | Supply with `AWSSecretAccessKey` for static credentials. |
| `AWSSecretAccessKey` | Omit both fields to use the SDK credential chain. Supplying only one fails configuration validation. |

```go
cfg := &protoflow.Config{
    PubSubSystem:       "aws",
    AWSRegion:          "us-east-1",
    AWSAccountID:       "000000000000",
    AWSEndpoint:        "http://127.0.0.1:4566", // Local emulator only
    AWSAccessKeyID:     "test",
    AWSSecretAccessKey: "test",
    PoisonQueue:        "failed-messages",
}
```

These placeholder credentials are for a local emulator only. For `AWSEndpoint` use an absolute HTTP or HTTPS URL with a host and no user information, query or fragment. [Endpoint tests](../../transport/aws/endpoint_test.go) cover client configuration. Verify delivery, access, retries and recovery separately in the intended environment. Use topic names valid for the SNS topic and its corresponding SQS queue. Check broker-specific routing for CloudEvents dead letters before relying on an automatic `.dead` suffix.

The adapter builds an SNS ARN from the region, account and topic. Pre-create the topics. Check permissions to read or create queues, set queue policies and subscribe. Existing resources may have policies that you need to preserve. The adapter can modify queue permissions. Use a dedicated queue for each topic. See the [SNS naming rules](https://docs.aws.amazon.com/sns/latest/api/API_CreateTopic.html) and [SQS naming rules](https://docs.aws.amazon.com/AWSSimpleQueueService/latest/APIReference/API_CreateQueue.html). A short name such as `orders-created` works for both standard resources.

#### Try an order on Moto

This [example](../../examples/proto/main.go) creates unique resources on a disposable emulator, sends a Protobuf order encoded as ProtoJSON and checks the processed order and correlation ID. From the repository root with Docker running, run the following in a POSIX shell. The subshell removes only the container it started.

```sh
(
  set -eu
  moto=$(docker run --rm -d -p 127.0.0.1::5000 motoserver/moto:5.1.12)
  trap 'docker rm -f "$moto" >/dev/null' EXIT
  export PROTOFLOW_TEST_MOTO_URL="http://$(docker port "$moto" 5000/tcp)"
  for attempt in 1 2 3 4 5 6 7 8 9 10; do
    if curl -fs "$PROTOFLOW_TEST_MOTO_URL/" >/dev/null; then break; fi
    sleep 1
  done
  curl -fsS "$PROTOFLOW_TEST_MOTO_URL/" >/dev/null
  go run ./examples/proto
)
```

Look for `Order A-1042 processed through both SNS topics and SQS queues`. Without that environment variable the example expects an emulator at `http://127.0.0.1:4566`. The [automated test](../../examples/proto/main_test.go) sets conflicting SDK endpoints to verify the override. Managed AWS permissions, quotas, visibility timeouts and redrive policies need separate tests.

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

### NATS JetStream

Select `nats-jetstream` and set `NATS_URL` to your broker's address in this example.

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
| `IOFile` | Append-only file. Defaults to `messages.log`. Resubscription starts at the beginning. |

```go
cfg := &protoflow.Config{
    PubSubSystem: "io",
    IOFile:       "/var/log/messages.log",
    PoisonQueue:  "failed.messages",
}
```

### SQLite (`"sqlite"`)

SQLite requires cgo and a C compiler. Use a persistent file to keep delayed messages and dead letters across restarts. The default file is `protoflow_queue.db` in the working directory.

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

For a raw message on SQLite or PostgreSQL, set the delay before publication.

```go
msg := message.NewMessage(protoflow.CreateULID(), payload)
msg.Metadata.Set("protoflow_delay", "5m")
return svc.Publish(ctx, "reminders", msg)
```

See [delayed delivery](../roadmap-delayed-delivery.md) for other adapters and timing limits.

### PostgreSQL (`"postgres"`)

Set `PostgresURL` to a PostgreSQL connection string. By default the service creates its queue tables in the `protoflow` schema and needs the corresponding permissions. For restricted serving roles use [pre-applied migrations](../postgres-upgrades.md) and transactional mode.

`Config.PostgresMaxOpenConns` bounds the queue pool per process. Zero selects ten. An explicit limit must be 3–1,024. Reserve room for any separate application pool and replicas during rolling updates. In transactional mode, two slots stay outside the callback concurrency limit for claiming, renewal and settlement.

#### Verify a poison forward

The [PostgreSQL example](../../examples/postgres/main.go) publishes four immediate messages and one message eligible after five seconds. One immediate handler call returns `ErrUnprocessable`. In this example the poison middleware forwards that message to a separate topic. No worker consumes it.

From the checkout, run this in a POSIX shell with Docker and OpenSSL. Use a fresh container for each run because the example reuses fixed message IDs.

```sh
(
  set -eu
  POSTGRES_PASSWORD=$(openssl rand -hex 18)
  export POSTGRES_PASSWORD
  pg=$(docker run --rm -d -p 127.0.0.1::5432 -e POSTGRES_PASSWORD -e POSTGRES_DB=protoflow postgres:16-alpine)
  trap 'docker rm -f "$pg" >/dev/null' EXIT
  for attempt in 1 2 3 4 5 6 7 8 9 10; do
    if docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then break; fi
    sleep 1
  done
  export POSTGRES_URL="postgres://postgres:$POSTGRES_PASSWORD@$(docker port "$pg" 5432/tcp)/protoflow?sslmode=disable"
  go run ./examples/postgres
  docker exec "$pg" psql -U postgres -d protoflow -Aqt -c \
    "select topic,status,convert_from(payload,'UTF8') from protoflow.messages order by id"
)
```

Expect `postgres.poison|pending|fail-order`. This is a queued message on a different topic. For native SQL dead letters and replay, see [queue operations](../operations.md).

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

Set `ServiceDependencies.PostgresTransactions` to commit handler writes through `postgres.Tx(ctx)` with the inbox and output queues. Set `PublishOnly` on the API replicas only. `Instance` adds a replica label to protected activity. [Read the crash matrix, setup and shutdown sequence](../transactional-workers.md) before enabling this mode. It uses native SQL retries and dead letters for all handler formats, including CloudEvents. Keep `PoisonQueue` empty. A separate outbox and custom handler transports are incompatible with this mode.

Set `Config.PostgresRequireSchema` to require an existing verified schema. `Config.PostgresMaxInterruptions` defaults to zero, which records interruptions without automatically holding work. Choose a threshold from 1 to 1,000,000 only with a [review process](../interrupted-deliveries.md) in place. Both settings and `PostgresTimeouts` require transactional mode when explicitly enabled.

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

## Common configuration

| Field | Description |
|:------|:------------|
| `PoisonQueue` | Optional queue for unprocessable messages. Empty disables the default poison middleware. |
| `HTTPBindHost` | Numeric IPv4 or IPv6 address for the dashboard and HTTP handlers. Empty listens on all interfaces. |
| `MetricsBindHost` | Optional address for a separate metrics listener. Shared dashboard and metrics ports require the same address. |
| `RetryMaxRetries` | Additional attempts in one delivery for the default retry middleware. Zero uses five. |
| `SQLMaxDeliver` | [Total native SQL deliveries](#sql-delivery-limits) before moving a negatively acknowledged row to dead letters. |
| `RetryInitialInterval` | Initial retry delay (default: 1s) |
| `RetryMaxInterval` | Max retry backoff (default: 16s) |
| `MetricsEnabled` | Enable the metrics middleware in the default chain. |
| `MetricsPort` | Set a positive port with `MetricsEnabled` to mount `/metrics`. |
| `WebUIEnabled` | Enable the handler summary API. Supply a dashboard handler separately to serve the UI. |
| `WebUIPort` | Port for WebUI API (default: 8081) |
| `OperationsToken` | Optional dedicated bearer token of 32–256 visible ASCII characters without spaces for [event traces and SQL dead-letter replay](../operations.md). Requires `WebUIEnabled`. |
| `OperationsReadToken` | Optional distinct token for read-only inspection. In token-only deployments, set just the read token to disable replay. It follows the same format as `OperationsToken`. |
| `WebUICORSAllowedOrigins` | Allowed origins for the public handler summary (e.g., `["*"]` or `["https://example.com"]`) |

Metrics, the dashboard page and token-only handler summaries can be public. Use `HTTPBindHost: "127.0.0.1"` for private development and check any separate metrics bind address. `WebUIEnabled` mounts `/api/handlers`. Supply `ServiceDependencies.Dashboard` to mount the page at `/`. Protected operations need credentials. [OIDC](../operations-access.md) also restricts handler summaries. Keep the listener private and use same-origin browser requests.

The [CloudEvents delivery guide](../cloudevents-model.md#decide-what-a-failure-means) separates event attempts from local retries, broker redelivery and transactional PostgreSQL. [Check transport support](../roadmap-delayed-delivery.md) before relying on delayed messages.

## Configuration validation

`protoflow.ValidateConfig(cfg)` checks configuration values without contacting brokers. `TryNewService` checks the configuration, constructs the selected transport and configures dependencies. Use `errors.As` with `protoflow.ConfigValidationError` for a configuration validation failure. Missing configuration and logger, broker failures and incompatible dependency choices may return different errors. `NewService` panics on construction failure.

```go
func build(ctx context.Context, cfg *protoflow.Config, deps protoflow.ServiceDependencies) (*protoflow.Service, error) {
    logger := protoflow.NewSlogServiceLogger(slog.Default())
    svc, err := protoflow.TryNewService(cfg, logger, ctx, deps)
    if err != nil {
        var invalid protoflow.ConfigValidationError
        if errors.As(err, &invalid) {
            return nil, fmt.Errorf("check service configuration: %w", err)
        }
        return nil, err
    }
    return svc, nil
}
```

## Service dependencies

Use named fields in [`protoflow.ServiceDependencies`](../../internal/runtime/service.go).

| Field | When to set it |
| --- | --- |
| `Validator` | Check incoming Protobuf values and output values from handlers that opt into `ValidateOutgoing`. |
| `Outbox` | Receive the event schema (or `unknown_event`), output UUID and payload string for each returned message before ordinary publication. This callback alone neither commits business writes atomically nor relays unsent rows. |
| `Middlewares`, `DisableDefaultMiddlewares` | Append registrations or replace the default stack entirely. See the [hooks example](../../examples/hooks/main.go). |
| `ErrorClassifier` | Categorize errors in handler statistics. Retry eligibility has its own policy. |
| `TransportFactory` | Override transport construction for this service. |
| `PostgresTransactions` | Use the native PostgreSQL queue, inbox, transactional handler context and atomic output publication. |
| `PostgresSubscriptions` | Declare [durable subscriber names](../workflows.md) before admitting publications. Requires PostgreSQL transactions. |
| `PublishOnly` | Register inputs for checks and operations without consuming them. Run separate workers against the same transactional PostgreSQL database. |
| `Instance` | Attach a non-secret replica label to protected activity. |
| `Dashboard` | Supply an HTTP handler for the public page, for example `dashboard.ForService("Shipping")`. Enable the Web UI listener separately. |
| `OperationsOIDC` | Configure [operator sign-in and grants](../operations-access.md) on transactional PostgreSQL with the Web UI enabled. |
| `OperationsService` | Set the service label for token-client audit records. Defaults to the OIDC service name or `default`. |
| `OperationsHistory` | Record shared activity on a transactional PostgreSQL worker without exposing an operations listener or credentials. |

## Custom transports

Use `ServiceDependencies.TransportFactory` for a service-specific override. The [factory](../../internal/runtime/transport/factory.go) implements `Build(context.Context, *protoflow.Config, watermill.LoggerAdapter) (protoflow.Transport, error)`. Supply a Watermill publisher and subscriber and close partially created resources on errors.

For a reusable adapter, register a [`transport.Builder`](../../transport/transport.go) and capability flags with [`transport.RegisterWithCapabilities`](../../transport/registry.go). The builder accepts `transport.Config` and returns `transport.Transport`. The [channel adapter](../../transport/channel/channel.go) is a small example. Register before construction and test readiness, cancellation, delivery after disconnect and shutdown.

## Default middleware order

The [default chain](../../internal/runtime/middleware.go) wraps handler calls from the outside in.

1. Restore or assign a correlation ID.
2. Log message identifiers and sizes.
3. Start an [OpenTelemetry span](../otel-tracing.md).
4. Record Prometheus metrics when enabled.
5. Forward unprocessable errors to `PoisonQueue` when configured.
6. Apply Protobuf input validation when a validator and schema are present.
7. Retry eligible errors with exponential backoff.
8. Pass successful returned messages to the configured outbox hook.
9. Recover panics from the inner handler as errors.

The outbox hook does not receive the destination topic or a full header map. A storage error can cause another handler attempt, even if an earlier output was already stored. Handle duplicate writes. Replacing the chain removes these defaults. If a custom retry policy wraps validation or outbox storage, test which failures repeat the business function. See [handler failure behavior](../handlers/README.md#delivery-and-failure-handling).
