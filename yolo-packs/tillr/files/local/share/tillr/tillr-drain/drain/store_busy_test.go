package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestBusyWriteRecordedAtNextSuccessfulWrite(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t, "item-a")
	// Busy samples carry the heartbeat's timestamp and are subject to wall-clock
	// telemetry retention, so keep the fixture's clock near the present.
	now := time.Now().UTC()
	l.cfg.Now = func() time.Time { return now }
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	if err := l.refreshSession(ctx, now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	l.sessionOptions = []store.OpenOption{store.WithBusyTimeout(0)}
	report := &lockedBuffer{}
	l.cfg.Report = report

	holder, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	holding, release := make(chan struct{}), make(chan struct{})
	releaseWriter := sync.OnceFunc(func() { close(release) })
	defer releaseWriter()
	held := make(chan error, 1)
	go func() {
		held <- holder.WriteTx(ctx, func(*store.Tx) error { close(holding); <-release; return nil })
	}()
	select {
	case <-holding:
	case err := <-held:
		t.Fatalf("holding the writer lock: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	now = now.Add(time.Second)
	if err := l.beat(ctx, now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report.String(), "the session heartbeat was not recorded") {
		t.Fatalf("heartbeat did not report contention:\n%s", report.String())
	}

	// While the store is busy, no drain.store-busy event can be written yet.
	if got := readStoreBusyEvents(t, f.storePath); len(got) != 0 {
		t.Fatalf("expected no store-busy event while store is busy, got %+v", got)
	}

	releaseWriter()
	if err := <-held; err != nil {
		t.Fatal(err)
	}

	// beat returns only after the state commit and its telemetry flush. Reading the
	// refreshed_at row alone would not establish that the sample has been appended.
	now = now.Add(time.Second)
	if err := l.beat(ctx, now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	if got := refreshedAt(t, f.storePath, l.sessionID); got != now.UnixMilli() {
		t.Fatalf("refreshed_at = %d, want %d\n%s", got, now.UnixMilli(), report.String())
	}
	got := readStoreBusyEvents(t, f.storePath)
	if len(got) != 1 {
		t.Fatalf("expected 1 store-busy event, got %d: %+v\n%s", len(got), got, report.String())
	}
	if got[0].Operation != "session-heartbeat" {
		t.Fatalf("expected operation %q, got %q", "session-heartbeat", got[0].Operation)
	}
	if got[0].WaitedMS < 0 {
		t.Fatalf("expected non-negative waited_ms, got %d", got[0].WaitedMS)
	}
	if n := stateStoreBusyEventCount(t, f.storePath); n != 0 {
		t.Fatalf("state.db drain.store-busy rows = %d, want 0 (telemetry only)", n)
	}
}

// readStoreBusyEvents reads drain.store-busy samples from telemetry.db beside path.
func readStoreBusyEvents(t *testing.T, path string) []StoreBusyFact {
	t.Helper()
	r, err := telemetrydb.OpenRead(context.Background(), telemetrydb.SiblingPath(path))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	samples, err := r.ReadByKind(context.Background(), StoreBusyKind)
	if err != nil {
		t.Fatal(err)
	}
	var facts []StoreBusyFact
	for _, sample := range samples {
		var fact StoreBusyFact
		if err := json.Unmarshal(sample.Payload, &fact); err != nil {
			t.Fatal(err)
		}
		facts = append(facts, fact)
	}
	return facts
}

// stateStoreBusyEventCount counts drain.store-busy rows in state.db, which must stay zero.
func stateStoreBusyEventCount(t *testing.T, path string) int {
	t.Helper()
	s, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, StoreBusyKind).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

type busyPassReportWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	once    sync.Once
	onRetry func()
}

func (w *busyPassReportWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	n, err := w.buf.Write(p)
	s := w.buf.String()
	w.mu.Unlock()
	if strings.Contains(s, "loop: store busy during pass; will retry on a later pass:") {
		w.once.Do(w.onRetry)
	}
	return n, err
}

func (w *busyPassReportWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func TestPassBusyStoreRetriesInsteadOfFaulting(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t, "item-a")
	// The busy sample must fall inside wall-clock telemetry retention.
	now := time.Now().UTC()
	l.cfg.Now = func() time.Time { return now }
	l.cfg.ExitWhenDrained = true
	l.cfg.BackoffBase = time.Millisecond
	l.sessionOptions = []store.OpenOption{store.WithBusyTimeout(0)}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateBlocked)
		return err
	})

	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	holder, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	holding, release := make(chan struct{}), make(chan struct{})
	releaseWriter := sync.OnceFunc(func() { close(release) })
	defer releaseWriter()
	held := make(chan error, 1)
	go func() {
		held <- holder.WriteTx(ctx, func(*store.Tx) error {
			close(holding)
			<-release
			return nil
		})
	}()
	select {
	case <-holding:
	case err := <-held:
		t.Fatalf("holding the writer lock: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	var holderErr error
	report := &busyPassReportWriter{onRetry: func() {
		releaseWriter()
		// Let the transaction finish before the retry starts.
		select {
		case holderErr = <-held:
		case <-ctx.Done():
			holderErr = ctx.Err()
		}
	}}
	l.cfg.Report = report

	var result LoopResult
	if err := l.runPasses(ctx, &result); err != nil {
		t.Fatalf("runPasses returned error on busy store: %v", err)
	}
	if result.Stop != StopQueueDrained {
		t.Fatalf("stop = %q, want %q (detail=%q)", result.Stop, StopQueueDrained, result.Detail)
	}
	if holderErr != nil {
		t.Fatal(holderErr)
	}
	if !strings.Contains(report.String(), "loop: store busy during pass; will retry on a later pass:") {
		t.Fatalf("expected busy pass retry log, got %q", report.String())
	}
	got := readStoreBusyEvents(t, f.storePath)
	if len(got) == 0 || got[0].Operation != "pass" {
		t.Fatalf("expected pass store-busy event, got %+v\n%s", got, report.String())
	}
}

func TestSweepRefsDoesNotHoldWriteLockDuringGitDelete(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t, "item-a")
	seedRefRun(t, f, "run-1", "item-a", 1)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ?`, StateLanded)
		return err
	})
	trunkOut, err := exec.Command("git", "-C", f.root, "rev-parse", TrunkRef).Output()
	if err != nil {
		t.Fatal(err)
	}
	trunk := strings.TrimSpace(string(trunkOut))
	if out, err := exec.Command("git", "-C", f.root, "update-ref", "refs/tillr/runs/run-1", trunk).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v: %s", err, out)
	}

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	shimDir := t.TempDir()
	entered := filepath.Join(shimDir, "entered")
	proceed := filepath.Join(shimDir, "proceed")
	shim := filepath.Join(shimDir, "git")
	script := "#!/bin/sh\n" +
		"for arg in \"$@\"; do\n" +
		"  if [ \"$arg\" = \"update-ref\" ]; then\n" +
		"    : > \"" + entered + "\"\n" +
		"    i=0\n" +
		"    while [ ! -f \"" + proceed + "\" ] && [ \"$i\" -lt 200 ]; do\n" +
		"      sleep 0.05\n" +
		"      i=$((i + 1))\n" +
		"    done\n" +
		"    break\n" +
		"  fi\n" +
		"done\n" +
		"exec \"" + realGit + "\" \"$@\"\n"
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	gitEnv := []string{"PATH=" + shimDir + string(os.PathListSeparator) + os.Getenv("PATH")}

	ctx := context.Background()
	sweepDone := make(chan error, 1)
	go func() {
		_, err := sweepRefs(ctx, RefSweepRequest{Root: f.root, Store: f.storePath, At: l.cfg.Now(), GitEnv: gitEnv}, sweepIfUnlocked)
		sweepDone <- err
	}()

	deadline := time.After(hangGuard)
	for {
		if _, err := os.Stat(entered); err == nil {
			break
		}
		select {
		case err := <-sweepDone:
			t.Fatalf("sweepRefs finished before git update-ref was invoked: err=%v", err)
		case <-deadline:
			t.Fatal("timed out waiting for git update-ref")
		case <-time.After(10 * time.Millisecond):
		}
	}

	concurrent, err := store.Open(ctx, f.storePath, false, store.WithBusyTimeout(0))
	if err != nil {
		_ = os.WriteFile(proceed, nil, 0o644)
		t.Fatal(err)
	}
	defer concurrent.Close()
	if err := concurrent.WriteTx(ctx, func(*store.Tx) error { return nil }); err != nil {
		_ = os.WriteFile(proceed, nil, 0o644)
		t.Fatalf("concurrent WriteTx during git update-ref failed (write lock still held): %v", err)
	}

	if err := os.WriteFile(proceed, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-sweepDone; err != nil {
		t.Fatalf("sweepRefs failed: %v", err)
	}
}

// A transient SQLITE_BUSY completion pushed by a background stage/launch goroutine
// (step == "start") must not abort passMode before remaining ready items are dispatched.
func TestStartCompletionSQLiteBusyDoesNotAbortPassDispatch(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixtureWithLanes(t, 2, "item-a", "item-b")
	steps := &recordingSteps{}
	loop := f.loop(t, steps, noopStager{})
	loop.cfg.Lanes = []string{"lane-1", "lane-2"}
	loop.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s' '{"index":{"documents":[]}}'`}
	loop.cfg.BackoffBase = time.Millisecond
	report := &lockedBuffer{}
	loop.cfg.Report = report

	// Produce a real SQLITE_BUSY error matching the live drain failure.
	holder, err := store.Open(context.Background(), f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	holding, release := make(chan struct{}), make(chan struct{})
	held := make(chan error, 1)
	go func() {
		held <- holder.WriteTx(context.Background(), func(*store.Tx) error {
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding
	contender, err := store.Open(context.Background(), f.storePath, false, store.WithBusyTimeout(0))
	if err != nil {
		close(release)
		<-held
		holder.Close()
		t.Fatal(err)
	}
	busyErr := contender.WriteTx(context.Background(), func(*store.Tx) error { return nil })
	contender.Close()
	close(release)
	if err := <-held; err != nil {
		holder.Close()
		t.Fatal(err)
	}
	holder.Close()
	if !store.IsBusy(busyErr) {
		t.Fatalf("expected SQLITE_BUSY error, got %v", busyErr)
	}

	// Simulate reportStageLaunchError pushing a transient start SQLITE_BUSY completion.
	loop.completions.Push(runCompletion{
		itemID:  "item-a",
		step:    "start",
		outcome: laneOutcome{err: fmt.Errorf("start item-a: %w", busyErr)},
	})

	var result LoopResult
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	_, err = loop.passMode(ctx, &result)
	if err != nil {
		t.Fatalf("passMode aborted on transient start SQLITE_BUSY completion: %v\nreport:\n%s", err, report.String())
	}
	waitUntil(t, func() bool {
		return steps.ran("item-a") && steps.ran("item-b")
	})
	if !strings.Contains(report.String(), "store busy during pass; will retry on a later pass:") {
		t.Fatalf("expected store-busy retry log, got:\n%s", report.String())
	}
}

// recordDispatchStaged retries briefly on transient SQLITE_BUSY instead of failing
// the whole stage attempt on a single contended write.
func TestRecordDispatchStagedRetriesTransientSQLiteBusy(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t, "item-a")
	l.sessionOptions = []store.OpenOption{store.WithBusyTimeout(0)}

	d := Decision{
		Action: ActionDispatch,
		ItemID: "item-a",
		LaneID: "lane-1",
		RunRequest: &run.Request{
			RunID:   "run-item-a-a1",
			ItemID:  "item-a",
			LaneID:  "lane-1",
			Backend: "stub",
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{
			Decision: d,
			BaseSHA:  "abc123",
		}, l.cfg.Now().UTC())
	})

	holder, err := store.Open(context.Background(), f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	holding := make(chan struct{})
	held := make(chan error, 1)
	go func() {
		held <- holder.WriteTx(context.Background(), func(*store.Tx) error {
			close(holding)
			time.Sleep(60 * time.Millisecond)
			return nil
		})
	}()
	<-holding

	committed, err := l.recordDispatchStaged(context.Background(), d, "abc123", "", l.cfg.Now().UTC())
	if hErr := <-held; hErr != nil {
		t.Fatal(hErr)
	}
	if err != nil {
		t.Fatalf("recordDispatchStaged failed on transient SQLITE_BUSY: %v", err)
	}
	if !committed {
		t.Fatal("recordDispatchStaged returned committed=false, want true")
	}
}
