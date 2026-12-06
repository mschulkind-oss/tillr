package drain

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"

	"github.com/mschulkind-oss/tillr/store"
)

// With the background actors active, a finished run's step in the loop pass must not
// replan. On 2026-11-28 at 11:50 ET it ran git and uvx vantage-check subprocesses inside an
// open read transaction (about 120 s of a 149 s pass), which held the pass while the
// store's write-ahead log could not restart. The actors and the pure pass schedule ready
// work from cached inputs, so the step starts no subprocess at all.
func TestFinishRunStepStartsNoSubprocessWhenActorsAreActive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Report = io.Discard
	l.cfg.QuestionsCmd = []string{"vantage-trap"}
	if err := l.seedActorCaches(ctx, &LoopResult{}); err != nil {
		t.Fatalf("seedActorCaches: %v", err)
	}
	l.actors.Active.Store(true)
	t.Cleanup(func() { l.actors.Active.Store(false) })

	trapDir := t.TempDir()
	trapLog := filepath.Join(trapDir, "invoked.log")
	for _, bin := range []string{"git", "uvx", "vantage-trap"} {
		script := "#!/bin/sh\necho " + bin + " \"$@\" >> " + trapLog + "\nexit 99\n"
		if err := os.WriteFile(filepath.Join(trapDir, bin), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	l.cfg.ChildEnv = []string{"PATH=" + trapDir}
	l.cfg.QuestionsCmd = []string{filepath.Join(trapDir, "vantage-trap")}

	stop, err := l.finishRunStep(ctx, runCompletion{id: "run-a", itemID: "item-a"}, &LoopResult{})
	if stop != "" || err != nil {
		t.Fatalf("finishRunStep = (%q, %v), want no stop and no error", stop, err)
	}
	if invoked, err := os.ReadFile(trapLog); err == nil && len(invoked) > 0 {
		t.Fatalf("finishRunStep replanned with actors active; it ran:\n%s", invoked)
	}
}

// A run that is still working keeps its lane lease while the loop is held inside the
// finishing step of another run, as in the 11:50 ET pass (129.6 s in finish_run_step).
// The step is held on the pass timer's clock, which the loop reads as the step begins, so
// the hold is in the loop's own step and ends only when the test releases it. While it is
// held the gc actor's reap runs with the clock 150 s on. The control is a run of a dead
// loop claimed the same way: the same reap releases it, so the live run's survival is
// the reaper's judgment of a live owner and not a reap that cannot reach a lane.
func TestALiveRunKeepsItsLeaseWhileAnotherRunFinishes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	l.cfg.Report = io.Discard
	if err := l.seedActorCaches(ctx, &LoopResult{}); err != nil {
		t.Fatalf("seedActorCaches: %v", err)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	claim := func(itemID string) (plannedApplication, *pendingWork) {
		p := decisionFor(t, l, itemID)
		ok, work, err := l.applyPlan(ctx, p, base, l.cfg.Now())
		if err != nil || !ok || work == nil {
			t.Fatalf("claim %s: ok=%v err=%v", itemID, ok, err)
		}
		return p, work
	}
	livePlan, _ := claim("item-a")
	liveID, liveLane := livePlan.decision.RunRequest.RunID, livePlan.decision.LaneID
	l.mu.Lock()
	l.active[liveID] = true
	l.mu.Unlock()

	// The dead loop's run: its owner's process is gone and its session ended.
	deadPlan := decisionFor(t, l, "item-b")
	deadID, deadLane := deadPlan.decision.RunRequest.RunID, deadPlan.decision.LaneID
	owner := relaunchedJailClaim(t, f, l, deadPlan)
	recordSession(t, f, owner, true)
	runStreams(t, f, deadID)
	if liveLane == deadLane {
		t.Fatalf("both runs claimed lane %s", liveLane)
	}

	l.actors.Active.Store(true)
	t.Cleanup(func() { l.actors.Active.Store(false) })

	// The pass timer reads its clock as each step begins: block there, once.
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	l.passTimer = newLoopPassTimer(func() time.Time {
		if l.passTimer != nil {
			once.Do(func() {
				close(held)
				<-release
			})
		}
		return time.Now()
	})
	l.sendCompletion(ctx, runCompletion{id: "run-finished", itemID: "item-a"})
	done := make(chan error, 1)
	go func() {
		_, err := l.drainCompletions(ctx, &LoopResult{})
		done <- err
	}()
	<-held

	later := l.cfg.Now().Add(150 * time.Second)
	// The loop that reaps is a later one, as the gc actor of a restarted loop is: it judges
	// the first loop's claims by their owners.
	next := f.loop(t, streamSteps{&recordingSteps{}, f.root}, &itemContentStager{})
	next.cfg.Lanes = l.cfg.Lanes
	if _, err := next.reapDeadAndExpired(ctx, later, nil); err != nil {
		t.Fatalf("reapDeadAndExpired while the step is held: %v", err)
	}
	// The reap is done with real git. From here any git the finishing step ran is recorded.
	trapDir := t.TempDir()
	entered := filepath.Join(trapDir, "entered")
	script := "#!/bin/sh\necho \"$@\" >> " + entered + "\nexit 1\n"
	if err := os.WriteFile(filepath.Join(trapDir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	l.cfg.ChildEnv = []string{"PATH=" + trapDir + string(os.PathListSeparator) + os.Getenv("PATH")}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("drainCompletions: %v", err)
	}
	if calls, err := os.ReadFile(entered); err == nil && len(calls) > 0 {
		t.Fatalf("the finishing step entered git:\n%s", calls)
	}
	if got := laneHolder(t, f, liveLane); got != liveID {
		t.Fatalf("lane %s is held by %q after the reap, want the live run %q", liveLane, got, liveID)
	}
	if got := laneHolder(t, f, deadLane); got != "" {
		t.Fatalf("control: lane %s still held by %q; the reap should have released the dead loop's run %q", deadLane, got, deadID)
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	count := func(runID string) (n int) {
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM events WHERE object_id = ? AND (kind = 'drain.orphaned' OR payload LIKE '%lease-expired%')`, runID).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(liveID); n != 0 {
		t.Fatalf("the live run has %d expiry events, want none", n)
	}
}

// A run that tillr-run ended on a store locking error is not the backend's failure. The
// settle step reads tillr-run's own stderr for it (the run record does not carry it), so
// the ending is an interruption that neither counts as an infrastructure failure nor
// moves the item off the backend. The control is the same ending with a different
// tillr-run error, which is still the backend's failure.
func TestSettleDoesNotCountAStoreLockingEndingAsAnInfrastructureFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, stderr string
		wantInfra    int
		wantClosed   bool
	}{
		{"store locking error", "tillr-run: reading pause request: locking protocol (15)\n", 0, false},
		{"control: another tillr-run error", "tillr-run: connection reset by peer\n", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			p := mustPlan(t, l)[0]
			mainSHA := runGit(t, f.root, "rev-parse", TrunkRef)
			if ok, _, err := l.applyPlan(context.Background(), p, mainSHA, l.cfg.Now()); err != nil || !ok {
				t.Fatalf("applyPlan: %v %v", ok, err)
			}
			rec := run.Record{
				RunID: p.decision.RunRequest.RunID, ItemID: "item-a", LaneID: p.decision.LaneID,
				Backend: "fixture", State: run.StateExited, ExitCode: code(-1),
				StartedAt: "2026-11-19T00:00:00Z", FinishedAt: "2026-11-19T00:00:01Z",
			}
			fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
			dir := RunDir(f.root, rec.RunID)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, RunStderrFile), []byte(tc.stderr), 0o644); err != nil {
				t.Fatal(err)
			}
			var result LoopResult
			l.settle(context.Background(), p.decision, rec, "", mainSHA, "tick-1", l.cfg.Now(), &result, &PassTiming{}, nil, true)
			if result.InfraFailures != tc.wantInfra {
				t.Fatalf("InfraFailures = %d, want %d", result.InfraFailures, tc.wantInfra)
			}
			// The availability reader, not settle, closes a backend.
			var closed map[string]bool
			fixtureRead(t, f, func(r *store.Reader) error {
				var err error
				closed, err = readInfrastructureClosed(r)
				return err
			})
			if closed["fixture"] != tc.wantClosed {
				t.Fatalf("backend fixture closed = %v, want %v (closed: %v)", closed["fixture"], tc.wantClosed, closed)
			}
		})
	}
}
