//go:build linux

package store_test

import (
	"context"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func rusageSelfWriteBytes() int64 {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	return max(0, int64(ru.Oublock)*512)
}

func TestReadOnlyOrderBySpillsZeroBytes(t *testing.T) {
	const ddl = `CREATE TABLE IF NOT EXISTS temp_store_sort_rows (k INTEGER NOT NULL, payload TEXT NOT NULL);`
	if err := store.RegisterDDL("temp-store-sort-test", ddl); err != nil {
		t.Fatalf("registering DDL: %v", err)
	}
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")

	w, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	payload := strings.Repeat("x", 4096)
	if err := w.WriteTx(ctx, func(tx *store.Tx) error {
		for i := range 1500 {
			if _, err := tx.Exec(`INSERT INTO temp_store_sort_rows (k, payload) VALUES (?, ?)`, i, payload); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		_ = w.Close()
		t.Fatalf("seeding rows: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close writable store: %v", err)
	}

	ro, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer ro.Close()

	before := rusageSelfWriteBytes()
	var count int
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM temp_store_sort_rows ORDER BY k DESC`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				return err
			}
			count++
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("ORDER BY query: %v", err)
	}
	after := rusageSelfWriteBytes()

	if count != 1500 {
		t.Fatalf("scanned %d rows, want 1500", count)
	}
	if delta := after - before; delta != 0 {
		t.Fatalf("read-only ORDER BY wrote %d disk bytes, want 0", delta)
	}
}
