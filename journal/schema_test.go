package journal_test

import (
	"database/sql"
	"testing"

	"github.com/drblury/protoflow/journal"
	"github.com/stretchr/testify/require"
)

func TestPreappliedJournalSchema(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	cfg := journal.Config{Topic: "orders", Dialect: journal.SQLite, RequireSchema: true}
	_, err = journal.Open[adjust, stock](t.Context(), db, cfg)
	require.ErrorContains(t, err, "missing journal schema")
	_, err = db.Exec(journal.SchemaSQL())
	require.NoError(t, err)
	_, err = db.Exec("PRAGMA query_only=ON")
	require.NoError(t, err)
	_, err = journal.Open[adjust, stock](t.Context(), db, cfg)
	require.NoError(t, err)
}
