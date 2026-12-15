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
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// This example demonstrates DLQ (Dead Letter Queue) metrics collection.
// It shows how to:
// - Track messages sent to the DLQ using protoflow.DLQMetrics
// - Count successful forwards per topic after exhausting retries
// - Export metrics to Prometheus

var (
	// Simulated error for demonstration
	ErrProcessingFailed = errors.New("message processing failed")
)

// buildMiddlewares creates the middleware chain with DLQ tracking.
func buildMiddlewares(dlqMetrics *protoflow.DLQMetrics) []protoflow.MiddlewareRegistration {
	return []protoflow.MiddlewareRegistration{
		protoflow.CorrelationIDMiddleware(),
		protoflow.PoisonQueueWithMetrics(func(err error) bool { return errors.Is(err, ErrProcessingFailed) }, dlqMetrics),
		protoflow.RetryMiddleware(protoflow.RetryMiddlewareConfig{
			MaxRetries:      2,
			InitialInterval: 100 * time.Millisecond,
		}),
		protoflow.RecovererMiddleware(),
	}
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	logger := protoflow.NewSlogServiceLogger(slog.New(slog.NewJSONHandler(os.Stdout, nil)))

	dlqMetrics := protoflow.NewDLQMetrics(prometheus.DefaultRegisterer)
	if err := dlqMetrics.Register(); err != nil {
		logger.Error("failed to register DLQ metrics", err, nil)
	}

	cfg := &protoflow.Config{PubSubSystem: "channel", PoisonQueue: "dlq.poison", HTTPBindHost: "127.0.0.1"}
	svc := protoflow.NewService(cfg, logger, ctx, protoflow.ServiceDependencies{
		DisableDefaultMiddlewares: true,
		Middlewares:               buildMiddlewares(dlqMetrics),
	})

	defer svc.Stop()
	svc.RegisterHTTPHandler(2112, "/metrics", promhttp.Handler())
	if err := protoflow.RegisterMessageHandler(svc, protoflow.MessageHandlerRegistration{
		Name:         "flaky-processor",
		ConsumeQueue: "dlq.incoming",
		Handler:      createFlakyHandler(logger),
	}); err != nil {
		panic(err)
	}

	go publishTestMessages(ctx, svc, logger)
	go printMetricsPeriodically(ctx, dlqMetrics, logger)

	if err := svc.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("service stopped with error", err, nil)
	}
	printSnapshot(dlqMetrics, logger)
}

// createFlakyHandler creates a handler that fails for certain messages
func createFlakyHandler(logger protoflow.ServiceLogger) func(msg *message.Message) ([]*message.Message, error) {
	return func(msg *message.Message) ([]*message.Message, error) {
		// Simulate failures for messages marked as "should_fail"
		if msg.Metadata.Get("should_fail") == "true" {
			logger.Info("❌ Handler failing (simulated)", protoflow.LogFields{
				"message_id": msg.UUID,
			})
			return nil, ErrProcessingFailed
		}

		logger.Info("✅ Handler succeeded", protoflow.LogFields{
			"message_id": msg.UUID,
		})
		return nil, nil
	}
}

func publishTestMessages(ctx context.Context, svc *protoflow.Service, logger protoflow.ServiceLogger) {
	if err := svc.WaitReady(ctx); err != nil {
		slog.Error("worker startup failed", "error", err)
		return
	}

	logger.Info("📤 Publishing test messages (some will fail)...", nil)

	for i := 0; i < 10; i++ {
		select {
		case <-ctx.Done():
			return
		default:
		}

		msg := message.NewMessage(protoflow.CreateULID(), []byte(fmt.Sprintf("message-%d", i)))
		msg.Metadata = message.Metadata{
			"event_source":         "dlq_metrics_example",
			"event_message_schema": "dlq.TestMessageV1",
		}

		// Make every 3rd message fail
		if i%3 == 0 {
			msg.Metadata.Set("should_fail", "true")
		}

		if err := svc.Publish(ctx, "dlq.incoming", msg); err != nil {
			logger.Error("failed to publish", err, nil)
		}

		time.Sleep(300 * time.Millisecond)
	}
}

func printMetricsPeriodically(ctx context.Context, metrics *protoflow.DLQMetrics, logger protoflow.ServiceLogger) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			printSnapshot(metrics, logger)
		}
	}
}

func printSnapshot(metrics *protoflow.DLQMetrics, logger protoflow.ServiceLogger) {
	snapshot := metrics.GetSnapshot()
	logger.Info("📊 DLQ Metrics Snapshot", protoflow.LogFields{
		"total_messages": snapshot.TotalMessages,
		"total_replayed": snapshot.TotalReplayed,
		"total_purged":   snapshot.TotalPurged,
		"topics_tracked": len(snapshot.TopicMetrics),
	})

	for topic, tm := range snapshot.TopicMetrics {
		logger.Info(fmt.Sprintf("   Topic: %s", topic), protoflow.LogFields{
			"current":  tm.MessagesCurrent,
			"received": tm.MessagesReceived,
			"replayed": tm.MessagesReplayed,
		})
	}
}
