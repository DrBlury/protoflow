// Package kafka provides a Kafka transport for protoflow.
package kafka

import (
	"context"
	"errors"

	"github.com/IBM/sarama"
	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill-kafka/v3/pkg/kafka"
	"github.com/ThreeDotsLabs/watermill/message"

	"github.com/drblury/protoflow/transport"
)

// TransportName is the name used to register this transport.
const TransportName = "kafka"

// PublisherFactory allows overriding the publisher creation for testing.
var PublisherFactory = func(cfg kafka.PublisherConfig, logger watermill.LoggerAdapter) (message.Publisher, error) {
	return kafka.NewPublisher(cfg, logger)
}

// SubscriberFactory allows overriding the subscriber creation for testing.
var SubscriberFactory = func(cfg kafka.SubscriberConfig, logger watermill.LoggerAdapter) (message.Subscriber, error) {
	return kafka.NewSubscriber(cfg, logger)
}

// Register registers the Kafka transport with the default registry.
// This should be called from an init() function in an importing package,
// or explicitly before using the transport.
func Register() {
	transport.RegisterWithCapabilities(TransportName, Build, transport.KafkaCapabilities)
}

// Build creates a new Kafka transport.
func Build(ctx context.Context, cfg transport.Config, logger watermill.LoggerAdapter) (transport.Transport, error) {
	brokers := cfg.GetKafkaBrokers()
	consumerGroup := cfg.GetKafkaConsumerGroup()
	read, write := kafka.DefaultSaramaSubscriberConfig(), kafka.DefaultSaramaSyncPublisherConfig()
	if id, ok := cfg.(interface{ GetKafkaClientID() string }); ok && id.GetKafkaClientID() != "" {
		read.ClientID, write.ClientID = id.GetKafkaClientID(), id.GetKafkaClientID()
	}
	if offset, ok := cfg.(interface{ GetKafkaInitialOffset() string }); ok {
		switch offset.GetKafkaInitialOffset() {
		case "oldest":
			read.Consumer.Offsets.Initial = sarama.OffsetOldest
		case "newest":
			read.Consumer.Offsets.Initial = sarama.OffsetNewest
		}
	}

	publisher, err := PublisherFactory(
		kafka.PublisherConfig{
			OverwriteSaramaConfig: write,
			Brokers:               brokers,
			Marshaler:             kafka.DefaultMarshaler{},
		},
		logger,
	)
	if err != nil {
		return transport.Transport{}, err
	}

	subscriber, err := SubscriberFactory(
		kafka.SubscriberConfig{
			OverwriteSaramaConfig: read,
			Brokers:               brokers,
			Unmarshaler:           kafka.DefaultMarshaler{},
			ConsumerGroup:         consumerGroup,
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
	return transport.KafkaCapabilities
}
