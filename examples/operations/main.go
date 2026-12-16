// The parcel exercise is a disposable local service. Two order sources fan
// out to a label printer and an audit log. Its first print fails once.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/drblury/protoflow"
	"github.com/drblury/protoflow/dashboard"
)

type parcel struct {
	Reference string `json:"reference"`
	Source    string `json:"source"`
}
type dispatch = protoflow.JSONHandlerRegistration[*parcel, *parcel]
type incoming = protoflow.JSONMessageContext[*parcel]
type outgoing = protoflow.JSONMessageOutput[*parcel]

func register(svc *protoflow.Service) error {
	routes := protoflow.Routes{Inputs: []string{"orders.shop", "orders.web"}, Outputs: []string{"labels.print", "shipments.audit"}}
	err := protoflow.RegisterJSONRoutes(svc, routes, dispatch{
		Name: "dispatch",
		Handler: func(ctx context.Context, in incoming) ([]outgoing, error) {
			next := *in.Payload
			next.Source = protoflow.InputTopic(ctx)
			return []outgoing{{Message: &next}}, nil
		},
	})
	if err != nil {
		return err
	}
	var offline atomic.Bool
	offline.Store(true)
	if err = protoflow.RegisterJSONHandler(svc, dispatch{
		Name: "label-printer", ConsumeQueue: "labels.print",
		Handler: func(_ context.Context, in incoming) ([]outgoing, error) {
			if in.Payload.Reference == "parcel-1001" {
				if offline.Swap(false) {
					return nil, errors.New("label printer missed first delivery")
				}
				slog.Info("Printed the recovered label", "reference", in.Payload.Reference)
			}
			return nil, nil
		},
	}); err != nil {
		return err
	}
	return protoflow.RegisterJSONHandler(svc, dispatch{
		Name: "shipment-audit", ConsumeQueue: "shipments.audit",
		Handler: func(_ context.Context, in incoming) ([]outgoing, error) {
			if in.Payload.Source == "" {
				return nil, errors.New("missing intake channel")
			}
			return nil, nil
		},
	})
}

func main() {
	port := flag.Int("port", 8081, "local dashboard port")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := demo(ctx, *port); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("Parcel demo stopped", "error", err)
		os.Exit(1)
	}
}

func demo(ctx context.Context, port int) error {
	if port < 1 || port > 65535 {
		return errors.New("choose a port between 1 and 65535")
	}
	dir, err := os.MkdirTemp("", "protoflow-parcels-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	key := os.Getenv("PROTOFLOW_OPERATIONS_TOKEN")
	access := "Use the PROTOFLOW_OPERATIONS_TOKEN you set before starting the parcel demo."
	if key == "" {
		access = "Open the private token file printed by the parcel demo in your terminal. Paste the value from that file below."
		key = rand.Text() + rand.Text()
		file := filepath.Join(dir, "operator-token")
		if err = os.WriteFile(file, []byte(key+"\n"), 0600); err != nil {
			return err
		}
		fmt.Println("Private token file for this run:", file)
	}
	cfg := &protoflow.Config{PubSubSystem: "sqlite", SQLiteFile: filepath.Join(dir, "queue.db"),
		WebUIEnabled: true, WebUIPort: port, HTTPBindHost: "127.0.0.1", OperationsToken: key, OperationsReadToken: os.Getenv("PROTOFLOW_OPERATIONS_READ_TOKEN")}
	// Skip in-handler retries so the first failed label reaches the transport DLQ.
	guide := dashboard.Guide{
		FirstMessage: "The demo sends its own orders. Open Live flow to follow a recent request.",
		ReadAccess:   access,
		ReplayAccess: "Start with the waiting label. Review its message ID before replaying it.",
	}
	if cfg.OperationsReadToken != "" {
		guide.ReadAccess = "To inspect this demo, use PROTOFLOW_OPERATIONS_READ_TOKEN from your environment."
		guide.ReplayAccess = "For replay only. " + access
	}
	deps := protoflow.ServiceDependencies{Dashboard: dashboard.WithGuide("Parcel dispatch", guide), DisableDefaultMiddlewares: true,
		Middlewares: []protoflow.MiddlewareRegistration{protoflow.CorrelationIDMiddleware(), protoflow.RecovererMiddleware()}}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	svc, err := protoflow.TryNewService(cfg, protoflow.NewSlogServiceLogger(logger), ctx, deps)
	if err != nil {
		return err
	}
	defer svc.Stop()
	if err = register(svc); err != nil {
		return err
	}
	return run(ctx, svc, port)
}

func run(parent context.Context, svc *protoflow.Service, port int) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- svc.StartContext(ctx) }()
	if err := svc.WaitReady(ctx); err != nil {
		cancel()
		return errors.Join(err, <-done)
	}
	fmt.Printf("Open http://127.0.0.1:%d/ and select Dead letters, then labels.print.\n", port)
	tick := time.NewTicker(1200 * time.Millisecond)
	defer tick.Stop()
	for n := 1001; ; n++ {
		id := fmt.Sprintf("parcel-%d", n)
		source := []string{"orders.shop", "orders.web"}[n%2]
		if err := svc.PublishJSON(protoflow.ContextWithCorrelationID(ctx, id), source, &parcel{Reference: id}, nil); err != nil {
			cancel()
			return errors.Join(err, <-done)
		}
		select {
		case <-tick.C:
		case err := <-done:
			return err
		case <-ctx.Done():
			return <-done
		}
	}
}
