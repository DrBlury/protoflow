# Follow a request and replay one dead letter

Start with the correlation ID returned by the application that accepted the work. The dashboard can follow that ID through several handlers and physical output topics. A native SQL queue also lets you recover one exhausted delivery after fixing its cause.

For a team running PostgreSQL, start with [individual sign-in, topic permissions and the audit log](operations-access.md). If a pod died before it acknowledged a message, inspect [Interruptions](#review-an-interrupted-delivery) first. A pending delivery may still finish.

Try the [parcel service](../examples/operations/main.go) with `go run ./examples/operations`. It binds to loopback, uses a disposable SQLite queue and deliberately fails the first label. Open the printed address. Unlock the console with the token from the private file or the `PROTOFLOW_OPERATIONS_TOKEN` you supplied. Look for `labels.print` under **Dead letters**. Replay it and follow the recovered delivery. Normal shutdown removes the temporary storage.

## Enable the console

The dashboard uses the same listener as the handler summary. An application can mount the embedded page, supply a custom `http.Handler` or use the API alone.

```go
import (
    "context"
    "os"

    "github.com/drblury/protoflow"
    "github.com/drblury/protoflow/dashboard"
)

func newService(ctx context.Context, logger protoflow.ServiceLogger) (*protoflow.Service, error) {
    return protoflow.TryNewService(&protoflow.Config{
        PubSubSystem:        "sqlite",
        SQLiteFile:          "deliveries.db",
        HTTPBindHost:        "127.0.0.1",
        WebUIEnabled:        true,
        WebUIPort:           8081,
        OperationsReadToken: os.Getenv("PROTOFLOW_OPERATIONS_READ_TOKEN"),
        OperationsToken:     os.Getenv("PROTOFLOW_OPERATIONS_TOKEN"),
    }, logger, ctx, protoflow.ServiceDependencies{
        Dashboard: dashboard.ForService("Fulfilment"),
    })
}
```

Register handlers before calling `StartContext`. Open [the local console](http://127.0.0.1:8081/) and supply the dedicated token when prompted. A conflicting dashboard path fails startup. The following table covers token-only deployments.

| Configured credentials | Access |
| --- | --- |
| Neither token | No protected operations routes. PostgreSQL workers can still contribute history with `OperationsHistory` |
| `OperationsReadToken` only | Inspect traces and native queue summaries. Replay returns 403 |
| `OperationsToken` only | Read and replay eligible SQL deliveries |
| Both | Each credential keeps its own permissions. The tokens must differ |

Generate a fresh random value for each role, for example with `openssl rand -hex 32`. Provide values through your secret manager. Both tokens accept 32–256 visible ASCII characters with no spaces. Use separate application credentials. Restart the service to rotate a token.

The page and any guide text are public on this listener. In token-only mode `GET /api/handlers` is also public, including counters and dependency health. [OIDC](operations-access.md) limits the summary to authorized inputs, hides dependencies and returns an empty list to anonymous clients. The `X-Protoflow-Operations` response header reports `off`, `flow` or `queues`. The dashboard uses this hint to avoid prompting for credentials on disabled views. All protected routes check permissions independently. Restrict the listener and use a TLS reverse proxy that preserves `Host` for remote access. Browser clients must use the same origin. `WebUICORSAllowedOrigins` applies only to the public summary.

For the built-in queue and trace routes, bearer clients send a single `Authorization: Bearer <token>` header and an empty request body. The console can also use [OIDC sessions](operations-access.md#session-lifetime-and-revocation). Keep tokens out of URLs, page source, logs and browser storage.

## Help a new operator get started

In **Live flow**, unlock with a read credential. Choose any card under **Follow a recent request**. Each shows the earliest visible topic for that ID, the time of its latest event and counts from the recent window. A failed attempt can still appear after recovery. **Dead letters** shows which deliveries are still waiting in a supported SQL queue.

[![Choose a recent parcel request to open its timeline](../assets/recent-requests.png)](../examples/operations/main.go)

Use **Clear** to switch requests. A search or event filter hides the cards until you clear it. To find an older entry in the window, enter a known correlation ID and choose **Follow**. The first HTTP request ID in Hatch identifies the submission. On an idempotent retry, use the original submission ID. After a restart a SQL queue can still contain the failed message even when its timeline has gone.

### Open a request from another tool

For a known dashboard, append `/#stream/parcel-1001` to its origin, replacing `parcel-1001` with the public correlation ID. Hatch can open the same view from its local API explorer. Unlock with a read token or open the link after signing in. The OIDC redirect returns to **Live flow** and discards any previous search. **Clear** returns to the recent list.

Use only non-sensitive IDs. The fragment accepts 1–31 ASCII letters, digits, dots, underscores or hyphens, beginning with a letter or digit. Longer IDs still work through the **Correlation ID** field. The dashboard replaces the fragment with `#stream` and makes the filtered events request after authentication. The link can appear in browser history or copied text. The authenticated request includes the ID in its query. Never put tokens or payload data in a link. Locking or reloading clears the selection.

### Explain access to operators

For your own application, provide contextual help when registering the dashboard. The strings are public and rendered as plain text. Supply instructions and variable names only. Keep credentials and internal addresses out of the guide.

```go
console := dashboard.WithGuide("Repair desk", dashboard.Guide{
    FirstMessage: "Submit a repair. Open Live flow and select its request.",
    ReadAccess: "Use the read token issued for the repair service.",
    ReplayAccess: "The service owner provides replay access separately.",
    ExtraLink: dashboard.Link{Name: "Deliveries", Path: "/deliveries"},
})
deps := protoflow.ServiceDependencies{Dashboard: console}
```

Pass `deps` to the same service constructor as in [Enable the console](#enable-the-console). Defaults remain available through `dashboard.ForService(name)`. The guide grants no permissions.

Only set `ExtraLink` if the service also mounts the page. A successful operations read reveals this link to a same-origin path such as `/deliveries`. The label and path are public. The link carries no token, session binding, query or fragment. The linked page must authenticate data requests independently, for example through a [protected operation](operations-access.md#add-a-protected-operation).

## Trace one workflow

Pass `protoflow.ContextWithCorrelationID(ctx, requestID)` to the first service publish call. An explicit correlation ID in message metadata takes precedence. Without either value, the service assigns an ID before it traces or publishes the message. Native SQL storage then keeps this ID through retries, dead-letter inspection and replay. Use an explicit ID to group several independent publications under one request.

External producers that bypass the service should set `correlation_id` in the message metadata. The standard middleware can generate an ID on receipt for older messages without one, but that ID is local to the attempt. Existing queue rows retain their original metadata.

`GET /api/events?correlation_id=req-57&limit=100` returns recent completions. Both parameters are optional. The limit accepts 1–512 entries. The response includes `capacity`, `dlq_supported`, `dlq_summary`, `dlq_review`, `dlq_search`, `dlq_topics`, `can_replay` and an `items` array. Check `replay_topics` to decide which input queues offer write controls. The legacy `can_replay` flag reports whether the account has any replay permission on a supported transport. `identity` contains the actor, issuer, service and whether the caller used a session. `audit` and `interruptions` indicate which additional views are available.

| Field | Meaning |
| --- | --- |
| `id`, `at` | Sequence as a decimal string and UTC timestamp. Shared history uses a database sequence |
| `topic`, `handler` | Physical topic and handler name when available |
| `message_id`, `correlation_id` | Delivery identity and workflow identity |
| `kind` | `published`, `processed`, `failed`, `poisoned` or `replayed` |
| `duration_ms` | Elapsed time in milliseconds for this publication, handler chain or replay |

A successful publication means the transport accepted the call. A handler can still fail later. A synchronous transport can finish processing before the initial publish returns. Processing reflects the outer middleware result, so retries inside that chain appear as one completion. Fan-out records each actual destination separately.

With operations enabled outside transactional PostgreSQL, each process retains its latest 512 completions in memory. Restarting clears the trace. Query the replica that handled the request. The feed excludes payloads, arbitrary metadata and raw failures. Keep credentials and personal information out of names, topics and IDs. Identifiers longer than 256 bytes or outside visible ASCII are omitted.

For [transactional PostgreSQL workers](transactional-workers.md), enable `OperationsHistory` on replicas that have no operations credentials. The response field `shared: true` indicates a database window of roughly 65,536 event IDs. The correlation filter runs before the 512-row page limit. The optional `instance` field identifies the replica. IDs are database sequence numbers. Commit and observation order can differ between replicas. Success records for handlers and their queued outputs commit together. Failed attempts, standalone publish observations and manual replay markers are best effort. A redelivery of an already committed input does not add a second successful handler record.

## Review an interrupted delivery

On a native transactional PostgreSQL queue, open **Interruptions**. Choose a topic, expand **Delivery history** and check the message ID, correlation ID and recent lease expiries. A worker might have finished an external call before losing its lease. Check that system before releasing work. See the [worker recovery guide](interrupted-deliveries.md) for automatic holds, streaks and monitoring.

1. Use `GET /api/interruptions?limit=25&offset=0`. Add `topic` to narrow the list. Only authorized, registered inputs appear. Limits are 1–100 and offsets 0–1,000,000. The response includes `total`, `held` and `items`. A settled delivery disappears from this view.
2. Read `id` as a decimal string. Each item reports `topic`, `message_id`, `correlation_id`, `state`, `can_manage`, `revision`, `created_at`, `last_interrupted_at`, `recent_interruptions` (up to eight lease deadlines, newest first), `interruptions`, `consecutive` and `retry_count`.
3. If `can_manage` is true, use **Hold** to stop the next attempt or **Release** after checking the cause. Select a [reason](operations-access.md#record-a-decision). API clients send `POST /api/interruptions/42/hold?topic=orders&revision=…` or `POST /api/interruptions/42/release?topic=orders&revision=…` with that reason and an empty body. Both actions require the reviewed revision.
4. Check the returned `id`, `topic` and `state` and the **Audit log**. A hold on an `available` delivery returns `held`. A hold on a `leased` delivery returns `hold_requested` and takes effect on the next attempt. An active handler can still finish. Releasing either state returns `released` and resets the consecutive count.

On `404`, `409` or `412`, refresh and check whether the delivery settled, committed or changed during review. If the response was lost, check the [audit record](operations-access.md#verify-the-outcome) before acting again. A release only makes the row eligible for normal processing.

## Recover a delivery

The native dead-letter queue belongs to the **event transport**. Using SQLite or PostgreSQL only as an application database does not enable replay. A successful poison-queue forward or CloudEvent `.dead` publication acknowledges the input and sends it to a separate topic. Those forwards appear as `poisoned` in the trace and follow their own consumer workflow.

[Choose a delivery limit](configuration/README.md#sql-delivery-limits) with `Config.SQLMaxDeliver`. Set it to `1` to move to dead letters on the first negative acknowledgement. In the absence of an override, SQLite allows one delivery and PostgreSQL allows four. Retries inside the middleware happen separately. A replay resets the transport retry count.

![The parcel dashboard shows four input topics and one label waiting for review](../assets/dead-letters.png)

For native SQL queues, **Dead letters** opens the first topic with work. Select a queue in the summary to switch topics. Refreshes preserve your selection even when another operator empties the queue.

When `dlq_summary` is true, use `GET /api/dlq/summary` with either role and no parameters. One grouped read returns the authorized registered input topics with a total across those queues, including zero counts. For example, a two-topic service might return

```json
{"items":[{"topic":"labels.print","count":1},{"topic":"shipments.audit","count":0}],"total":1}
```

The summary and the current page are separate reads. Counts can change between them as deliveries fail or other operators replay messages. A custom transport can implement `transport.DLQCounter` as well as `transport.DLQOperations` for this view.

1. Choose a topic listed in `dlq_topics`. Only inputs registered on the shared SQL subscriber are eligible. A custom subscriber does not grant access to data for the same topic in the default transport.
2. Read `GET /api/dlq?topic=orders.created&limit=25&offset=0`. The response has `topic`, `total` and `items`. Each row has a string `id`, `message_id`, `correlation_id`, `failed_at` and `retry_count`. Pages are newest first. Limits range from 1 to 100 and offsets from 0 to 1,000,000. Refresh after a replay because rows can move between pages.
3. Check the original failure in your trusted application logs. Fix the cause and confirm any external side effects are idempotent.
4. Use **Review** and confirm the selected delivery. API clients should [send the reviewed revision](#confirm-the-reviewed-delivery) with `POST /api/dlq/42/replay?topic=orders.created&revision=…` and no body. A 200 response such as `{"id":"42","topic":"orders.created","state":"replayed"}` confirms the atomic move back to the original queue. Follow the correlation ID to check the business outcome.

Authenticated replay requests emit an info-level `Dead-letter replay` record with `topic`, `queue_id` and `result`. Unknown topics and malformed identifiers are omitted. Native PostgreSQL also commits a [durable decision record](operations-access.md#verify-the-outcome) with every successful HTTP replay. Shared tokens identify only a role. Use OIDC to attribute decisions to individual accounts.

Replay preserves the message ID, body, metadata and correlation. It resets the transport retry count. A failed transfer leaves the dead letter in place. If two operators select the same row, only one can move it. Retrying after a lost response may return 404. Check the audit log when available and refresh the queue and trace before acting again. There is no bulk replay, retarget or purge route.

Use `ReplayDeadLetter` or the protected HTTP route to preserve identity on either SQL transport. The older `ReplayDLQMessage` and `ReplayAllDLQ` methods behave differently across transports. [PostgreSQL preserves the original message ID](../transport/postgres/work_test.go) so a committed inbox entry can suppress a duplicate effect. [SQLite appends a replay suffix](../transport/sqlite/sqlite.go) and returns `sql.ErrNoRows` on a second `ReplayDLQMessage` call for a removed row. These older methods do not check a reviewed revision.

| Status | What to check |
| --- | --- |
| 400 or 405 | Use the documented method, unique parameters and an empty body |
| 401 or 403 | Check the session or bearer token, topic grants and same-origin policy |
| 404 | Operations may be disabled, the topic may be unavailable, or another operator moved the row |
| 409 | The original message ID is already active. Wait for it to finish and refresh |
| 412 | The delivery changed since the operator reviewed it. Inspect the new record. |
| 501 | The subscriber does not implement the requested queue capability. |
| 503 | Check service readiness and the SQL transport before retrying |

### Find one delivery

An HTTP request can create several messages. When all you have is the request ID, select **Correlation ID**, paste the ID and choose **Find across topics**. One read checks every authorized input registered on the shared SQLite or PostgreSQL transport. This also works after a restart if the service reconnects to the same queue database. A new search keeps the current topic if it matches, otherwise it opens the first matching queue. Select another topic to inspect its deliveries without changing the filter.

Use **Message ID** to isolate one branch or **Queue ID** for one numbered entry. **Clear** restores the full counts. From a request timeline in **Live flow**, use **Check all queues**. From a single failed event, **Find in dead letters** opens that topic and searches for its message ID. A failed handler may still be retrying or the delivery may already have moved.

A result of **No matching deliveries** only applies to the submitted identifier on the registered queues you can read. Clear the search to check for other pending work.

[![Searching four registered queues by correlation ID with a read-only token](../assets/queue-lookup.png)](../assets/queue-lookup.png)

Select **Export page** to save just the current page. The JSON contains `captured_at`, `topic`, `filter`, `offset`, `limit`, the matching `total` and `items`. Filtering happens before counting and paging. The summary above it counts matches across inputs when **Find across topics** is available. The list and export cover one selected topic. Share exports only with people allowed to see the identifiers.

For other clients, `dlq_review: true` in `GET /api/events` indicates support for exact lookup and conditional replay. Pass **one** of `id`, `message_id` and `correlation_id` to `GET /api/dlq` alongside `topic`. For example, `GET /api/dlq?topic=labels.print&correlation_id=parcel-1001&limit=20`. Matching is literal and case-sensitive. Use the complete visible ID, URL-encoded. Keep queue IDs as decimal strings, including in JavaScript. An unfiltered page works with older services. A custom subscriber can implement [`transport.DLQReview`](../transport/review.go) to support exact lookup and conditional replay.

When `GET /api/events` reports `dlq_search: true`, find the relevant topics before requesting rows. The example uses the read token on a local listener. Use its configured port and one complete identifier.

```sh
printf 'Authorization: Bearer %s\n' "$PROTOFLOW_OPERATIONS_READ_TOKEN" | \
  curl --fail --silent --show-error --get --header @- \
  --data-urlencode "correlation_id=parcel-1001" \
  http://127.0.0.1:8081/api/dlq/summary
```

`GET /api/dlq/summary` accepts the same single filter as a queue page. It returns counts including zeros and echoes the validated filter. An example with two registered inputs follows.

```json
{"filter":{"correlation_id":"parcel-1001"},"items":[{"topic":"labels.print","count":1},{"topic":"shipments.audit","count":0}],"total":1}
```

Check the returned filter before treating counts as matches. Fetch each desired `/api/dlq` page using the **same filter** plus its topic. Each page has a separate read time. Other operators can move deliveries between queries. An unfiltered summary retains its earlier shape. On older services without grouped lookup, search one registered topic at a time when `dlq_review` is available. Custom transports can implement [`transport.DLQSearch`](../transport/review.go) to support the grouped lookup. The search grants no replay rights.

### Confirm the reviewed delivery

Native SQL services return a 64-character `revision` on rows with displayable identifiers. The dashboard sends it with the operator’s replay request. A manual client should do the same, using the current row’s values for `QUEUE_ID`, `TOPIC` and `REVISION`. Supply the operator credential separately. The following request moves one real delivery.

```sh
printf 'Authorization: Bearer %s\n' "$PROTOFLOW_OPERATIONS_TOKEN" | \
  curl --silent --show-error --fail-with-body --request POST --header @- \
  --header "X-Protoflow-Reason: fault-fixed" \
  --url-query "topic=$TOPIC" --url-query "revision=$REVISION" \
  "http://127.0.0.1:8081/api/dlq/$QUEUE_ID/replay"
```

The revision covers the topic, row ID, message ID, correlation ID, failure time and retry count. It is checked inside the transaction that moves the row. It does not cover payload bytes or authenticate a caller. A changed snapshot returns `412` and leaves the queues untouched. Re-read and review it. Never silently retry without a revision. A missing row returns `404`. A read credential cannot replay a row, even with its revision.

OIDC requires the revision and a [reason](operations-access.md#record-a-decision). The original topic-and-row request remains available to bearer clients and skips the metadata check. Upgrade all dashboard instances and clients before relying on conditional replay. Apply the PostgreSQL queue migrations before using the audit and interruption views.

### Slow workers and restarts

PostgreSQL computes message availability on the database clock, including explicit delays. The poller and lease checks use that same clock. A difference between publisher and database clocks no longer postpones immediate messages.

SQLite and PostgreSQL workers renew an active delivery every third of the lease period, including while waiting for a handler to accept it. The default lease is 30 seconds. On PostgreSQL, `postgres.Config.LockTimeout` controls the period. If a worker stops renewing, another poller can claim the row after expiry. Each acknowledgement, retry, release and dead-letter move must match the current claim. A late response from the old worker cannot settle its replacement's delivery.

Watch the handler context for cancellation when ownership is lost. A stalled worker can still have completed an external write before it learned about the takeover. Keep those writes idempotent. Put a deadline on long-running dependencies because a healthy polling loop continues to renew a blocked delivery.

Both transports use `locked_until`. The PostgreSQL queue migration also records claim generations and interruption history. Drain older workers first. Upgrade every worker sharing the queue before relying on the ownership checks. For PostgreSQL, follow the [schema and writer cutover](postgres-upgrades.md) before resuming intake.

Run `scripts/test-brokers.sh -run 'TestOperationsNativeDLQ|TestPostgresLease|TestExpiredWorker' ./internal/runtime ./transport/postgres ./transport/sqlite` to exercise real SQLite and disposable PostgreSQL delivery, supplied and generated correlation IDs, concurrent claims and a final acknowledgement.
