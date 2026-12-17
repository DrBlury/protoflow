# Protoflow CloudEvents extensions

These are application conventions used by [Protoflow's CloudEvents handlers](cloudevents-model.md). Extensions appear beside the core fields in JSON. A receiver with different extension naming rules may reject them. Agree on a mapping with external consumers and test a wire sample first.

## Attempts and failure details

| JSON field | Meaning | Public helpers |
| --- | --- | --- |
| `pf_attempt` | Current handler attempt. Starts at zero when absent and increments before the handler runs. | `GetAttempt`, `SetAttempt`, `IncrementAttempt` |
| `pf_max_attempts` | Event limit, including the first call. Omitted or zero defaults to three. A positive registration override wins. | `GetMaxAttempts`, `SetMaxAttempts`, `WithMaxAttempts` |
| `pf_next_attempt_at` | Informational timestamp. The setter writes RFC3339. A timestamp alone does not schedule work. | `GetNextAttemptAt`, `SetNextAttemptAt`, `SetNextAttemptAfter` |
| `pf_dead_letter` | Marks a forwarded dead letter to prevent another automatic `.dead` suffix. | `IsDeadLetter`, `SetDeadLetter` |
| `pf_original_topic` | Registered event type that sent the dead letter. | `GetOriginalTopic`, `SetOriginalTopic` |
| `pf_error_message` | Error text included in the forwarded event. Use a safe reason without credentials or personal data. | `GetErrorMessage`, `SetErrorMessage` |

`PrepareForRetry` increments the counter and sets the next-attempt timestamp. `PrepareForDLQ` sets the flag, original topic and, for a non-nil error, its text. Both mutate an event in memory. Neither publishes. Let the built-in handler manage the count when using its [retry policy](cloudevents-model.md#decide-what-a-failure-means). Native PostgreSQL transactional retries and SQL dead letters have a separate delivery policy.

## pf_delay_ms

`SetDelay` converts a Go duration to whole milliseconds. `SetDelayMs` writes a millisecond value directly. Read it with `GetDelay` or `GetDelayMs`. A positive duration below one millisecond becomes zero.

```go
func remind(ctx context.Context, svc *protoflow.Service) error {
    evt := protoflow.NewCloudEvent("orders.reminder", "/orders",
        map[string]string{"id": "A-1042"})
    protoflow.SetDelay(&evt, 5*time.Minute)
    return svc.PublishEvent(ctx, evt)
}
```

The publisher also sets `protoflow_delay` metadata for a positive delay so the native SQL transports can parse a duration. JetStream uses decimal milliseconds. A successful publish can lead to immediate processing on another adapter. See [delayed delivery](roadmap-delayed-delivery.md) and [cancellable PostgreSQL timers](workflows.md).

## Correlation and versioning

| JSON field | Use |
| --- | --- |
| `pf_correlation_id` | Request identity. `WithCorrelationID` sets an explicit value on `PublishData`. `GetCorrelationID` and `SetCorrelationID` work on events. |
| `pf_trace_id`, `pf_parent_id` | Application tracing strings. `WithTracing` sets both. `CopyTracingContext` copies nonempty tracing and correlation values to a destination event. [OpenTelemetry propagation](otel-tracing.md) requires separate wiring. |
| `pf_event_version` | Application payload version via `GetEventVersion` and `SetEventVersion`. The envelope's `specversion` stays `1.0`. Your application enforces compatibility. |
| `protoflow_route_id` | Identity for a routed result. Read with `event.GetExtensionString(protoflow.MetadataKeyRouteID)`. Preserve stable result order across retries. See [routing](handlers/routing.md#retries-and-observability). |

## Add application fields safely

Use `evt = evt.WithExtension("region", "eu")` or `protoflow.WithExtension("region", "eu")` as a `PublishData` option. Use simple JSON values. Nested values remain shared by shallow copies. Choose keys that do not collide with `pf_*`, `protoflow_*` or transport metadata.

The [encoder](../internal/runtime/cloudevents/event.go) rejects extension names equal to core fields such as `id`, `source`, `subject` and `data`, and mirrored metadata keys such as `ce_id` and `ce_type`. Check validation and publish errors. Treat incoming extensions as producer-supplied values. A correlation ID, attempt count or route ID alone proves neither permission nor delivery.

See the [extension helpers](../internal/runtime/cloudevents/extensions.go) and [public exports](../libapi.go).
