package main

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/notify"
)

var (
	sharedViewOnce sync.Once
	sharedViewBin  string
	sharedViewErr  error

	sharedItemOnce sync.Once
	sharedItemBin  string
	sharedItemErr  error
)

func builtViewBinary(t *testing.T) string {
	t.Helper()
	if bin := os.Getenv("TILLR_VIEW_TEST_SHARED_BIN"); bin != "" {
		return bin
	}
	sharedViewOnce.Do(func() {
		dir, err := os.MkdirTemp("", "tillr-view-bin-")
		if err != nil {
			sharedViewErr = err
			return
		}
		bin := filepath.Join(dir, "tillr-view")
		if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
			sharedViewErr = fmt.Errorf("%v\n%s", err, out)
			return
		}
		sharedViewBin = bin
	})
	if sharedViewErr != nil {
		t.Fatalf("building tillr-view: %v", sharedViewErr)
	}
	return sharedViewBin
}

func builtItemBinary(t *testing.T) string {
	t.Helper()
	sharedItemOnce.Do(func() {
		dir, err := os.MkdirTemp("", "tillr-item-bin-")
		if err != nil {
			sharedItemErr = err
			return
		}
		bin := filepath.Join(dir, "tillr-item")
		cmd := exec.Command("go", "build", "-o", bin, ".")
		cmd.Dir = "../tillr-item"
		if out, err := cmd.CombinedOutput(); err != nil {
			sharedItemErr = err
			_ = out
			return
		}
		sharedItemBin = bin
	})
	if sharedItemErr != nil {
		t.Fatalf("building tillr-item: %v", sharedItemErr)
	}
	return sharedItemBin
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
