// Run with "go run ./examples/http". See docs/http-to-events.md for curl commands.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/drblury/protoflow"
)

const created = "orders.created"

type order struct {
	ID string `json:"id"`
}

// This small interface is enough to mount the same routes on an existing
// net/http server or a generated Hatch service.
type publisher interface {
	protoflow.JSONProducer
	Ready(context.Context) error
}

func routes(svc publisher) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if svc.Ready(r.Context()) != nil {
			http.Error(w, "starting or stopping", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /orders", func(w http.ResponseWriter, r *http.Request) {
		// A service with APIWeaver can use its existing request ID here.
		id := protoflow.NewEventID()
		w.Header().Set("X-Request-ID", id)
		ctx := protoflow.ContextWithCorrelationID(r.Context(), id)
		if svc.Ready(ctx) != nil {
			http.Error(w, "worker unavailable", http.StatusServiceUnavailable)
			return
		}
		next, err := readOrder(w, r)
		if err != nil {
			http.Error(w, "expected one JSON object with a nonempty id", http.StatusBadRequest)
			return
		}
		if err := svc.PublishJSON(ctx, created, next, protoflow.NewMetadata("origin", "http")); err != nil {
			http.Error(w, "publish failed", http.StatusServiceUnavailable)
			return
		}
		// The publisher accepted the order. The worker may still be running.
		w.WriteHeader(http.StatusAccepted)
	})
	return mux
}

func readOrder(w http.ResponseWriter, r *http.Request) (order, error) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	var next order
	if err := decoder.Decode(&next); err != nil {
		return order{}, err
	}
	next.ID = strings.TrimSpace(next.ID)
	if next.ID == "" || decoder.Decode(new(any)) != io.EOF {
		return order{}, errors.New("invalid order")
	}
	return next, nil
}

func newWorker(ctx context.Context, receive func(order, string)) (*protoflow.Service, error) {
	cfg := &protoflow.Config{PubSubSystem: "channel", HTTPBindHost: "127.0.0.1"}
	logger := protoflow.NewSlogServiceLogger(slog.Default())
	svc, err := protoflow.TryNewService(cfg, logger, ctx, protoflow.ServiceDependencies{})
	if err != nil {
		return nil, err
	}
	err = protoflow.RegisterJSONHandler(svc, protoflow.JSONHandlerRegistration[*order, struct{}]{
		Name: "receipt", ConsumeQueue: created,
		Handler: func(ctx context.Context, evt protoflow.JSONMessageContext[*order]) ([]protoflow.JSONMessageOutput[struct{}], error) {
			receive(*evt.Payload, protoflow.CorrelationIDFromContext(ctx))
			return nil, nil
		},
	})
	if err != nil {
		svc.Stop()
		return nil, err
	}
	return svc, nil
}

func run(ctx context.Context, port int, receive func(order, string)) error {
	if port < 1 || port > 65535 {
		return errors.New("port must be between 1 and 65535")
	}
	svc, err := newWorker(ctx, receive)
	if err != nil {
		return err
	}
	defer svc.Stop()
	svc.RegisterHTTPHandler(port, "/", routes(svc))
	return svc.Start(ctx)
}

func main() {
	port := flag.Int("port", 8080, "loopback HTTP port")
	flag.Parse()
	receive := func(next order, id string) {
		slog.Info("Order received", "order_id", next.ID, "request_id", id)
	}
	if err := run(context.Background(), *port, receive); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
