package tlog

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseLevelsResolutionAndValidation(t *testing.T) {
	levels, err := ParseLevels("all=off,drain=info,drain.pass=verbose")
	if err != nil {
		t.Fatal(err)
	}
	l := &logger{levels: levels}
	if resolve(l, DrainPass) != TraceLevel {
		t.Fatal("exact selector")
	}
	if resolve(l, DrainHeavy) != Info {
		t.Fatal("ancestor selector")
	}
	if resolve(l, Store) != Off {
		t.Fatal("all selector")
	}
	for _, bad := range []string{"unknown=debug", "all=info,all=off", "store=loud"} {
		if _, err := ParseLevels(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
func TestTraceAliasEmitsCanonicalTraceAndRegistersWatchModules(t *testing.T) {
	var got []string
	closeFn, err := Init(Config{Levels: "watch.rule=verbose", Sink: func(b []byte) error {
		got = append(got, string(b))
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	Trace(context.Background(), WatchRule, "selected")
	closeFn()
	current.Store(nil)
	if len(got) != 1 || !strings.Contains(got[0], `"level":"trace"`) {
		t.Fatalf("verbose record = %q", got)
	}
	registered := RegisteredModules()
	for _, module := range []Module{WatchPoll, WatchRule, WatchDelivery, WatchTriage, WatchWake} {
		found := false
		for _, candidate := range registered {
			found = found || candidate == module
		}
		if !found {
			t.Errorf("module %q is not registered", module)
		}
	}
}

func TestChildSpanPropagatesContext(t *testing.T) {
	var records []map[string]any
	closeFn, err := Init(Config{Levels: "store=debug", Sink: func(b []byte) error {
		var record map[string]any
		if err := json.Unmarshal(b, &record); err != nil {
			return err
		}
		records = append(records, record)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	parentCtx, parent := Start(context.Background(), Store, Debug, "parent")
	childCtx, child := Start(parentCtx, Store, Debug, "child")
	Event(childCtx, Store, Debug, "inside")
	child.End("ok")
	parent.End("ok")
	closeFn()
	current.Store(nil)
	if len(records) != 5 {
		t.Fatalf("records=%d, want 5", len(records))
	}
	traceID, _ := records[0]["trace_id"].(string)
	parentID, _ := records[0]["span_id"].(string)
	if traceID == "" || parentID == "" {
		t.Fatalf("parent ids missing: %#v", records[0])
	}
	for _, record := range records[2:] {
		if record["trace_id"] != traceID {
			t.Fatalf("trace id changed: %#v", record)
		}
	}
	if records[1]["parent_span_id"] != parentID {
		t.Fatalf("child parent = %v, want %s", records[1]["parent_span_id"], parentID)
	}
}

func TestEnabledUsesModuleOverrides(t *testing.T) {
	closeFn, err := Init(Config{Levels: "all=debug,store=warn,store.wal=trace", Sink: func([]byte) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	if Enabled(Store, Info) || !Enabled(Store, Warn) {
		t.Fatal("store override did not replace all=debug")
	}
	if !Enabled(StoreWAL, TraceLevel) || !Enabled(DrainPass, Debug) || Enabled(DrainPass, TraceLevel) {
		t.Fatal("module resolution did not honor exact, ancestor, and all selectors")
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
func TestConcurrentWritersRotateWithinBudget(t *testing.T) {
	root := t.TempDir()
	closeFn, err := Init(Config{Root: root, Binary: "unit", Levels: "store=info", MaxBytes: 1200, SegmentBytes: 300, MaxRecordBytes: 200, Queue: 4096})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for writer := 0; writer < 8; writer++ {
		wg.Add(1)
		go func(writer int) {
			defer wg.Done()
			for n := 0; n < 100; n++ {
				Event(context.Background(), Store, Info, "event", Int("writer", writer), Int("n", n))
			}
		}(writer)
	}
	wg.Wait()
	closeFn()
	current.Store(nil)
	dir := filepath.Join(root, ".tillr", "logs")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	var segments int
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "unit.jsonl") {
			info, _ := entry.Info()
			total += info.Size()
			segments++
		}
	}
	if total > 1200 {
		t.Fatalf("retained %d bytes", total)
	}
	if segments < 2 {
		t.Fatalf("rotation produced %d segments", segments)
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
