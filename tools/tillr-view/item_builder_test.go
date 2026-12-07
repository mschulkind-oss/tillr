package main

import (
	"database/sql"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/testbin"
)

var (
	sharedViewBinary = testbin.New("tillr-view", ".", ".")
	sharedItemBinary = testbin.New("tillr-item", "../tillr-item", ".")
)

func builtViewBinary(t *testing.T) string {
	t.Helper()
	return sharedViewBinary.Path(t)
}

func builtItemBinary(t *testing.T) string {
	t.Helper()
	return sharedItemBinary.Path(t)
}

func seedItems(t *testing.T, exec item.SQLExecutor, items ...item.SeedItem) {
	t.Helper()
	if err := item.SeedItems(exec, items...); err != nil {
		t.Fatalf("seeding items: %v", err)
	}
}

func (h *serveHarness) seed(items ...item.SeedItem) {
	h.t.Helper()
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		h.t.Fatalf("opening the store to seed items: %v", err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		h.t.Fatalf("beginning seed tx: %v", err)
	}
	defer tx.Rollback() //nolint:errcheck
	if err := item.SeedItems(tx, items...); err != nil {
		h.t.Fatalf("seeding items: %v", err)
	}
	if err := tx.Commit(); err != nil {
		h.t.Fatalf("committing seed tx: %v", err)
	}
	_ = notify.Publish(h.store, notify.Frame{Topic: notify.TopicQueueChanged})
}
