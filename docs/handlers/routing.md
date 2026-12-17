# Fan-in and fan-out

Use `protoflow.Routes` when several topics carry the same kind of input, or when several consumers need an independent copy of the result. A web order can trigger the stock and audit workflows even if the shop has never sent an order.

```text
orders.web   ─┐             ┌─ stock.reserve
              ├─ normalize ─┤
orders.shop  ─┘             └─ audit.orders
```

Register routes before starting the service. Put the topics in `Inputs` and `Outputs` and leave the registration's `ConsumeQueue`, `PublishQueue` or `EventType` empty. Each delivery invokes the same handler independently. The handler may run concurrently, and the router does not buffer requests to join them by time or ID.

## JSON

```go
type Order struct {
    ID string `json:"id"`
}

func registerOrders(svc *protoflow.Service) error {
    return protoflow.RegisterJSONRoutes(svc, protoflow.Routes{
        Inputs:  []string{"orders.web", "orders.shop"},
        Outputs: []string{"stock.reserve", "audit.orders"},
    }, protoflow.JSONHandlerRegistration[*Order, *Order]{
        Name: "normalize",
        Handler: func(ctx context.Context, in protoflow.JSONMessageContext[*Order]) ([]protoflow.JSONMessageOutput[*Order], error) {
            if in.Payload.ID == "" {
                return nil, protoflow.ErrUnprocessable
            }
            return []protoflow.JSONMessageOutput[*Order]{
                {Message: in.Payload, Metadata: protoflow.NewMetadata("origin", protoflow.InputTopic(ctx))},
            }, nil
        },
    })
}
```

Read the current subscription with `protoflow.InputTopic(ctx)`. If a batch returns two results to two outputs, Protoflow submits both results to each destination in the order returned. Consumer completion order depends on the transport and worker concurrency. Return `nil, nil` for a filtered message. Omit `Outputs` for a terminal consumer and return no messages.

With [PostgreSQL transactions](../transactional-workers.md), outputs are inserted in the same transaction as the input's completion. A failed destination rolls back every branch. Consumers still run independently and may finish in a different order.

## Protobuf

Reuse your generated types and the usual registration options. This example uses `google.golang.org/protobuf/types/known/wrapperspb`. Each input gets the same protobuf prototype. With a configured validator and `ValidateOutgoing: true`, the handler validates output messages before routing.

```go
func registerLabels(svc *protoflow.Service) error {
    return protoflow.RegisterProtoRoutes(svc, protoflow.Routes{
        Inputs:  []string{"labels.imported", "labels.edited"},
        Outputs: []string{"labels.search", "labels.archive"},
    }, protoflow.ProtoHandlerRegistration[*wrapperspb.StringValue]{
        Name: "index", ValidateOutgoing: true,
        Handler: func(_ context.Context, in protoflow.ProtoMessageContext[*wrapperspb.StringValue]) ([]protoflow.ProtoMessageOutput, error) {
            return []protoflow.ProtoMessageOutput{{Message: in.Payload}}, nil
        },
    })
}
```

## Raw Watermill messages

Each destination owns its bytes, metadata and acknowledgement state. The router assigns new transport UUIDs. Import `github.com/ThreeDotsLabs/watermill/message` for the raw type.

```go
func registerFiles(svc *protoflow.Service) error {
    return protoflow.RegisterMessageRoutes(svc, protoflow.Routes{
        Inputs:  []string{"files.in"},
        Outputs: []string{"files.checksum", "files.backup"},
    }, protoflow.MessageHandlerRegistration{
        Name: "replicate",
        Handler: func(in *message.Message) ([]*message.Message, error) {
            return []*message.Message{in.Copy()}, nil
        },
    })
}
```

## CloudEvents

Each input names an event type. A successful handler forwards the data, source, subject, schema, content type and tracing to a new CloudEvent per output type. Every copy has a fresh event ID. Attempts, delays, dead-letter flags and unrelated extensions stay on the original. Outside transactional PostgreSQL, returning `protoflow.ErrSkip` suppresses forwarding. The following example uses that behavior.

```go
func registerAlerts(svc *protoflow.Service) error {
    return protoflow.RegisterCloudEventsRoutes(svc, protoflow.Routes{
        Inputs:  []string{"system.warning", "system.critical"},
        Outputs: []string{"incident.open", "timeline.append"},
    }, protoflow.CloudEventsHandlerRegistration{
        Name: "notify",
        Handler: func(_ context.Context, event protoflow.Event) error {
            if event.Subject == nil {
                return protoflow.ErrSkip
            }
            return nil
        },
    })
}
```

In [transactional PostgreSQL](../transactional-workers.md), `ErrSkip` triggers rollback like every other non-nil error. For conditional forwarding or destination-specific payloads, use a terminal `RegisterCloudEventsHandler`. Return `nil` to consume without forwarding. To forward, call `svc.PublishEvent` with the handler context and return any publication error.

## Retries and observability

- **Partial success is possible outside transactional PostgreSQL.** Protoflow calls the publisher once per destination in declaration order. The first failed publish stops later destinations and the router nacks the input. Whether and when it returns depends on the transport. A publish that returned an error may already have reached the broker. Plan for duplicate delivery, including on branches that succeeded.
- **Deduplicate side effects.** Read `protoflow.MetadataKeyRouteID` from message metadata or the forwarded CloudEvent extension. The key stays stable across retries with the same input identity, handler name, input topic, output topic and result position. The initial identity uses the transport UUID for JSON, Protobuf and raw messages, and the source and event ID for CloudEvents. Routed inputs carry their previous key into the calculation. Keep result order deterministic and store each processed key in the same transaction as the business change. Use a domain key for distinct submissions of the same business action. Authenticate producers before trusting their metadata.
- **Keep middleware context.** A configured outbox sees one message per result and destination before ordinary publication. A separate outbox is incompatible with transactional PostgreSQL. Middleware that replaces a returned message must preserve its context with `CopyWithContext` or `SetContext`. Routes select destinations from registration data. A lost routing context fails the batch.
- **Inspect individual inputs.** Multi-input handlers appear as `normalize@orders.web` and `normalize@orders.shop`. Each has its own metrics, hooks and publisher dependencies. A handler can finish successfully before broker publication fails. Check the destination health and publication trace as well as the handler result.
- **Avoid cycles.** Duplicate and overlapping inputs and outputs are rejected during registration. Protoflow checks indirect cycles involving routes and declared single-topic handlers before adding a subscription. Dynamic calls to `Publish` inside application code and external broker forwarding rules remain your responsibility.

Run `go test -race -run TestRoutedDeliveries .` in the Protoflow checkout to exercise all four formats on channels and SQLite.
