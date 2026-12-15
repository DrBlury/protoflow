package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/drblury/protoflow"
)

// This example demonstrates the SQLite transport with features like:
// - Persistent message queue stored in a local database
// - Delayed message processing (schedule jobs for the future)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	logger := protoflow.NewSlogServiceLogger(slog.New(slog.NewJSONHandler(os.Stdout, nil)))

	// Keep this example isolated from any existing database in the checkout.
	dir, err := os.MkdirTemp("", "protoflow-sqlite-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	cfg := &protoflow.Config{
		PubSubSystem: "sqlite",
		SQLiteFile:   filepath.Join(dir, "events.db"),
		PoisonQueue:  "sqlite.poison",
		// Note: For testing, use ":memory:" for an in-memory database
	}

	svc := protoflow.NewService(cfg, logger, ctx, protoflow.ServiceDependencies{})
	defer svc.Stop()

	// Register a handler for immediate jobs
	err = protoflow.RegisterMessageHandler(svc, protoflow.MessageHandlerRegistration{
		Name:         "immediate-processor",
		ConsumeQueue: "sqlite.jobs",
		Handler:      createHandler(logger, "immediate"),
	})
	if err != nil {
		panic(err)
	}

	// Register a handler for delayed/scheduled jobs
	err = protoflow.RegisterMessageHandler(svc, protoflow.MessageHandlerRegistration{
		Name:         "scheduled-processor",
		ConsumeQueue: "sqlite.scheduled",
		Handler:      createHandler(logger, "scheduled"),
	})
	if err != nil {
		panic(err)
	}

	// Publish some sample messages
	go publishExampleMessages(ctx, svc, logger)

	if err := svc.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("service stopped with error", err, nil)
	}

	logger.Info("SQLite example completed", nil)
}

func createHandler(logger protoflow.ServiceLogger, handlerType string) func(msg *message.Message) ([]*message.Message, error) {
	return func(msg *message.Message) ([]*message.Message, error) {
		logger.Info(fmt.Sprintf("📥 [%s] Processing message", handlerType), protoflow.LogFields{
			"message_id":   msg.UUID,
			"payload":      string(msg.Payload),
			"processed_at": time.Now().Format(time.RFC3339),
		})
		return nil, nil
	}
}

func publishExampleMessages(ctx context.Context, svc *protoflow.Service, logger protoflow.ServiceLogger) {
	if err := svc.WaitReady(ctx); err != nil {
		slog.Error("worker startup failed", "error", err)
		return
	}

	// 1. Publish immediate jobs
	logger.Info("📤 Publishing immediate jobs...", nil)
	for i := 0; i < 3; i++ {
		msg := message.NewMessage(protoflow.CreateULID(), []byte(fmt.Sprintf("immediate-job-%d", i)))
		msg.Metadata = message.Metadata{
			"event_source":         "sqlite_example",
			"event_message_schema": "sqlite.JobV1",
		}
		if err := svc.Publish(ctx, "sqlite.jobs", msg); err != nil {
			logger.Error("failed to publish", err, nil)
		}
	}

	// 2. Publish delayed jobs - these will only be processed after the delay
	logger.Info("📤 Publishing delayed jobs (will process in 3 seconds)...", nil)
	for i := 0; i < 2; i++ {
		msg := message.NewMessage(protoflow.CreateULID(), []byte(fmt.Sprintf("scheduled-job-%d", i)))
		msg.Metadata = message.Metadata{
			"event_source":         "sqlite_example",
			"event_message_schema": "sqlite.ScheduledJobV1",
			// The magic: set protoflow_delay to schedule future processing
			"protoflow_delay": "3s", // Will be available for processing after 3 seconds
		}
		if err := svc.Publish(ctx, "sqlite.scheduled", msg); err != nil {
			logger.Error("failed to publish", err, nil)
		}
	}

	logger.Info("⏰ Immediate jobs will process now, scheduled jobs in ~3 seconds", nil)

}
