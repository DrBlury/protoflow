# Transport capabilities

Use [the transport guide](transports/README.md) to choose a queue. Use this page to interpret what the Go registry reports. A capability describes a driver or backend feature. You still need to verify broker settings, adapter behavior and the failure guarantees required by your application.

## Querying capabilities

### By transport name

Import `github.com/drblury/protoflow`. The root package registers the built-in transports. An unknown name is echoed in `Name` with all flags disabled. Use `transport.DefaultRegistry.Has(name)` from `github.com/drblury/protoflow/transport` to check whether a builder exists.

```go
caps := protoflow.GetCapabilities("postgres")
fmt.Println(caps.SupportsDelay, caps.SupportsNativeDLQ)
fmt.Println(caps.SupportsOrdering, caps.SupportsPriority)
// Prints true true, then false false.
```

### From a service

`svc.GetTransportCapabilities()` looks up the configured transport by name. It does not probe a running broker or check the privileges of the current connection.

## Transport comparison

These are the values returned by [the public API](../libapi.go). [The documentation test](../transport_guide_test.go) checks the entire table against the registered names and flags. Run `go test -run '^(TestTransportGuideMatchesRegistry|ExampleGetCapabilities)$' .` from the repository root.

<!-- transport flags -->
| Transport | Delay | Native DLQ | Ordering | Ack | Nack | Priority | Partitioning | Batching | Tracing |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| aws | yes | yes | yes | yes | yes | no | no | yes | yes |
| channel | no | no | yes | yes | yes | no | no | no | no |
| http | no | no | no | no | no | no | no | no | yes |
| io | no | no | yes | no | no | no | no | no | no |
| kafka | no | no | yes | yes | no | no | yes | yes | yes |
| nats | no | no | no | no | no | no | no | no | yes |
| nats-jetstream | yes | yes | yes | yes | yes | no | no | yes | yes |
| postgres | yes | yes | no | yes | yes | no | no | yes | no |
| rabbitmq | yes | yes | yes | yes | yes | yes | no | no | yes |
| sqlite | yes | yes | yes | yes | yes | no | no | yes | no |
<!-- end transport flags -->

**Ordering.** A positive flag may apply only within a partition, stream or specific queue configuration. Retries and concurrent workers can change completion order. Use [named PostgreSQL subscriptions](workflows.md) or publish to separate topics for independent delivery. Workers on the same physical queue compete.

**Delay.** Check [the implemented paths](roadmap-delayed-delivery.md#current-status) before using a deadline. The registry includes broker features. For example, the AWS and RabbitMQ entries report support, but the generic CloudEvents delay metadata alone does not establish a delivery time on those adapters.

**Dead letters.** The flag describes backend support. The [operations console](operations.md#recover-a-delivery) can inspect and replay native SQL dead letters. An external broker needs its own configuration and tools. A poison topic and a native dead-letter queue are separate destinations.

**Tracing.** The flag refers to transport support. Protoflow can still attach correlation metadata and [record shared PostgreSQL activity](transactional-workers.md#operate-replicas).

## PostgreSQL

The [poller](../transport/postgres/postgres.go) selects due messages by `available_at` and row ID. It skips locked rows so another worker can make progress. A later message can finish first. PostgreSQL workers provide **neither FIFO completion nor message priority**. Use the [command journal](command-journal.md) to order decisions per business scope.

For a service running in replaceable pods, [enable transactional workers](transactional-workers.md). Keep the inbox, business writes and outgoing publications in the same PostgreSQL transaction. A positive acknowledgement flag alone cannot provide this guarantee. A remote recipient still needs a stable key and its own duplicate protection.

## Helper methods

- `RequiresDelayEmulation()` returns the inverse of `SupportsDelay`. It does not start a scheduler.
- `RequiresDLQEmulation()` returns the inverse of `SupportsNativeDLQ`. Choose how to handle failures and where to inspect them.
- `SupportsReliableDelivery()` requires both `SupportsAck` and `SupportsNack`. An in-memory channel passes this check and can still lose its contents on exit.

Inspect the [capability definitions](../transport/capabilities.go) for the limit fields. Compare the configured message size and delay against the broker and service. A zero value cannot establish the limits of a deployment.

## Custom transport capabilities

Register a builder and its flags together with [`transport.RegisterWithCapabilities`](../transport/registry.go). The [PostgreSQL adapter](../transport/postgres/postgres.go) registers its primary name and an alias. When writing a new adapter, test its actual behavior on disconnect, redelivery and shutdown separately from the flags.
