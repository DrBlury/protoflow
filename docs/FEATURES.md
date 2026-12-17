# Protoflow v1.0.0 features

[Quick start](../README.md#quick-start) · [Guides by task](README.md) · [Upgrade from v0.5.1](UPGRADING.md) · [Roadmap](../ROADMAP.md)

**Protoflow is a Go library.** A service owns a Watermill router and its messaging adapters. You supply handlers, business rules and storage. Start with one in-process message, then choose the state that must survive a restart.

| Requirement | Start here | Keep in mind |
| --- | --- | --- |
| Test a single handler | [Channel](../examples/simple/main.go) | Wait for subscriptions before publishing. The queue lives in the process. |
| Debug a failure locally | [SQLite parcel service](../examples/operations/main.go) | Keep a persistent file to survive restarts. The demo deliberately removes its temporary database on normal exit. |
| Use an existing broker | [Choose among ten adapters](transports/README.md) | Check the actual consumer group, acknowledgement and retention settings. Registry flags describe capabilities. |
| Survive pod loss during a SQL write | [Transactional PostgreSQL](transactional-workers.md) | Requires the same durable database, retained inbox identities and writes through the callback transaction. |
| Confirm an external action | [Derive a stable delivery key](transactional-workers.md#retry-an-external-action) | The recipient must deduplicate with its effect or you must reconcile it. A local transaction cannot undo a remote charge. |

## Build and run a service

| Available in the library | How it works | Evidence |
| --- | --- | --- |
| JSON, Protobuf, CloudEvents and raw Watermill handlers | Pair the [wire format](http-to-events.md#choose-a-payload-contract) with its registration. Protobuf uses ProtoJSON. CloudEvents use a JSON envelope with Protoflow extensions. | [Mixed-format workflow](../workflow_test.go) |
| One handler with several inputs or destinations | [Routes](handlers/routing.md) dispatch each input independently. Outputs carry a stable route identifier for a retry with the same identity and ordering. Ordinary publication can partially succeed. | [Route tests](../lib_routes_test.go) and [failure cases](../internal/runtime/routes_test.go) |
| Route SNS and SQS through an explicit endpoint | Override all three SDK clients together. The [Moto example](configuration/README.md#try-an-order-on-moto) checks two local topics, queue creation and correlation. Verify managed AWS permissions, redrive and retention separately. | [Endpoint selection](../transport/aws/endpoint_test.go) and [order round trip](../examples/proto/main_test.go) |
| Validate a message before publishing | `PublishCheckedJSON` tries the registered local JSON and Protobuf decoders for that topic. Remote consumers and business validation need their own tests. | [Checked publication](../internal/runtime/publish_checked_test.go) |
| Lifecycle and readiness | [Start, wait, probe and stop](configuration/README.md#service-lifecycle). A lost subscription stops the router. Core NATS and JetStream expose local connection state. | [Readiness](../internal/runtime/readiness_test.go) and [NATS](../broker_test.go) |
| Extend the service | Provide a [validator, middleware chain, outgoing message store or transport factory](configuration/README.md#service-dependencies). A custom store needs its own recovery path. | [Dependency wiring](../internal/runtime/service.go) and [middleware](../internal/runtime/middleware.go) |
| Retry and error handling | [Middleware](handlers/README.md#delivery-and-failure-handling) retries transient failures within a delivery. An optional poison topic, CloudEvents dead-letter forwarding and native SQL dead letters are different recovery paths. | [Delivery tests](../internal/runtime/delivery_test.go) |
| Delay a message | [PostgreSQL, SQLite and JetStream](roadmap-delayed-delivery.md) honor delay metadata in different ways. A delay specifies eligibility. It cannot guarantee completion by a deadline. | [SQL lease test](../transport/postgres/lease_test.go) and [JetStream tests](../transport/jetstream/jetstream_test.go) |
| Correlate requests and measure work | [Correlation IDs](http-to-events.md#understand-correlation-and-metadata), [OpenTelemetry spans](otel-tracing.md), optional Prometheus metrics, hooks and handler statistics. Configure your own telemetry backend and network policy. | [Correlation](../internal/runtime/correlation_test.go), [middleware](../internal/runtime/middleware_test.go) and [hooks](../internal/runtime/hooks_test.go) |

## Protect work across restarts

| Capability | Scope and limits | Evidence |
| --- | --- | --- |
| Native queues and dead letters | SQLite and PostgreSQL use leases. [Delivery limits](configuration/README.md#sql-delivery-limits) count native failures separately from local retry attempts. An expired claim can transfer without consuming a retry. | [SQLite tests](../transport/sqlite/sqlite_test.go) and [PostgreSQL tests](../transport/postgres/lease_test.go) |
| Command journal | [Ordered decisions per scope](command-journal.md) in SQLite or PostgreSQL. Reuse an idempotency key and check conflicts. Separate scopes can progress independently. | [Competing operations](../journal/service_test.go) and [transactional relay](../journal/transactional_test.go) |
| Transactional inbox, publishing and request results | PostgreSQL only. [Commit a local SQL effect and output rows together](transactional-workers.md#what-survives-a-crash). A callback may run again. New message IDs are new deliveries. | [Killed workers](../internal/runtime/transactional_test.go) and [rollback](../transport/postgres/work_test.go) |
| Independent subscriptions | Each [named subscription](workflows.md#give-each-team-a-copy) receives its own physical PostgreSQL queue. Consumers within one name compete. Adding a name applies to future publishes only. Retiring a name requires a separate plan. | [Catalog and fan-out](../transport/postgres/subscriptions_test.go) |
| Joins and timers | [Wait for replies or a deadline](workflows.md) and schedule, reschedule, repeat or cancel work with the PostgreSQL clock. A worker must service the clock. The application defines the business decision. | [State transitions](../transport/postgres/workflow_test.go) and [process loss](../internal/runtime/workflow_test.go) |
| Schema checks and retention review | [Inspect, migrate and verify](postgres-upgrades.md) queue schemas. Retention preview counts candidates. It deletes nothing. You own backups, restore, custom schemas and access grants. | [Migration and retention checks](../transport/postgres/schema_checks_test.go) |

## Operate a queue

| Capability | Scope and limits | Evidence |
| --- | --- | --- |
| Embedded console and Live flow | Enable the listener, mount the [dashboard](../dashboard) and configure protected access. [Live flow](operations.md) shows recent activity metadata. Shared history requires transactional PostgreSQL. Public summaries and metrics require network controls. | [Console tests](../tests/dashboard/dashboard.test.js) |
| Review and replay | Search native SQLite or PostgreSQL dead letters, check the exact row and [replay one delivery](operations.md#recover-a-delivery). External broker queues and separate poison topics have their own tools. | [SQL replay races](../internal/runtime/operations_sql_test.go) |
| Repeated crash protection | PostgreSQL [interruption tracking](interrupted-deliveries.md), manual holds and releases. An automatic hold threshold is opt-in. Assign someone to review holds first. | [Fenced attempts and lost acknowledgements](../transport/postgres/interruptions_test.go) |
| Operator identity and audit | Shared read and replay tokens, or [OIDC and topic grants](operations-access.md) on transactional PostgreSQL. Shared tokens identify a role. Individual sign-in requires your own issuer and policy. | [Scope and session checks](../internal/runtime/operations_session_test.go) and [interrupted replay](../internal/runtime/operations_crash_test.go) |

## What the other projects add

- [Hatch](https://github.com/DrBlury/hatch) provides the CLI, service builder, generated handlers, development infrastructure, deployment templates and [AsyncAPI checks](asyncapi-integration.md). It can also generate [HTTPS delivery handlers and recovery commands](https://github.com/DrBlury/hatch/blob/v1.0.0/docs/DESTINATIONS.md). You supply the remote recipient and its idempotency behavior.
- [APIWeaver](https://github.com/DrBlury/apiweaver) provides HTTP routing and [documentation viewers](https://github.com/DrBlury/apiweaver/blob/v1.0.0/info/README.md). Use [the request bridge](http-to-events.md#connect-apiweaver-and-hatch) to correlate an HTTP call with a queue delivery.
- Your service decides who may act, which keys identify the same operation and how to recover a partially completed external action. Exercise those decisions with the [local test guide](development/README.md) before connecting production traffic.
