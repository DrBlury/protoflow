package journal_test

import (
	"database/sql"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/drblury/protoflow/journal"
	"github.com/stretchr/testify/require"
)

func TestCommandDigest(t *testing.T) {
	digest := func(s string) string {
		t.Helper()
		d, err := journal.CommandDigest(json.RawMessage(s))
		require.NoError(t, err)
		require.Len(t, d, 64)
		return d
	}
	first := digest(`{"z":[1,2],"a":{"y":true,"x":9007199254740993}}`)
	require.Equal(t, first, digest(`{ "a": {"x":9007199254740993, "y":true}, "z":[1, 2] }`))
	require.NotEqual(t, first, digest(`{"z":[1,2],"a":{"y":true,"x":9007199254740992}}`))
	require.NotEqual(t, first, digest(`{"z":[2,1],"a":{"y":true,"x":9007199254740993}}`))
	require.NotEqual(t, digest(`1`), digest(`1.0`))
	_, err := journal.CommandDigest(math.NaN())
	require.Error(t, err)
}

func TestVerifiedHistory(t *testing.T) {
	withDatabase(t, func(t *testing.T, db *sql.DB, cfg journal.Config) {
		ctx := t.Context()
		j, err := journal.Open[adjust, stock](ctx, db, cfg)
		require.NoError(t, err)
		a, _, err := j.Submit(ctx, "store", "secret-idempotency-key", adjust{Delta: 9})
		require.NoError(t, err)
		b, _, err := j.Submit(ctx, "store", "another-key", adjust{Delta: -11})
		require.NoError(t, err)
		_, err = j.Consume(ctx, event{ID: a.ID, Scope: "store", Sequence: 1, Command: adjust{Delta: 9}}, apply)
		require.NoError(t, err)
		basic, err := j.History(ctx, "store", 0, 10)
		require.NoError(t, err)
		require.Len(t, basic, 2)
		raw, err := json.Marshal(basic)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "command_sha256")
		for i, delta := range []int64{9, -11} {
			entries, e := j.HistoryWithDigest(ctx, "store", int64(i), 1)
			require.NoError(t, e)
			require.Len(t, entries, 1)
			require.Equal(t, basic[i], entries[0].Operation)
			want, e := journal.CommandDigest(adjust{Delta: delta})
			require.NoError(t, e)
			require.Equal(t, want, entries[0].CommandSHA256)
			data, e := json.Marshal(entries)
			require.NoError(t, e)
			require.NotContains(t, string(data), "delta")
			require.NotContains(t, string(data), "secret-idempotency-key")
		}
		require.Equal(t, b.ID, basic[1].ID)
		empty, err := j.HistoryWithDigest(ctx, "other", 0, 10)
		require.NoError(t, err)
		require.Equal(t, []journal.HistoryEntry{}, empty)
		_, err = j.HistoryWithDigest(ctx, "store", -1, 1)
		require.Error(t, err)
		_, err = j.HistoryWithDigest(ctx, strings.Repeat("x", 65), 0, 1)
		require.ErrorIs(t, err, journal.ErrInvalid)
	})
}
