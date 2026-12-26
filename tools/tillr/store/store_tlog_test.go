package store

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/tlog"
)

// fakeTlogSink collects tlog records in memory so a test can read what the store emitted.
type fakeTlogSink struct {
	mu      sync.Mutex
	records []string
}

func (f *fakeTlogSink) sink(b []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, string(b))
	return nil
}

func (f *fakeTlogSink) joined() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.records, "\n")
}

// With tlog enabled for the store, a write emits a store span carrying its operation and
// retry count, and an owner's checkpoint emits a store.wal span carrying its outcome and
// frame counts. Both reach the injected sink, so an operator can read the store's work
// from the log alone.
func TestStoreWriteAndWALSpansReachInjectedSink(t *testing.T) {
	sink := &fakeTlogSink{}
	closeLog, err := tlog.Init(tlog.Config{Levels: "store=trace", Sink: sink.sink})
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "board.sqlite3")
	s, err := Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *Tx) error {
		_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('tlog', '1') ON CONFLICT(key) DO UPDATE SET value = meta.value || '1'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	owner, err := OwnCheckpoints(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Close(ctx); err != nil {
		t.Fatal(err)
	}
	closeLog()
	out := sink.joined()
	for _, needle := range []string{
		`"module":"store","msg":"span.end","op":"write","outcome":"ok"`,
		`"retries":0`,
		`"module":"store.wal","msg":"span.end","op":"checkpoint"`,
		`"frames":`,
		`"dur_ms":`,
	} {
		if !strings.Contains(out, needle) {
			t.Errorf("tlog output missing %s:\n%s", needle, out)
		}
	}
}

// With tlog off, the same store work reaches no sink and the write still commits.
func TestStoreWritesEmitNothingWhenTlogDisabled(t *testing.T) {
	sink := &fakeTlogSink{}
	closeLog, err := tlog.Init(tlog.Config{Levels: "", Sink: sink.sink})
	if err != nil {
		t.Fatal(err)
	}
	defer closeLog()
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "board.sqlite3"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *Tx) error {
		_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('tlog', '1')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	closeLog()
	if got := sink.joined(); got != "" {
		t.Fatalf("disabled tlog wrote records: %s", got)
	}
}
