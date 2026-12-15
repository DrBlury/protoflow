# Handler Guide

Protoflow's typed handlers let you focus on business logic while the library handles unmarshaling, validation, and infrastructure concerns.

## Registering Protobuf Handlers

`RegisterProtoHandler` creates a type-safe handler that:

1. Unmarshals the payload into your protobuf type
2. Provides cloned metadata for safe mutation
3. Validates outgoing messages (if configured)
4. Publishes results to the specified queue

```go
err := protoflow.RegisterProtoHandler(svc, protoflow.ProtoHandlerRegistration[*models.OrderCreated]{
    Name:         "orders-created",
    ConsumeQueue: "orders.created",
    PublishQueue: "orders.audit", // Optional: auto-publish outputs here
    Options: []protoflow.ProtoHandlerOption{
        protoflow.WithPublishMessageTypes(&models.OrderHandled{}),
    },
    Handler: func(ctx context.Context, evt protoflow.ProtoMessageContext[*models.OrderCreated]) ([]protoflow.ProtoMessageOutput, error) {
        // Log with the handler's logger
        evt.Logger.Info("Processing order", protoflow.LogFields{"order_id": evt.Payload.OrderId})

        // Clone metadata for safe mutation
        metadata := evt.CloneMetadata().With("handled_by", "proto")

        // Create response
        msg := &models.OrderHandled{OrderId: evt.Payload.OrderId}

        return []protoflow.ProtoMessageOutput{{
            Message:  msg,
            Metadata: metadata,
        }}, nil
    },
})
```

### Handler Registration Fields

| Field | Required | Description |
|:------|:---------|:------------|
| `Name` | Yes | Unique handler identifier |
| `ConsumeQueue` | Yes | Queue/topic to consume from |
| `PublishQueue` | No | Queue/topic for output messages |
| `Handler` | Yes | Handler function |
| `Options` | No | Handler options (e.g., `WithPublishMessageTypes`) |
| `ValidateOutgoing` | No | Validate outgoing messages |

### Handler Options

- **`WithPublishMessageTypes(...proto.Message)`**: Register additional message types for validation at startup

## Registering JSON Handlers

`RegisterJSONHandler` provides the same type safety for JSON payloads:

```go
type IncomingOrder struct {
    ID       string `json:"id"`
    Customer string `json:"customer"`
}

type OutgoingOrder struct {
    ID       string `json:"id"`
    Status   string `json:"status"`
}

err := protoflow.RegisterJSONHandler(svc, protoflow.JSONHandlerRegistration[*IncomingOrder, *OutgoingOrder]{
    Name:         "json-orders",
    ConsumeQueue: "json.orders",
    PublishQueue: "json.audit",
    Handler: func(ctx context.Context, evt protoflow.JSONMessageContext[*IncomingOrder]) ([]protoflow.JSONMessageOutput[*OutgoingOrder], error) {
        evt.Logger.Info("Processing JSON order", protoflow.LogFields{"id": evt.Payload.ID})
        
        return []protoflow.JSONMessageOutput[*OutgoingOrder]{
            {Message: &OutgoingOrder{ID: evt.Payload.ID, Status: "processed"}},
        }, nil
    },
})
```

The JSON input must be a pointer such as `*IncomingOrder`. Outputs may be values or pointers. The encoder accepts `false`, `0` and `""` and rejects nil payloads. Register a publish queue when returning output messages.

A configured protobuf validator checks the registered input type of each typed protobuf consumer. JSON and CloudEvents handlers can coexist in that service. Raw handlers use `MetadataKeyEventSchema` and the registered protobuf schema list when validation is enabled.

## Message Context

Both `ProtoMessageContext` and `JSONMessageContext` embed `MessageContextBase`:

```go
type MessageContextBase struct {
    Metadata protoflow.Metadata      // Incoming message metadata
    Logger   protoflow.ServiceLogger // Handler-scoped logger
}
```

### Available Methods

| Method | Description |
|:-------|:------------|
| `evt.CloneMetadata()` | Returns a deep copy of metadata for safe mutation |
| `evt.Get(key)` | Get a metadata value by key |
| `evt.CorrelationID()` | Get the correlation ID from metadata |
| `evt.Logger` | Access the handler's logger |
| `evt.Payload` | Access the typed message payload |

### Metadata Helpers

```go
// Clone for safe mutation
metadata := evt.CloneMetadata()

// Add values (returns new map)
metadata = metadata.With("key", "value")

// Access values
correlationID := evt.CorrelationID()
value := evt.Get("custom_key")
```

## Publishing Events Outside Handlers

Pair `Service.PublishJSON` with a JSON handler, `Service.PublishProto` with a protobuf handler, or `Service.PublishData` with a CloudEvents consumer. See [HTTP requests to events](../http-to-events.md) for a runnable receiver and the APIWeaver request ID bridge.

For a generated protobuf message, set an explicit event source in metadata.

```go
metadata := protoflow.Metadata{
    "event_source": "api",
}

err := svc.PublishProto(ctx, "orders.created", &models.OrderCreated{
    OrderId: "123",
}, metadata)
```

## Raw Message Handlers

For full control, use `RegisterMessageHandler` with raw Watermill messages:

```go
protoflow.RegisterMessageHandler(svc, protoflow.MessageHandlerRegistration{
    Name:         "raw-handler",
    ConsumeQueue: "raw.messages",
    PublishQueue: "raw.processed",
    Handler: func(msg *message.Message) ([]*message.Message, error) {
        // Direct access to Watermill message
        return nil, nil
    },
})
```

## Delivery and failure handling

| Outcome | Return from the handler | Default effect |
| --- | --- | --- |
| Success | `nil, nil` for a typed consumer | Acknowledge the input |
| Transient error | `nil, err` | Retry with bounded exponential backoff |
| Invalid JSON or protobuf | Decoder returns a `*protoflow.DecodeError` | Skip local retries and use the configured poison queue |
| Permanent business rejection | `nil, protoflow.ErrUnprocessable` | Skip local retries and use the configured poison queue |
| Failed CloudEvent | `protoflow.ErrDeadLetter` | Forward to `<event-type>.dead` |

For typed handlers, a missing poison queue leaves the error with the router. Broker redelivery policy still applies. Never include a payload, token or connection URL in an error that could reach a broker. Use `errors.As` for codec details when debugging with disposable data.

Poison forwarding assigns a fresh delivery UUID because the source delivery may still occupy a row in SQLite or PostgreSQL. Read `msg.Metadata.Get(protoflow.MetadataKeyOriginalUUID)` to locate the source. The correlation ID and payload survive forwarding. A failure to forward returns an error. A poison consumer that fails will not create another copy on its own poison topic.

For custom middleware, wrap retry in `PoisonQueueWithMetrics(filter, metrics)` to count successful forwards after the retry budget expires. Place `JobHooksMiddleware` inside retry to observe each attempt. The [hooks](../../examples/hooks/main.go) and [metrics](../../examples/dlq_metrics/main.go) examples show the ordering.

## Logging and metadata

Use `protoflow.NewSlogServiceLogger(slog.Default())` with the standard library. The typed message exposes `evt.Logger`. Keep structured fields small and stable.

```go
evt.Logger.Info("Order received", protoflow.LogFields{
    "order_id": evt.Payload.OrderId,
    "correlation_id": evt.CorrelationID(),
})
```

Nil output metadata inherits the incoming headers. To limit propagation to an allowlist, construct fresh metadata such as `protoflow.NewMetadata("origin", "worker")`. The default middleware carries the request ID across the boundary. Set `protoflow.MetadataKeyCorrelationID` on the output to choose a different ID explicitly.

Use `MetadataKeyEventSchema`, `MetadataKeyQueueDepth`, `MetadataKeyEnqueuedAt`, `MetadataKeyTraceID` and `MetadataKeySpanID` instead of hard-coding their wire names. Record request IDs in logs or traces. Keep them out of metric labels.
