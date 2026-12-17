# Send and handle CloudEvents

Choose a structured JSON envelope when the consumer needs an event ID, source, type and payload together. For a plain JSON body use [a JSON handler](handlers/README.md). Protoflow also supports raw Watermill messages and Protobuf's JSON encoding.

## Publish and receive one event

These functions use `context`, `log/slog` and `github.com/drblury/protoflow`. Call `registerReceipts` before starting the service, then call `sendOrder` after [readiness](configuration/README.md#service-lifecycle). Use a fresh ID for a new event and the original ID for retries of that event.

```go
func registerReceipts(svc *protoflow.Service) error {
    return svc.ConsumeEvents("orders.created", func(ctx context.Context, evt protoflow.Event) error {
        var order struct {
            ID string `json:"id"`
        }
        if err := evt.UnmarshalData(&order); err != nil || order.ID == "" {
            return protoflow.ErrUnprocessable
        }
        slog.InfoContext(ctx, "order received", "id", order.ID, "event", evt.ID)
        return nil
    })
}

func sendOrder(ctx context.Context, svc *protoflow.Service, eventID string) error {
    evt := protoflow.NewCloudEventWithID(eventID, "orders.created", "/orders",
        map[string]string{"id": "A-1042"}).WithSubject("A-1042")
    return svc.PublishEvent(ctx, evt)
}
```

`NewCloudEvent` generates a ULID and sets UTC time. `PublishData` constructs and publishes in one call. `PublishEventAfter` and `PublishDataAfter` request a [delay](roadmap-delayed-delivery.md). Run the [JetStream example](../examples/nats-cloudevents-delayed/README.md) to watch a retry and dead-letter forward.

## What goes on the wire

The [publisher](../internal/runtime/cloudevents_api.go) uses the event type as the topic. It sends a JSON envelope in the Watermill payload, mirrors core fields in `ce_*` metadata and converts non-nil extensions to text for transport metadata. The initial Watermill UUID is the event ID. This is one possible envelope.

```json
{
  "specversion": "1.0",
  "type": "orders.created",
  "source": "/orders",
  "id": "evt-1042",
  "time": "2026-01-21T09:00:00Z",
  "subject": "A-1042",
  "data": {"id": "A-1042"},
  "pf_correlation_id": "request-456"
}
```

- [`Event.Validate`](../internal/runtime/cloudevents/event.go) requires `specversion` equal to `1.0` and nonempty type, source and ID. Validation and JSON encoding reject reserved extension names, simultaneous JSON and base64 data, and invalid standard base64. Publication validates before sending. See [wire tests](../internal/runtime/cloudevents/wire_test.go).
- The application checks source and schema URIs, allowed event types, extension conventions and payload rules. Use a scoped event ID that is unique across producers on the same queue. [Transactional PostgreSQL](transactional-workers.md) identifies a delivery by physical topic and transport UUID.
- `UnmarshalData` decodes JSON data into a pointer. Missing data and binary data return errors. Read `DataBase64` explicitly and decode the string for binary data. JSON numbers pass through `any` and can lose precision. Keep opaque identifiers as strings.
- Extensions appear at the top level. [Protoflow-specific fields](protoflow-extensions.md) such as `pf_attempt` may require translation for another implementation. Test the actual receiver. `Clone` copies the extension map and optional pointers. Treat the data and nested extension values as shared.

## Check the consumer boundary

`ConsumeEvents` and `RegisterCloudEventsHandler` first try to decode and validate the structured envelope. If that fails, the [compatibility path](../internal/runtime/cloudevents_api.go) builds an event with the Watermill UUID and the raw payload as **a string**. It reads the type from `ce_type` or `event_message_schema` and the source from `ce_source` or `event_source`. Each defaults to `unknown`. A subscription selects a topic. It cannot certify the type or source inside an incoming envelope.

For a strict boundary, use a raw handler and decode the original bytes with `json.Unmarshal` into `protoflow.Event`. Call `Validate`, verify the expected type and allowed source, enforce the data contract and reject untrusted metadata. Validating a synthetic event later cannot establish that the received bytes contained a valid envelope.

## Decide what a failure means

**Transactional PostgreSQL** rolls back on **every non-nil handler error**, including `ErrSkip` and `ErrRetryAfter`. Local retry middleware can invoke the handler again. Native [SQL delivery limits](configuration/README.md#sql-delivery-limits) govern failed deliveries and native dead letters. A terminal consumer that intentionally does nothing should return `nil`. A successful routed handler forwards to its declared outputs. Use a terminal consumer with conditional publication through the handler context when filtering is required.

For **ordinary CloudEvents handlers**, the [result handler](../internal/runtime/cloudevents_api.go) applies the following policy.

| Return value | Behavior |
| --- | --- |
| `nil` | Success. A [route](handlers/routing.md#cloudevents) creates one new event per output. |
| `protoflow.ErrSkip` | Success without route forwarding. |
| `protoflow.ErrUnprocessable`, `protoflow.ErrDeadLetter` or `protoflow.ErrDeadLetterWithReason(reason, cause)` | Attempt immediate forwarding to `<registered-event-type>.dead`. |
| `protoflow.ErrRetry` or an ordinary error | Return an error for retry unless the event attempt limit has been reached. At the limit, try a dead-letter forward. |
| `protoflow.ErrRetryAfter(delay, cause)` | At the limit, try a dead-letter forward. Otherwise, when `SupportsDelay` is set, republish with delay metadata and return success only after publication succeeds. Without that flag, return the error for ordinary retry. |

The default event limit is three attempts including the first. A positive `CloudEventsHandlerRegistration.MaxAttempts` overrides the envelope setting. The handler increments the count on each invocation and retains it in the current message's metadata. A broker redelivery of the original bytes can restart the count. Middleware retry budgets, broker limits and lease takeovers are independent. Check [what actually honors delays](roadmap-delayed-delivery.md#current-status), especially for AWS and RabbitMQ.

A delayed retry or dead-letter forward preserves event ID and type and assigns a new transport UUID. A failed forward returns an error. A successful forward and acknowledgement of the original can still be separated by a crash. Protect side effects from duplicates. An event marked as a dead letter cannot be forwarded recursively to another `.dead` topic by this path. Subscribe to that topic separately. The [operations console](operations.md) reviews native SQL dead letters.
