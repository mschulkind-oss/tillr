package tlog

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseLevelsResolutionAndValidation(t *testing.T) {
	levels, err := ParseLevels("all=off,drain=info,drain.pass=trace")
	if err != nil {
		t.Fatal(err)
	}
	l := &logger{levels: levels}
	if resolve(l, DrainPass) != Trace {
		t.Fatal("exact selector")
	}
	if resolve(l, DrainHeavy) != Info {
		t.Fatal("ancestor selector")
	}
	if resolve(l, Store) != Off {
		t.Fatal("all selector")
	}
	for _, bad := range []string{"unknown=debug", "all=info,all=off", "store=verbose"} {
		if _, err := ParseLevels(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
func TestDisabledDoesNotCreateFiles(t *testing.T) {
	root := t.TempDir()
	closeFn, err := Init(Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	Event(context.Background(), Store, Info, "unused")
	if _, err := os.Stat(filepath.Join(root, ".tillr", "logs")); !os.IsNotExist(err) {
		t.Fatalf("logs exists: %v", err)
	}
}
func TestEventsUseInjectedSink(t *testing.T) {
	var got []string
	_, err := Init(Config{Levels: "store=trace", Sink: func(b []byte) error { got = append(got, string(b)); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, span := Start(context.Background(), Store, Info, "read")
	Event(ctx, Store, Info, "inside")
	span.End("ok")
	span.End("again")
	l := current.Load()
	l.close()
	current.Store(nil)
	if len(got) != 3 {
		t.Fatalf("records=%d", len(got))
	}
	joined := strings.Join(got, "\n")
	for _, needle := range []string{"trace_id", "span_id", "parent_span_id", "dur_ms"} {
		if !strings.Contains(joined, needle) {
			t.Errorf("missing %s", needle)
		}
	}
}
func TestRotationCapsRetainedBytes(t *testing.T) {
	root := t.TempDir()
	closeFn, err := Init(Config{Root: root, Binary: "unit", Levels: "store=info", MaxBytes: 900, SegmentBytes: 240, MaxRecordBytes: 200})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		Event(context.Background(), Store, Info, "event", Int("n", i))
	}
	closeFn()
	current.Store(nil)
	dir := filepath.Join(root, ".tillr", "logs")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "unit.jsonl") {
			info, _ := entry.Info()
			total += info.Size()
		}
	}
	if total > 900 {
		t.Fatalf("retained %d bytes", total)
	}
}
func TestQueueDropsWithoutBlocking(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	_, err := Init(Config{Levels: "store=info", Queue: 1, Sink: func([]byte) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	Event(context.Background(), Store, Info, "first")
	<-entered
	Event(context.Background(), Store, Info, "queued")
	Event(context.Background(), Store, Info, "dropped")
	if n := current.Load().dropped.Load(); n != 1 {
		t.Fatalf("dropped=%d", n)
	}
	close(release)
	current.Load().close()
	current.Store(nil)
}
func TestEventDuringCloseDoesNotSendOnClosedQueue(t *testing.T) {
	inClock := make(chan struct{})
	releaseClock := make(chan struct{})
	var first atomic.Bool
	_, err := Init(Config{Levels: "store=info", Sink: func([]byte) error { return nil }, Clock: func() time.Time {
		if first.CompareAndSwap(false, true) {
			close(inClock)
			<-releaseClock
		}
		return time.Unix(0, 0)
	}})
	if err != nil {
		t.Fatal(err)
	}
	l := current.Load()
	done := make(chan struct{})
	go func() {
		defer close(done)
		Event(context.Background(), Store, Info, "racing")
	}()
	<-inClock
	l.close()
	close(releaseClock)
	<-done
	if current.Load() != nil {
		t.Fatal("close left the logger installed")
	}
}
