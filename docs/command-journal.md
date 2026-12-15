# Accept a command once and process it in order

Use [journal](../journal) for a bounded state machine such as reserving one warehouse's inventory or reconciling one account. It keeps commands, idempotency records, decisions and the latest projection in the same SQL database. The relay uses a normal Protoflow JSON producer. The worker can run in another process with access to the same tables.

[Run the service test](../journal/service_test.go) for a complete application using the public API. The SQLite case uses a local channel. The PostgreSQL case uses a separate database transport pool.

```sh
go test -race -v ./journal
scripts/test-brokers.sh -shuffle=on -v ./journal
```

The second command starts disposable PostgreSQL and NATS containers. The [relay tests](../journal/relay_test.go) simulate lost deliveries, temporary publisher errors and a restart. The [concurrency tests](../journal/journal_test.go) exercise duplicate submissions and competing consumers.

## Follow a real warehouse order

With [Hatch](https://github.com/DrBlury/hatch) installed, generate the inventory scenario in an empty directory.

```sh
hatch init warehouse --scenario inventory
cd warehouse
hatch dev
```

In a second terminal in `warehouse`, run `hatch exercise --scope night-shift`. The client sends commands through APIWeaver and waits for each Protoflow decision. One reservation asks for more cables than the warehouse has. The entire reservation fails, so a later order can use the hubs. Read the resulting state and decisions with `hatch request /warehouses/night-shift` and `hatch request /warehouses/night-shift/history`. Restart the service and run `hatch exercise --check night-shift`. The second check only reads.

To exercise JetStream and PostgreSQL instead, start a fresh service with `hatch init depot --scenario inventory --profile backend --up`. Run the same exercise inside `depot` and stop its containers with `hatch down`. Check the generated `CASE.md` for the data model, limits and failure cases.

## Verify an exercise after restart

The ordinary `History`, `Lookup` and `Submit` results contain no payload, key or digest. For a trusted verification tool, `HistoryWithDigest(ctx, scope, after, limit)` adds `command_sha256` to each operation. It reads the stored JSON, so there is no database migration. Like `History`, pass the last sequence as `after`, starting at zero, with a page size between 1 and 100.

Compare the returned digest with `journal.CommandDigest(command)` for the typed input you expected. Object field order and whitespace do not matter. Array order and the exact numeric representation do. Hatch uses this check to catch an edited fixture, even if the new command would have produced the same rejection. A receipt and a final snapshot alone cannot establish that the submitted payload was the one you intended.

Restrict this endpoint to authorized readers. A digest lets someone test guesses about the original data. It cannot prove authenticity or protect against an attacker who can rewrite the journal.

## Wire a service

Choose the business entity that needs ordering. Two reservations for the same warehouse share a scope, while another warehouse can progress independently. Resolve permissions before using a scope from the URL.

```go
type Adjustment struct {
    Delta int64 `json:"delta"`
}
type Stock struct {
    Available int64 `json:"available"`
}

book, err := journal.Open[Adjustment, Stock](ctx, db, journal.Config{
    Dialect: journal.Postgres,
    Topic: "warehouse.adjustments",
    RetryAfter: 10 * time.Second,
})
if err != nil {
    return err
}
```

A new scope starts with zero state. Use typed integers for counts and money in minor units. A command that would change on a typed JSON round trip fails before entering the queue. Supply a file-backed SQLite database for development. Canceling a transaction can discard a private `:memory:` database along with its connection.

An outcome persists your changes. A rejection advances the sequence while discarding mutations. Returning an error rolls back both the projection and decision. A future delivery will retry the same head command.

```go
decide := func(s *Stock, c Adjustment) (journal.Decision, error) {
    if c.Delta == 0 || c.Delta < -s.Available || c.Delta > 1000000-s.Available {
        return journal.Decision{Rejection: "outside stock limits"}, nil
    }
    s.Available += c.Delta
    return journal.Decision{Outcome: "adjusted"}, nil
}

type Input = journal.Message[Adjustment]
err = protoflow.RegisterJSONHandler(svc, protoflow.JSONHandlerRegistration[*Input, *struct{}]{
    Name: "inventory", ConsumeQueue: "warehouse.adjustments",
    Handler: func(ctx context.Context, event protoflow.JSONMessageContext[*Input]) (
        []protoflow.JSONMessageOutput[*struct{}], error,
    ) {
        _, err := book.Consume(ctx, *event.Payload, decide)
        if errors.Is(err, journal.ErrMismatch) {
            return nil, protoflow.ErrUnprocessable
        }
        return nil, err
    },
})
if err != nil {
    return err
}
```

Register before starting your service. Run `book.Run(workerCtx, svc)` in a goroutine and join it on shutdown. It waits during disconnections reported by `Ready`, retries after transient failures and returns the context error after cancellation. Close the caller-owned database after the relay and worker stop.

## Connect APIWeaver

Validate the request and require a single `Idempotency-Key` header for the business attempt. The key must start with an ASCII letter or digit and use at most 128 letters, digits, periods, underscores, colons or hyphens. The same rules apply to correlation IDs. Scope identifiers allow up to 64 characters and exclude colons.

```go
ctx := protoflow.ContextWithCorrelationID(r.Context(), responder.RequestIDFromContext(r.Context()))
op, replay, err := book.Submit(ctx, warehouse, key, command)
```

| Result | HTTP contract |
| --- | --- |
| New operation | Return 202 after the SQL commit. Set `Location` to a local operation URL. The broker may still be offline. |
| Same scope, key and command | Return 200 with the saved operation. Send `Idempotency-Replayed: true` and `Hatch-Submission-ID` with the first request ID. Each HTTP attempt still has its own `X-Request-ID`. |
| `ErrConflict` | Return 409. Ask the client to check the original command before trying a new key. |
| Unknown commit outcome | Retry with the identical key and payload. The existing row wins if the original transaction committed. |
| `book.Lookup(ctx, id)` | A pending command returns 202. Applied and rejected decisions return 200. An unknown ID returns `sql.ErrNoRows`. |

A transport-level duplicate still carries the original command ID. The worker verifies the ID, scope, position and payload against the admission record. Repeated delivery of a committed decision returns that decision.

## Operate the queue

- Call `Snapshot` to compare accepted and processed counts. Call `History(ctx, scope, after, limit)` with the previous page's last sequence to inspect up to 100 operations. `attempts` counts leases, including a publisher that crashed before sending. Times are Unix milliseconds. Use sequence numbers for order.
- Watch for old pending commands and a rising attempt count. A worker returning an error indefinitely blocks only its own scope. Investigate invalid stored data and handler failures. Use `OnError` for relay failures. Keep request bodies and credentials out of logs.
- The relay reserves only the next command in each scope and releases SQL locks before publishing. Another relay can take over when a lease expires. Keep clocks synchronized and choose a lease longer than normal delivery and decision latency.
- The state transition is one SQL transaction. A callback can run again after a rollback. Keep it deterministic and free of network calls. An external email, transfer or deployment needs its own durable handoff and idempotent recipient. The existing `OutboxStore` middleware records outgoing handler messages separately.
- `Open` creates `protoflow_command_scopes` and `protoflow_commands`. Plan migrations, permissions, capacity, encryption and data retention before production use. Keys are hashed. Request data and decisions remain in SQL. Removing idempotency history changes replay behavior. No rows expire automatically.
- Treat the topic as a versioned namespace. Keep JSON names and meanings compatible across every writer and reader. Changed object field order is safe. Arrays retain order. For an incompatible command or projection, drain and migrate existing rows or use a new versioned topic. Test with saved data from the old version.

[Read the HTTP workflow](http-to-events.md) · [Service lifecycle](configuration/README.md#service-lifecycle) · [Contributing](../CONTRIBUTING.md)
