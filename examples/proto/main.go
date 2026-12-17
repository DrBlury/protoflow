// Package main sends an order through two SNS topics and their SQS queues on
// a disposable local emulator. The example creates resources on that emulator.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sns"

	"github.com/drblury/protoflow"
	"github.com/drblury/protoflow/examples/models"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	endpoint := os.Getenv("PROTOFLOW_TEST_MOTO_URL")
	if endpoint == "" {
		endpoint = "http://127.0.0.1:4566"
	}
	err := run(ctx, endpoint)
	cancel()
	if err != nil {
		slog.Error("local SNS/SQS example failed", "error", err)
		os.Exit(1)
	}
	fmt.Println("Order A-1042 processed through both SNS topics and SQS queues")
}

// Create only unique topics on a loopback emulator with disposable keys.
// Watermill subscribes a queue named after each topic.
func setup(ctx context.Context, endpoint, input, output string) (*protoflow.Config, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.User != nil ||
		endpoint != "http://127.0.0.1:"+u.Port() {
		return nil, errors.New("use a disposable emulator at http://127.0.0.1:PORT")
	}
	cfg := &protoflow.Config{
		PubSubSystem: "aws", AWSRegion: "us-east-1", AWSEndpoint: endpoint,
		AWSAccessKeyID: "test", AWSSecretAccessKey: "test",
	}
	client := sns.NewFromConfig(aws.Config{
		Region: cfg.AWSRegion, BaseEndpoint: aws.String(endpoint),
		Credentials: credentials.NewStaticCredentialsProvider(cfg.AWSAccessKeyID, cfg.AWSSecretAccessKey, ""),
	})
	for _, topic := range []string{input, output} {
		result, err := client.CreateTopic(ctx, &sns.CreateTopicInput{Name: &topic})
		if err != nil {
			return nil, err
		}
		id, err := arn.Parse(aws.ToString(result.TopicArn))
		if err != nil {
			return nil, err
		}
		cfg.AWSAccountID = id.AccountID
	}
	return cfg, nil
}

func run(ctx context.Context, endpoint string) error {
	id := protoflow.NewEventID()
	input, output := "orders-created-"+id, "orders-processed-"+id
	cfg, err := setup(ctx, endpoint, input, output)
	if err != nil {
		return err
	}
	svc, err := protoflow.TryNewService(cfg, protoflow.NewSlogServiceLogger(slog.Default()), ctx, protoflow.ServiceDependencies{})
	if err != nil {
		return err
	}
	defer svc.Stop()
	receipt := make(chan bool, 1)
	if err := register(svc, input, output, id, receipt); err != nil {
		return err
	}

	done := make(chan error, 1)
	go func() { done <- svc.Start(ctx) }()
	if err = svc.WaitReady(ctx); err == nil {
		order := &models.OrderCreated{OrderId: "A-1042", Customer: "Example"}
		err = svc.PublishProto(protoflow.ContextWithCorrelationID(ctx, id), input, order, nil)
	}
	if err == nil {
		select {
		case valid := <-receipt:
			if !valid {
				err = errors.New("order receipt or correlation ID did not match")
			}
		case <-ctx.Done():
			err = ctx.Err()
		case stopped := <-done:
			return errors.Join(errors.New("service stopped before delivery"), stopped)
		}
	}
	svc.Stop()
	return errors.Join(err, <-done)
}

func register(svc *protoflow.Service, input, output, id string, receipt chan<- bool) error {
	err := protoflow.RegisterProtoHandler(svc, protoflow.ProtoHandlerRegistration[*models.OrderCreated]{
		Name: "process-order", ConsumeQueue: input, PublishQueue: output,
		Handler: func(_ context.Context, evt protoflow.ProtoMessageContext[*models.OrderCreated]) ([]protoflow.ProtoMessageOutput, error) {
			return []protoflow.ProtoMessageOutput{{
				Message:  &models.OrderProcessed{OrderId: evt.Payload.GetOrderId(), Status: "processed"},
				Metadata: evt.Metadata.With("event_version", "v1"),
			}}, nil
		},
		Options: []protoflow.ProtoHandlerOption{protoflow.WithPublishMessageTypes(&models.OrderProcessed{})},
	})
	if err != nil {
		return err
	}
	return protoflow.RegisterProtoHandler(svc, protoflow.ProtoHandlerRegistration[*models.OrderProcessed]{
		Name: "confirm-order", ConsumeQueue: output,
		Handler: func(ctx context.Context, evt protoflow.ProtoMessageContext[*models.OrderProcessed]) ([]protoflow.ProtoMessageOutput, error) {
			valid := evt.Payload.GetOrderId() == "A-1042" && evt.Payload.GetStatus() == "processed" &&
				evt.Metadata["event_version"] == "v1" && protoflow.CorrelationIDFromContext(ctx) == id
			select {
			case receipt <- valid:
			default:
			}
			return nil, nil
		},
	})
}
