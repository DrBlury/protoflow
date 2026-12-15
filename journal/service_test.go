package journal_test

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/drblury/protoflow"
	"github.com/drblury/protoflow/journal"
	"github.com/stretchr/testify/require"
)

// Carry the HTTP request ID through SQL, the actual Protoflow JSON codec,
// a broker message and the final decision. PostgreSQL uses a separate pool
// for the broker to ensure no in-process context can hide a wire-format bug.
func TestService(t *testing.T) {
	withDatabase(t, func(t *testing.T, db *sql.DB, cfg journal.Config) {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		config := &protoflow.Config{PubSubSystem: "channel"}
		if cfg.Dialect == journal.Postgres {
			config.PubSubSystem = "postgres"
			config.PostgresURL = os.Getenv("PROTOFLOW_TEST_POSTGRES_URL")
		}
		cfg.RetryAfter = 2 * time.Second
		j, err := journal.Open[adjust, stock](ctx, db, cfg)
		require.NoError(t, err)
		log := protoflow.NewSlogServiceLogger(slog.New(slog.DiscardHandler))
		svc, err := protoflow.TryNewService(config, log, ctx, protoflow.ServiceDependencies{})
		require.NoError(t, err)
		defer svc.Stop()
		delivered := make(chan string, 8)
		err = protoflow.RegisterJSONHandler(svc, protoflow.JSONHandlerRegistration[*event, *struct{}]{
			Name: "stock", ConsumeQueue: cfg.Topic,
			Handler: func(ctx context.Context, in protoflow.JSONMessageContext[*event]) ([]protoflow.JSONMessageOutput[*struct{}], error) {
				if _, err := j.Consume(ctx, *in.Payload, apply); err != nil {
					return nil, err
				}
				select {
				case delivered <- protoflow.CorrelationIDFromContext(ctx):
				case <-ctx.Done():
				}
				return nil, nil
			},
		})
		require.NoError(t, err)
		request := protoflow.ContextWithCorrelationID(ctx, "req.stock-7")
		op, _, err := j.Submit(request, "store", "restock", adjust{Delta: 9007199254740993})
		require.NoError(t, err)
		serviceDone, relayDone := make(chan error, 1), make(chan error, 1)
		go func() { serviceDone <- svc.StartContext(ctx) }()
		require.NoError(t, svc.WaitReady(ctx))
		relayCtx, stop := context.WithCancel(ctx)
		defer stop()
		go func() { relayDone <- j.Run(relayCtx, svc) }()
		select {
		case id := <-delivered:
			require.Equal(t, "req.stock-7", id)
		case <-ctx.Done():
			t.Fatal("command delivery timed out")
		}
		stop()
		require.ErrorIs(t, <-relayDone, context.Canceled)
		saved, err := j.Lookup(ctx, op.ID)
		require.NoError(t, err)
		require.Equal(t, journal.Applied, saved.State)
		require.Equal(t, op.CorrelationID, saved.CorrelationID)
		snap, err := j.Snapshot(ctx, "store")
		require.NoError(t, err)
		require.Equal(t, int64(9007199254740993), snap.Data.Units)
		svc.Stop()
		if err := <-serviceDone; !errors.Is(err, context.Canceled) {
			require.NoError(t, err)
		}
	})
}
