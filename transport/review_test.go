package transport

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDeadLetterFilter(t *testing.T) {
	for _, f := range []DeadLetterFilter{{}, {ID: 8}, {MessageID: "delivery:1"}, {CorrelationID: strings.Repeat("a", 256)}} {
		require.True(t, f.Valid())
	}
	for _, f := range []DeadLetterFilter{{ID: -1}, {ID: 1, MessageID: "m"}, {ID: 1, CorrelationID: "c"}, {MessageID: "m", CorrelationID: "c"}, {MessageID: "a b"}, {CorrelationID: "a\nb"}, {MessageID: strings.Repeat("x", 257)}} {
		require.False(t, f.Valid())
	}
}

func TestReviewedIdentity(t *testing.T) {
	d := DeadLetter{ID: 1, MessageID: "a", CorrelationID: "b", FailedAt: time.Now(), RetryCount: 1}
	before := d.Revision("in")
	require.Regexp(t, "^[0-9a-f]{64}$", before)
	require.NotEqual(t, before, d.Revision("other"))
	shifted := d
	shifted.FailedAt = shifted.FailedAt.In(time.FixedZone("local", 8*3600))
	require.Equal(t, before, shifted.Revision("in"))
	for _, change := range []func(*DeadLetter){
		func(e *DeadLetter) { e.ID++ },
		func(e *DeadLetter) { e.MessageID = "m" },
		func(e *DeadLetter) { e.CorrelationID = "c" },
		func(e *DeadLetter) { e.RetryCount++ },
		func(e *DeadLetter) { e.FailedAt = e.FailedAt.Add(time.Nanosecond) },
	} {
		item := d
		change(&item)
		require.NotEqual(t, before, item.Revision("in"))
	}
}
