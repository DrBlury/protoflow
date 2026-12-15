# Follow a request and replay one dead letter

Start with the correlation ID returned by the application that accepted the work. The dashboard can follow that ID through several handlers and physical output topics. A native SQL queue also lets you recover one exhausted delivery after fixing its cause.

Try the [parcel service](../examples/operations/main.go) with `go run ./examples/operations`. It binds to loopback, uses a disposable SQLite queue and deliberately fails the first label. Open the printed address, unlock the console with the token in the private file and look for `labels.print` under **Dead letters**. Replay it and follow the recovered delivery. Stopping the demo removes its temporary storage.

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

Register handlers before calling `StartContext`. Open [the local console](http://127.0.0.1:8081/) and supply the dedicated token when prompted. A conflicting dashboard path fails startup.

| Configured credentials | Access |
| --- | --- |
| Neither token | No trace history or operations routes |
| `OperationsReadToken` only | Inspect traces and native queue summaries. Replay returns 403 |
| `OperationsToken` only | Read and replay eligible SQL deliveries |
| Both | Each credential keeps its own permissions. The tokens must differ |

Generate a fresh random value for each role, for example with `openssl rand -hex 32`. Provide values through your secret manager. Both tokens accept 32–256 visible ASCII characters with no spaces. Use separate application credentials. Restart the service to rotate a token.

The page and `GET /api/handlers` are public on this listener. Handler summaries include counters and dependency health. Free-form errors and dependency details are omitted. For remote access, restrict the listener and use a TLS reverse proxy that preserves `Host`. Browser clients must use the same origin. `WebUICORSAllowedOrigins` applies only to the public handler summary.

Operations routes accept a single `Authorization: Bearer <token>` header and an empty request body. Keep tokens out of URLs, page source, logs and browser storage.

## Trace one workflow

Pass `protoflow.ContextWithCorrelationID(ctx, requestID)` to the first service publish call. An explicit correlation ID in message metadata takes precedence. If neither source sets an ID, the standard correlation middleware assigns one on receipt.

`GET /api/events?correlation_id=req-57&limit=100` returns newest completions first. Both parameters are optional. The limit accepts 1–512 entries. The response includes `capacity`, `dlq_supported`, `dlq_topics`, `can_replay` and an `items` array. Only a replay credential on a supported transport returns `can_replay: true`.

| Field | Meaning |
| --- | --- |
| `id`, `at` | Process-local sequence as a string and UTC completion timestamp |
| `topic`, `handler` | Physical topic and handler name when available |
| `message_id`, `correlation_id` | Delivery identity and workflow identity |
| `kind` | `published`, `processed`, `failed`, `poisoned` or `replayed` |
| `duration_ms` | Elapsed time in milliseconds for this publication, handler chain or replay |

A successful publication means the transport accepted the call. A handler can still fail later. A synchronous transport can finish processing before the initial publish returns. Processing reflects the outer middleware result, so retries inside that chain appear as one completion. Fan-out records each actual destination separately.

Each process retains its latest 512 completions in memory. Restarting clears the trace. Query the replica that handled the request. The feed excludes payloads, arbitrary metadata and raw failures. Keep credentials and personal information out of names, topics and IDs. Identifiers longer than 256 bytes or outside visible ASCII are omitted.

## Recover a delivery

The native dead-letter queue belongs to the **event transport**. Using SQLite or PostgreSQL only as an application database does not enable replay. A successful poison-queue forward or CloudEvent `.dead` publication acknowledges the input and sends it to a separate topic. Those forwards appear as `poisoned` in the trace and follow their own consumer workflow.

1. Choose a topic listed in `dlq_topics`. Only inputs registered on the shared SQL subscriber are eligible. A custom subscriber does not grant access to data for the same topic in the default transport.
2. Read `GET /api/dlq?topic=orders.created&limit=25&offset=0`. The response has `topic`, `total` and `items`. Each row has a string `id`, `message_id`, `correlation_id`, `failed_at` and `retry_count`. Pages are newest first. Limits range from 1 to 100 and offsets from 0 to 1,000,000. Refresh after a replay because rows can move between pages.
3. Check the original failure in your trusted application logs. Fix the cause and confirm any external side effects are idempotent.
4. Send `POST /api/dlq/42/replay?topic=orders.created` with the selected queue row ID and no body. A 200 response such as `{"id":"42","topic":"orders.created","state":"replayed"}` confirms the atomic move back to the original queue. Follow the correlation ID to check the business outcome.

Authenticated replay requests emit an info-level `Dead-letter replay` record with `topic`, `queue_id` and `result`. Unknown topics and malformed identifiers are omitted from the values. Use your access proxy to attribute an action to an individual when multiple operators share a role.

Replay preserves the message ID, body, metadata and correlation. It resets the transport retry count. A failed transfer leaves the dead letter in place. If two operators select the same row, only one can move it. Retrying after a lost response may return 404. Refresh the queue and trace before acting again. There is no bulk replay, retarget or purge route.

| Status | What to check |
| --- | --- |
| 400 or 405 | Use the documented method, unique parameters and an empty body |
| 401 or 403 | Check the bearer token, its role and the same-origin browser policy |
| 404 | Operations may be disabled, the topic may be unavailable, or another operator moved the row |
| 409 | The original message ID is already active. Wait for it to finish and refresh |
| 501 | The event subscriber does not support native queue management |
| 503 | Check service readiness and the SQL transport before retrying |

Run `scripts/test-brokers.sh -run TestOperationsNativeDLQ ./internal/runtime` to exercise real SQLite and disposable PostgreSQL delivery, a failed replay, concurrent claims and a final acknowledgement.
