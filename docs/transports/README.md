# Choose a message transport

Start with `channel` to test a handler in one process. Choose `sqlite` for a local queue on persistent storage. For several interchangeable workers that must commit business writes with their output messages, use [transactional PostgreSQL](../transactional-workers.md). When a team already operates a broker, test its adapter with the real topology, retention and failure policy.

The root package registers ten built-in transports. Set `Config.PubSubSystem` to the exact name below. The empty value selects `channel`. Aliases `gochannel` and `postgresql` also work. See the [configuration guide](../configuration/README.md) for Go settings and the [registry table](../transport-capabilities.md) for capability flags.

## Feature comparison matrix

| Adapter | Delivery model | Check before using it |
| --- | --- | --- |
| [`channel`](../../transport/channel/channel.go) | In-memory Watermill GoChannel in one process | Wait for subscriptions before publishing. Restarting loses pending work. |
| [`sqlite`](../../transport/sqlite/sqlite.go) | Poll a local database with leases, delays and native dead letters | Requires cgo and a C compiler. Persist the database file. `:memory:` disappears with the process. A separate application write and acknowledgement can diverge. |
| [`postgres`](../../transport/postgres/postgres.go) | Shared queues with leases, delayed rows and native dead letters | Workers on a physical queue compete. [Transactions](../transactional-workers.md) and [independent subscriptions](../workflows.md) require explicit setup. Check grants, migrations and connection budgets. |
| [`nats`](../../transport/nats/nats.go) | Core NATS broadcasts to live subscribers or distributes within `NATSConsumerGroup` | A disconnected subscriber can miss publications. A queue group alone stores no backlog. |
| [`nats-jetstream`](../../transport/jetstream/jetstream.go) | A stream and durable consumers with acknowledgements | Decide which consumers share a group. Check retained history, `NATSMaxDeliver` and `NATSAckWait`. A delayed redelivery can use delivery budget. |
| [`kafka`](../../transport/kafka/kafka.go) | Watermill's synchronous Sarama publisher and group-aware subscriber | Configure brokers and a group. Choose `KafkaInitialOffset` for a group without committed offsets. Check partitions, retention, restarts and duplicate handling under rebalances. |
| [`rabbitmq`](../../transport/rabbitmq/rabbitmq.go) | Watermill durable AMQP pub/sub with a queue named from the topic | Consumers on one queue compete. Provision separate destinations for independent copies. Check bindings, rejected messages and broker-specific dead-letter policies. |
| [`aws`](../../transport/aws/aws.go) | SNS publication and SQS subscription with a queue name derived from the topic | Configure region, account, credentials and permissions. Verify name restrictions, subscriptions, visibility timeout and redrive policy. [Endpoint tests](../../transport/aws/endpoint_test.go) exercise configuration separately from real AWS delivery. |
| [`http`](../../transport/http/http.go) | POST messages to the publisher base URL plus topic. The [subscriber](../../transport/http/subscriber.go) waits for acknowledgement or rejection. | No durable queue. The client timeout is 15 seconds. The inbound body limit defaults to 8 MiB. A timed-out request may have had effects. |
| [`io`](../../transport/io/io.go) | Append newline-delimited records to `IOFile`, default `messages.log` | Subscriptions start at the beginning. No durable read cursor. A negative acknowledgement is logged without scheduling a retry. Use for inspection or controlled replay. |

## Decide who gets a copy

For one consumer group, start two instances with the same group or queue and track which processes handle each ID. For independent teams, publish [separate branches](../handlers/routing.md) or assign separate broker subscriptions. A Kafka partition, JetStream durable or SQL queue is a different unit of work from an application request. Concurrent workers and retries can reorder completion.

For PostgreSQL, declare all [named subscriptions](../workflows.md#give-each-team-a-copy) before intake. An added name receives future publications. A [command journal](../command-journal.md) can order decisions for a business scope. Ordinary fan-in runs each input independently.

## Delayed message support summary

- PostgreSQL uses the database clock. SQLite uses the publisher's clock. JetStream checks the remaining time on receipt and can request redelivery.
- The AWS and RabbitMQ capability flags describe backend features. These adapters do not translate a CloudEvents delay into a broker timer. Channel, Core NATS, Kafka, file and HTTP have no generic delay path.
- See [the metadata and timing guide](../roadmap-delayed-delivery.md). For cancellation, rescheduling and recurring work, use the [PostgreSQL workflow clock](../workflows.md).

## Locate failures

| Destination | Where to investigate |
| --- | --- |
| `Config.PoisonQueue` | A separate topic for unprocessable messages when the poison middleware is configured. Subscribe to that topic. |
| `<event-type>.dead` | A separate [CloudEvents forward](../cloudevents-model.md#decide-what-a-failure-means) outside transactional PostgreSQL. |
| Native SQL dead letters | Inspect and [replay one reviewed delivery](../operations.md#recover-a-delivery) on SQLite or PostgreSQL. A hold for [repeated interruptions](../interrupted-deliveries.md) is a separate state. |
| Broker-managed dead letters, expired retention or exhausted deliveries | Inspect the broker's own policies and tools. Configure recovery before enabling traffic. |

A broker acknowledgement cannot commit a separate SQL update or a remote API call. Protect each effect with a business identity. See the [worker crash matrix](../transactional-workers.md#what-survives-a-crash).

## Verify your choice

1. Run `go run ./examples/simple` from this checkout. Repeat with [a JetStream server](../../examples/nats-cloudevents-delayed/README.md) or `go run ./examples/operations` for a temporary SQLite queue.
2. Run [the broker suite](../development/README.md) with disposable PostgreSQL, NATS and [Moto](../configuration/README.md#try-an-order-on-moto) instances. Those fixtures do not exercise live Kafka, RabbitMQ or managed AWS deployments.
3. In staging, interrupt a consumer before acknowledgement and after the business commit. Compare delivery IDs, queue depth, stored effects and dead letters. Check what happens when there are no consumers and when one publication in a multi-destination route fails.
4. Measure throughput and recovery time with representative payloads, retention, concurrency and durability settings. Registry flags cannot predict these numbers.
