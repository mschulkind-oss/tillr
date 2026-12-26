package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// renameBriefColumn breaks one query's column reference so its prepare step fails.
func renameBriefColumn(t *testing.T, storePath, table, from, to string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`ALTER TABLE ` + table + ` RENAME COLUMN ` + from + ` TO ` + to); err != nil {
		t.Fatalf("rename %s.%s: %v", table, from, err)
	}
}

func openBriefStoreForErrorTest(t *testing.T) (*store.Store, string) {
	t.Helper()
	storePath := filepath.Join(t.TempDir(), "state.db")
	seedEmptyBriefStore(t, storePath)
	s, err := store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, storePath
}

func TestOperatorBriefDrainingLanesScanFailureIsReturned(t *testing.T) {
	s, storePath := openBriefStoreForErrorTest(t)
	db, err := sql.Open("sqlite", "file:"+storePath)
	if err != nil {
		t.Fatal(err)
	}
	// A NULL lane_id cannot scan into a string, so the draining-lane list would be truncated.
	if _, err := db.Exec(`INSERT INTO lanes(lane_id, state) VALUES (NULL, 'draining')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	var brief operatorBrief
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		return populateWorkersAndCapacity(r, storePath, time.Now(), &brief)
	})
	if err == nil {
		t.Fatal("populateWorkersAndCapacity returned nil after draining-lane scan failed; lane list would look complete")
	}
}

func TestOperatorBriefBlockedItemsQueryFailureIsReturned(t *testing.T) {
	s, storePath := openBriefStoreForErrorTest(t)
	renameBriefColumn(t, storePath, "items", "state", "item_state")

	var aq briefAuthorityQueue
	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return populateAuthorityQueue(r, time.Now(), &aq)
	})
	if err == nil {
		t.Fatal("populateAuthorityQueue returned nil after blocked-items query failed; owner waits would look complete")
	}
}

func TestOperatorBriefFixerRunLookupFailureIsReturned(t *testing.T) {
	s, storePath := openBriefStoreForErrorTest(t)
	db, err := sql.Open("sqlite", "file:"+storePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES ('fixer-main-1', 'fixer', 'not-started', 0)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	renameBriefColumn(t, storePath, "runs", "lane_id", "runs_lane")

	var brief operatorBrief
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		return populateFixersAndQueue(r, time.Now(), &brief)
	})
	if err == nil {
		t.Fatal("populateFixersAndQueue returned nil after fixer run lookup failed")
	}
}
