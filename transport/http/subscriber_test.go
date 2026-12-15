package http

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/stretchr/testify/require"
)

type testHTTPConfig struct{ mockConfig }

func (*testHTTPConfig) GetHTTPMaxMessageBytes() int64 { return 12 }

func TestHTTPSubscriberLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	cfg := &testHTTPConfig{mockConfig{httpServerAddress: "127.0.0.1:0"}}
	tr, err := Build(ctx, cfg, watermill.NopLogger{})
	require.NoError(t, err)
	defer func() { require.NoError(t, tr.Publisher.Close()) }()
	defer func() { require.NoError(t, tr.Subscriber.Close()) }()
	addr := tr.Subscriber.(*subscriber).server.Addr
	cfg.httpServerAddress = addr
	_, err = Build(ctx, cfg, watermill.NopLogger{})
	require.ErrorContains(t, err, addr)
	topic := "orders.created"
	out, err := tr.Subscriber.Subscribe(ctx, topic)
	require.NoError(t, err)
	_, err = tr.Subscriber.Subscribe(ctx, "/"+topic)
	require.Error(t, err)
	send := func(body string) int {
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/"+topic, strings.NewReader(body))
		if err != nil {
			return -1
		}
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			return -1
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		return res.StatusCode
	}
	require.Equal(t, 413, send("this message exceeds twelve bytes"))
	for _, status := range []int{200, 500, 503} {
		result := make(chan int, 1)
		go func() { result <- send("ok") }()
		var m *message.Message
		select {
		case m = <-out:
			require.NotNil(t, m)
		case <-ctx.Done():
			t.Fatal("delivery timeout")
		}
		require.NotEmpty(t, m.UUID)
		require.Equal(t, "ok", string(m.Payload))
		switch status {
		case 200:
			m.Ack()
		case 500:
			m.Nack()
		case 503:
			require.NoError(t, tr.Subscriber.Close())
		}
		require.Equal(t, status, <-result)
	}
	select {
	case _, open := <-out:
		require.False(t, open)
	case <-ctx.Done():
		t.Fatal("subscription still open")
	}
	_, err = tr.Subscriber.Subscribe(ctx, "late")
	require.ErrorIs(t, err, http.ErrServerClosed)
}
