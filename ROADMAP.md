# Protoflow roadmap

[What v1.0.0 ships](docs/FEATURES.md) · [Upgrade guide](docs/UPGRADING.md) · [How to contribute](CONTRIBUTING.md)

These are proposed changes and tests in priority order. Each item describes how to tell when it works. There are no scheduled dates. The existing [crash tests](internal/runtime/transactional_test.go), [OIDC replay tests](internal/runtime/operations_crash_test.go) and [broker tests](scripts/test-brokers.sh) are a starting point for the additional checks below.

## First priority · Protect stored work

| Proposed work | Acceptance test |
| --- | --- |
| Add a repeatable upgrade suite for a real v0.5.1 database and every future v1 migration | Seed a file and a PostgreSQL database using the old release. Include pending work, an expired lease, delayed work and a dead letter. Upgrade a restored copy twice. Compare payloads, IDs, retry counts and final totals. Reject incompatible schemas before admission. |
| Add a reviewed way to retire a [named subscription](docs/workflows.md#give-each-team-a-copy) | Show pending rows, active leases, holds and dead letters first. Race a retirement with a publication. Verify no acknowledged copy disappears, no sibling queue changes and an obsolete plan cannot run. Record who authorized the cutover. |
| Extend [retention preview](docs/postgres-upgrades.md#review-retention) with a safe, bounded maintenance workflow | Protect pending, held and replayable work, unresolved requests and workflow deadlines. Interrupt a batch and restart it. Restore a backup, retry an old key inside the retention window and check one business result. |
| Exercise long-running PostgreSQL recovery under resource pressure | Introduce lock contention, a saturated queue pool and repeated connection loss during admission, timer delivery and acknowledgement. Check totals after recovery, expose oldest pending age and report recovery times alongside the actual workload. |

## Next · Make adapter behavior easier to predict

| Proposed work | Acceptance test |
| --- | --- |
| Distinguish broker capability flags from adapter-level [delay behavior](docs/roadmap-delayed-delivery.md) | Publish identical dated reminders on every adapter. Verify the supported paths and reject unsupported scheduling in a new explicit API before publishing. Test clock skew, cancellation and JetStream delivery limits. Preserve ordinary publish behavior for current clients. |
| Extend broker coverage beyond PostgreSQL, NATS and the [Moto round trip](examples/proto/main_test.go) | Add isolated Kafka and RabbitMQ jobs. Extend the emulator test with a redrive policy and a failed consumer. Restart consumers before and after acknowledgement. Record duplicate identities, recovery order, retained messages and failure destinations. Keep any real AWS test separate from emulator results. |
| Add a documented interoperability profile for CloudEvents | Exchange representative envelopes with an independent implementation. Check reserved attributes, extension spelling, missing values, integer precision and binary data. Offer explicit strict validation while preserving the existing [consumer fallback](docs/cloudevents-model.md). |
| Test distributed trace linkage across processes | Give the publisher and consumer separate tracing providers. Check parent identity after a normal delivery, retry and dead-letter forward. Reject malformed or untrusted parent context according to policy. Verify exported spans exclude payloads and credentials. |

## Later · Improve operations and integration

| Proposed work | Acceptance test |
| --- | --- |
| Add a permission-aware view for stored joins and timers | Filter by permitted scope, status and deadline. Verify a read-only account cannot reschedule a timer. Race a reviewed cancellation with the clock and preserve exactly one terminal decision and an attributable record. |
| Expand operator recovery drills | Rotate identity-provider keys and client credentials during a review, change grants, replace application pods and repeat a stale replay. Verify session invalidation, denied access, durable decisions and safe errors without exposing message bodies. |
| Test resource isolation between busy and quiet queues | Flood one subscription while another receives occasional work. Measure lag and connection use, then test bounded concurrency and shutdown while deliveries are leased. Publish the conditions behind any performance claims. |
| Maintain a release-to-release integration job with Hatch and APIWeaver | Generate a service from a customer-shaped contract, import it into a clean module and retry an accepted HTTP request after replacing workers. Check the API response, original submission ID, correlated activity and committed business result across supported version combinations. |

## Evidence to attach to a change

Include the tested module versions, broker settings, workload, failure location, results and any skipped cases. For durability changes, compare a non-idempotent test effect such as a balance increment as well as row counts. For public Go changes, compile existing consumers and review a public API diff. For recovery screens, test keyboard access and small screens with read-only and replay roles.
