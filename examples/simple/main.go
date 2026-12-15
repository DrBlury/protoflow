// Run with "go run ./examples/simple". No external broker is required.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/drblury/protoflow"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := run(ctx); err != nil {
		slog.Error("example failed", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	logger := protoflow.NewSlogServiceLogger(slog.Default())
	svc, err := protoflow.TryNewService(&protoflow.Config{PubSubSystem: "channel"}, logger, ctx, protoflow.ServiceDependencies{})
	if err != nil {
		return err
	}
	defer svc.Stop()

	received := make(chan string, 1)
	err = protoflow.RegisterMessageHandler(svc, protoflow.MessageHandlerRegistration{
		Name: "receipt", ConsumeQueue: "orders.created",
		Handler: func(msg *message.Message) ([]*message.Message, error) {
			received <- string(msg.Payload)
			return nil, nil
		},
	})
	if err != nil {
		return err
	}

	// A listener or subscription failure wakes WaitReady immediately.
	done := make(chan error, 1)
	go func() { done <- svc.Start(ctx) }()
	if err := svc.WaitReady(ctx); err != nil {
		svc.Stop()
		return errors.Join(err, <-done)
	}

	msg := message.NewMessage(protoflow.NewEventID(), []byte("order-1042"))
	if err := svc.Publish(ctx, "orders.created", msg); err != nil {
		svc.Stop()
		return errors.Join(err, <-done)
	}
	select {
	case order := <-received:
		fmt.Println("Receipt created for", order)
	case <-ctx.Done():
		return errors.Join(ctx.Err(), <-done)
	case err := <-done:
		return errors.Join(errors.New("stopped before delivery"), err)
	}
	svc.Stop()
	return <-done
}
