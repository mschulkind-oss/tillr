package store_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestQueryPressureRecorderNormalizesExplainsAndCountsRows(t *testing.T) {
	s, err := store.InitFixture(context.Background(), filepath.Join(t.TempDir(), "pressure.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE query_pressure_rows(id INTEGER PRIMARY KEY, label TEXT NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO query_pressure_rows(id,label) VALUES(1,'indexed'),(2,'unindexed')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	capture := store.StartQueryPressureCapture()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		for _, id := range []int{1, 2} {
			var label string
			if err := r.QueryRow(`SELECT label FROM query_pressure_rows WHERE id = ?`, id).Scan(&label); err != nil {
				return err
			}
		}
		rows, err := r.Query(`SELECT id FROM query_pressure_rows WHERE label = ?`, "indexed")
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
		}
		return rows.Close()
	}); err != nil {
		t.Fatal(err)
	}
	snapshot := capture.Stop()
	if len(snapshot.Statements) != 3 {
		t.Fatalf("statements = %+v, want the read stamp plus indexed and unindexed skeletons", snapshot.Statements)
	}
	var sawRepeat bool
	for _, stmt := range snapshot.Statements {
		if store.NormalizeSQL(stmt.SQL) == "select label from query_pressure_rows where id = ?" {
			sawRepeat = stmt.Executions == 2 && stmt.Rows == 2
		}
	}
	if !sawRepeat || snapshot.Queries != 4 || snapshot.Rows != 4 {
		t.Fatalf("capture=%+v, want the stamp plus 3 query executions and rows", snapshot)
	}

	var plans []store.QueryPressurePlan
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		plans, err = store.ExplainQueryPlans(r, snapshot)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var scanSeen, searchSeen bool
	for _, plan := range plans {
		if plan.FullScan() {
			scanSeen = true
		} else if len(plan.Detail) > 0 {
			searchSeen = true
		}
	}
	if !scanSeen || !searchSeen {
		t.Fatalf("plans did not expose both indexed search and full-scan detail: %+v", plans)
	}
}
