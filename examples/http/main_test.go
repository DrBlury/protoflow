package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/drblury/protoflow"
)

func TestRequestReachesWorker(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type receipt struct{ orderID, requestID string }
	received := make(chan receipt, 2)
	svc, err := newWorker(ctx, func(next order, id string) {
		received <- receipt{next.ID, id}
	})
	require.NoError(t, err)
	defer svc.Stop()
	server := httptest.NewServer(routes(svc))
	defer server.Close()

	request := func(method, path, body string, status int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("X-Request-ID", "untrusted")
		req.Header.Set("Content-Type", "application/json")
		res, err := server.Client().Do(req)
		require.NoError(t, err)
		require.NoError(t, res.Body.Close())
		require.Equal(t, status, res.StatusCode)
		return res.Header.Get("X-Request-ID")
	}
	request("GET", "/readyz", "", 503)
	request("POST", "/orders", `{"id":"skipped"}`, 503)
	done := make(chan error, 1)
	go func() { done <- svc.Start(ctx) }()
	require.NoError(t, svc.WaitReady(ctx))
	request("GET", "/readyz", "", 204)
	for _, payload := range []string{"", `{}`, `{"id":" "}`, `{"id":"A","extra":1}`, `{"id":"A"}{}`, strings.Repeat("x", 17<<10)} {
		request("POST", "/orders", payload, 400)
	}
	id := request("POST", "/orders", `{"id":"A-1042"}`, 202)
	require.NotEmpty(t, id)
	require.NotEqual(t, "untrusted", id)
	select {
	case got := <-received:
		require.Equal(t, receipt{"A-1042", id}, got)
	case <-ctx.Done():
		t.Fatal("accepted order did not reach the consumer")
	}
	svc.Stop()
	require.NoError(t, <-done)
	request("GET", "/readyz", "", 503)
	require.Empty(t, received)
}

type unavailablePublisher struct{}

func (unavailablePublisher) Ready(context.Context) error { return nil }
func (unavailablePublisher) PublishJSON(context.Context, string, any, protoflow.Metadata) error {
	return errors.New("broker unavailable")
}

func TestPublishFailure(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/orders", strings.NewReader(`{"id":"A"}`))
	rec := httptest.NewRecorder()
	routes(unavailablePublisher{}).ServeHTTP(rec, req)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.NotContains(t, rec.Body.String(), "broker unavailable")
}
