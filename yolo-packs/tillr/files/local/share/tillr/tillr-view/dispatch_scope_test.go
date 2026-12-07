package main

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestReadDispatchIntakeSources(t *testing.T) {
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (
			key TEXT PRIMARY KEY,
			value_json TEXT NOT NULL,
			source TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			updated_by TEXT NOT NULL
		)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by) VALUES('dispatch_intake_sources','["request","idea","generated"]','operator','2026-12-07T15:00:00Z','whale')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	got, err := readDispatchIntakeSources(ctx, storePath)
	if err != nil {
		t.Fatalf("readDispatchIntakeSources: %v", err)
	}
	if !slices.Equal(got, []string{"request", "idea", "generated"}) {
		t.Fatalf("got %v, want [request idea generated]", got)
	}
}

func TestPrintWaitingQuietDispatchScope(t *testing.T) {
	rows := []waitingRow{
		{ItemID: "item-design-a", Class: "parked", Where: "queue", Why: "intake-source-paused: sync-design", Mover: "the owner; change or clear dispatch_intake_sources with tillr-drain dispatch-scope --all"},
		{ItemID: "item-plan-b", Class: "parked", Where: "queue", Why: "intake-source-paused: sync-plan", Mover: "the owner; change or clear dispatch_intake_sources with tillr-drain dispatch-scope --all"},
	}
	var out bytes.Buffer
	quiet := waitingQuietState{Roadmaps: []string{"docs/tillr/roadmap.md"}}
	if err := printWaitingWithQuiet(&out, rows, quiet); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "nothing draining, nothing needs you; 2 items parked by dispatch scope.") ||
		!strings.Contains(got, "next: run tillr-drain dispatch-scope --all to resume roadmap items, or file an in-scope item.") {
		t.Fatalf("dispatch-scope quiet output:\n%s", got)
	}
}
