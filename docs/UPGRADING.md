# Upgrade Protoflow from v0.5.1 to v1.0.0

Start with a working v0.5.1 build and a test copy of your service's data. Upgrade the library before adopting optional features. Keep the existing transport, topic names, consumer groups and handler identities during the first rehearsal. A new group can receive a different set of messages.

## Build your application

The module path remains `github.com/drblury/protoflow`. The [module](../go.mod) requires Go 1.26.0, up from 1.25.4, and suggests toolchain `go1.26.12` when working in this repository. Update CI and container builders. The bundled SQLite transport and SQLite test driver require cgo and a C compiler.

```sh
# Run in the application's module.
go version
go get github.com/drblury/protoflow@v1.0.0
go mod tidy
git diff -- go.mod go.sum
go test ./...
go vet ./...
```

Run `go test -race ./...` on a supported build host. Rebuild and test any generated code in its own module. No importable v0.5.1 package was removed. Some structs gained fields, including `postgres.Config.RequireSchema` and `jetstream.Config.ConsumerGroup`. Replace positional literals with keyed literals, including when using exported aliases. Check your own interfaces, wrappers, serialized configuration and dependency versions.

## Review behavior before rollout

| Area | Check in your application |
| --- | --- |
| [Startup and shutdown](configuration/README.md#service-lifecycle) | Use `TryNewService` and check registration errors. Give each handler a unique name. Register before starting. Wait for `WaitReady` with a deadline, monitor the result of `Start` or `StartContext` and stop unused services. Invalid settings, failed subscriptions and route cycles can reject startup. |
| [Core NATS and JetStream](configuration/README.md#nats-jetstream) | Expect temporary disconnects to fail readiness. A lost subscription can terminate the service. Check durable names, existing stream subjects, delivery limits and acknowledgement windows before changing a group. A new durable reads retained history. |
| [AWS endpoint selection](../transport/aws/endpoint_test.go) | An explicit `AWSEndpoint` overrides the SDK setting for the SNS publisher and both subscription clients. Use an absolute HTTP or HTTPS URL without user information, query or fragment. Set both static credential fields together or omit both to use the SDK credential chain. Check the permissions to create queues and subscribe them. Confirm every client targets the intended environment before sending. |
| [Handler inputs and outputs](handlers/README.md) | Replay representative old bytes through each decoder. Verify validation, error classification, correlation IDs and publication failures. Test partial delivery across destinations. Keep business deduplication separate from correlation. |
| [CloudEvents](cloudevents-model.md) | Remove extension keys that shadow standard fields. When supplying data, choose `data` or a valid `data_base64` string. Verify delay behavior and error routing on your actual transport. Transactional handlers roll back on every non-nil error, including `ErrSkip`. |
| [Delivery budgets](configuration/README.md#sql-delivery-limits) | Count local middleware retries separately from native deliveries. Zero selects the default for both settings. A negative acknowledgement, lost lease and manual replay have different effects. Test your selected poison topic or native dead-letter path. |
| [HTTP and operations](operations.md) | Check listener bindings, inbound HTTP body limits, reverse proxy and network policy. Handler summaries, page assets and metrics can be public. Configure protected access separately. Keep the console private and test denied reads and replays. |

## Preserve stored messages

1. **Inventory and isolate.** Record pending and delayed IDs, delivery counts, dead letters, active leases, durable names and outstanding external calls. Stop intake, drain workers and shut down old consumers and publishers. Take a consistent backup and verify a restore away from production recipients.
2. **SQLite.** Rehearse the upgrade with a restored copy on isolated persistent storage. Include outstanding WAL state in the backup process. Verify the service opens the intended file. A fresh empty file can look healthy while containing none of the original work. Restore the original path and mount configuration for the production cutover.
3. **PostgreSQL.** Follow the [schema upgrade procedure](postgres-upgrades.md) for inspection, migration, verification, grants and writer checks. Use the same database and schema. Stop old binaries before moving to the new ownership checks. Restore business tables, journal and queue together. Verify migrations on the copy first, even if using automatic startup migration.
4. **External brokers.** Reconnect a staging consumer with equivalent retention, offset and acknowledgement settings. Check the oldest available message, a new publication, retry and recovery after replacement. Plan separately for messages in flight. A channel carries no backlog across process replacement.
5. **Validate and reopen.** Compare IDs and business totals before admitting traffic. Process a known request, replay it under the same business key and check a deliberately failed delivery. If recovery is needed, stop writers first. An older binary may be unsafe against the migrated schema. Restore the consistent snapshot or roll forward, and reconcile later accepted requests and external effects.

## Adopt new behavior separately

- [Transactional PostgreSQL](transactional-workers.md) requires explicit configuration and handler changes. Write through `postgres.Tx(ctx)` and keep stable delivery identities. The same key must survive client retries. Calls to external systems still need recipient-side deduplication or reconciliation.
- [Named subscriptions](workflows.md) start with future publications. Drain or migrate the existing queue explicitly. Use one deployment plan for every publisher. Keep the workflow clock running if you use joins or timers.
- [Operator access](operations-access.md) and [automatic holds](interrupted-deliveries.md) need a recovery owner. Test a read-only account, a reviewed replay and a lost response before enabling them.
- [Hatch and APIWeaver](asyncapi-integration.md) are separate projects. Updating this library does not regenerate templates, contracts or deployment manifests.

See the [feature list](FEATURES.md) for implementation and test links. The [roadmap](../ROADMAP.md) includes expanding automated historical upgrade coverage. A successful package build alone cannot verify a particular queue or broker migration.
