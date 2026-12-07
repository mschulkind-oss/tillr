package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/internal/cli"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestExportImportCLI(t *testing.T) {
	ctx := context.Background()
	srcDir := t.TempDir()
	srcDB := filepath.Join(srcDir, "state.db")
	s, err := store.Open(ctx, srcDB, true)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at, rank) VALUES ('item-cli-1', 'CLI item', 'in-queue', ?, 'a')`, at.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	outFile := filepath.Join(t.TempDir(), "queue-export.json")
	if code := cli.Run([]string{"export", "--store", srcDB, "--out", outFile}); code != record.ExitOK {
		t.Fatalf("export failed with code %d", code)
	}
	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	var env record.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	if env.Kind != item.QueueExportKind || env.RecordVersion != 1 {
		t.Fatalf("unexpected envelope: kind=%q version=%d", env.Kind, env.RecordVersion)
	}

	dstDir := t.TempDir()
	dstDB := filepath.Join(dstDir, "state.db")
	dst, err := store.Open(ctx, dstDB, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = dst.Close()

	if code := cli.Run([]string{"import", "--store", dstDB, "--input", outFile, "--now", "2026-12-02T12:00:00Z"}); code != record.ExitOK {
		t.Fatalf("import failed with code %d", code)
	}

	dst, err = store.OpenRead(ctx, dstDB)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if err := dst.ReadTx(ctx, func(r *store.Reader) error {
		var title, rank string
		if err := r.QueryRow(`SELECT title, rank FROM items WHERE item_id = 'item-cli-1'`).Scan(&title, &rank); err != nil {
			return err
		}
		if title != "CLI item" || rank != "a" {
			t.Fatalf("unexpected imported item: title=%q rank=%q", title, rank)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
