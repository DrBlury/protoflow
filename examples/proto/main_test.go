package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSNSSQSDelivery(t *testing.T) {
	endpoint := os.Getenv("PROTOFLOW_TEST_MOTO_URL")
	if endpoint == "" {
		t.Skip("run scripts/test-brokers.sh to start Moto")
	}
	// Deliberately conflicting SDK defaults must never override the explicit
	// emulator address on either publisher or subscriber clients.
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_ENDPOINT_URL_SNS", "http://127.0.0.1:1")
	t.Setenv("AWS_ENDPOINT_URL_SQS", "http://127.0.0.1:1")
	t.Setenv("AWS_CONFIG_FILE", t.TempDir()+"/config")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", t.TempDir()+"/credentials")
	t.Setenv("AWS_PROFILE", "")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	require.NoError(t, run(ctx, endpoint))
}

func TestExampleRequiresDisposableLocalEndpoint(t *testing.T) {
	for _, raw := range []string{"https://sns.example", "http://127.0.0.1", "http://user@127.0.0.1:4566", "/bad"} {
		require.ErrorContains(t, run(t.Context(), raw), "disposable emulator")
	}
}
