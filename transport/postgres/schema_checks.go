package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lib/pq"
)

// TableCheck lists the columns and unconditional unique keys expected by
// the application. Each key is a comma-separated list of column names.
type TableCheck struct {
	Name    string
	Columns []string
	Unique  []string
}

// VerifyTables checks permanent, WAL-logged tables, required columns and
// valid immediate unique indexes without reading application rows. It is
// deliberately narrower than a schema diff or a backup verification.
func VerifyTables(ctx context.Context, db SQL, schema string, tables []TableCheck) error {
	name, err := checkedSchema(schema)
	if err != nil {
		return err
	}
	wanted := make(map[string]TableCheck, len(tables))
	names := make([]string, 0, len(tables))
	for _, table := range tables {
		if table.Name == "" || wanted[table.Name].Name != "" {
			return errors.New("postgres: expected distinct table names")
		}
		wanted[table.Name] = table
		names = append(names, table.Name)
	}
	rows, err := db.QueryContext(ctx, catalogTables, strings.ToLower(name), pq.Array(names))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var table string
		var columns, keys []string
		if err = rows.Scan(&table, pq.Array(&columns), pq.Array(&keys)); err != nil {
			return err
		}
		if err = wanted[table].verify(columns, keys); err != nil {
			return err
		}
		delete(wanted, table)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, expected := range names {
		if _, ok := wanted[expected]; ok {
			return fmt.Errorf("postgres: missing permanent table %s.%s", name, expected)
		}
	}
	return nil
}

func (t TableCheck) verify(columns, keys []string) error {
	for _, col := range t.Columns {
		if !slices.Contains(columns, col) {
			return fmt.Errorf("postgres: missing column %s.%s", t.Name, col)
		}
	}
	for _, key := range t.Unique {
		if !slices.Contains(keys, key) {
			return fmt.Errorf("postgres: missing unique key %s(%s)", t.Name, key)
		}
	}
	return nil
}

const catalogTables = `
SELECT t.relname,
 ARRAY(SELECT a.attname FROM pg_catalog.pg_attribute a
  WHERE a.attrelid=t.oid AND a.attnum>0 AND NOT a.attisdropped),
 ARRAY(SELECT string_agg(a.attname,',' ORDER BY k.ordinality)
  FROM pg_catalog.pg_index i
  CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(num,ordinality)
  JOIN pg_catalog.pg_attribute a ON a.attrelid=t.oid AND a.attnum=k.num
  WHERE i.indrelid=t.oid AND i.indisvalid AND i.indisready AND i.indisunique AND i.indimmediate
  AND i.indpred IS NULL AND i.indexprs IS NULL AND k.ordinality<=i.indnkeyatts
  GROUP BY i.indexrelid)
 FROM pg_catalog.pg_class t JOIN pg_catalog.pg_namespace n ON n.oid=t.relnamespace
 WHERE n.nspname=$1 AND t.relname=ANY($2) AND t.relpersistence='p' AND t.relkind IN ('r','p')`

// VerifySchema requires the current migration history and the tables it
// protects. A copied history without its queue must fail closed.
func VerifySchema(ctx context.Context, db SQL, schema string) error {
	plan, err := InspectSchema(ctx, db, schema)
	if err != nil {
		return err
	}
	if len(plan.Pending) != 0 {
		return fmt.Errorf("postgres: run migrations first (current %d, required %d)", plan.Current, plan.Latest)
	}
	return verifyQueueTables(ctx, db, schema)
}

func verifyQueueTables(ctx context.Context, db SQL, schema string) error {
	return VerifyTables(ctx, db, schema, []TableCheck{
		{"schema_migrations", strings.Fields("version name sha256 applied_at"), []string{"version"}},
		{"messages", strings.Fields("id uuid topic payload metadata created_at available_at locked_until retry_count status claim_generation interruptions consecutive_interruptions recent_interruptions hold_requested review_generation"), []string{"id", "uuid"}},
		{"dead_letter_queue", strings.Fields("id uuid original_topic payload metadata error_message failed_at retry_count"), []string{"id"}},
		{"inbox", strings.Fields("identity_hash input_hash result created_at entry_kind"), []string{"identity_hash"}},
		{"activity", strings.Fields("id at kind instance handler topic message_id correlation_id duration_ms"), []string{"id"}},
		{"operations_audit", strings.Fields("id at service issuer actor action topic queue_id revision reason result"), []string{"id"}},
		{"operations_sessions", strings.Fields("digest scope subject memberships expires_at"), []string{"digest"}},
		{"subscriptions", strings.Fields("topic subscription queue_name created_at"), []string{"topic,subscription", "queue_name"}},
		{"workflows", strings.Fields("scope workflow_id kind state definition revision due_at period_us fired output_topic expiry_topic payload expected parts wake_id updated_at"), []string{"scope,workflow_id", "wake_id"}},
	})
}
