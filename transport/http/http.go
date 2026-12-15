// Package http provides an HTTP transport for protoflow.
package http

import (
	"context"
	"errors"
	nethttp "net/http"
	"strings"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill-http/v2/pkg/http"
	"github.com/ThreeDotsLabs/watermill/message"

	"github.com/drblury/protoflow/transport"
)

// TransportName is the name used to register this transport.
const TransportName = "http"

// PublisherFactory allows overriding the publisher creation for testing.
var PublisherFactory = func(config http.PublisherConfig, logger watermill.LoggerAdapter) (message.Publisher, error) {
	return http.NewPublisher(config, logger)
}

// SubscriberFactory allows overriding the subscriber creation for testing.
var SubscriberFactory = func(addr string, config http.SubscriberConfig, logger watermill.LoggerAdapter) (message.Subscriber, error) {
	return newSubscriber(addr, config.UnmarshalMessageFunc, logger)
}

// Register registers the HTTP transport with the default registry.
// This should be called from an init() function in an importing package,
// or explicitly before using the transport.
func Register() {
	transport.RegisterWithCapabilities(TransportName, Build, transport.HTTPCapabilities)
}

// Build creates a new HTTP transport.
func Build(ctx context.Context, cfg transport.Config, logger watermill.LoggerAdapter) (transport.Transport, error) {
	serverAddr := cfg.GetHTTPServerAddress()
	publisherURL := strings.TrimRight(cfg.GetHTTPPublisherURL(), "/") + "/"
	limit := int64(8 << 20)
	if c, ok := cfg.(interface{ GetHTTPMaxMessageBytes() int64 }); ok && c.GetHTTPMaxMessageBytes() > 0 {
		limit = c.GetHTTPMaxMessageBytes()
	}

	publisher, err := PublisherFactory(
		http.PublisherConfig{
			Client:                            &nethttp.Client{Timeout: 15 * time.Second},
			DoNotLogResponseBodyOnServerError: true,
			MarshalMessageFunc: func(topic string, msg *message.Message) (*nethttp.Request, error) {
				req, err := http.DefaultMarshalMessageFunc(publisherURL+strings.TrimLeft(topic, "/"), msg)
				if err != nil {
					return nil, err
				}
				return req.WithContext(msg.Context()), nil
			},
		},
		logger,
	)
	if err != nil {
		return transport.Transport{}, err
	}

	subscriber, err := SubscriberFactory(
		serverAddr,
		http.SubscriberConfig{
			UnmarshalMessageFunc: func(topic string, r *nethttp.Request) (*message.Message, error) {
				r.Body = nethttp.MaxBytesReader(nil, r.Body, limit)
				return http.DefaultUnmarshalMessageFunc(topic, r)
			},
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
	return transport.HTTPCapabilities
}
