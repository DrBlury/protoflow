<h1 align="center">
  <picture>
    <source media="(prefers-reduced-motion: reduce)" srcset="assets/brand/banner.svg">
    <img src="assets/banner.gif" width="100%" alt="Protoflow · A folded kingfisher flies alongside a stream of messages">
  </picture>
</h1>

[![Go Reference](https://pkg.go.dev/badge/github.com/drblury/protoflow.svg)](https://pkg.go.dev/github.com/drblury/protoflow)
[![CI](https://github.com/DrBlury/protoflow/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/DrBlury/protoflow/actions/workflows/ci.yml)
[![License](https://img.shields.io/github/license/DrBlury/protoflow)](LICENSE)

**Route events between Go handlers and follow a request across topics.** Protoflow manages a [Watermill](https://watermill.io/) router, subscribers and publishers. Use Protobuf, JSON, CloudEvents or raw messages. Start with an in-memory channel or choose a transport for the delivery guarantees you need.

[Quick start](#quick-start) · [Recover a parcel](#trace-and-recover-a-parcel) · [Examples](#examples) · [v1.0.0 features](docs/FEATURES.md) · [Upgrade from v0.5.1](docs/UPGRADING.md) · [All guides](docs/README.md) · [Roadmap](ROADMAP.md)

## Quick start

With Go 1.26 or newer, run the [in-memory example](examples/simple/main.go). It publishes one order, prints `Receipt created for order-1042` and shuts down.

```sh
go run github.com/drblury/protoflow/examples/simple@v1.0.0
```

To try the rest of the examples, check out the matching source.

```sh
git clone --branch v1.0.0 --depth 1 https://github.com/DrBlury/protoflow.git
cd protoflow
go run ./examples/simple
```

To use the APIs shown here in your own module, run `go get github.com/drblury/protoflow@v1.0.0` and commit the resolved version in `go.mod` and `go.sum`.

## Trace and recover a parcel

An order triggers two jobs. The audit handler succeeds, but the printer misses its first label. Recover just that label in the [parcel service](examples/operations/main.go). The demo uses a temporary SQLite database and requires cgo and a C compiler.

[![Web and shop orders feed dispatch. The audit succeeds, the printer fails, and only the failed label is replayed.](assets/brand/workflow.svg)](docs/operations.md#recover-a-delivery)

```sh
go run ./examples/operations
```

1. Open [the console](http://127.0.0.1:8081/). The demo prints the path of a private token file. If you already set `PROTOFLOW_OPERATIONS_TOKEN`, use that credential.
2. Select **Dead letters** and unlock the console. The [queue summary](assets/dead-letters.png) shows one waiting message on `labels.print`. Choose **Correlation ID**, enter `parcel-1001`, then **Find across topics**. Select **Review** on the matching label.
3. Confirm **Replay message**. Under **Live flow**, select the [recent request](docs/operations.md#help-a-new-operator-get-started) for `parcel-1001`. If a newer request has replaced it, enter `parcel-1001` and choose **Follow**. Select the `labels.print` row to isolate the original failure, replay and successful delivery. **Export JSON** saves the visible event metadata.
4. Stop with Ctrl+C to remove the disposable queue.

[![One live request has three message IDs. The label keeps its ID through failure, replay and processing.](assets/parcel-trace.png)](docs/operations.md)

[Find a failed delivery](docs/operations.md#find-one-delivery) by request, message or exact queue ID. One search checks the SQL inputs your role can read. SQL dead letters survive a process restart when you keep the queue database. Export the selected page of metadata for a teammate. Replay checks one reviewed row inside the database transaction.

The optional [console](docs/operations.md#enable-the-console) supports separate read and replay credentials. Transactional PostgreSQL services can use [individual sign-in, topic permissions and audit](docs/operations-access.md). Outside transactional PostgreSQL, enabled Live flow retains up to 512 completions in memory per process. With transactional PostgreSQL and activity recording enabled on each writer, the console reads a shared window across replicas. The feed excludes payloads and raw errors. Queue review and replay use native SQLite or PostgreSQL message transports.

## Route several topics

```go
type Order struct {
    ID string `json:"id"`
}

func registerOrders(svc *protoflow.Service) error {
    return protoflow.RegisterJSONRoutes(svc, protoflow.Routes{
        Inputs:  []string{"orders.web", "orders.shop"},
        Outputs: []string{"stock.reserve", "audit.orders"},
    }, protoflow.JSONHandlerRegistration[*Order, *Order]{
        Name: "dispatch",
        Handler: func(ctx context.Context, in protoflow.JSONMessageContext[*Order]) ([]protoflow.JSONMessageOutput[*Order], error) {
            if in.Payload.ID == "" {
                return nil, protoflow.ErrUnprocessable
            }
            return []protoflow.JSONMessageOutput[*Order]{
                {Message: in.Payload, Metadata: protoflow.NewMetadata("origin", protoflow.InputTopic(ctx))},
            }, nil
        },
    })
}
```

Each input invokes the same handler independently. Protoflow submits each result to the destinations in declaration order. Consumers may finish in a different order. Outside transactional PostgreSQL a failure can leave one destination with a copy while another has none. On retry, deduplicate effects using `protoflow.MetadataKeyRouteID` and a domain key for the business operation. The [routing guide](docs/handlers/routing.md) covers all four formats, cycles and partial publication.

| Question | Where to verify |
| --- | --- |
| Does each destination get an independent delivery? | [Public routing tests](lib_routes_test.go) |
| What if a later publish fails? | [Partial publication tests](internal/runtime/routes_test.go) |
| Can audit proceed while billing is paused? | [Independent PostgreSQL subscriptions](internal/runtime/named_subscriptions_test.go) |
| What if a deadline and the last reply race? | [Transactional joins and timers](transport/postgres/workflow_test.go) |
| Can two operators replay the same row? | [SQLite and PostgreSQL race tests](internal/runtime/operations_sql_test.go) |
| What happens when processing exceeds a lease? | [Worker renewal and the rolling upgrade sequence](docs/operations.md#slow-workers-and-restarts) |

## Run replaceable workers

With [PostgreSQL transactions](docs/transactional-workers.md) enabled, the worker commits its duplicate check, SQL changes and every output queue row together. A replacement can acknowledge the original delivery without repeating the committed change. Enable [activity recording](docs/operations.md) on workers to follow deliveries across replicas. Clients still need stable retry keys and external calls need their own safeguards.

| Check | Evidence |
| --- | --- |
| Kill a process immediately before or after commit | [Two competing replacements and one balance change](internal/runtime/transactional_test.go) |
| Pause a client with unfinished writes | [PostgreSQL releases the lock and rejects the stale commit](transport/postgres/timeouts_test.go) |
| Concurrent requests and a failure on the second output | [PostgreSQL transaction tests](transport/postgres/work_test.go) |
| Kill a worker while a deadline fires | [One terminal result before and after the commit boundary](internal/runtime/workflow_test.go) |
| Lose an operator's HTTP response | [Atomic queue change and actor record](internal/runtime/operations_crash_test.go) |

For a service with several teams, [give each consumer its own subscription](docs/workflows.md), [hold repeatedly interrupted work for review](docs/interrupted-deliveries.md), and [check migrations before a rollout](docs/postgres-upgrades.md).

## Connect an HTTP API

Try the [loopback HTTP example](examples/http/main.go) with `go run ./examples/http`. Check the worker from another terminal.

```sh
curl -i http://127.0.0.1:8080/readyz
curl -i -H 'Content-Type: application/json' -d '{"id":"A-1042"}' http://127.0.0.1:8080/orders
```

Look for `204` on the probe and `202` on the order. The worker logs the ID returned in `X-Request-ID`. Stop with Ctrl+C.

[Hatch](https://github.com/DrBlury/hatch) generates services that pair [APIWeaver](https://github.com/DrBlury/apiweaver) with Protoflow. Pass the original request ID to the publisher.

```go
ctx := protoflow.ContextWithCorrelationID(r.Context(), requestID)
err := svc.PublishJSON(ctx, "orders.created", order, protoflow.NewMetadata("origin", "api"))
if err != nil {
    http.Error(w, "publish failed", http.StatusServiceUnavailable)
    return
}
w.WriteHeader(http.StatusAccepted)
```

If the API and worker share a service, [`svc.PublishCheckedJSON`](docs/http-to-events.md#check-a-local-consumer-before-publishing) can catch a type mismatch before enqueueing. For example, an HTTP integer can be too large for a Protobuf `int32` field.

Use `RegisterJSONHandler` for this payload. A handler can read the ID from `evt.CorrelationID()` or `protoflow.CorrelationIDFromContext(ctx)`. Passing its context to `PublishProto` or `PublishData` carries the same ID into a protobuf message or CloudEvent. [Compare payload contracts](docs/http-to-events.md#choose-a-payload-contract).

In a generated service with operations enabled, choose **Open Live flow** in a [linked local explorer](docs/operations.md#open-a-request-from-another-tool) or use **Copy trace command** to follow the submission in a terminal. The [HTTP guide](docs/http-to-events.md) follows the ID to a consumer. The standalone example logs receipt. Hatch can generate a service that stores it.

### Handle competing writes

When a client loses a response, a second submission can otherwise reserve stock twice. The optional [command journal](docs/command-journal.md) accepts an idempotency key, keeps per-scope order in SQLite or PostgreSQL and retries delivery. With the [transactional PostgreSQL relay](docs/command-journal.md#run-replaceable-workers) running, the next command in each scope can stay queued while workers are offline. The relay records the handoff and enqueue in one commit. [Run the journal service tests](journal/service_test.go) with `go test -race -v ./journal`.

### Register a Protobuf handler

Use an existing service context and your generated `models.OrderCreated` type. The [example schema](examples/models/orders.proto) defines the fields below.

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

## Supported transports

Check the [adapter guide](docs/transports/README.md) for message retention, delayed delivery and recovery limits.

| Transport | Config Value | Use Case |
|-----------|--------------|----------|
| Go Channels | `"channel"` | Testing, local development |
| Kafka | `"kafka"` | Partitioned event logs and consumer groups |
| RabbitMQ | `"rabbitmq"` | Traditional message queuing |
| AWS SNS/SQS | `"aws"` | SNS topics with matching SQS queue names |
| Core NATS | `"nats"` | Live fan-out or queue groups |
| NATS JetStream | `"nats-jetstream"` | Durable subscriptions and delayed delivery |
| SQLite | `"sqlite"` | Embedded persistent queues |
| PostgreSQL | `"postgres"` | Shared SQL queues |
| HTTP | `"http"` | HTTP message publisher and subscriber |
| File I/O | `"io"` | Append messages to a local file |

## Default middleware stack

The default chain adds correlation IDs, logs message IDs and sizes, starts OpenTelemetry spans and records Prometheus metrics when enabled. An optional poison queue wraps protobuf validation and handling. Transient errors use exponential backoff. The optional outbox hook sees returned messages before publication. Applications supply the store and recovery process. The innermost middleware converts handler panics into errors.

Outside transactional PostgreSQL, the [CloudEvents handler](docs/cloudevents-model.md) sends dead letters to `<event-type>.dead`. A dead-letter forward retains the original event ID and type. A [routed output](docs/handlers/routing.md#cloudevents) receives a new event ID and the destination type. Each forwarded delivery has its own transport ID. A failed forward returns an error to the router. In transactional PostgreSQL every handler error rolls back, including `ErrSkip`. The native SQL queue manages dead letters.

Set [`Config.SQLMaxDeliver`](docs/configuration/README.md#sql-delivery-limits) to control how many native deliveries a failing SQLite or PostgreSQL message receives. The same setting works on both. Handler retries run inside each delivery.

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
| `go run ./examples/postgres` | Immediate and delayed orders, plus a poison forward. Use a [disposable PostgreSQL database](docs/configuration/README.md#verify-a-poison-forward). This example uses a plain queue. |
| `go run ./examples/proto` | Send and confirm a ProtoJSON order through two SNS topics and their SQS queues. [Start a disposable emulator](docs/configuration/README.md#try-an-order-on-moto) first. |
| `go run ./examples/json` | A RabbitMQ worker using `RABBITMQ_URL` |
| `go run ./examples/nats-cloudevents-delayed` | [Delayed CloudEvents and retries](examples/nats-cloudevents-delayed/README.md) on a JetStream server using `NATS_URL` |
| `go run ./examples/full` | A Kafka service with custom middleware and a sample validator |

## Developer guides

- [Handlers](docs/handlers/README.md) covers typed messages, metadata, logging and error classification.
- [Configuration](docs/configuration/README.md) describes transports, timeouts, retries and custom middleware.
- [Contract checks](docs/asyncapi-integration.md) and [tracing](docs/otel-tracing.md) explain what to configure in your application.
- [Development](docs/development/README.md) lists the Go and Task commands. The [broker suite](scripts/test-brokers.sh) runs with disposable PostgreSQL, NATS and Moto containers.
- [Contributing](CONTRIBUTING.md) explains how to verify the console, review delivery guarantees and run checks across the three projects.

[Brand kit](assets/brand) · [Generate the 3D kingfisher](tools/banner) · [MIT license](LICENSE)
