# Protoflow developer guide

[v1.0.0 feature list](FEATURES.md) · [Upgrade from v0.5.1](UPGRADING.md) · [Roadmap](../ROADMAP.md)

| I want to… | Start here |
| --- | --- |
| See the first message arrive | [Run a standalone order](../README.md#quick-start) |
| Connect an API, event and worker | [HTTP to events with Hatch and APIWeaver](http-to-events.md) |
| Check a service contract before sending | [Local type checks, Hatch and AsyncAPI](asyncapi-integration.md) |
| Route multiple inputs to several destinations | [Fan-in and fan-out](handlers/routing.md) |
| Replace a crashed pod without applying a SQL change twice | [Transactional workers](transactional-workers.md) |
| Receive independent copies, join results or schedule a deadline | [Workflows](workflows.md) |
| Stop repeated crashes and review work | [Interrupted deliveries](interrupted-deliveries.md) |
| Limit recovery access to a team | [Individual accounts and audit](operations-access.md) |
| Upgrade or restore a PostgreSQL service | [Schema checks, migrations and retention](postgres-upgrades.md) |
| Queue commands and recover a lost delivery | [Command journal and idempotent retries](command-journal.md) |
| Choose a payload contract | [JSON, protobuf and raw handlers](handlers/README.md) |
| Handle startup, retries and shutdown | [Service lifecycle](configuration/README.md#service-lifecycle) |
| Choose persistence and delivery behavior | [Transport comparison](transports/README.md) and [registered capabilities](transport-capabilities.md) |
| Schedule work for later | [Delayed delivery and its limits](roadmap-delayed-delivery.md) |
| Inspect an event envelope | [CloudEvents](cloudevents-model.md) and [Protoflow extensions](protoflow-extensions.md) |
| Follow a correlation ID or replay a failed delivery | [Operations console and protected API](operations.md) |
| Observe a handler or poison delivery | [Lifecycle hooks](../examples/hooks/main.go) and [DLQ metrics](../examples/dlq_metrics/main.go) |
| Connect application traces | [OpenTelemetry and request IDs](otel-tracing.md) |
| Reproduce CI and propose changes | [Local development](development/README.md) and [contributing](../CONTRIBUTING.md) |

Use the [public API](../libapi.go) in applications. The [HTTP integration test](../examples/http/main_test.go), [mixed-format workflow](../workflow_test.go) and [NATS checks](../broker_test.go) exercise it from a consumer's perspective.
