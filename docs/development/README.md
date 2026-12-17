# Development guide

## First run

Use Go 1.26 with the patch toolchain specified in [go.mod](../../go.mod), a C compiler and CGO enabled. Run the first command from the repository root to verify delivery and shutdown without installing a broker.

```sh
go run ./examples/simple
go test -race -count=1 ./examples/http .
go vet ./...
go mod tidy -diff
go build ./...
```

The standalone example prints `Receipt created for order-1042`. The HTTP test sends a real loopback request and checks the worker's request ID. For an interactive run, follow [HTTP requests to events](../http-to-events.md).

For local linting, use the same release as the [CI action](../../.github/actions/run-golangci-lint/action.yml). Put the Go binary directory on your `PATH`.

```sh
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.11.3
golangci-lint run --timeout=6m ./...
```

## Reproduce a failure

| Goal | Command |
| --- | --- |
| Full local suite with the race detector | `go test -count=1 -shuffle=on -race -timeout=4m ./...` |
| Repeat handler and middleware tests | `go test -race -count=10 ./internal/runtime ./internal/runtime/handlers` |
| Try a known shuffle order | `go test -race -shuffle=12345 -count=1 ./internal/runtime` |
| Inspect local coverage | `go test -coverprofile=coverage.out -covermode=atomic ./... && go tool cover -func=coverage.out` |
| Check built-in transports | `go test -race ./transport/...` |

If `go test` reports a shuffle seed, use it in place of `12345`. A passing package rerun helps narrow down the cause. Repeat the full failing command after the fix.

## Exercise PostgreSQL, NATS, JetStream and Moto

With Bash, OpenSSL and a local Docker daemon available, run the same [fixture script](../../scripts/test-brokers.sh) as CI. It uses random PostgreSQL credentials, ephemeral loopback ports, temporary storage and per-run container IDs. Cleanup targets only the containers it created.

```sh
scripts/test-brokers.sh
scripts/test-brokers.sh -count=3 -run 'TestNATSBrokers|TestSNSSQSDelivery|TestRequestToEventWorkflow|TestCloudEventForwarding|TestPoisonForwarding' . ./internal/runtime ./examples/proto
```

Docker fetches missing `postgres:16-alpine`, `nats:2.11-alpine` and `motoserver/moto:5.1.12` images by default. Set `PROTOFLOW_TEST_PULL=never` to use cached images exclusively. The script accepts extra `go test` arguments. Include the package paths when passing flags.

If you already operate disposable fixtures, set `PROTOFLOW_TEST_POSTGRES_URL`, `PROTOFLOW_TEST_NATS_URL` and `PROTOFLOW_TEST_MOTO_URL` in the environment and run `go test -race ./...` directly. PostgreSQL tests create queue tables. JetStream tests create and remove a uniquely named stream. The [SNS/SQS example](../configuration/README.md#try-an-order-on-moto) requires a disposable Moto endpoint on `http://127.0.0.1:PORT`. It leaves its topics and queues on the emulator until teardown. The ordinary local suite skips these integrations when their corresponding environment variables are absent. A local pass alone leaves those real brokers unverified.

## Optional Task shortcuts

Install [Task](https://taskfile.dev/installation/) and run `task --list` for the full [Taskfile](../../taskfile.yml).

| Command | Runs |
| --- | --- |
| `task lint` | Module consistency, vet and golangci-lint |
| `task test` | The shuffled race suite |
| `task test:brokers` | The race suite with isolated PostgreSQL, NATS and Moto fixtures |
| `task examples:simple` | One in-memory delivery |
| `task examples:http` | A loopback HTTP server and JSON worker |

Read [CONTRIBUTING.md](../../CONTRIBUTING.md) for the review checklist and [configuration](../configuration/README.md) for transport settings.
