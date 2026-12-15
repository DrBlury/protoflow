// Package nats provides a NATS Core transport for protoflow.
package nats

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill-nats/v2/pkg/nats"
	"github.com/ThreeDotsLabs/watermill/message"
	nc "github.com/nats-io/nats.go"

	"github.com/drblury/protoflow/transport"
)

// TransportName is the name used to register this transport.
const TransportName = "nats"

// PublisherFactory allows overriding the publisher creation for testing.
var PublisherFactory = func(cfg nats.PublisherConfig, logger watermill.LoggerAdapter) (message.Publisher, error) {
	// Keep access to the actual connection for local readiness. Preserve
	// Watermill's publisher defaults before using its connection constructor.
	if cfg.Marshaler == nil {
		cfg.Marshaler = &nats.NATSMarshaler{}
	}
	if cfg.SubjectCalculator == nil {
		cfg.SubjectCalculator = nats.DefaultSubjectCalculator
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	conn, err := nc.Connect(cfg.URL, cfg.NatsOptions...)
	if err != nil {
		return nil, fmt.Errorf("connect Core NATS publisher: %w", err)
	}
	pub, err := nats.NewPublisherWithNatsConn(conn, cfg.GetPublisherPublishConfig(), logger)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return &corePublisher{Publisher: pub, conn: conn}, nil
}

// SubscriberFactory allows overriding the subscriber creation for testing.
var SubscriberFactory = func(cfg nats.SubscriberConfig, logger watermill.LoggerAdapter) (message.Subscriber, error) {
	conn, err := nc.Connect(cfg.URL, cfg.NatsOptions...)
	if err != nil {
		return nil, fmt.Errorf("connect Core NATS: %w", err)
	}
	s, err := nats.NewSubscriberWithNatsConn(conn, cfg.GetSubscriberSubscriptionConfig(), logger)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return &coreSubscriber{Subscriber: s, conn: conn}, nil
}

type corePublisher struct {
	*nats.Publisher
	conn *nc.Conn
}

// IsConnected also returns true for a draining connection, which can no
// longer accept new subscriptions. Only CONNECTED is ready for work.
func (p *corePublisher) TransportConnected() bool {
	return p != nil && p.conn != nil && p.conn.Status() == nc.CONNECTED
}
func (s *coreSubscriber) TransportConnected() bool {
	return s != nil && s.conn != nil && s.conn.Status() == nc.CONNECTED
}

// The publisher uses a different connection. A successful QueueSubscribe
// only writes to a local buffer. Wait for the broker's PONG after SUB before
// the router signals readiness, or the first message can be lost.
type coreSubscriber struct {
	*nats.Subscriber
	conn *nc.Conn
}

func (s *coreSubscriber) Subscribe(ctx context.Context, topic string) (<-chan *message.Message, error) {
	out, err := s.Subscriber.Subscribe(ctx, topic)
	if err != nil {
		return nil, err
	}
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.conn.FlushWithContext(wait); err != nil {
		return nil, fmt.Errorf("confirm Core NATS subscription: %w", err)
	}
	return out, nil
}

// Register registers the NATS transport with the default registry.
// This should be called from an init() function in an importing package,
// or explicitly before using the transport.
func Register() {
	transport.RegisterWithCapabilities(TransportName, Build, transport.NATSCapabilities)
}

// Build creates a new NATS transport.
func Build(ctx context.Context, cfg transport.Config, logger watermill.LoggerAdapter) (transport.Transport, error) {
	url := cfg.GetNATSURL()
	marshaler := &nats.NATSMarshaler{}
	var group string
	if c, ok := cfg.(interface{ GetNATSConsumerGroup() string }); ok {
		group = c.GetNATSConsumerGroup()
	}
	// Core NATS has no stream or JetStream consumer to bind to.
	core := nats.JetStreamConfig{Disabled: true}

	publisher, err := PublisherFactory(
		nats.PublisherConfig{
			JetStream: core,
			URL:       url,
			Marshaler: marshaler,
		},
		logger,
	)
	if err != nil {
		return transport.Transport{}, err
	}

	subscriber, err := SubscriberFactory(
		nats.SubscriberConfig{
			JetStream:        core,
			URL:              url,
			Unmarshaler:      marshaler,
			QueueGroupPrefix: group,
		},
		logger,
	)
	if err != nil {
		return transport.Transport{}, errors.Join(err, publisher.Close())
	}

	return transport.Transport{
		Publisher:  publisher,
		Subscriber: subscriber,
	}, nil
}

// Capabilities returns the capabilities of this transport.
func Capabilities() transport.Capabilities {
	return transport.NATSCapabilities
}
