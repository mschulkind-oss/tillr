package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/readfacetiming"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/store"
)

func TestReadFaceTimingDefaultLoopDoesNotSpawnWhyChild(t *testing.T) {
	calls := 0
	l := &Loop{}
	l.actors.ReadFaceTiming.InitialDelay = 30 * time.Second
	l.actors.ReadFaceTiming.Executable = func() (string, error) {
		calls++
		return "/unused/tillr-drain", nil
	}
	l.actors.ReadFaceTiming.Slot.Timer = func(time.Duration) (<-chan time.Time, func()) {
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		return ch, func() {}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := l.startLoopReadFaceTimingActor(ctx)
	stop()
	if calls != 0 {
		t.Fatalf("default loop started the read-face executable %d times", calls)
	}
}

func TestReadFaceTimingLoopActorWiring(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	bin := filepath.Join(dir, "tillr-drain")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '{\"ok\":true}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	sampled := make(chan struct{}, 1)
	l := &Loop{
		cfg: LoopConfig{
			Store: storePath,
			Root:  dir,
			Now:   time.Now,
		},
	}
	l.actors.ReadFaceTiming.Faces = []string{"drain.why"}
	l.actors.ReadFaceTiming.Executable = func() (string, error) { return bin, nil }
	l.actors.ReadFaceTiming.Slot.Timer = func(d time.Duration) (<-chan time.Time, func()) {
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		return ch, func() {}
	}
	l.actors.ReadFaceTiming.OnSample = func(face string) {
		select {
		case sampled <- struct{}{}:
		default:
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	stop := l.startReadFaceTimingActor(ctx)
	defer func() {
		cancel()
		stop()
	}()

	select {
	case <-sampled:
	case <-time.After(hangGuard):
		t.Fatal("timed out waiting for loop read-face timing sample")
	}
	cancel()
	stop()

	if got := l.actors.ReadFaceTiming.Slot.Runs.Load(); got < 1 {
		t.Fatalf("Runs = %d, want >= 1", got)
	}

	rs, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatalf("open read: %v", err)
	}
	defer rs.Close()
	telemetryReader, err := telemetrydb.OpenRead(context.Background(), telemetrydb.SiblingPath(storePath))
	if err != nil {
		t.Fatalf("open telemetry: %v", err)
	}
	samples, err := telemetryReader.ReadByKind(context.Background(), ReadFaceTimingKind)
	if closeErr := telemetryReader.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatalf("query telemetry: %v", err)
	}
	var count int
	var payload readfacetiming.Payload
	for _, sample := range samples {
		if sample.ObjectType != "read_face" || sample.ObjectID != "drain.why" {
			continue
		}
		if err := json.Unmarshal(sample.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		count++
	}
	var stateCount int
	if err := rs.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, ReadFaceTimingKind).Scan(&stateCount)
	}); err != nil {
		t.Fatalf("query events: %v", err)
	}
	if stateCount != 0 {
		t.Fatalf("state.db read-face timing rows = %d, want 0", stateCount)
	}
	if count == 0 {
		t.Fatal("expected at least one drain.read-face-timing event")
	}
	if payload.Face != "drain.why" || payload.ExitCode != 0 || payload.OutputBytes == 0 {
		t.Fatalf("unexpected payload: %+v", payload)
	}
}

func TestReadFaceTimingLoopShutdownKillsChildAndWritesNoEvent(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	pidFile := filepath.Join(dir, "child.pid")
	bin := filepath.Join(dir, "tillr-drain")
	script := fmt.Sprintf("#!/bin/sh\nsleep 30 &\necho $! > %q\nwait\n", pidFile)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	l := &Loop{
		cfg: LoopConfig{
			Store: storePath,
			Root:  dir,
			Now:   time.Now,
		},
	}
	l.actors.ReadFaceTiming.Faces = []string{"drain.why"}
	l.actors.ReadFaceTiming.Executable = func() (string, error) { return bin, nil }
	l.actors.ReadFaceTiming.Ceiling = 10 * time.Second
	l.actors.ReadFaceTiming.Slot.Timer = func(d time.Duration) (<-chan time.Time, func()) {
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		return ch, func() {}
	}

	ctx, cancel := context.WithCancel(context.Background())
	stop := l.startReadFaceTimingActor(ctx)

	deadline := time.Now().Add(hangGuard)
	var pid int
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if p, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && p > 0 {
				pid = p
				break
			}
		}
		runtime.Gosched()
	}
	if pid == 0 {
		cancel()
		stop()
		t.Fatal("child process did not start")
	}

	cancel()
	stop()

	rs, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatalf("open read: %v", err)
	}
	defer rs.Close()
	var count int
	if err := rs.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, ReadFaceTimingKind).Scan(&count)
	}); err != nil {
		t.Fatalf("query count: %v", err)
	}
	if count != 0 {
		t.Fatalf("got %d state.db events on shutdown, want 0", count)
	}
	telemetryReader, err := telemetrydb.OpenRead(context.Background(), telemetrydb.SiblingPath(storePath))
	if err != nil {
		t.Fatalf("open telemetry: %v", err)
	}
	telemetryCount, err := telemetryReader.Count(context.Background(), ReadFaceTimingKind)
	if closeErr := telemetryReader.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatalf("count telemetry: %v", err)
	}
	if telemetryCount != 0 {
		t.Fatalf("got %d telemetry samples on shutdown, want 0", telemetryCount)
	}

	waitForProcessDead(t, pid)
}
