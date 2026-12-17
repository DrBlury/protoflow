# Delayed delivery

Use a delay when a message should become eligible later. Delays do not reserve execution time. Backlog, lease recovery, unavailable workers and a cold start can postpone processing.

## Current status

| Path | How a delivery becomes eligible | What to check |
| --- | --- | --- |
| [PostgreSQL](../transport/postgres/postgres.go) | The publisher writes `available_at` using the database clock. Workers claim due rows with an expired or absent lease. | All replicas need the same durable database. A long publishing transaction can outlast the requested delay. |
| [SQLite](../transport/sqlite/sqlite.go) | The adapter computes `available_at` using the publishing process clock. | Keep the SQLite file across restarts. |
| [NATS JetStream](../transport/jetstream/jetstream.go) | The publisher derives `pf_delay_until` from `pf_delay_ms`. An early delivery requests redelivery for the remaining time. | Check clock skew, stream retention and delivery limits. |
| [AWS](../transport/aws/aws.go) and [RabbitMQ](../transport/rabbitmq/rabbitmq.go) | The [registry](transport-capabilities.md) declares backend support. The generic publication path does not provision a delay queue or translate `pf_delay_ms` into a broker timer. | Provision and verify a broker-specific route or use a separate scheduler before depending on delivery time. |
| Channel, file I/O, HTTP, Kafka and Core NATS | These adapters declare no delay support. | Schedule elsewhere. A successful publish can lead to immediate processing. |

## Usage

### Using PublishEventAfter

With a running service configured for one of the implemented paths, publish a reminder as a CloudEvent.

```go
evt := protoflow.NewCloudEvent("reminder.send", "orders", map[string]string{"order_id": "4711"})
if err := svc.PublishEventAfter(ctx, evt, 5*time.Minute); err != nil {
    return err
}
```

The [publisher](../internal/runtime/cloudevents_api.go) sets a positive delay on a copy of the event. It can publish even when the adapter ignores the delay. Check support for the chosen path before publishing work that must never arrive early. Use a fresh event when a previous one already has delay metadata.

### Using the delay extension

`protoflow.SetDelay(&evt, 5*time.Minute)` followed by `svc.PublishEvent(ctx, evt)` stores the same delay in the envelope. [The extension](../internal/runtime/cloudevents/extensions.go) uses whole milliseconds. A positive value below one millisecond becomes zero. `pf_next_attempt_at` by itself does not schedule an SQL delivery.

### Using raw message metadata

Set the key **before** calling `svc.Publish`. The SQL transports parse a Go duration. JetStream reads decimal milliseconds.

| Adapter | Metadata for a five-minute delay |
| --- | --- |
| SQLite or PostgreSQL | `msg.Metadata.Set("protoflow_delay", "5m")` |
| NATS JetStream | `msg.Metadata.Set("pf_delay_ms", "300000")` |

Both metadata values are produced by the CloudEvents conversion for a positive whole-millisecond delay. Invalid raw SQL delay text can result in immediate delivery. Validate durations at the boundary.

## PostgreSQL

For [cancellable deadlines, repeated timers or waiting for several replies](workflows.md), register the PostgreSQL workflow clock. A message published with `PublishEventAfter` has no schedule revision or cancellation handle.

To inspect the default schema without returning payloads, use a read-only connection with the appropriate grants.

```sql
SELECT topic, count(*) AS scheduled, min(available_at) AS next_due
FROM protoflow.messages
WHERE status = 'pending' AND available_at > statement_timestamp()
GROUP BY topic
ORDER BY next_due;
```

This includes future retries. An empty result can coexist with a backlog of already-due work. Check pending age, outstanding leases and dead letters separately. [The lease test](../transport/postgres/lease_test.go) checks the actual database timestamps, including the rounding of sub-microsecond raw delays.

## Retries and replacement workers

An initial delivery delay and a failed delivery are separate policies. A [transactional PostgreSQL handler](transactional-workers.md) returns an error to roll back the attempt. The SQL delivery policy controls retries. A CloudEvents retry hint cannot commit partial work or override that policy. If the worker dies before recording the outcome, another worker can claim the input after the lease expires.

Use stable identities for repeatable work. Review [the crash boundaries](transactional-workers.md#what-survives-a-crash) and [operator recovery procedure](operations.md#recover-a-delivery) before enabling replay.

## Roadmap

The [roadmap](../ROADMAP.md) proposes adapter checks for unsupported delays and a console for reviewing stored timers. Today, use the [PostgreSQL workflow APIs](workflows.md) to change a deadline or cancel a pending timer. Check the current business decision in the handler whenever a delivery may already be queued.

See [the runnable JetStream example](../examples/nats-cloudevents-delayed/README.md) and [the extension reference](protoflow-extensions.md).
