# Choose a message transport

Choose the failure behavior before the broker. Acknowledging a delivery and committing a business change are separate operations unless the application coordinates them.

## Feature comparison matrix

| Transport | Good fit | What happens when a worker disappears |
| --- | --- | --- |
| `channel` | Tests or an isolated local run | In-process messages disappear |
| `io` | Inspect an append log | Files need persistent storage. The reader's current position is local |
| `http` | Live HTTP handoff | No persistent queue between endpoints. The sender needs a retry and deduplication policy |
| `nats` | Live Core NATS notifications | No persistent stream. Use JetStream for durable subscriptions |
| `nats-jetstream` | Shared durable consumers with an existing NATS cluster | Use stable groups and check stream retention and delivery limits |
| `rabbitmq` | Existing exchanges and queues | Verify queue durability, publisher behavior, acknowledgements and redrive policy on the broker |
| `kafka` | Partitioned streams | Use stable consumer groups and design for redelivery at an offset boundary |
| `aws` | SNS and SQS infrastructure | Check subscriptions, permissions, visibility timeout and redrive on AWS |
| `sqlite` | A single local deployment with a persistent file | Lease recovery requires the same database file. Pod-local storage can disappear |
| `postgres` | Replicas with one shared database | Expired leases allow takeover. Enable [transactional workers](../transactional-workers.md) for a shared inbox and atomic SQL output |

Use [the configuration reference](../configuration/README.md) for connection fields, [the checked capability table](../transport-capabilities.md#transport-comparison) for registry flags and [the broker test script](../../scripts/test-brokers.sh) for integration coverage. Delivery can repeat. A broker transaction alone cannot guarantee a single application write. Each PostgreSQL topic is a competing queue, so use distinct destinations for independent recipients.

## Transport Details

### Go Channel (`channel`)

**Best For:** Testing, local development, single-process applications

```go
cfg := &protoflow.Config{
    PubSubSystem: "channel",
}
```

**Pros:**

- Zero external dependencies
- No broker connection
- Simplest setup

**Cons:**

- No persistence (messages lost on restart)
- Single process only
- No consumer groups

---

### Apache Kafka (`kafka`)

**Best For:** High-throughput event streaming, event sourcing, real-time analytics

```go
cfg := &protoflow.Config{
    PubSubSystem:       "kafka",
    KafkaBrokers:       []string{"localhost:9092"},
    KafkaConsumerGroup: "my-service",
}
```

**Pros:**

- Extremely high throughput (millions of messages/sec)
- Strong ordering guarantees within partitions
- Built-in replication and fault tolerance
- Message retention for replay

**Cons:**

- Complex operational overhead
- No native delayed message support
- Ordering only guaranteed within a partition

**Delayed Messages Workaround:**

Kafka doesn't support delayed messages natively. Alternatives:

1. Use a separate "delay" topic with a consumer that waits
2. Use Kafka Streams with a state store for scheduling
3. Combine with a scheduler service

---

### RabbitMQ (`rabbitmq`)

**Best For:** Traditional messaging, complex routing, enterprise integration

```go
cfg := &protoflow.Config{
    PubSubSystem: "rabbitmq",
    RabbitMQURL:  "amqp://guest:guest@localhost:5672/",
}
```

**Pros:**

- Mature, battle-tested broker
- Broker-specific routing options when provisioned
- Flexible routing patterns
- Message prioritization

**Cons:**

- Lower throughput than Kafka
- More complex to scale horizontally
- Delays require compatible routing and deployment settings. Test the actual publisher and queues before relying on [a delivery time](../roadmap-delayed-delivery.md#current-status).

---

### AWS SQS (`aws`)

**Best For:** AWS-native applications, serverless architectures

```go
cfg := &protoflow.Config{
    PubSubSystem: "aws",
    AWSRegion:    "us-east-1",
    AWSAccountID: "123456789012",
}
```

**Pros:**

- Managed queues and topics
- Automatic scaling
- Pay-per-use pricing
- Native AWS integration

**Cons:**

- The [AWS adapter](../../transport/aws/aws.go) publishes through SNS. Do not rely on generic CloudEvents delay metadata to schedule an SQS delivery.
- Configure subscriptions, permissions, redrive and visibility for the deployed queues. A visibility timeout affects consumers after delivery.
- Verify ordering and deduplication against the actual topic and queue configuration.

---

### NATS (`nats`)

**Best For:** Low-latency messaging, microservices communication, edge computing

```go
cfg := &protoflow.Config{
    PubSubSystem: "nats",
    NATSURL:      "nats://localhost:4222",
}
```

**Pros:**

- Extremely low latency
- Simple deployment
- Request-reply pattern support
- Lightweight resource usage

**Cons:**

- No delayed messages
- Requires JetStream for persistence
- Simpler feature set than Kafka/RabbitMQ

---

### HTTP (`http`)

**Best For:** Webhooks, request-response patterns, API-based integration

```go
cfg := &protoflow.Config{
    PubSubSystem:      "http",
    HTTPServerAddress: ":8080",
    HTTPPublisherURL:  "http://localhost:8080",
}
```

**Pros:**

- Universal compatibility
- Easy debugging with standard HTTP tools
- Works through firewalls

**Cons:**

- No persistence
- Synchronous processing only
- No consumer groups or scaling

---

### File I/O (`io`)

**Best For:** Simple persistence, debugging, development

```go
cfg := &protoflow.Config{
    PubSubSystem: "io",
    IOFile:       "/var/log/messages.log",
}
```

**Pros:**

- Simple file-based persistence
- Easy to inspect messages
- No external dependencies

**Cons:**

- Single consumer only
- No delayed messages
- Limited scalability

---

### SQLite (`sqlite`)

**Best For:** Embedded applications, single-node services, prototyping, edge deployments

```go
cfg := &protoflow.Config{
    PubSubSystem: "sqlite",
    SQLiteFile:   "queue.db", // Use ":memory:" for in-memory
}
```

**Pros:**

- ✅ **Native delayed message support** - Schedule jobs for future processing
- Persistent, ACID-compliant storage
- Built-in DLQ with inspection and replay
- No external dependencies
- Queue introspection (pending count, DLQ count)
- Transactional message handling

**Cons:**

- Single-node only (no clustering)
- Lower throughput than dedicated message brokers
- Not suitable for high-volume distributed systems

**Delayed Messages:**

```go
msg := message.NewMessage(protoflow.CreateULID(), payload)
msg.Metadata.Set("protoflow_delay", "30s")  // Process after 30 seconds
msg.Metadata.Set("protoflow_delay", "5m")   // Process after 5 minutes
msg.Metadata.Set("protoflow_delay", "1h")   // Process after 1 hour
```

**DLQ Management:**

SQLite transport provides programmatic DLQ access:

- `ListDLQMessages(topic, limit, offset)` - Browse failed messages
- `ReplayDLQMessage(dlqID)` - Retry a single message
- `ReplayAllDLQ(topic)` - Retry all messages for a topic
- `PurgeDLQ(topic)` - Delete all DLQ messages for a topic
- `GetDLQCount(topic)` - Get DLQ message count
- `GetPendingCount(topic)` - Get pending message count

---

### PostgreSQL (`postgres`)

**Best For:** Production workloads, multi-node services, teams already using PostgreSQL

```go
cfg := &protoflow.Config{
    PubSubSystem: "postgres",
    PostgresURL:  os.Getenv("POSTGRES_URL"), // Use a TLS-verified writer connection.
}
```

**Pros:**

- ✅ **Native delayed message support** - Schedule jobs for future processing
- Concurrent claims use `SKIP LOCKED`. Business rows can still block. Concurrent consumers can finish out of order.
- Optional [atomic inbox and output queue](../transactional-workers.md)
- Built-in DLQ with inspection and replay
- Horizontal scaling with multiple consumers
- Exponential backoff retry
- Connection pooling
- Works with existing PostgreSQL infrastructure

**Cons:**

- Requires PostgreSQL server
- Budget for PostgreSQL storage, connection limits and backup recovery
- Polling-based (configurable poll interval)

**Delayed Messages:**

```go
msg := message.NewMessage(protoflow.CreateULID(), payload)
msg.Metadata.Set("protoflow_delay", "30s")  // Process after 30 seconds
msg.Metadata.Set("protoflow_delay", "5m")   // Process after 5 minutes
msg.Metadata.Set("protoflow_delay", "1h")   // Process after 1 hour
```

**DLQ Management:**

PostgreSQL transport provides the same DLQ API as SQLite:

- `ListDLQMessages(topic, limit, offset)` - Browse failed messages
- `ReplayDLQMessage(dlqID)` - Retry a single message
- `ReplayAllDLQ(topic)` - Retry all messages for a topic
- `PurgeDLQ(topic)` - Delete all DLQ messages for a topic
- `GetDLQCount(topic)` - Get DLQ message count
- `GetPendingCount(topic)` - Get pending message count

**Maintenance Operations:**

```go
// Cleanup expired locks (for crashed consumers)
transport.CleanupExpiredLocks()

// Reclaim space after high-volume processing
transport.VacuumTables()
```

---

## Use Case Recommendations

### Testing & Development

**Recommended:** Channel or SQLite (in-memory)

```go
cfg := &protoflow.Config{
    PubSubSystem: "channel",  // Or "sqlite" with SQLiteFile: ":memory:"
}
```

### Single-Node Production with Delayed Jobs

**Recommended:** SQLite

```go
cfg := &protoflow.Config{
    PubSubSystem: "sqlite",
    SQLiteFile:   "/var/lib/myapp/queue.db",
}
```

### High-Throughput Event Streaming

**Recommended:** Kafka

```go
cfg := &protoflow.Config{
    PubSubSystem:       "kafka",
    KafkaBrokers:       []string{"kafka1:9092", "kafka2:9092"},
    KafkaConsumerGroup: "my-service",
}
```

### Enterprise Integration with Complex Routing

**Recommended:** RabbitMQ

```go
cfg := &protoflow.Config{
    PubSubSystem: "rabbitmq",
    RabbitMQURL:  "amqp://user:pass@rabbitmq-cluster:5672/",
}
```

### AWS Cloud-Native Applications

**Recommended:** AWS SQS

```go
cfg := &protoflow.Config{
    PubSubSystem: "aws",
    AWSRegion:    "us-east-1",
    AWSAccountID: "123456789012",
}
```

### Low-Latency Microservices

**Recommended:** NATS

```go
cfg := &protoflow.Config{
    PubSubSystem: "nats",
    NATSURL:      "nats://nats-cluster:4222",
}
```

### Edge/Embedded Systems

**Recommended:** SQLite

```go
cfg := &protoflow.Config{
    PubSubSystem: "sqlite",
    SQLiteFile:   "queue.db",
}
```

### Production with Existing PostgreSQL Infrastructure

**Recommended:** PostgreSQL

```go
cfg := &protoflow.Config{
    PubSubSystem: "postgres",
    PostgresURL:  "postgres://user@postgres-cluster:5432/myapp?sslmode=verify-full",
}
```

---

## Delayed Message Support Summary

For raw messages, PostgreSQL and SQLite read `protoflow_delay` as a Go duration. JetStream reads `pf_delay_ms` as decimal milliseconds. For a CloudEvent, `PublishEventAfter` sets the delay metadata. Polling, recovery and backlog can postpone processing. Check [the implemented paths and their limits](../roadmap-delayed-delivery.md#current-status).

## DLQ (Dead Letter Queue) Capabilities

The protected operations API can inspect and replay rows on the built-in SQLite and PostgreSQL queues. Select one reviewed delivery, correct the failure and [replay it](../operations.md#recover-a-delivery) with its original identity. A PostgreSQL ID collision prevents restoring a duplicate active row. A poison forward or an external broker's own dead letters require a separate consumer or broker tooling.

## See Also

- [Configuration guide](../configuration/README.md)
- [Examples](../../examples/)
- [PostgreSQL transport with delayed messages](../../examples/postgres/)
- [SQLite jobs](../../examples/sqlite/)
- [Job lifecycle hooks](../../examples/hooks/)
- [DLQ metrics collection](../../examples/dlq_metrics/)
