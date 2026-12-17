# Delayed CloudEvents on NATS JetStream

Watch one payment retry, one delayed notification and one failed order in the [example worker](main.go). Use an isolated server. The worker creates a stream and durable consumer state. Reusing an existing server can deliver retained messages or conflict with earlier settings.

## Run locally

From the repository root with Go 1.26 or newer and Docker, start a temporary JetStream server on an available loopback port. The subshell stops this container when you exit the example.

```sh
(
  set -e
  broker=$(docker run --rm -d -p 127.0.0.1::4222 nats:2.11-alpine -js)
  trap 'docker stop "$broker" >/dev/null' EXIT
  export NATS_URL="nats://$(docker port "$broker" 4222/tcp)"
  go run ./examples/nats-cloudevents-delayed
)
```

For an existing test server, set `NATS_URL` and run `go run ./examples/nats-cloudevents-delayed`. The default is `nats://localhost:4222`. Enable JetStream and allow stream and consumer setup.

## Read the log

The handlers run concurrently. Wait until you see **Processing scheduled notification**, then use Ctrl+C to stop.

| Event | Expected behavior |
| --- | --- |
| `order.created` | The handler reads the order, then publishes `payment.initiated`. |
| `payment.initiated` | Attempt one requests a two-second delay. Attempt two logs **Payment processed successfully**. Compare the event ID across attempts and the two transport message IDs. |
| `order.problematic` | The first attempt returns a retry error. On the second attempt the handler requests dead-letter forwarding. Look for `order.problematic.dead` in the log. |
| `notification.scheduled` | A five-second initial delay appears as `delay_ms=5000`. Delivery can take longer. |
| `order.updated` | The example publishes through `PublishData`. It registers no consumer for this topic. |

The example also registers no consumer for `order.problematic.dead`. That topic is separate from the configured poison topic `protoflow.dlq` and from [native SQL replay](../../docs/operations.md). The example copies tracing fields between events. It does not configure a trace exporter.

See [JetStream settings](../../docs/configuration/README.md#nats-jetstream), [delay semantics](../../docs/roadmap-delayed-delivery.md), [CloudEvents failures](../../docs/cloudevents-model.md) and [OpenTelemetry](../../docs/otel-tracing.md).
