# Describe and check an event contract

A producer and a consumer need to agree on the **topic, encoding and payload**. An AsyncAPI document describes that agreement. Protoflow delivers the messages. Contract generation, document hosting and application validation are separate steps.

| Need | Owner |
| --- | --- |
| Register a handler and check locally registered JSON or Protobuf decoders | [Protoflow](http-to-events.md#check-a-local-consumer-before-publishing) |
| Generate an AsyncAPI 3.0.0 document and check managed handlers and HTTP publishers | [Hatch event tooling](https://github.com/DrBlury/hatch/blob/v1.0.0/docs/EVENTS.md) |
| Serve a supplied document and provide a viewer | [APIWeaver `info`](https://github.com/DrBlury/apiweaver/blob/v1.0.0/info/README.md) |
| Validate business rules, test remote consumers, review compatibility and coordinate rollout | Your application and consuming teams |

## Check a local consumer in Go

Register the matching [handler](handlers/README.md) before publishing. For a service with a JSON input on `orders.created`, try this function with an order containing one string field.

```go
func submitOrder(ctx context.Context, svc *protoflow.Service, id string) error {
    return svc.PublishCheckedJSON(ctx, "orders.created",
        map[string]string{"id": id},
        protoflow.NewMetadata("origin", "api"))
}
```

[The publisher](../internal/runtime/publisher.go) serializes once, gives each matching local JSON and Protobuf decoder a copy, then publishes the original bytes if all checks pass. An incompatible decoder can return a `*protoflow.DecodeError` before contacting the transport. With no matching typed decoders this still publishes. Raw handlers, CloudEvents and other processes are outside this check. A missing required business value can decode successfully.

The Protoflow module has no `asyncapi` package. Your application or build tooling owns document generation and schema validation. If you maintain your own Go service, version a contract with its handlers. Check real serialized examples against the consumer, including an incompatible example and one with optional fields missing. Use [the publication tests](../internal/runtime/publish_checked_test.go) and [mixed-format workflow](../workflow_test.go) as starting points.

## Check a Hatch project

Run these commands in a generated project with the Hatch CLI. Inspect the contract first, then export it after the checks pass.

```sh
hatch events
hatch events --check
hatch contracts
hatch events --check --json > asyncapi.json
```

`hatch events --check` checks the managed document and generated code against the project. `hatch contracts` also checks declared HTTP-to-event links. Review any deliberate custom routing separately. For a project with an `orders.created` receive operation and a sample, run `hatch try orders.created --example`. This executes your Go handlers locally. Isolate real dependencies first, especially handlers that call another service. An in-memory run cannot prove delivery through a deployed broker.

## Publish the document alongside the API

With APIWeaver, supply the JSON to `info.WithAsyncAPIProvider` when mounting the info routes. Choose `info.WithOfflineAsyncAPI()` for its bundled viewer. At the default root the routes are `/info/asyncapi.json` and `/info/asyncapi.html`. Restrict access when the contract reveals internal names or examples.

For a generated API with probes and both documents enabled, rebuild the binary after changing its embedded contract. Run `hatch contracts --live` against the running service. Compare the served contract with the deployed consumers before switching producers. A viewer can show an example without sending any message.
