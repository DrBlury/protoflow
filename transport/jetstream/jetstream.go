// Package jetstream provides a NATS JetStream transport for protoflow.
package jetstream

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/nats-io/nats.go"

	"github.com/drblury/protoflow/transport"
)

// TransportName is the name used to register this transport.
const TransportName = "nats-jetstream"

const (
	// DefaultMaxDeliver is the default max delivery attempts.
	DefaultMaxDeliver = 3

	// DefaultAckWait is the default ack wait timeout.
	DefaultAckWait = 30 * time.Second

	// MetadataDelay is the metadata key for delay.
	MetadataDelay   = "pf_delay_ms"
	messageIDHeader = "Protoflow-Message-Id"
)

// Register registers the JetStream transport with the default registry.
// This should be called from an init() function in an importing package,
// or explicitly before using the transport.
func Register() {
	transport.RegisterWithCapabilities(TransportName, Build, transport.NATSJetStreamCapabilities)
}

// Build creates a new NATS JetStream transport.
func Build(ctx context.Context, cfg transport.Config, logger watermill.LoggerAdapter) (transport.Transport, error) {
	config := Config{
		URL: cfg.GetNATSURL(),
	}

	if c, ok := cfg.(interface {
		GetNATSStreamName() string
		GetNATSConsumerGroup() string
		GetNATSMaxDeliver() int
		GetNATSAckWait() time.Duration
	}); ok {
		config.StreamName, config.ConsumerGroup = c.GetNATSStreamName(), c.GetNATSConsumerGroup()
		config.MaxDeliver, config.AckWait = c.GetNATSMaxDeliver(), c.GetNATSAckWait()
	}
	t, err := New(config, logger)
	if err != nil {
		return transport.Transport{}, err
	}

	return transport.Transport{
		Publisher:  t,
		Subscriber: t,
	}, nil
}

// Capabilities returns the capabilities of this transport.
func Capabilities() transport.Capabilities {
	return transport.NATSJetStreamCapabilities
}

// Config holds NATS JetStream-specific configuration.
type Config struct {
	// URL is the NATS server URL.
	URL string

	// StreamName is the name of the JetStream stream to use.
	// If empty, defaults to "PROTOFLOW".
	StreamName string
	// ConsumerGroup identifies replicas sharing a durable for each topic.
	ConsumerGroup string

	// MaxDeliver is the maximum number of delivery attempts.
	MaxDeliver int

	// AckWait is the duration to wait for acknowledgment.
	AckWait time.Duration

	// Replicas is the number of stream replicas (for clustering).
	Replicas int

	// RetentionPolicy: "limits" (default), "interest", or "workqueue"
	RetentionPolicy string
}

func (c Config) withDefaults() Config {
	if c.StreamName == "" {
		c.StreamName = "PROTOFLOW"
	}
	if c.MaxDeliver <= 0 {
		c.MaxDeliver = DefaultMaxDeliver
	}
	if c.AckWait <= 0 {
		c.AckWait = DefaultAckWait
	}
	if c.Replicas <= 0 {
		c.Replicas = 1
	}
	return c
}

// Transport implements Publisher and Subscriber for NATS JetStream.
type Transport struct {
	nc     *nats.Conn
	js     nats.JetStreamContext
	config Config
	logger watermill.LoggerAdapter

	subscriptions map[string]*nats.Subscription
	subMu         sync.RWMutex

	closed     bool
	closedMu   sync.RWMutex
	closedChan chan struct{}
}

// New creates a new NATS JetStream transport.
func New(cfg Config, logger watermill.LoggerAdapter) (*Transport, error) {
	cfg = cfg.withDefaults()

	nc, err := nats.Connect(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to NATS: %w", err)
	}

	js, err := nc.JetStream()
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("failed to create JetStream context: %w", err)
	}

	t := &Transport{
		nc:            nc,
		js:            js,
		config:        cfg,
		logger:        logger,
		subscriptions: make(map[string]*nats.Subscription),
		closedChan:    make(chan struct{}),
	}

	if err := t.ensureStream(); err != nil {
		nc.Close()
		return nil, fmt.Errorf("failed to ensure stream: %w", err)
	}

	return t, nil
}

func (t *Transport) ensureStream() error {
	streamCfg := &nats.StreamConfig{
		Name:     t.config.StreamName,
		Subjects: []string{t.config.StreamName + ".>"},
		MaxAge:   24 * time.Hour * 7,
		Replicas: t.config.Replicas,
	}

	switch t.config.RetentionPolicy {
	case "interest":
		streamCfg.Retention = nats.InterestPolicy
	case "workqueue":
		streamCfg.Retention = nats.WorkQueuePolicy
	default:
		streamCfg.Retention = nats.LimitsPolicy
	}

	_, err := t.js.AddStream(streamCfg)
	if errors.Is(err, nats.ErrStreamNameAlreadyInUse) {
		// Respect operator-managed retention, limits, replicas and storage.
		info, lookupErr := t.js.StreamInfo(streamCfg.Name)
		if lookupErr != nil {
			return fmt.Errorf("cannot inspect stream %s: %w", streamCfg.Name, lookupErr)
		}
		if slices.Contains(info.Config.Subjects, streamCfg.Subjects[0]) || slices.Contains(info.Config.Subjects, ">") {
			return nil
		}
		return fmt.Errorf("existing stream %s must include subject %s", streamCfg.Name, streamCfg.Subjects[0])
	}
	if err != nil {
		return fmt.Errorf("cannot configure stream %s: %w", streamCfg.Name, err)
	}
	return nil
}

// Publish publishes messages to the JetStream stream.
func (t *Transport) Publish(topic string, messages ...*message.Message) error {
	t.closedMu.RLock()
	if t.closed {
		t.closedMu.RUnlock()
		return fmt.Errorf("transport is closed")
	}
	t.closedMu.RUnlock()

	subject := t.topicToSubject(topic)

	for _, msg := range messages {
		headers := nats.Header{}
		for k, v := range msg.Metadata {
			headers.Set(k, v)
		}

		if msg.UUID != "" {
			headers.Set(messageIDHeader, msg.UUID)
		}
		if delayStr := msg.Metadata.Get(MetadataDelay); delayStr != "" {
			delayMs, err := strconv.ParseInt(delayStr, 10, 64)
			if err == nil && delayMs > 0 {
				headers.Set("pf_publish_time", strconv.FormatInt(time.Now().UnixMilli(), 10))
				headers.Set("pf_delay_until", strconv.FormatInt(time.Now().Add(time.Duration(delayMs)*time.Millisecond).UnixMilli(), 10))
			}
		}

		natsMsg := &nats.Msg{
			Subject: subject,
			Data:    msg.Payload,
			Header:  headers,
		}

		_, err := t.js.PublishMsg(natsMsg)
		if err != nil {
			return fmt.Errorf("failed to publish to JetStream: %w", err)
		}
	}

	return nil
}

// Subscribe subscribes to a topic and returns a channel of messages.
func (t *Transport) Subscribe(ctx context.Context, topic string) (<-chan *message.Message, error) {
	t.closedMu.RLock()
	if t.closed {
		t.closedMu.RUnlock()
		return nil, fmt.Errorf("transport is closed")
	}
	t.closedMu.RUnlock()

	subject := t.topicToSubject(topic)
	consumerName := t.topicToConsumer(topic)
	output := make(chan *message.Message)

	consumerCfg := &nats.ConsumerConfig{
		Durable:       consumerName,
		FilterSubject: subject,
		AckPolicy:     nats.AckExplicitPolicy,
		MaxDeliver:    t.config.MaxDeliver,
		AckWait:       t.config.AckWait,
		DeliverPolicy: nats.DeliverAllPolicy,
	}

	_, err := t.js.AddConsumer(t.config.StreamName, consumerCfg)
	if err != nil {
		return nil, fmt.Errorf("cannot bind consumer %s (use a new group for different settings): %w", consumerName, err)
	}

	sub, err := t.js.PullSubscribe(subject, consumerName, nats.Bind(t.config.StreamName, consumerName))
	if err != nil {
		return nil, fmt.Errorf("failed to subscribe: %w", err)
	}

	t.subMu.Lock()
	if t.shouldStop(ctx) {
		t.subMu.Unlock()
		_ = sub.Unsubscribe()
		return nil, fmt.Errorf("subscription closed during setup")
	}
	t.subscriptions[topic] = sub
	t.subMu.Unlock()

	go t.fetchMessages(ctx, sub, output, topic)

	return output, nil
}

func (t *Transport) fetchMessages(ctx context.Context, sub *nats.Subscription, output chan<- *message.Message, topic string) {
	defer close(output)

	for {
		if t.shouldStop(ctx) {
			return
		}

		// One outstanding delivery per loop prevents slow handlers from
		// consuming the ack deadline of queued messages in a batch.
		wait, cancel := context.WithTimeout(ctx, time.Second)
		msgs, err := sub.Fetch(1, nats.Context(wait))
		cancel()
		if err != nil {
			if !t.retryFetch(ctx, topic, err) {
				// Closing output signals ErrSubscriptionLost unless shutdown was requested.
				return
			}
			continue
		}

		for _, natsMsg := range msgs {
			if t.handleDelayedMessage(natsMsg) {
				continue
			}
			if !t.processMessage(ctx, natsMsg, output) {
				return
			}
		}
	}
}

// A pull timing out on an idle subscription is normal. Back off on transient
// broker errors and let cancellation interrupt the wait.
func (t *Transport) retryFetch(ctx context.Context, topic string, err error) bool {
	if t.shouldStop(ctx) || errors.Is(err, nats.ErrBadSubscription) || errors.Is(err, nats.ErrConnectionClosed) {
		return false
	}
	if errors.Is(err, nats.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if lost := t.consumerLoss(ctx, topic, err); lost != nil {
		t.handleFetchError(lost, topic)
		return false
	}
	t.handleFetchError(err, topic)
	select {
	case <-ctx.Done():
		return false
	case <-t.closedChan:
		return false
	case <-time.After(250 * time.Millisecond):
		return true
	}
}

// A pending pull gets ErrConsumerDeleted. Between pulls a removed durable
// can look like an ordinary failover. Only stop after an explicit broker
// response confirms the consumer or its parent stream has disappeared.
func (t *Transport) consumerLoss(ctx context.Context, topic string, err error) error {
	if errors.Is(err, nats.ErrNoResponders) && t.TransportConnected() {
		probe, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		_, err = t.js.ConsumerInfo(t.config.StreamName, t.topicToConsumer(topic), nats.Context(probe))
	}
	if errors.Is(err, nats.ErrConsumerDeleted) || errors.Is(err, nats.ErrConsumerNotFound) || errors.Is(err, nats.ErrStreamNotFound) {
		return err
	}
	return nil
}

// shouldStop checks if the fetch loop should terminate.
func (t *Transport) shouldStop(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	case <-t.closedChan:
		return true
	default:
		return false
	}
}

// handleFetchError logs fetch errors (except timeout which is normal).
func (t *Transport) handleFetchError(err error, topic string) {
	if t.logger != nil {
		t.logger.Error("Failed to fetch messages", err, watermill.LogFields{
			"topic": topic,
		})
	}
}

// handleDelayedMessage checks if a message should be delayed and NAKs it if so.
// Returns true if the message was delayed (caller should skip processing).
func (t *Transport) handleDelayedMessage(natsMsg *nats.Msg) bool {
	delayUntilStr := natsMsg.Header.Get("pf_delay_until")
	if delayUntilStr == "" {
		return false
	}
	delayUntil, err := strconv.ParseInt(delayUntilStr, 10, 64)
	if err != nil || time.Now().UnixMilli() >= delayUntil {
		return false
	}
	remainingDelay := time.Duration(delayUntil-time.Now().UnixMilli()) * time.Millisecond
	if err := natsMsg.NakWithDelay(remainingDelay); err != nil && t.logger != nil {
		t.logger.Error("Failed to NAK delayed message", err, nil)
	}
	return true
}

// processMessage converts and sends a NATS message to the output channel.
// Returns false if context was cancelled (caller should return).
func (t *Transport) processMessage(ctx context.Context, natsMsg *nats.Msg, output chan<- *message.Message) bool {
	wmMsg := t.natsToWatermill(natsMsg)
	wmMsg.SetContext(ctx)

	select {
	case output <- wmMsg:
		return t.waitForAck(ctx, natsMsg, wmMsg)
	case <-ctx.Done():
		return false
	case <-t.closedChan:
		return false
	}
}

// waitForAck waits for message acknowledgment and handles it.
// Returns false if context was cancelled.
func (t *Transport) waitForAck(ctx context.Context, natsMsg *nats.Msg, wmMsg *message.Message) bool {
	select {
	case <-wmMsg.Acked():
		if err := natsMsg.Ack(); err != nil && t.logger != nil {
			t.logger.Error("Failed to ack", err, nil)
		}
		return true
	case <-wmMsg.Nacked():
		if err := natsMsg.Nak(); err != nil && t.logger != nil {
			t.logger.Error("Failed to nak", err, nil)
		}
		return true
	case <-ctx.Done():
		return false
	case <-t.closedChan:
		return false
	}
}

func (t *Transport) natsToWatermill(natsMsg *nats.Msg) *message.Message {
	msgID := natsMsg.Header.Get(messageIDHeader)
	var payload map[string]any
	if msgID == "" && json.Unmarshal(natsMsg.Data, &payload) == nil {
		if id, ok := payload["id"].(string); ok {
			msgID = id
		}
	}
	if msgID == "" {
		msgID = natsMsg.Header.Get("ce_id")
	}
	if msgID == "" {
		msgID = fmt.Sprintf("%d", time.Now().UnixNano())
	}

	wmMsg := message.NewMessage(msgID, natsMsg.Data)

	for k, v := range natsMsg.Header {
		if len(v) > 0 && !strings.EqualFold(k, messageIDHeader) {
			wmMsg.Metadata.Set(k, v[0])
		}
	}

	return wmMsg
}

func (t *Transport) topicToSubject(topic string) string {
	return t.config.StreamName + "." + topic
}

func (t *Transport) topicToConsumer(topic string) string {
	if t.config.ConsumerGroup != "" {
		return fmt.Sprintf("group_%x", sha256.Sum256([]byte(t.config.ConsumerGroup+"\x00"+topic)))
	}
	// A durable cannot contain dots or wildcard tokens. Keep existing
	// simple names stable and separate the two namespaces to avoid collisions.
	if strings.ContainsAny(topic, ". *>\\/\t\r\n") || len(topic) > 200 {
		return fmt.Sprintf("pf_%x", sha256.Sum256([]byte(topic)))
	}
	return "consumer_" + topic
}

// TransportConnected reports the locally known state of the shared
// JetStream connection. Temporary disconnects do not end the service.
func (t *Transport) TransportConnected() bool {
	if t == nil {
		return false
	}
	t.closedMu.RLock()
	defer t.closedMu.RUnlock()
	return !t.closed && t.nc != nil && t.nc.Status() == nats.CONNECTED
}

// Close closes the JetStream transport.
func (t *Transport) Close() error {
	t.closedMu.Lock()
	if t.closed {
		t.closedMu.Unlock()
		return nil
	}
	t.closed = true
	close(t.closedChan)
	t.closedMu.Unlock()

	t.subMu.Lock()
	for _, sub := range t.subscriptions {
		_ = sub.Unsubscribe() // Error intentionally ignored during cleanup
	}
	t.subscriptions = make(map[string]*nats.Subscription)
	t.subMu.Unlock()

	t.nc.Close()

	return nil
}

// GetCapabilities returns the JetStream transport capabilities.
func (t *Transport) GetCapabilities() transport.Capabilities {
	return transport.NATSJetStreamCapabilities
}
