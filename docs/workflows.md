# Independent subscriptions, joins and deadlines

Use these features with [transactional PostgreSQL workers](transactional-workers.md). They share the queue database. A registered Protoflow worker must service the workflow clock for joins and timers. Keep the clock scope and subscription names stable across replicas and releases.

| What should happen | Use |
| --- | --- |
| Any one worker can handle each job | Several replicas on the same plain queue |
| Both billing and audit must see each paid order | A named subscription for each, with replicas competing within that name |
| Processing must wait for two replies or a deadline | A join with explicit input names |
| A reminder can move or repeat | A timer with a reviewed revision |
| Commands must execute in business order | The [per-scope command journal](command-journal.md) |

## Give each team a copy

Set these fields on `protoflow.ServiceDependencies` before constructing the service.

```go
deps.PostgresTransactions = true
deps.PostgresSubscriptions = map[string][]string{
    "orders.paid": {"audit", "billing"},
}
```

Publish one message to `orders.paid`. Register the audit handler with `ConsumeQueue: "orders.paid.pfsub.audit"` and the billing handler with `ConsumeQueue: "orders.paid.pfsub.billing"`. Use `protoflow.SubscriptionTopic(topic, name)` to validate and build each address. Declare the catalog before starting any producer. A publish-only API replica can register the same handlers with `PublishOnly: true`.

A committed publish creates both rows or neither. Each gets its own stable ID derived from the source topic, name and original UUID. Metadata preserves `pf_source_topic`, `pf_source_id` and `pf_subscription`. Use the physical queue for permissions, autoscaling, dead letters, holds and replay. A paused or failed billing handler does not stop the audit queue. No FIFO completion guarantee applies. Give separate workloads their own resource limits to avoid starving a sibling.

**Cutover.** Drain existing plain consumers and resolve their dead letters before declaring subscriptions. Replace old writers first, while traffic is stopped. A declaration requires an empty plain queue and dead-letter list. The persistent catalog is additive. Later subscribers receive only new publications. Removing a process or a declaration from code leaves its subscription active, so future messages build up. There is no automatic retirement or catch-up from history. Review catalog changes with the database owner. Do not mix plain consumers with subscriptions or publish directly to a physical queue.

Use up to 64 names per source. A name starts with a lowercase ASCII letter and contains up to 63 lowercase letters, digits, underscores or hyphens. Reserve `pfsub` as a segment and `pf.clock.` for the scheduler. Limit the combined address to 255 bytes. See [independent progress](../internal/runtime/named_subscriptions_test.go) and [concurrent catalog and rollback tests](../transport/postgres/subscriptions_test.go).

## Wait for an order decision

Call `flow, err := svc.RegisterWorkflows("escrow")` once before starting the service. Check the error. This registers `pf.clock.escrow`. Include that input when scaling on due messages. Configure the same scope on API and worker replicas. A worker must eventually run to emit a scheduled result. Keep downstream handlers registered for both outcomes.

Create the join before dispatching its requests. Here `ctx` comes from a transactional handler or the callback you pass to `PostgresRequest` after authenticating the caller. The join, marker and two requests commit together. Use a stable tenant-scoped operation ID and absolute deadline.

```go
_, err := flow.StartJoin(ctx, protoflow.JoinPlan{
    ID: orderID, Inputs: []string{"stock", "billing"},
    Deadline: deadline, OnComplete: "order.ready", OnExpire: "order.expired",
})
if err != nil {
    return err
}
for _, topic := range []string{"stock.check", "billing.check"} {
    if err := svc.PublishJSON(ctx, topic, order, nil); err != nil {
        return err
    }
}
return nil
```

Each result handler records its own part, for example `_, err := flow.Arrive(ctx, orderID, "stock", replyJSON)`. Return errors to the transaction. An identical reply is harmless. A different value for the same part returns `protoflow.ErrWorkflowConflict`. Equality ignores JSON whitespace and preserves object member order, number spelling and string escapes. A join accepts 2–64 distinct input names, each using the subscription name syntax, and up to 64 KiB of UTF-8 JSON per part. Plan for the combined payload size.

A complete set produces a `protoflow.JoinResult` with state `completed`. An incomplete set at the deadline produces `expired` with received values and sorted missing names. A [row lock](https://www.postgresql.org/docs/16/explicit-locking.html#LOCKING-ROWS) serializes the final reply and expiry. The decision checks [database time](https://www.postgresql.org/docs/16/functions-datetime.html#FUNCTIONS-DATETIME-CURRENT) after acquiring that lock. A reply arriving at or after the deadline can trigger expiry itself. A clock firing after completion is harmless. A later reply cannot reverse a terminal decision. Completion only means every part arrived. Define business approval and compensation in the result handlers.

## Move or cancel a reminder

```go
s, err := flow.Schedule(ctx, protoflow.Timer{
    ID: "report:warehouse-7", Topic: "reports.generate",
    Payload: []byte(`{"warehouse":7}`), DueAt: first, Every: time.Hour,
})
if err != nil {
    return err
}
s, err = flow.Reschedule(ctx, s.ID, s.Revision, replacement, 2*time.Hour)
if err != nil {
    return err
}
_, err = flow.Cancel(ctx, s.ID, s.Revision)
return err
```

Use `Every: 0` for one firing. Repeating intervals range from one second to 366 days at [microsecond precision](https://www.postgresql.org/docs/16/datatype-datetime.html). Use absolute dates from 1970 through 2199. Payloads up to 1 MiB are sent as supplied. Each firing includes `pf_workflow_scope`, `pf_workflow_id`, `pf_workflow_tick` and `pf_workflow_due` metadata. Fixed-rate scheduling emits once for missed periods and advances to the next future boundary. There is no timezone calendar or cron interpretation.

Call `flow.Status(ctx, id)` to inspect the revision. `Cancel` and `Reschedule` require the current active revision. If another action won, handle `protoflow.ErrWorkflowStale` by refreshing. A cancelled timer cannot retract a published message. A join deadline can move with the interval set to zero. Schedule changes race a due firing under the same lock. A rescheduled or cancelled marker already held or dead-lettered can still appear in operations. Replaying a superseded marker cannot fire it.

## Operate and recover

- Keep IDs unique within a scope. Use 1–160 ASCII letters, digits, dots, colons, underscores or hyphens, beginning with a letter or digit. Reusing an ID with its original definition returns its current state. Changed definitions conflict. Retain the terminal row to protect against retries.
- A delayed queue entry wakes a worker. Completion, output publication, clock progress and the duplicate check commit together. A lost acknowledgement permits a redelivery. Normal queue recovery applies if a handler repeatedly fails or a worker repeatedly dies. Include the clock in [monitoring and recovery grants](interrupted-deliveries.md).
- Calls outside a transactional context use their own transaction. To include a business decision, pass the original callback context and return every error. Keep external effects behind idempotent handlers. A repeated standalone `StartJoin` does not deduplicate separate dispatch calls.
- Reproduce the [duplicate and rollback tests](../transport/postgres/workflow_test.go) and [process-kill deadline test](../internal/runtime/workflow_test.go) with `scripts/test-brokers.sh -run 'Test(Workflow|PostgresDeadline|IndependentSubscriber)' ./transport/postgres ./internal/runtime`.
