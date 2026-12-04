package idempotency

import (
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/testutil"
)

// TestPruneIndexMigration asserts migration 010 created the composite index
// idempotency_receipts_prune over (state, created_at): the columns Prune filters
// on, equality column first. Without it every sweep full-scans the receipt
// table, which only ever grows between sweeps.
func TestPruneIndexMigration(t *testing.T) {
	db := testutil.DB(t)

	var table, indexSQL string
	if err := db.QueryRow(
		`SELECT tbl_name, sql FROM sqlite_master
		  WHERE type = 'index' AND name = 'idempotency_receipts_prune'`,
	).Scan(&table, &indexSQL); err != nil {
		t.Fatalf("index idempotency_receipts_prune missing: %v", err)
	}
	if table != "idempotency_receipts" {
		t.Errorf("index on table %q, want idempotency_receipts", table)
	}
	if got, want := strings.ToLower(indexSQL), "(state, created_at)"; !strings.Contains(
		strings.Join(strings.Fields(got), " "), want) {
		t.Errorf("index DDL %q does not cover %s", indexSQL, want)
	}

	var unique, partial int
	var origin string
	if err := db.QueryRow(
		`SELECT "unique", origin, partial FROM pragma_index_list('idempotency_receipts')
		  WHERE name = 'idempotency_receipts_prune'`,
	).Scan(&unique, &origin, &partial); err != nil {
		t.Fatalf("pragma_index_list idempotency_receipts_prune: %v", err)
	}
	if unique != 0 {
		t.Errorf("index is UNIQUE, want a plain index")
	}
	if partial != 0 {
		t.Errorf("index is partial (%d), want it to cover every state", partial)
	}
	if origin != "c" {
		t.Errorf("index origin = %q, want c (created by an explicit CREATE INDEX)", origin)
	}

	// pragma_index_info reports the indexed columns in key order (seqno).
	rows, err := db.Query(`SELECT cid, seqno, name FROM pragma_index_info('idempotency_receipts_prune') ORDER BY seqno`)
	if err != nil {
		t.Fatalf("pragma_index_info: %v", err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var name string
		var cid, seq int
		if err := rows.Scan(&cid, &seq, &name); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(cols) != 2 || cols[0] != "state" || cols[1] != "created_at" {
		t.Fatalf("index columns = %v, want [state created_at]", cols)
	}

	// The index must be usable by the settled-receipt delete, i.e. the planner
	// sees it as an addressing option for Prune's WHERE clause.
	var plan strings.Builder
	qe, err := db.Query(
		`EXPLAIN QUERY PLAN DELETE FROM idempotency_receipts WHERE state = 'done' AND created_at <= 1234567890`)
	if err != nil {
		t.Fatalf("explain prune delete: %v", err)
	}
	for qe.Next() {
		var id, parent, notused int
		var detail string
		if err := qe.Scan(&id, &parent, &notused, &detail); err != nil {
			qe.Close()
			t.Fatal(err)
		}
		plan.WriteString(detail)
		plan.WriteByte('\n')
	}
	if err := qe.Err(); err != nil {
		qe.Close()
		t.Fatal(err)
	}
	qe.Close()
	if !strings.Contains(plan.String(), "idempotency_receipts_prune") {
		t.Errorf("prune delete plan does not offer the index: %s", plan.String())
	}
}
