# Write a message handler

Choose a handler that matches the bytes on the topic. Register it before starting the service and check the returned error. Use distinct names for each registration. For several topics, see [fan-in and fan-out](routing.md).

| Input | Publisher | Consumer |
| --- | --- | --- |
| JSON object | `svc.PublishJSON` or `svc.PublishCheckedJSON` | `protoflow.RegisterJSONHandler` |
| Generated Protobuf message encoded as ProtoJSON | `svc.PublishProto` | `protoflow.RegisterProtoHandler` |
| [CloudEvents envelope](../cloudevents-model.md) | `svc.PublishEvent` or `svc.PublishData` | `svc.ConsumeEvents` or `protoflow.RegisterCloudEventsHandler` |
| Application-defined Watermill bytes | `svc.Publish` | `protoflow.RegisterMessageHandler` |

## Registering JSON handlers

Use a pointer for the input type. An output can be a value or pointer. The encoder accepts `false`, `0` and `""` and rejects nil payloads. Validate business rules in the handler even if the request already passed a type check.

```go
type IncomingOrder struct {
    ID string `json:"id"`
}

type OutgoingOrder struct {
    ID     string `json:"id"`
    Status string `json:"status"`
}

func registerOrders(svc *protoflow.Service) error {
    return protoflow.RegisterJSONHandler(svc, protoflow.JSONHandlerRegistration[*IncomingOrder, *OutgoingOrder]{
        Name: "json-orders", ConsumeQueue: "json.orders", PublishQueue: "json.audit",
        Handler: func(ctx context.Context, evt protoflow.JSONMessageContext[*IncomingOrder]) ([]protoflow.JSONMessageOutput[*OutgoingOrder], error) {
            if evt.Payload.ID == "" {
                return nil, protoflow.ErrUnprocessable
            }
            return []protoflow.JSONMessageOutput[*OutgoingOrder]{
                {Message: &OutgoingOrder{ID: evt.Payload.ID, Status: "processed"}},
            }, nil
        },
    })
}
```

Return `nil, nil` for a terminal consumer and omit `PublishQueue`. Specify an output queue when returning messages. See [the HTTP example](../http-to-events.md) to submit the JSON and carry a request ID.

## Registering Protobuf handlers

This uses the generated [example types](../../examples/models/orders.pb.go) imported as `github.com/drblury/protoflow/examples/models`. Use your generated types in your service. A missing Protobuf handler name is derived from the input type. Name each handler explicitly when reusing an input type.

```go
func registerAudit(svc *protoflow.Service) error {
    return protoflow.RegisterProtoHandler(svc, protoflow.ProtoHandlerRegistration[*models.OrderCreated]{
        Name: "orders-created", ConsumeQueue: "orders.created", PublishQueue: "orders.audit",
        ValidateOutgoing: true,
        Options: []protoflow.ProtoHandlerOption{
            protoflow.WithPublishMessageTypes(&models.OrderProcessed{}),
        },
        Handler: func(ctx context.Context, evt protoflow.ProtoMessageContext[*models.OrderCreated]) ([]protoflow.ProtoMessageOutput, error) {
            if evt.Payload.OrderId == "" {
                return nil, protoflow.ErrUnprocessable
            }
            return []protoflow.ProtoMessageOutput{{
                Message: &models.OrderProcessed{OrderId: evt.Payload.OrderId, Status: "processed"},
                Metadata: protoflow.NewMetadata("origin", "orders"),
            }}, nil
        },
    })
}
```

With the default middleware and `ServiceDependencies.Validator` set, Protoflow checks the registered input type. [Outgoing validation](../../internal/runtime/registration_proto.go) requires both a validator and `ValidateOutgoing: true`. `WithPublishMessageTypes` registers extra Protobuf prototypes. It does not impose an output allowlist. JSON and CloudEvents handlers skip the Protobuf validation middleware.

## Raw message handlers

Import `github.com/ThreeDotsLabs/watermill/message`. Return messages for publication or return an error. Leave acknowledgement to the router. A raw handler can use the service transport or supply a custom subscriber and publisher outside transactional PostgreSQL.

```go
func registerArchive(svc *protoflow.Service) error {
    return protoflow.RegisterMessageHandler(svc, protoflow.MessageHandlerRegistration{
        Name: "archive", ConsumeQueue: "files.in", PublishQueue: "files.archive",
        Handler: func(in *message.Message) ([]*message.Message, error) {
            if len(in.Payload) == 0 {
                return nil, protoflow.ErrUnprocessable
            }
            out := message.NewMessage(protoflow.NewEventID(), in.Payload)
            return []*message.Message{out}, nil
        },
    })
}
```

When a Protobuf validator is enabled, the default middleware can select a registered prototype using `MetadataKeyEventSchema` on a raw message. Supplying an unknown schema can reject the input before the handler runs.

## Message context and logging

Both typed handlers expose `evt.Payload`, `evt.Logger`, `evt.Get(key)` and `evt.CorrelationID()`. Use `protoflow.NewSlogServiceLogger(slog.Default())` with the standard library. The metadata map holds strings. `evt.CloneMetadata()` produces an independent map. `metadata.With("origin", "worker")` returns another copy.

Nil typed output metadata inherits incoming headers. To cross a trust boundary, construct fresh metadata such as `protoflow.NewMetadata("origin", "worker")`. The default middleware still carries the correlation ID. Set `protoflow.MetadataKeyCorrelationID` on the output to choose a different ID explicitly. Keep credentials and personal information out of headers. Avoid request IDs as metric labels.

## Delivery and failure handling

| Outcome | Return from the handler | Default effect |
| --- | --- | --- |
| Success | `nil, nil` for a terminal typed handler | The router can acknowledge the input. Returned outputs must also publish successfully. |
| Transient failure | `nil, err` | Eligible errors retry with bounded exponential backoff. Context cancellation and deadline errors skip this retry loop. |
| Malformed JSON or ProtoJSON | Decoder error before business logic | Skip local retries and use the configured poison path if present. |
| Permanent business rejection | `nil, protoflow.ErrUnprocessable` | Skip local retries and use the configured poison path if present. |

Without a poison queue, an unhandled error reaches the router. Redelivery depends on the transport. An ordinary [CloudEvents consumer](../cloudevents-model.md#decide-what-a-failure-means) has its own attempt and dead-letter policy. In [transactional PostgreSQL](../transactional-workers.md), any handler error rolls back the transaction. Leave `PoisonQueue` empty. Review [SQL delivery limits](../configuration/README.md#sql-delivery-limits).

The [default poison middleware](../../internal/runtime/poison.go) selects unprocessable errors. A successful forward uses a fresh delivery UUID and preserves the payload and correlation ID. Look up the source with `msg.Metadata.Get(protoflow.MetadataKeyOriginalUUID)`. A failed forward returns an error. The middleware avoids forwarding a failure back to the same poison topic. Use safe error messages. Broker metadata can outlive the original request.

For custom middleware, wrap retry in `PoisonQueueWithMetrics(filter, metrics)` to count successful forwards of matching errors. Place `JobHooksMiddleware` inside retry to observe each attempt. The [hooks](../../examples/hooks/main.go) and [metrics](../../examples/dlq_metrics/main.go) examples show the ordering. Verify any custom chain against malformed inputs, publication failures and worker termination.
