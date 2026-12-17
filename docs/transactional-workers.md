# Replace a worker without applying an order twice

Choose this mode when replicas consume from **one PostgreSQL queue** and all irreversible changes for a delivery fit in **one transaction on that database**. A replacement needs the database connection and the same topic names. Its filesystem can be empty.

For an email, card charge, webhook, object upload or write to another database, queue an intent on a separate topic. Give the receiver a stable business ID and reconcile its outcome. SQL rollback cannot undo a remote call.

## What survives a crash

| Where the worker stops | What PostgreSQL has | What another worker does |
| --- | --- | --- |
| Before the handler writes anything | Leased input | Claims it when the lease expires |
| After a balance change, before commit | Uncommitted transaction, leased input | PostgreSQL rolls back when it detects the lost connection. The next attempt can apply the change |
| After writing the first of two outputs, before the second succeeds | Both outputs and the balance are in one transaction | A failure rolls back the whole group |
| After commit, before acknowledgement | Inbox entry, balance and every queued output, plus the old input | Recognizes the delivery, skips the callback and acknowledges it |
| After acknowledgement | Committed effect and any unconsumed output | Continues with the next delivery |

Delivery is **at least once**. For a retained topic and message UUID, at most one callback can commit through this inbox. A callback can start more than once. Two independently generated UUIDs represent different deliveries, even when their JSON is identical. A caller that retries a submission needs its own stable key.

## Register a worker

Give each service or trust boundary a separate database. Use the same DB and queue schema on every replica. Bring your own TLS-verified connection string. Import `github.com/drblury/protoflow` and `github.com/drblury/protoflow/transport/postgres`. Existing services keep their previous behavior until you enable this option.

```go
cfg := &protoflow.Config{
    PubSubSystem:  "postgres",
    PostgresURL:   os.Getenv("POSTGRES_URL"),
    SQLMaxDeliver: 4,
}
svc, err := protoflow.TryNewService(cfg, protoflow.NewSlogServiceLogger(slog.Default()), ctx,
    protoflow.ServiceDependencies{
        PostgresTransactions: true,
        Instance:             os.Getenv("POD_NAME"),
    })
if err != nil {
    return err
}
defer svc.Stop()
```

Assume a migration has created `account_totals(account_id text primary key, cents bigint not null)`. Register this handler before `svc.Start(ctx)`. The additive update makes duplicate booking visible.

```go
type Credit struct {
    Account string `json:"account"`
    Cents   int64  `json:"cents"`
}

err = protoflow.RegisterJSONRoutes(svc, protoflow.Routes{
    Inputs:  []string{"credits.web", "credits.store"},
    Outputs: []string{"credits.audit", "credits.applied"},
}, protoflow.JSONHandlerRegistration[*Credit, *Credit]{
    Name: "credit",
    Handler: func(ctx context.Context, event protoflow.JSONMessageContext[*Credit]) ([]protoflow.JSONMessageOutput[*Credit], error) {
        c := event.Payload
        if c == nil || c.Account == "" || c.Cents <= 0 {
            return nil, protoflow.ErrUnprocessable
        }
        tx, ok := postgres.Tx(ctx)
        if !ok {
            return nil, errors.New("credit requires PostgreSQL transactions")
        }
        _, err := tx.ExecContext(ctx,
            "INSERT INTO account_totals(account_id,cents) VALUES($1,$2) "+
                "ON CONFLICT(account_id) DO UPDATE SET cents=account_totals.cents+excluded.cents",
            c.Account, c.Cents)
        if err != nil {
            return nil, err
        }
        return []protoflow.JSONMessageOutput[*Credit]{{Message: c}}, nil
    },
})
if err != nil {
    return err
}
return svc.Start(ctx)
```

Use the callback's `ctx`, including on explicit `svc.PublishJSON(ctx, ...)` calls. Return every write or publish error. A new `sql.DB` connection or a new context bypasses the transaction. Finish all writes before returning. Do not retain the executor or launch background work from the callback. Raw handlers report success or failure by returning. Calling `Ack` or `Nack` on the isolated input rejects the attempt.

If a durable command row already owns the claim, `svc.PostgresTransaction(ctx, fn)` can lock that row, update it and publish in the same commit. The callback must enforce its own uniqueness. For ordered changes, use the [transactional command journal](command-journal.md#run-replaceable-workers), which implements this protocol. For HTTP submissions use `PostgresRequest` so retries can retrieve a recorded response.

### How the outbox works

`protoflow.inbox` stores one hashed identity, an input hash and an optional result. PostgreSQL serializes concurrent inserts on the identity. The winner executes the handler. A conflicting retry waits, then returns the committed result or runs after rollback. Different bytes under a committed key return `postgres.ErrConflict`. Delivery identity uses the physical topic and transport UUID, independent of pod and handler names. The delivery fingerprint covers the payload. Keep business inputs in that payload.

The **outbox is the queue**. Protoflow writes returned messages directly into `protoflow.messages` in the transaction, including all routed outputs. Consumers on those topics are the delivery workers. A second publisher or a scan of a log table is unnecessary. A topic without a consumer retains pending rows. There is no automatic forwarding to another broker.

## Retry an external action

A payment or a webhook can commit at the recipient while your worker is still waiting for its reply. Put each action on a dedicated output topic in the original SQL transaction. Give that topic a separate consumer. A remote outage can then delay the action without rolling back unrelated local work.

In that consumer, derive a stable provider key from the **incoming delivery**. The provider must store the key with its effect, reject changed input, and keep it long enough for recovery and manual replay. Confirm its documented key length and character limits. Protoflow produces 68 ASCII characters. If the recipient cannot deduplicate, use a unique business reference plus reconciliation or human review before retrying an ambiguous result.

```go
key, err := postgres.DeliveryKey(ctx, "shipping/merchant-27/reserve")
if err != nil {
    return err
}
req.Header.Set("Idempotency-Key", key)
```

Construct the request from the original durable payload. Use a configured HTTPS destination, short deadlines and a client that rejects redirects. Return errors for failed or ambiguous attempts. Do not include an attempt count, new timestamps or random fields in the request. Repeating the same topic, UUID and action yields the same key across process death, queue retries and native SQL replay. Use distinct action names for distinct calls. For a batch, include the stable item identity.

This helper requires a transactional consumer. It returns an error during an HTTP admission, outside a handler or with a blank action. A new message UUID produces a different key, even with the same correlation ID. For deduplication across *new* submissions use a stable domain operation ID. The [compatibility test](../transport/postgres/work_test.go) pins the key format across upgrades. The key provides no authentication. Keep the provider credential separate.

## Make client retries safe

Run a copy of the same service with `PublishOnly: true` for HTTP ingress. Register the same handlers to keep input checks and queue visibility. This copy takes no work. Keep at least one API replica when scaling workers to zero.

After authenticating and validating the request, use `svc.PostgresRequest(ctx, scope, key, fingerprint, callback)`. Scope by service, tenant, caller and operation as appropriate. Reject missing or ambiguous keys. Fingerprint all significant inputs including path, body and preconditions. On a timeout retry the same key and identical input.

```go
result, replayed, err := svc.PostgresRequest(ctx, scope, key, body,
    func(txCtx context.Context) ([]byte, error) {
        if err := svc.PublishCheckedJSON(txCtx, "credits.web", credit, nil); err != nil {
            return nil, err
        }
        return []byte(submissionID), nil
    })
```

Return `409` for `postgres.ErrConflict`. Return the original successful result on a replay. Use a new request ID for each HTTP attempt and keep the original submission ID for tracing. Results are stored as bytes. Never put credentials or unbounded response streams there. Protect backups and [review retention](postgres-upgrades.md#review-retention) before deleting any identity that a retry could still use.

## A frozen worker can still hold locks

Lease expiry permits a different worker to claim the input. It cannot release locks held by an old database session. For instance, a paused node can leave a transaction open between incrementing stock and committing the receipt. Another worker could block on the inbox entry or even on startup schema checks.

An inbox sets two [PostgreSQL limits](https://www.postgresql.org/docs/16/runtime-config-client.html) for the duration of a transaction. These clocks run on the database even while the worker is frozen.

| Setting | Default | What it bounds |
| --- | --- | --- |
| `Config.PostgresTimeouts.Statement` | 15 seconds | One SQL statement, including a wait for a lock. A timeout aborts the statement. Return the error so the attempt rolls back. |
| `Config.PostgresTimeouts.Idle` | 15 seconds | Waiting for the next command in an open transaction. PostgreSQL disconnects a client that stays idle too long, releasing the transaction. |

The limits cover `PostgresRequest`, `PostgresTransaction` and transactional consumers. Zero selects the default. Use a whole number of milliseconds from 1 ms through 24 hours. An existing stricter server setting wins. The [transaction-local settings](https://www.postgresql.org/docs/16/functions-admin.html#FUNCTIONS-ADMIN-SET) do not change another user of the connection. For a command journal set `journal.Config.PostgresTimeouts` too. That controls the separate admission transaction.

For example, to allow a longer SQL statement while retaining the default idle period, set `cfg.PostgresTimeouts.Statement = 25 * time.Second` before constructing the service. Start with the defaults and measure before raising them. For the native transport use `OpenInboxWithTimeouts(ctx, postgres.TransactionTimeouts{Statement: 25 * time.Second})`. Existing non-transactional consumers do not acquire these limits.

These bounds provide no deadline for a series of short statements, time spent waiting for a connection, or application code. Apply context deadlines, keep external timeouts below the idle limit and split long tasks into durable steps. A remote server can still complete a timed-out request. Reuse its delivery key. Monitor long transactions and blocking sessions during deployments. A database outage can delay recovery regardless of these limits.

## Operate replicas

- **Write readiness.** Use `svc.PostgresWritable(ctx)` with a short deadline to check lifecycle and the actual queue pool. `svc.Ready(ctx)` alone is a local check. Use `postgres.CheckWritable(ctx, db)` for a separate application pool. Never gate liveness on these probes. Transactions check their own connection before entering the callback. A server in recovery or a session with a read-only default cannot admit new work through these transactions. This matters because [lib/pq can explicitly request read-write mode](https://github.com/lib/pq/blob/v1.10.9/conn_go18.go#L58-L82) regardless of the [session default](https://www.postgresql.org/docs/current/runtime-config-client.html). Probes cannot prove grants, storage capacity, replication safety or future commit success. Retry uncertain outcomes with the same identity.
- **Intake and shutdown.** Stop admission, drain HTTP, then call `svc.Drain(deadlineCtx)` while `StartContext` still has a live independent context. Cancel that context afterwards and wait for `StartContext` to return, even on timeout. A hard kill skips drain. The PostgreSQL lease defaults to 30 seconds. A new owner takes over after expiry and the old owner cannot acknowledge that claim.
- **Concurrency.** Workers on a topic compete for rows. Use [named subscriptions](workflows.md) or distinct topics for independent subscribers. No FIFO completion or priority is guaranteed. Use the [command journal](command-journal.md) for per-scope ordering. Keep transactions short, apply dependency deadlines and budget for connection pools across all replicas. The native pool defaults to ten connections. Eight slots can execute inbox transactions concurrently at this setting. Tune `Config.PostgresMaxOpenConns` per replica (3–1,024, or zero for the default). Two pool connections are kept outside the transaction slot limit for claims, lease renewal and settlement. Include your application's other SQL pools, temporary rollout pods, autoscaler and administrative reserve in the connection budget.
- **Failure policy.** Leave `PoisonQueue` empty. Transactional handlers reject a separate `OutboxStore` or custom per-handler transport. Handler errors roll back, including `protoflow.ErrSkip` and `protoflow.ErrRetryAfter`. The default middleware can retry locally before the transport records a failed delivery. Native SQL delivery limits and the SQL dead-letter queue replace CloudEvents forwarding in this mode. Middleware surrounds the transaction. Keep business writes in the handler. Middleware cannot revise outputs after commit.
- **Repeated process loss.** A lease takeover can resume an attempt without increasing its recorded failure count. For example, if a worker dies on the last allowed attempt before committing or recording another failure, another worker can take over at that count. Alert on worker restarts and the age of unsettled work. A handler that repeatedly crashes the process can keep one message pending indefinitely. Monitor [interruptions and reviewed holds](interrupted-deliveries.md) and consider an explicit threshold once you have a recovery operator.
- **Live flow.** Configure [operator access](operations-access.md) on replicas serving the dashboard. Use `OperationsHistory: true` for workers that only record activity. PostgreSQL retains a rolling window of roughly 65,536 metadata entries. SQL success records commit with work. Failed-attempt and manual replay observations are best effort. A page contains up to 512 matches. Set a non-sensitive `Instance` label to identify the pod. Public counters remain per process.
- **Database lifecycle.** Automatic migrations need schema and table privileges. [Pre-apply migrations](postgres-upgrades.md) with a dedicated role to run serving pods without DDL. Keep inbox entries for at least your maximum redelivery, replay, restore and client retry horizon. Removing them permits a later retry to apply again. No automatic inbox deletion is enabled. Clean up completed work only under a reviewed retention plan. Monitor pending age, dead letters, storage, connection saturation and backups. Losing or restoring PostgreSQL can lose work. Recover the queue, inbox and application tables together.
- **Rolling upgrades.** Drain all old consumers and stop old publishers before switching to this mode. Old workers can bypass the inbox. Resolve historical duplicate IDs and pending external side effects first. Keep identity rules stable across deployments.

## Prove the crash boundaries

From the Protoflow checkout with Go and Docker available, run

```sh
scripts/test-brokers.sh -v -run 'Test(PostgresWorkerDeath|PostgresDrain|Transactional|Inbox|PostgresLease)' ./internal/runtime ./transport/postgres
```

[The worker test](../internal/runtime/transactional_test.go) launches a child process twice. It blocks at a known point, checks the visible balance and leased input, kills the child, then starts two competing consumers. It checks a single 700-cent increment and one row on each of two output queues. [A stalled client test](../transport/postgres/timeouts_test.go) lets a second worker commit before the first callback returns, then verifies that the old client cannot commit its queued output. [The transaction tests](../transport/postgres/work_test.go) race client retries and force a late fan-out error. Neither test assumes graceful termination.
