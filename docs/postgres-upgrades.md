# Upgrade a PostgreSQL service

Treat queues, dead letters, inbox results, subscriptions, timers, operator records, journal and business tables as **one recovery unit**. Deploy to a dedicated database and test a consistent restore in isolation. Keep remote recipients disconnected or pointed at a test account.

## Plan before traffic

1. Take a backup and record the old binary, schema, pending work, unsettled external calls and client retry horizon. Rehearse restoring the entire database before changing it.
2. Use `postgres.InspectSchema(ctx, db, "protoflow")` to list pending revisions. Zero denotes fresh or unversioned installations. A gap, changed checksum or newer revision fails inspection. The plan carries names and hashes, without SQL or credentials. Verify the target host and database separately.
3. Stop intake, drain workers and stop old replicas. Avoid mixing older queue writers, which bypass named subscriptions, and workers without the ownership fence. Budget for [table locks during ALTER TABLE](https://www.postgresql.org/docs/16/sql-altertable.html). Leave a rollback window before admitting new requests.
4. Use a short-lived schema owner to run `postgres.Migrate(ctx, db, "protoflow")`. Each step and its marker commit together under a transaction-scoped lock. The fixed schema name is the default. To include application changes use `postgres.MigrateTx(ctx, tx, schema)` in a READ COMMITTED writer transaction, aborting on any error. Apply `journal.SchemaSQL()` on the application's search path if using the command journal.
5. Check `postgres.VerifySchema(ctx, db, schema)` and run a writer probe with the service account. Verification checks migration history, permanent tables, selected column names and the unique keys used for identity. It does not compare every type, permission or constraint. Test reads, inserts, sequence access, updates and settlement in staging.
6. Set `Config.PostgresRequireSchema = true` with `PostgresTransactions: true` on serving replicas. Set `journal.Config.RequireSchema` too if applicable. These modes refuse missing schema and issue no startup DDL. Grant schema usage, the required table operations and sequence privileges. Keep the scaler on its own narrowly scoped read login. The native transport also accepts `postgres.Config.RequireSchema`.
7. Declare subscriptions, start workers, check readiness and allow traffic. Extend the schema by appending migrations. A binary rollback to an older schema version can be unsafe. Restore the complete backup or roll forward under your recovery plan. Reconcile accepted work since the snapshot before resuming.

Existing applications default to startup migration for compatibility. Concurrent initializers serialize and recheck the migration ledger. Run with context deadlines. [Upgrade tests](../transport/postgres/interruptions_test.go) preserve pending deliveries and retry results through a legacy upgrade. [Schema checks](../transport/postgres/schema_checks_test.go) reject missing uniqueness and missing tables.

## Review retention

Run `postgres.PreviewRetention(ctx, db, schema, before)` with an explicit cutoff and query deadline. It counts older HTTP and delivery identities, legacy records of unknown kind, pending and held work, dead letters, active and terminal workflows and operator audit rows. The query can scan large tables. Use an isolated copy for expensive analysis. It performs **zero deletions**.

Protect even old identities while requests, duplicate publications, restored backups, unresolved deliveries, charge retries or late replies can return. Deleting a terminal workflow can reopen a completed operation. A cutoff alone cannot prove safety. Review retention and minimization with the application owner. Expired sign-in sessions and rolling Live flow activity have separate bounded lifetimes.

## Prove recovery

Restore the database under a new name. Re-run the checks with the restored service account. Retry a request with its original key and input, verify the original result, change the payload to check the conflict, then start replacement workers. Compare the business total, IDs, delayed messages, held rows and dead letters against the original inventory. Reconcile external effects before permitting sends. A backup does not cover newer commits, and a database that loses acknowledged transactions can lose the deduplication records as well.
