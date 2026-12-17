# Follow an HTTP request into a worker

A caller submits an order. The API accepts it for processing, and the worker records a receipt. A shared request ID lets you find both sides even when the worker runs in another process.

## Run it locally

The [HTTP example](../examples/http/main.go) binds to loopback and uses an in-memory queue. Run it from a Protoflow checkout.

```sh
go run ./examples/http -port 8080
```

In a second terminal, check readiness and submit an order.

```sh
curl -i http://127.0.0.1:8080/readyz
curl -i -H 'Content-Type: application/json' \
  -d '{"id":"A-1042"}' http://127.0.0.1:8080/orders
```

The first request returns `204` after subscription. The second returns `202` and an `X-Request-ID` header. Match it to `request_id` in the worker's `Order received` log. Send `{}` to exercise the `400` response. Stop with Ctrl+C.

A `202` means the transport accepted the message. It does not confirm worker completion or guarantee that an in-memory message will survive a restart. The example logs the receipt in the worker and keeps no persistent receipt store. It returns `503` when the worker is unavailable or publishing fails. [The HTTP test](../examples/http/main_test.go) checks the request, worker receipt and error paths.

## Connect APIWeaver and Hatch

[Hatch](https://github.com/DrBlury/hatch) can generate the service wiring. If you already have [APIWeaver](https://github.com/DrBlury/apiweaver) request IDs, carry the existing ID across the queue. Keep the framework adapter in the application. Protoflow needs only a Go context and the value to publish.

```go
import (
    "context"

    "github.com/drblury/apiweaver/responder"
    "github.com/drblury/protoflow"
)

type OrderCreated struct {
    ID string `json:"id"`
}

func enqueue(ctx context.Context, publisher protoflow.JSONProducer, order OrderCreated) error {
    id := responder.RequestIDFromContext(ctx)
    if id == "" {
        id = protoflow.NewEventID()
    }
    ctx = protoflow.ContextWithCorrelationID(ctx, id)
    return publisher.PublishJSON(ctx, "orders.created", order, protoflow.NewMetadata("origin", "api"))
}
```

Pass `r.Context()` after the APIWeaver request middleware has run. The plain Go example generates an ID itself. Avoid accepting an arbitrary client header as a trusted identity. Never send a bearer token, session cookie or full request headers to the broker.

A typed JSON or protobuf consumer can read `evt.CorrelationID()`. In any handler, `protoflow.CorrelationIDFromContext(ctx)` returns the ID installed by the default middleware. A Hatch receipt can save it as `correlation_id`. Use the same handler context for the next `PublishJSON`, `PublishProto` or `PublishData` call. CloudEvents consumers can also read `protoflow.GetCorrelationID(evt)`.

## Check a local consumer before publishing

An API accepts an integer. A worker expects a signed 32-bit value. The number `2147483648` passes a plain integer check and then fails in the worker. Put the range in the HTTP contract. When the API and worker share a Protoflow service, check the message against the registered Go input too.

```go
ctx := protoflow.ContextWithCorrelationID(r.Context(), requestID)
err := svc.PublishCheckedJSON(ctx, "scans.drop", scan, nil)
var invalid *protoflow.DecodeError
switch {
case errors.As(err, &invalid):
    http.Error(w, "request does not match the event type", http.StatusBadRequest)
case err != nil:
    http.Error(w, "publish failed", http.StatusServiceUnavailable)
default:
    w.WriteHeader(http.StatusAccepted)
}
```

Register consumers before publishing. The method checks the bytes it will send against **every local JSON and Protobuf input on that topic**, including each input to a multi-topic handler. For [named PostgreSQL subscriptions](workflows.md#give-each-team-a-copy), publish to the logical source. [Registration](../internal/runtime/registration.go) groups local subscription checks under that source. It uses the same decoders as delivery. A mismatch returns `*protoflow.DecodeError` before contacting the transport. Keep the underlying decoder error private because it may contain input values. [Publication tests](../internal/runtime/publish_checked_test.go) cover shared topics, incompatible types and correlation IDs.

This costs an extra decode per local typed consumer. Use side-effect-free codecs. No business handler, middleware or application validator runs in the check. A successful publish still needs a receipt for business confirmation. Raw and CloudEvents handlers, remote consumers and later topics in a chain are outside this check. On a topic without a local JSON or Protobuf consumer, publication works like `PublishJSON`.

To add this option to a small Go interface, accept `protoflow.CheckedJSONProducer`. Existing `JSONProducer` implementations keep their current behavior. Use `PublishProto` for a Go Protobuf message that needs ProtoJSON encoding.

## Choose a payload contract

| Sender | Consumer | Wire representation |
| --- | --- | --- |
| `svc.PublishJSON(ctx, topic, value, md)` | `RegisterJSONHandler` | Plain JSON, including valid scalar values such as `false` and `0` |
| `svc.PublishProto(ctx, topic, value, md)` | `RegisterProtoHandler` | Protobuf's JSON encoding |
| `svc.PublishData(ctx, topic, source, value)` | `svc.ConsumeEvents` | A structured CloudEvent with a `data` member |
| `svc.Publish(ctx, topic, msg)` | `RegisterMessageHandler` | A Watermill message with application-defined bytes |

The [mixed workflow test](../workflow_test.go) uses an explicit wire-compatible JSON string and a protobuf `StringValue`, then emits a CloudEvent. Run it against memory, SQLite and PostgreSQL with `scripts/test-brokers.sh -run TestRequestToEventWorkflow .`. A CloudEvent handler can use `evt.UnmarshalData(&order)` to decode its JSON data. Use strings for opaque numeric identifiers.

## Understand correlation and metadata

- Explicit nonempty `MetadataKeyCorrelationID` or CloudEvents `WithCorrelationID` values override the context ID. An incoming structured CloudEvent's `pf_correlation_id` is available even when transport headers are absent.
- The default middleware creates an ID at consumption if the sender supplied none. Set one before publishing whenever the sender and multiple consumers need to agree on it.
- Typed outputs with nil metadata inherit the incoming map. Specify fresh metadata to limit which keys cross the next boundary. The middleware still carries the ID. A new explicit ID on an output starts a separate correlation chain.
- Only serialized fields reach another process. A deadline, cancellation signal or other Go context value does not travel through a durable broker.

## Avoid lost work and duplicates

Register every handler before starting. Check `svc.Ready(ctx)` in a probe or call `svc.WaitReady(ctx)` from the HTTP startup path. The probe reflects local subscription and shutdown state. A remote broker can fail afterward, so check the publish error on every request.

Use a stable business key such as the order ID for idempotent writes. A single request can create many events. Keep its correlation ID separate from the event ID. A retry or poison forward can use a new transport UUID. Acknowledge only after the required side effect succeeds. On [transactional PostgreSQL](transactional-workers.md), write through `postgres.Tx(ctx)` and enqueue the output in the same transaction. For a separate broker, store the event alongside the business change and publish from a relay. Protoflow's optional `OutboxStore` callback alone cannot make your business transaction and broker publish atomic.

See [service lifecycle](configuration/README.md#service-lifecycle) and [handler delivery](handlers/README.md#delivery-and-failure-handling) for the corresponding service contracts.
