package keep

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	_ "github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestClosedStoreLoopFilesOneDefectAfterTheGrace(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "state.db")
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	held := []string{"/dev/null"}
	var filed []invariants.Violation
	var out bytes.Buffer
	w := &ClosedStoreWatch{
		Store: storePath, Grace: time.Minute, Now: func() time.Time { return now }, Out: &out,
		Handles: func(int) ([]string, error) { return held, nil },
		File:    func(_ context.Context, v invariants.Violation) error { filed = append(filed, v); return nil },
	}
	ctx := context.Background()
	w.Observe(ctx, 10)
	now = now.Add(59 * time.Second)
	w.Observe(ctx, 10)
	if len(filed) != 0 {
		t.Fatalf("filed inside the grace: %v", filed)
	}
	now = now.Add(2 * time.Second)
	w.Observe(ctx, 10)
	w.Observe(ctx, 10)
	if len(filed) != 1 || filed[0].Kind != invariants.KindClosedStore || filed[0].Subject != storePath || !strings.Contains(filed[0].Observed, "process 10") {
		t.Fatalf("filed = %+v, want one closed-store violation naming the store and process", filed)
	}
	// Reopening the store ends the episode; a later closure is a new one.
	held = []string{storePath + "-wal"}
	w.Observe(ctx, 10)
	held = nil
	now = now.Add(time.Hour)
	w.Observe(ctx, 10)
	now = now.Add(2 * time.Minute)
	w.Observe(ctx, 10)
	if len(filed) != 2 {
		t.Fatalf("filed = %d after a second closure, want 2", len(filed))
	}
}

func TestClosedStoreLoopIgnoresAProcessWhoseHandlesCannotBeRead(t *testing.T) {
	now := time.Now()
	var filed int
	w := &ClosedStoreWatch{
		Store: "/x/state.db", Grace: time.Nanosecond, Now: func() time.Time { return now },
		Handles: func(int) ([]string, error) { return nil, errors.New("denied") },
		File:    func(context.Context, invariants.Violation) error { filed++; return nil },
	}
	w.Observe(context.Background(), 1)
	now = now.Add(time.Hour)
	w.Observe(context.Background(), 1)
	if filed != 0 {
		t.Fatal("an unreadable process was reported as closed")
	}
}

func TestClosedStoreLoopFilesTheDefectItemInTheStore(t *testing.T) {
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	// A real process that holds nothing on the store, observed through /proc.
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skip("no sleep binary")
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	w := &ClosedStoreWatch{Store: storePath, Grace: time.Second, Now: func() time.Time { return now }}
	w.Observe(ctx, cmd.Process.Pid)
	now = now.Add(5 * time.Second)
	w.Observe(ctx, cmd.Process.Pid)
	w.closedSince, w.reported = time.Time{}, false
	w.Observe(ctx, cmd.Process.Pid)
	now = now.Add(5 * time.Second)
	w.Observe(ctx, cmd.Process.Pid)
	r, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var n int
	if err := r.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("defect items = %d, want 1 however many times the closure was seen", n)
	}
	if _, err := os.Stat(storePath); err != nil {
		t.Fatal(err)
	}
}
