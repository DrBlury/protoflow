# Contributing to Protoflow

Start with a user-visible behavior. A useful bug report gives the transport, Go version, handler shape, expected delivery and actual result. A small failing Go test is ideal. Replace credentials, customer payloads and private broker addresses with disposable data before attaching logs.

## Get a clean baseline

Use the Go toolchain declared in [go.mod](go.mod). Enable CGO and install a C compiler for SQLite and race detection. From the repository root, run these checks.

```sh
go run ./examples/simple
go test -count=1 -shuffle=on -race -timeout=4m ./...
go vet ./...
go mod tidy -diff
go build ./...
golangci-lint run --timeout=6m ./...
```

The [feature list](docs/FEATURES.md) links behavior to tests. The [roadmap](ROADMAP.md) lists open work and proposed acceptance checks. The [development guide](docs/development/README.md) covers the linter version, optional Task shortcuts and the Docker integration suite. Keep changes on a focused branch. If you have another checkout in the middle of a merge or rebase, work in a separate clean checkout.

## Choose the right layer

| Change | Where it belongs | Evidence to include |
| --- | --- | --- |
| Public method or option | [libapi.go](libapi.go) and [internal/runtime](internal/runtime) | Test it from `package protoflow_test` using only public symbols |
| Payload, metadata or validation | [handlers](internal/runtime/handlers) and [CloudEvents](internal/runtime/cloudevents) | A round trip plus malformed input, explicit overrides and a caller-owned metadata map |
| Transport or delivery | [transport](transport) and [runtime bindings](internal/runtime/transport) | Successful delivery, unavailable broker, cancellation, retry and shutdown |
| Lifecycle, middleware or hooks | [runtime](internal/runtime) | Startup failure, concurrent stop, handler error, cleanup and a race run |
| Durable admission and delivery | [Command journal](docs/command-journal.md) and [public tests](journal) | Duplicate and conflicting keys, a rollback, restart after a lost delivery and unchanged typed JSON on both databases |
| PostgreSQL migrations, timers or subscriptions | [Queue schema](docs/postgres-upgrades.md) and [workflows](docs/workflows.md) | Upgrade a restored copy, restart during a handoff, compare business totals and inspect delayed, held and dead-letter rows |
| Operator access or recovery | [Operator policy](docs/operations-access.md) and [console](docs/operations.md) | Test read-only access, topic isolation, stale revisions, competing actions and a lost response |
| A cross-project workflow | [HTTP example](examples/http) and [workflow test](workflow_test.go) | Follow the HTTP request ID through the final consumer on a durable queue |

When changing JSON or ProtoJSON decoding, run both delivery and [checked publication tests](internal/runtime/publish_checked_test.go). A malformed local request must reach neither the broker nor the handler. Keep the encoded bytes, caller metadata and correlation ID identical on success. Exercise both branches of a multi-topic registration and a topic without a local consumer.

Keep existing interfaces implementable by downstream applications. A separate narrow interface such as `JSONProducer` lets existing `Producer` implementations keep compiling. Avoid introducing a framework dependency into the core library for convenience in a single example.

## Review a delivery change

1. **Register before startup.** Surface configuration errors, duplicate names, missing transport dependencies and partial subscription failures. Dispose of unused services. A failed startup must wake callers waiting for readiness.
2. **Own the lifecycle.** Wait for `WaitReady` before the first local publish. Use deadlines, channel synchronization and bounded shutdown in tests. Collect `Start`'s result after requesting shutdown. Close each owned resource once.
3. **Preserve identity.** Keep the business key, CloudEvent ID, delivery UUID and request correlation ID distinct. Forward before acknowledging. Test the failure path when the target is down. Check a database transport because an existing delivery can still hold its UUID.
4. **Assume duplicates.** A crash between a successful publish and an acknowledgement can redeliver the input. Make side effects idempotent and avoid sending the same event both directly and as a handler output.
5. **Protect payloads.** Keep tokens, cookies, connection strings and full request bodies out of logs, fixtures, error text and forwarded headers. Limit metric labels to stable handler names and topics. Use an allowlist for outgoing metadata.
6. **Keep tests isolated.** Use temporary directories, ephemeral loopback ports and unique topics. Never target a shared database or remove a stream you did not create. Run `scripts/test-brokers.sh` for changes that affect delivery, subscriptions or acknowledgment. For connection-aware transports, verify independent publisher and subscriber loss, temporary reconnection and permanent shutdown. A readiness check must not block or open a second connection.

### Check a journal consumer

Use the [warehouse exercise](docs/command-journal.md#follow-a-real-warehouse-order) after changes to ordering, relay timing or retry handling. In the generated module, run `go work init . /absolute/path/to/protoflow` before `hatch dev` to use your checkout. The command should run in a new directory without an existing workspace. Keep that file local.

In a test, let two clients compete for a last unit. Expect one reservation and one rejection, then retry both keys after a restart. Confirm the same operation IDs, a continuous per-scope history and exactly one unit on hold. Separate expected rejections from unavailable dependencies or a corrupt projection. The latter must stop the decision so a retry can succeed after repair.

## Verify the operator console

Test the first visit without knowing a request ID. Open **Live flow**, select a recent request by keyboard and compare its ID to the timeline. Check the empty service, a missing ID and a case with multiple deliveries. Clear the filters, lock the console and check that all protected rows and shortcuts disappear. Keep public instructions free of credentials.

The [dashboard](dashboard) is embedded in Go and has no external assets at runtime. Start [the parcel example](examples/operations) manually or run the browser tests from a clean checkout with Node 22+, Go and a C compiler.

On macOS, keep the login user’s normal `HOME` and check `/usr/bin/security default-keychain -d user` in the launch environment before running WebKit. If it is unavailable or the browser needs an isolated home, omit `webkit` from both browser lists and report the missing coverage. Leave the keychain untouched.

```sh
cd tests/dashboard
npm ci --ignore-scripts
npx playwright install chromium firefox webkit
PROTOFLOW_BROWSERS=chromium,firefox,webkit npm test
```

Each parcel run uses a new private SQLite queue, a fresh browser context and separate operator and read credentials. It verifies the dashboard, rejection of a wrong token, read-only lookup, a queue export, navigation from a failed trace, cancellation, a stale review, a real replay and an exported trace without message bodies. The timestamps and message IDs come from that run. Use `PROTOFLOW_CAPTURES` for optional Chromium captures. The [separate OIDC browser test](docs/operations-access.md#reproduce-the-checks) uses a local TLS issuer and a fresh PostgreSQL schema per engine. From the repository root, run it with Docker after installing the browser dependencies.

```sh
PROTOFLOW_TEST_OPERATOR_BROWSERS=chromium,firefox,webkit \
  scripts/test-brokers.sh -v -run '^TestOIDCOperatorBrowser$' ./internal/runtime
```

For links from other tools, check the locked and unavailable views before trying a read token. Exercise a short public ID, an invalid fragment and a second navigation. Verify that lock and reload forget the selection and that no replay request is made. Use [the parcel browser test](tests/dashboard/dashboard.test.js).

For changes to queue management, test with two subscribers that share a database and an unrelated topic. Compare the summary and page counts before and after a replay. Exercise exact filters beyond the first page, full decimal IDs above the JavaScript integer boundary, a replaced message on the same row, a stale claim, a rollback, concurrent reviewers and an operation that outlives the original lease. A client given a stale revision must never retry without it. The [operator guide](docs/operations.md#slow-workers-and-restarts) includes the SQL test commands and upgrade sequence.

For PostgreSQL transaction or shutdown changes run the [process-kill tests](docs/transactional-workers.md#prove-the-crash-boundaries). Check the visible value on both sides of commit and the active input lease before terminating the child. Keep fault injection in tests only. A unique receipt row alone cannot prove that a balance changed once.

Before changing [multi-topic delivery](docs/handlers/routing.md), test every format with both in-process and SQL transports. Confirm a failure on one branch cannot silently drop another. Preserve the stable route identifier across retries, keep the correlation ID, and exercise an idempotent receiver.

## Submit a change

Describe the behavior before and after the patch, any migration needed and the exact checks you ran. Distinguish skipped providers from passing integration tests. Update the public example, documentation and tests in the same change. For public Go changes, compare exported symbols against the previous tag and compile a downstream module. Check configuration and stored data separately using the [upgrade guide](docs/UPGRADING.md). For integration work, include the resolved Protoflow revision and the matching Hatch or APIWeaver revision.

The [service workflow](.github/workflows/ci.yml) runs on pull requests into `main`, pushes to `main` and manual dispatch. Run it on the feature branch before promotion. Coverage and SBOM uploads run only on a push to `main`. Keep pull requests free of local `replace` directives, generated databases and live credentials.
