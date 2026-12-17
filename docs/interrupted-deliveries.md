# Repeated worker loss

A worker can die during the same delivery on every restart. A negative acknowledgement records a handler failure. A lost lease records an interruption when the next worker claims it. A graceful release during shutdown does neither. These are separate signals. An expired lease can also mean a stalled node, a network partition or a missed renewal.

## Start with observation

Enable [transactional PostgreSQL](transactional-workers.md). The default `PostgresMaxInterruptions: 0` keeps retrying after lost claims and records the last eight lease deadlines, the current streak and lifetime interruptions **for the outstanding row**. A normal failed attempt resets the streak. Once the queue settles the row, the interruption view no longer lists it. Use metrics and the audit log for history.

Scrape the internal metrics listener. The measurements cover the registered inputs, so replicas with the same subscriptions see the same backlog. Take the maximum across equivalent replicas. Separate different services and environments in your scrape labels.

| Gauge | Suggested starting alert |
| --- | --- |
| `protoflow_postgres_interruption_query_success` | Zero for two minutes. Check the queue connection and permissions. Also monitor missing scrape targets. |
| `protoflow_postgres_max_consecutive_interruptions` | Three or more. Check worker restarts, CPU limits, connection delays and lock renewal. |
| `protoflow_postgres_held_deliveries` | Above zero. Assign an operator to review the held input. |
| `protoflow_postgres_interrupted_deliveries` | Includes held work. Watch for sustained growth. |
| `protoflow_postgres_oldest_interrupted_seconds` | Compare age since publication with your recovery objective. It can include an intentional delivery delay. |

A failed metrics query reports zero for query success and omits the other samples. Scale-to-zero deployments need an always-on observer, for example a publish-only API replica registering the same inputs.

## Isolate a delivery

1. Open **Interruptions** in the [console](operations.md). Check the physical topic, ID, recent lease expiries, consecutive interruptions and retry count. Compare them with worker logs to identify which replica held the claim. A reader can inspect metadata only.
2. With replay access, review one revision and choose **Hold**. An active worker can finish. A requested hold stops the next attempt at a claim boundary if the original result did not commit. A held row stays in the queue, outside normal claims. Other eligible messages can continue. Work ordered behind it in the same journal scope may wait.
3. Correct the handler, fix the dependency or reconcile the remote effect. **Release** retains the original ID, schedule, body, total losses and SQL retry count while resetting the interruption streak. A release only makes work eligible. Check for completion.
4. If the reply is lost, refresh the row and inspect [audit records](operations-access.md) before acting again. A new owner or review invalidates stale confirmations. Neither replays nor holds can roll back an external charge.

To hold automatically after three consecutive lost leases, set `cfg.PostgresMaxInterruptions = 3` on every worker before startup. Use a value from 1 through 1,000,000 only with monitoring and an available operator. The queue checks the committed inbox under the delivery lock. A lost acknowledgement after a successful transaction can settle automatically, even at the threshold. If an earlier owner resumes after takeover, its attempt cannot commit a second business transaction.

## API for an internal tool

Authenticate as described in [operations access](operations-access.md). List `GET /api/interruptions?topic=orders&limit=25&offset=0`. Filter omission returns all permitted inputs. Maximum page size is 100. Treat `id` as a decimal string. Never send message bodies or tokens in query parameters.

Use `POST /api/interruptions/{id}/hold?topic=orders&revision={revision}` or the corresponding `/release` endpoint. URL-encode parameters. Provide the reviewed revision and a supported `X-Protoflow-Reason`. Browser sessions also require their session binding. On 412 refresh the changed row. On 409 the state no longer permits the change. On 404 check scope and whether the row has settled.

See the [ownership and race tests](../transport/postgres/interruptions_test.go) and [protected HTTP and metrics tests](../internal/runtime/interruptions_test.go).
