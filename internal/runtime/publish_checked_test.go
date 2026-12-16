package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/wrapperspb"

	errspkg "github.com/drblury/protoflow/internal/runtime/errors"
	handlerpkg "github.com/drblury/protoflow/internal/runtime/handlers"
	metadatapkg "github.com/drblury/protoflow/internal/runtime/metadata"
)

func checkedInt32(t *testing.T, s *Service) {
	t.Helper()
	err := RegisterProtoRoutes(s, Routes{Inputs: []string{"drop", "pickup"}}, handlerpkg.ProtoHandlerRegistration[*wrapperspb.Int32Value]{
		Name: "scan",
		Handler: func(context.Context, handlerpkg.ProtoMessageContext[*wrapperspb.Int32Value]) ([]handlerpkg.ProtoMessageOutput, error) {
			t.Error("publish called a consumer")
			return nil, nil
		},
	})
	require.NoError(t, err)
}

func TestCheckedPublicationChecksEachTypedInput(t *testing.T) {
	s := newTestService(t)
	dst := &recordingPublisher{}
	s.publisher = dst
	checkedInt32(t, s)
	require.NoError(t, RegisterJSONRoutes(s, Routes{Inputs: []string{"pickup", "json"}}, handlerpkg.JSONHandlerRegistration[*uint32, int]{
		Name: "unsigned",
		Handler: func(context.Context, handlerpkg.JSONMessageContext[*uint32]) ([]handlerpkg.JSONMessageOutput[int], error) {
			t.Error("publish called a consumer")
			return nil, nil
		},
	}))
	ctx := ContextWithCorrelationID(t.Context(), "req-7")
	md := metadatapkg.Metadata{"origin": "test"}
	for _, tc := range []struct {
		topic  string
		value  any
		format string
	}{
		{"drop", int64(2147483648), "protobuf"},
		{"pickup", -1, "JSON"},
		{"json", -1, "JSON"},
		{"drop", "private-example", "protobuf"},
	} {
		err := s.PublishCheckedJSON(ctx, tc.topic, tc.value, md)
		var dec *errspkg.DecodeError
		require.ErrorAs(t, err, &dec)
		require.ErrorIs(t, err, errspkg.ErrUnprocessable)
		require.Equal(t, tc.format, dec.Format)
		require.NotContains(t, err.Error(), "private-example")
	}
	require.Empty(t, dst.topics)
	for _, topic := range []string{"drop", "pickup", "json", "external"} {
		require.NoError(t, s.PublishCheckedJSON(ctx, topic, 42, md))
	}
	require.NoError(t, s.PublishJSON(ctx, "drop", "plain", nil))
	require.Equal(t, []string{"drop", "pickup", "json", "external", "drop"}, dst.topics)
	require.Equal(t, "req-7", messageCorrelation(dst.messages[0]))
	require.Equal(t, "test", dst.messages[0].Metadata.Get("origin"))
	require.Len(t, md, 1)
}

type oneEncoding struct{ calls atomic.Int32 }

func (p *oneEncoding) MarshalJSON() ([]byte, error) {
	count := p.calls.Add(1)
	return []byte(fmt.Sprint(count)), nil
}

func TestCheckedPublicationErrorsAndBytes(t *testing.T) {
	s := newTestService(t)
	dst := &recordingPublisher{}
	s.publisher = dst
	checkedInt32(t, s)
	var zero *Service
	require.ErrorIs(t, zero.PublishCheckedJSON(t.Context(), "drop", false, nil), errspkg.ErrServiceRequired)
	require.ErrorIs(t, s.PublishCheckedJSON(t.Context(), "", false, nil), errspkg.ErrTopicRequired)
	require.ErrorIs(t, s.PublishCheckedJSON(t.Context(), "drop", nil, nil), errspkg.ErrEventPayloadRequired)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	val := new(oneEncoding)
	require.ErrorIs(t, s.PublishCheckedJSON(ctx, "drop", val, nil), context.Canceled)
	require.Empty(t, dst.topics)
	require.Zero(t, val.calls.Load())
	// Under -race Sonic also invokes encoding/json to detect unsafe reads.
	// Use a single ordinary publication as the encoder's reference behavior.
	plain := new(oneEncoding)
	require.NoError(t, s.PublishJSON(t.Context(), "drop", plain, nil))
	require.NoError(t, s.PublishCheckedJSON(t.Context(), "drop", val, nil))
	require.Positive(t, plain.calls.Load())
	require.Equal(t, plain.calls.Load(), val.calls.Load())
	require.Len(t, dst.messages, 2)
	require.Equal(t, dst.messages[0].Payload, dst.messages[1].Payload)
	dst.err = errors.New("offline")
	require.ErrorIs(t, s.PublishCheckedJSON(t.Context(), "drop", 9, nil), dst.err)
	s.stopped = true
	require.ErrorIs(t, s.PublishCheckedJSON(t.Context(), "drop", 9, nil), errspkg.ErrServiceStopped)
}

func TestCheckedPublicationConcurrent(t *testing.T) {
	s := newTestService(t)
	checkedInt32(t, s)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			ctx := ContextWithCorrelationID(t.Context(), fmt.Sprint(i))
			if err := s.PublishCheckedJSON(ctx, "drop", i, nil); err != nil {
				t.Error(err)
			}
			if err := s.PublishCheckedJSON(ctx, "pickup", true, nil); !errors.Is(err, errspkg.ErrUnprocessable) {
				t.Errorf("expected decode error: %v", err)
			}
		})
	}
	wg.Wait()
	require.Len(t, s.publisher.(*testPublisher).Topics(), 40)
}
