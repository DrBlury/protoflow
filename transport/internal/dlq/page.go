// Package dlq reads bounded operator summaries for the SQL transports.
package dlq

import (
	"context"
	"database/sql"
	"errors"

	"github.com/drblury/protoflow/transport"
)

// Scan accepts only the projected fields, never the body or unfiltered metadata.
func Scan(row interface{ Scan(...any) error }) (transport.DeadLetter, error) {
	var d transport.DeadLetter
	err := row.Scan(&d.ID, &d.MessageID, &d.CorrelationID, &d.FailedAt, &d.RetryCount)
	d.FailedAt = d.FailedAt.UTC()
	return d, err
}

// Where builds one static predicate from a filter. The caller supplies
// constants for the transport's JSON projection and parameter syntax.
// Values are always separate query arguments.
func Where(f transport.DeadLetterFilter, correlation, marker string) (string, []any, error) {
	switch {
	case !f.Valid():
		return "", nil, errors.New("invalid dead-letter filter")
	case f.ID != 0:
		return " AND id = " + marker, []any{f.ID}, nil
	case f.MessageID != "":
		return " AND uuid = " + marker, []any{f.MessageID}, nil
	case f.CorrelationID != "":
		return " AND " + correlation + " = " + marker, []any{f.CorrelationID}, nil
	default:
		return "", nil, nil
	}
}

// Page returns a snapshot, including the total even when the page is empty.
func Page(ctx context.Context, db *sql.DB, count, page, topic string, limit, offset int, filter ...any) ([]transport.DeadLetter, int64, error) {
	if topic == "" || limit < 1 || limit > 100 || offset < 0 || offset > 1_000_000 {
		return nil, 0, errors.New("invalid dead-letter page")
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var total int64
	args := append([]any{topic}, filter...)
	if err := tx.QueryRowContext(ctx, count, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := tx.QueryContext(ctx, page, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := make([]transport.DeadLetter, 0, limit)
	for rows.Next() {
		entry, err := Scan(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return items, total, tx.Commit()
}

// Counts reads the two-column result of a scoped GROUP BY query. The entire
// topic set is one bound value, including names with commas or quotes.
func Counts(ctx context.Context, db *sql.DB, query string, topics any, filter ...any) (map[string]int64, error) {
	rows, err := db.QueryContext(ctx, query, append([]any{topics}, filter...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]int64)
	for rows.Next() {
		var topic string
		var n int64
		if err := rows.Scan(&topic, &n); err != nil {
			return nil, err
		}
		result[topic] = n
	}
	return result, rows.Err()
}
