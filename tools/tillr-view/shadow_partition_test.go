package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

func TestShadowStatePartition(t *testing.T) {
	shadowMu.Lock()
	shadowDigest = ""
	shadowMu.Unlock()
	path := filepath.Join(t.TempDir(), "state.db")
	s0, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s0.WriteTx(context.Background(), func(tx *store.Tx) error {
		return item.SeedItems(tx,
			item.SeedItem{ItemID: "stuck", State: "blocked"},
			item.SeedItem{ItemID: "fine", State: "in-queue"},
		)
	}); err != nil {
		s0.Close()
		t.Fatal(err)
	}
	s0.Close()
	writeStore(t, path, func(db *sql.DB) {
		for _, q := range []string{
			`CREATE TABLE IF NOT EXISTS runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT NOT NULL, backend TEXT NOT NULL, state TEXT NOT NULL, started_at INTEGER NOT NULL, finished_at INTEGER NOT NULL)`,
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('r1','stuck','l1','b','running',1,0)`,
		} {
			mustExec(t, db, q)
		}
	})
	s, err := store.Open(context.Background(), path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var lines []string
	read := func() {
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			shadowStatePartition(r, func(l string) { lines = append(lines, l) })
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	read()
	read()
	if len(lines) != 1 {
		t.Fatalf("diagnostics = %d, want one for an unchanged mismatch: %v", len(lines), lines)
	}
	for _, want := range []string{`"drain.state-partition-mismatch"`, `"blocked-with-running-attempt"`, `"source":"view"`, `"item_id":"stuck"`} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("diagnostic lacks %s: %s", want, lines[0])
		}
	}
}
