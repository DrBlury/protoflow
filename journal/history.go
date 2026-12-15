package journal

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
)

// HistoryEntry is an operation with a digest of its stored command. Restrict
// access to trusted readers. A digest can disclose low-entropy inputs by guessing.
type HistoryEntry struct {
	Operation
	CommandSHA256 string `json:"command_sha256"`
}

// CommandDigest returns the lowercase SHA-256 of a command's compact JSON
// with sorted object names. It preserves array order and JSON number spellings.
// Pass the same typed value used with Submit. Validate untrusted JSON before
// decoding it, in particular, reject duplicate object names.
func CommandDigest(command any) (string, error) {
	raw, err := json.Marshal(command)
	if err != nil {
		return "", err
	}
	return digestJSON(raw)
}

func digestJSON(raw []byte) (string, error) {
	if !json.Valid(raw) {
		return "", errors.New("invalid stored command JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return "", err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// History returns up to limit decisions and pending commands in acceptance
// order after a sequence cursor. An empty scope returns an empty page.
func (j *Journal[C, S]) History(ctx context.Context, scope string, after int64, limit int) ([]Operation, error) {
	rows, err := j.historyRows(ctx, scope, after, limit, false)
	if err != nil {
		return nil, err
	}
	return readPage(rows, limit, func(row scanner) (Operation, error) { return scan(row) })
}

// HistoryWithDigest is History with a digest of each command as stored at
// admission. The digest can be compared to CommandDigest without reading
// the key or payload over the wire. It is not a signature.
func (j *Journal[C, S]) HistoryWithDigest(ctx context.Context, scope string, after int64, limit int) ([]HistoryEntry, error) {
	rows, err := j.historyRows(ctx, scope, after, limit, true)
	if err != nil {
		return nil, err
	}
	return readPage(rows, limit, func(row scanner) (HistoryEntry, error) {
		var raw []byte
		op, err := scan(row, &raw)
		if err != nil {
			return HistoryEntry{}, err
		}
		digest, err := digestJSON(raw)
		return HistoryEntry{Operation: op, CommandSHA256: digest}, err
	})
}

func (j *Journal[C, S]) historyRows(ctx context.Context, scope string, after int64, limit int, withDigest bool) (*sql.Rows, error) {
	if !scopePattern.MatchString(scope) {
		return nil, ErrInvalid
	}
	if after < 0 || limit < 1 || limit > 100 {
		return nil, errors.New("use a non-negative cursor and a limit between 1 and 100")
	}
	fields := columns
	if withDigest {
		fields += ",payload"
	}
	return j.db.QueryContext(ctx, j.bind(`SELECT `+fields+` FROM protoflow_commands WHERE topic=? AND scope=? AND position>? ORDER BY position LIMIT ?`), j.cfg.Topic, scope, after, limit)
}

func readPage[T any](rows *sql.Rows, limit int, read func(scanner) (T, error)) ([]T, error) {
	defer func() { _ = rows.Close() }()
	page := make([]T, 0, limit)
	for rows.Next() {
		item, err := read(rows)
		if err != nil {
			return nil, err
		}
		page = append(page, item)
	}
	return page, rows.Err()
}
