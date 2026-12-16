package runtime

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"

	"github.com/drblury/protoflow/transport"
	"github.com/drblury/protoflow/transport/postgres"
)

const traceCapacity = 512

type operationEvent = postgres.Activity

type operations struct {
	instance       string
	service        string
	oidc           *operatorLogin
	tokens         bool
	audit          *postgres.Transport
	history        *postgres.Transport
	writer, reader [sha256.Size]byte
	dlq            transport.DLQOperations

	mu     sync.Mutex
	seq    uint64
	events [traceCapacity]operationEvent
}

func newOperations(writer, reader string, subscriber message.Subscriber) *operations {
	dlq, _ := subscriber.(transport.DLQOperations)
	return &operations{
		tokens: writer != "" || reader != "",
		writer: sha256.Sum256([]byte(writer)), reader: sha256.Sum256([]byte(reader)), dlq: dlq,
	}
}

func (o *operations) access(token string) (authorized, canReplay bool) {
	// Missing credentials must never match an unconfigured role.
	if token == "" {
		return false, false
	}
	digest := sha256.Sum256([]byte(token))
	writer := subtle.ConstantTimeCompare(digest[:], o.writer[:])
	reader := subtle.ConstantTimeCompare(digest[:], o.reader[:])
	return writer|reader == 1, writer == 1
}

func (o *operations) isSecret(value string) bool {
	if value == "" {
		return false
	}
	secret, _ := o.access(value)
	return secret || o.oidc != nil && value == o.oidc.config.ClientSecret
}

func (o *operations) sharedEvents(ctx context.Context, limit int, correlation string) ([]operationEvent, error) {
	user, _ := OperationAccess(ctx)
	if user.readAll {
		return o.history.RecentActivity(ctx, limit, correlation)
	}
	topics := make([]string, 0, len(user.permissions))
	for topic := range user.permissions {
		topics = append(topics, topic)
	}
	return o.history.RecentActivityForTopics(ctx, limit, correlation, topics)
}

// Do not retain oversized backing strings, arbitrary headers or error text.
// Omit invalid identifiers instead of truncating two distinct IDs to one value.
func (o *operations) identifier(value string) string {
	if len(value) == 0 || len(value) > 256 {
		return ""
	}
	if o.isSecret(value) {
		return ""
	}
	for i := range len(value) {
		if value[i] < '!' || value[i] > '~' {
			return ""
		}
	}
	return strings.Clone(value)
}

func (o *operations) event(topic string, msg *message.Message) operationEvent {
	return operationEvent{
		Instance: o.instance, Topic: o.identifier(topic), Handler: o.identifier(message.HandlerNameFromCtx(msg.Context())),
		MessageID: o.identifier(msg.UUID), CorrelationID: o.identifier(messageCorrelation(msg)),
	}
}

func (o *operations) record(event operationEvent, started time.Time) {
	event.DurationMS = float64(time.Since(started)) / float64(time.Millisecond)
	o.mu.Lock()
	defer o.mu.Unlock()
	event.At = time.Now().UTC()
	event.ID = strconv.FormatUint(o.seq+1, 10)
	o.events[o.seq%traceCapacity] = event
	o.seq++
}

func (o *operations) recent(limit int, correlation string) []operationEvent {
	items := make([]operationEvent, 0, limit)
	o.mu.Lock()
	defer o.mu.Unlock()
	for i := range min(o.seq, traceCapacity) {
		event := o.events[(o.seq-1-i)%traceCapacity]
		if correlation == "" || correlation == event.CorrelationID {
			items = append(items, event)
			if len(items) == limit {
				break
			}
		}
	}
	return items
}

type poisonFlag struct{}

// Outermost middleware observes the result of the entire chain. Forwarding to
// a poison queue counts as a successful acknowledgement but a failed delivery.
func (o *operations) observe(next message.HandlerFunc) message.HandlerFunc {
	return func(msg *message.Message) ([]*message.Message, error) {
		started := time.Now()
		var poisoned atomic.Bool
		ctx := context.WithValue(msg.Context(), poisonFlag{}, &poisoned)
		msg.SetContext(ctx)
		out, err := next(msg)
		event := o.event(message.SubscribeTopicFromCtx(ctx), msg)
		event.Kind = "processed"
		switch {
		case poisoned.Load():
			event.Kind = "poisoned"
		case err != nil:
			event.Kind = "failed"
		}
		if o.history != nil && err != nil {
			// Diagnostics must not turn a failed handler into a success. The
			// business transaction was rolled back before this observation.
			write, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			event.DurationMS = float64(time.Since(started)) / float64(time.Millisecond)
			_ = o.history.RecordActivity(write, event)
			stop()
		}
		o.record(event, started)
		return out, err
	}
}

func markPoisoned(ctx context.Context) {
	if flag, ok := ctx.Value(poisonFlag{}).(*atomic.Bool); ok {
		flag.Store(true)
	}
}

type observedPublisher struct {
	message.Publisher
	ops *operations
}

func (o *operations) wrapPublisher(pub message.Publisher) message.Publisher {
	if o == nil || pub == nil {
		return pub
	}
	return observedPublisher{pub, o}
}

func (p observedPublisher) Publish(topic string, messages ...*message.Message) error {
	// Snapshot before handing messages to the transport. Some implementations
	// can deliver to a consumer before Publish returns.
	started := time.Now()
	batch := messages[max(0, len(messages)-traceCapacity):]
	events := make([]operationEvent, 0, len(batch))
	for _, msg := range batch {
		if msg != nil {
			events = append(events, p.ops.event(topic, msg))
		}
	}
	err := p.Publisher.Publish(topic, messages...)
	for _, event := range events {
		event.Kind = "published"
		if err != nil {
			event.Kind = "failed"
		}
		p.ops.record(event, started)
	}
	return err
}
