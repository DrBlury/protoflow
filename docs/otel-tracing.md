# Follow a message with OpenTelemetry

Use a **correlation ID** to find the deliveries associated with a request in [Live flow](operations.md). Use a **trace** to inspect execution time and parentage in your telemetry backend. These identifiers have separate lifetimes.

## What the library records

The [default middleware](../internal/runtime/middleware.go) calls `otel.Tracer("events-service-tracer")`, starts a `ProcessMessage` span from the incoming Watermill message context, and places the resulting context back on the message. It adds two attributes.

| Attribute | Value |
| --- | --- |
| `message.uuid` | Watermill delivery identifier |
| `message.metadata_count` | Number of metadata entries at span creation |

The span ends when the wrapped call returns. With the default order it can cover several local retry attempts. A later broker redelivery can produce another span. The handler span alone cannot confirm publication, durable acknowledgement or remote completion. The middleware does not record error status or payloads. [Middleware tests](../internal/runtime/middleware_test.go) cover the wrapper.

## Connect your application

1. Configure your application's OpenTelemetry tracer provider, sampling and exporter before starting the service. Arrange to flush and close the provider after worker shutdown. Protoflow installs no exporter.
2. Keep the default middleware or include `protoflow.TracerMiddleware()` in your custom chain. Pass the handler context to downstream calls. For a child span, import `go.opentelemetry.io/otel` and `go.opentelemetry.io/otel/codes`.
3. Label the work with a fixed name and record only safe failure details. This example wraps an application function and returns its error to the delivery policy.

```go
func reserveStock(ctx context.Context, reserve func(context.Context) error) error {
    ctx, span := otel.Tracer("orders").Start(ctx, "reserve stock")
    defer span.End()
    err := reserve(ctx)
    if err != nil {
        span.SetStatus(codes.Error, "reservation failed")
    }
    return err
}
```

If a custom handler adds retries, tracking or logging, verify what a single recorded duration represents. Keep message bodies, authentication values and raw downstream errors out of attributes.

## Cross a broker boundary

A Go context does not travel over a broker by itself. The default tracer middleware neither injects nor extracts W3C `traceparent` or `tracestate`. If a parent span must cross a process boundary, choose a propagator, inject before publication and extract from trusted incoming metadata before starting the consumer span. Use an outer wrapper or a custom middleware chain for that ordering. Decide whether to link or parent redeliveries. Check that the selected adapter preserves the metadata.

[CloudEvents extensions](protoflow-extensions.md) such as `pf_trace_id` and `pf_parent_id` carry strings. `protoflow.WithTracing` sets them on `PublishData`, and `protoflow.CopyTracingContext` copies nonempty tracing and correlation values to another event. Neither helper establishes OpenTelemetry parentage.

For HTTP requests, pass the verified request ID via `protoflow.ContextWithCorrelationID`. The next handler can call `protoflow.CorrelationIDFromContext`. See the [APIWeaver example](http-to-events.md#connect-apiweaver-and-hatch). Never use a caller-supplied correlation ID as proof of identity or duplicate protection.

## Check a deployment

Send a request with a known correlation ID and inspect both the worker's `ProcessMessage` span and your child span. Force one transient failure. Compare the spans to the local retry count and the transport delivery IDs. Repeat across **separate processes** to check your propagation code. Test an untrusted parent separately. Seeing the same ID in two logs only proves correlation.
