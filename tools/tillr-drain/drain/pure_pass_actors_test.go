package drain

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/store"
)

// TestPurePassZeroSubprocesses verifies Slice 6's core invariant (D-SN1, R-SN1,
// D-SN10): when the background actors own housekeeping and cache trunk state, a
// scheduling pass invokes zero git/Vantage subprocesses during both ReadTx
// selection (passPlansMode) and assignment WriteTx commit (applyPlan).
func TestPurePassZeroSubprocesses(t *testing.T) {
	t.Setenv("TILLR_LOOP_STORE", "")
	ctx := context.Background()
	_, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Report = io.Discard
	l.cfg.ExitWhenDrained = true
	l.cfg.QuestionsCmd = []string{"vantage-trap"}
	// Seed actor caches with real git first (as Loop.Run does on startup).
	if err := l.seedActorCaches(ctx, &LoopResult{}); err != nil {
		t.Fatalf("seedActorCaches: %v", err)
	}
	l.actors.Active.Store(true)
	t.Cleanup(func() { l.actors.Active.Store(false) })

	// Replace PATH with trap binaries so any subprocess call (git, vantage, etc.)
	// during the scheduling pass is immediately detected and fails the test.
	trapDir := t.TempDir()
	trapLog := filepath.Join(trapDir, "invoked.log")
	for _, bin := range []string{"git", "uvx", "vantage-trap"} {
		script := "#!/bin/sh\necho " + bin + " \"$@\" >> " + trapLog + "\nexit 99\n"
		if err := os.WriteFile(filepath.Join(trapDir, bin), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", trapDir)

	var gen string
	plans, _, err := l.passPlansMode(ctx, l.cfg.Now(), &gen)
	if err != nil {
		t.Fatalf("pure passPlansMode failed: %v", err)
	}
	if invoked, err := os.ReadFile(trapLog); err == nil && len(invoked) > 0 {
		t.Fatalf("pure passPlansMode invoked external subprocesses:\n%s", invoked)
	}

	var dispatched *plannedApplication
	for i := range plans {
		if plans[i].decision.Action == ActionDispatch && plans[i].decision.ItemID == "item-a" {
			dispatched = &plans[i]
			break
		}
	}
	if dispatched == nil {
		t.Fatalf("pure passPlansMode did not select item-a for dispatch: %+v", plans)
	}

	// Assignment WriteTx must also invoke zero subprocesses.
	ok, work, err := l.applyPlan(ctx, *dispatched, l.cachedTrunkTip(), l.cfg.Now())
	if err != nil || !ok || work == nil {
		t.Fatalf("applyPlan = (ok=%v work=%+v err=%v), want claimed", ok, work, err)
	}
	if invoked, err := os.ReadFile(trapLog); err == nil && len(invoked) > 0 {
		t.Fatalf("pure applyPlan invoked external subprocesses:\n%s", invoked)
	}
}

// TestBackgroundActorsSyncTrunkProofAndGC verifies that the three independent
// background actors (sync, trunk-proof, gc) wake on notifications, update
// cached trunk state outside the scheduling pass, and signal passWake.
func TestBackgroundActorsSyncTrunkProofAndGC(t *testing.T) {
	t.Setenv("TILLR_LOOP_STORE", "")
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()

	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	report := &lockedBuffer{}
	l.cfg.Report = report
	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s' '{"index":{"documents":[]}}'`}

	if err := l.seedActorCaches(ctx, &LoopResult{}); err != nil {
		t.Fatalf("seedActorCaches: %v", err)
	}
	initialTip := l.cachedTrunkTip()
	if initialTip == "" {
		t.Fatal("seedActorCaches did not populate cached trunk tip")
	}

	// The fallback timer is armed after each actor iteration, including the startup scan.
	// Disable fallback ticks so an iteration can only follow one of our explicit wakes.
	observeIterations := func(timer *func(time.Duration) (<-chan time.Time, func())) <-chan struct{} {
		settled := make(chan struct{}, 1)
		*timer = func(time.Duration) (<-chan time.Time, func()) {
			select {
			case settled <- struct{}{}:
			default:
			}
			return nil, func() {}
		}
		return settled
	}
	syncSettled := observeIterations(&l.actors.Sync.Timer)
	trunkSettled := observeIterations(&l.actors.TrunkProof.Timer)
	gcSettled := observeIterations(&l.actors.GC.Timer)
	waitSettled := func(settled <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-settled:
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v\n%s", what, ctx.Err(), report.String())
		}
	}

	result := &LoopResult{}
	stopSync := l.startSyncActor(ctx, result)
	defer stopSync()
	stopTrunk := l.startTrunkProofActor(ctx, result)
	defer stopTrunk()
	stopGC := l.startGCActor(ctx, result)
	defer stopGC()

	// A startup scan can observe the moved trunk before the explicit wake and
	// leave nothing for that wake to do. Wait for startup before changing inputs.
	waitSettled(syncSettled, "sync startup")
	waitSettled(trunkSettled, "trunk-proof startup")
	waitSettled(gcSettled, "gc startup")
	select {
	case <-l.actors.PassWakeChan():
	default:
	}

	// Advance trunk on disk and wake all three actors.
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "advance trunk")
	newTip := runGit(t, f.root, "rev-parse", TrunkRef)
	if newTip == initialTip {
		t.Fatal("trunk did not advance")
	}

	beforeSync := l.actors.Sync.Runs.Load()
	beforeTrunk := l.actors.TrunkProof.Runs.Load()
	beforeGC := l.actors.GC.Runs.Load()

	l.signalSyncWake()
	l.signalTrunkProofWake()
	l.signalGCWake()

	waitSettled(syncSettled, "sync wake")
	waitSettled(trunkSettled, "trunk-proof wake")
	waitSettled(gcSettled, "gc wake")
	if l.actors.Sync.Runs.Load() <= beforeSync {
		t.Fatal("sync actor did not run after wake")
	}
	if l.actors.TrunkProof.Runs.Load() <= beforeTrunk {
		t.Fatal("trunk-proof actor did not run after wake")
	}
	if l.actors.GC.Runs.Load() <= beforeGC {
		t.Fatal("gc actor did not run after wake")
	}
	if got := l.cachedTrunkTip(); got != newTip {
		t.Fatalf("trunk-proof actor cached tip = %q, want %q", got, newTip)
	}

	// All actors have finished handling the wake, so a pass wake must already be queued.
	select {
	case <-l.actors.PassWakeChan():
	default:
		t.Fatalf("no pass wake after trunk moved\n%s", report.String())
	}
}

func TestGCActorSkipsRepeatedIdleWakesButRunsOnRealStoreChange(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f, l := passFixture(t, "held-gc-idle")
	l.cfg.Report = io.Discard
	l.cfg.StorePollInterval = time.Hour
	l.cfg.ExitWhenDrained = false
	if err := l.seedActorCaches(ctx, &LoopResult{}); err != nil {
		t.Fatal(err)
	}

	stopGC := l.startGCActor(ctx, &LoopResult{})
	defer stopGC()
	waitUntil(t, func() bool { return l.actors.GC.Runs.Load() > 0 })
	time.Sleep(100 * time.Millisecond)
	l.actors.GCMu.Lock()
	l.actors.GCMu.Unlock()
	select {
	case <-l.actors.GCWakeChan():
	default:
	}
	l.setIdleState(l.captureIdleState(ctx, nil, l.cfg.Now().UTC()))
	if l.idleState == nil {
		t.Fatal("could not capture idle state")
	}
	settled := l.actors.GC.Runs.Load()
	if !l.idleFallbackUnchanged(ctx, true) {
		t.Fatal("captured idle state is not unchanged before GC wake")
	}
	for range 8 {
		l.signalGCWake()
	}
	time.Sleep(150 * time.Millisecond)
	if got := l.actors.GC.Runs.Load(); got != settled {
		t.Fatalf("repeated unchanged GC wakes ran %d extra scans (got=%d settled=%d)", got-settled, got, settled)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		id := "held-gc-idle"
		_, err := tx.Append(event.Event{
			Kind: "item.update", ObjectType: "item", ObjectID: &id,
			Payload: []byte(`{"reason":"wake"}`), At: l.cfg.Now().UTC(),
		})
		return err
	})
	l.signalGCWake()
	waitUntil(t, func() bool { return l.actors.GC.Runs.Load() > settled })
}

// TestPurePassUsesCachedUnprovedBlockersWithoutGit verifies that unprovedBlockersPure
// computes unproved blocker holds purely from the cached rev-list set without
// spawning git during passPlansMode.
func TestPurePassUsesCachedUnprovedBlockersWithoutGit(t *testing.T) {
	t.Setenv("TILLR_LOOP_STORE", "")
	ctx := context.Background()
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Report = io.Discard
	l.gatePolicy.LaneBase = "green"

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "unproved landing for item-a")
	unprovedTip := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES ('item-b', 'item-a', 'blocked_by')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES ('l-1', 'item-a', 'run-a', 'v-1', 'landed', ?, ?, ?, ?, 1)`, base, unprovedTip, base, unprovedTip)
		return err
	})

	if _, err := l.refreshTrunkCache(ctx, unprovedTip); err != nil {
		t.Fatalf("refreshTrunkCache: %v", err)
	}
	if _, err := l.refreshSyncPlannerCaches(ctx); err != nil {
		t.Fatalf("refreshSyncPlannerCaches: %v", err)
	}
	l.actors.Active.Store(true)
	t.Cleanup(func() { l.actors.Active.Store(false) })

	// Block git so any accidental git call fails.
	t.Setenv("PATH", t.TempDir())

	var gen string
	plans, _, err := l.passPlansMode(ctx, l.cfg.Now(), &gen)
	if err != nil {
		t.Fatalf("passPlansMode with unproved blocker: %v", err)
	}
	for _, p := range plans {
		if p.decision.ItemID == "item-b" {
			if p.decision.Action != ActionHold || !strings.Contains(p.decision.Reason, "unproved") {
				t.Fatalf("item-b decision = %+v, want hold on unproved blocker", p.decision)
			}
			return
		}
	}
	t.Fatalf("item-b not found in plans: %+v", plans)
}

type purePassSlotSteps struct {
	recordingSteps
	fixture refusalLoopFixture
	now     func() time.Time
	mu      sync.Mutex
	started []string
	landed  []Candidate
}

func (s *purePassSlotSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	// Publish the tip we report so cache refreshes and the next lane reset
	// agree on the landed base.
	if _, err := heavyGitOutput(ctx, s.fixture.root, "merge", "--ff-only", c.HeadSHA); err != nil {
		return LandOutcome{}, err
	}
	s.mu.Lock()
	s.landed = append(s.landed, c)
	s.mu.Unlock()
	st, err := store.Open(ctx, s.fixture.storePath, true)
	if err != nil {
		return LandOutcome{}, err
	}
	defer st.Close()
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, c.ItemID)
		return err
	}); err != nil {
		return LandOutcome{}, err
	}
	return LandOutcome{Result: LandLanded, TrunkAfter: c.HeadSHA}, nil
}

func (s *purePassSlotSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	wt := filepath.Join(s.fixture.laneRoot, req.LaneID, req.WorkingDir)
	file := filepath.Join("tools", req.ItemID, "work.txt")
	if err := os.MkdirAll(filepath.Dir(filepath.Join(wt, file)), 0o755); err != nil {
		return run.Record{}, "", err
	}
	if err := os.WriteFile(filepath.Join(wt, file), []byte(req.ItemID+"\n"), 0o644); err != nil {
		return run.Record{}, "", err
	}
	for _, args := range [][]string{{"add", file}, {"commit", "-m", req.ItemID + " work"}} {
		if _, err := heavyGitOutput(ctx, wt, args...); err != nil {
			return run.Record{}, "", err
		}
	}
	st, err := store.Open(ctx, s.fixture.storePath, true)
	if err != nil {
		return run.Record{}, "", err
	}
	defer st.Close()
	exit := 0
	stamp := s.now().UTC().Format(time.RFC3339Nano)
	reportPath := filepath.Join(s.fixture.laneRoot, req.LaneID, req.RunID+"-report.md")
	_ = os.WriteFile(reportPath, []byte("RESULT: done\n"), 0o644)
	rec := run.Record{
		RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
		State: run.StateExited, ExitCode: &exit, EndCause: run.EndNormalExit, StartedAt: stamp, FinishedAt: stamp,
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) }); err != nil {
		return rec, "", err
	}
	s.mu.Lock()
	s.started = append(s.started, req.ItemID)
	s.mu.Unlock()
	return rec, "RESULT: done\n", nil
}

// TestPurePassSlotRefillAndNoNotifyParity proves structurally (without
// wall-clock assertions, per D-GR47 and D-SN10) that notifications drive
// single-slot refill across two queued items even with a non-firing fallback
// poll timer, that drain_passes records stage_ms == 0, and that --no-notify
// produces identical recorded outcomes (D-SN6, D-SN7).
func TestPurePassSlotRefillAndNoNotifyParity(t *testing.T) {
	runCase := func(t *testing.T, noNotify bool, poll time.Duration) []string {
		t.Helper()
		t.Setenv("TILLR_LOOP_STORE", "")
		f := newRefusalLoopFixtureWithLanes(t, 1, "item-a", "item-b")
		steps := &purePassSlotSteps{fixture: f, now: time.Now}
		l := f.loop(t, steps, settlingStartStager{f.laneRoot})
		l.cfg.Lanes = []string{"lane-1"}
		l.cfg.Now = time.Now
		l.cfg.Report = io.Discard
		l.cfg.NoNotify = noNotify
		l.cfg.StorePollInterval = poll
		l.cfg.ExitWhenDrained = true
		l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s' '{"index":{"documents":[]}}'`}
		holdWALKeeper(t, f.storePath)

		if !noNotify {
			relayCtx, relayCancel := context.WithCancel(context.Background())
			relayDone := make(chan error, 1)
			go func() {
				relayDone <- notify.Serve(relayCtx, notify.ServeConfig{
					StorePath: f.storePath,
					IdleExit:  time.Minute,
				})
			}()
			t.Cleanup(func() {
				relayCancel()
				<-relayDone
			})
		}

		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		res, err := l.Run(ctx)
		if err != nil {
			t.Fatalf("Loop.Run(noNotify=%v): %v (res=%+v)", noNotify, err, res)
		}
		if res.Stop != StopQueueDrained {
			t.Fatalf("stop = %q, want %q (detail=%q)", res.Stop, StopQueueDrained, res.Detail)
		}
		if res.Landed != 2 {
			t.Fatalf("landed = %d, want 2 (res=%+v)", res.Landed, res)
		}
		if res.Dispatched != 2 {
			t.Fatalf("dispatched = %d, want 2 (res=%+v)", res.Dispatched, res)
		}
		if res.Rejected != 0 || len(res.RefusedSteps) != 0 {
			t.Fatalf("rejected = %d, refused steps = %v, want none (res=%+v)", res.Rejected, res.RefusedSteps, res)
		}
		steps.mu.Lock()
		started := slices.Clone(steps.started)
		landed := slices.Clone(steps.landed)
		steps.mu.Unlock()
		if want := []string{"item-a", "item-b"}; !slices.Equal(started, want) {
			t.Fatalf("worker started items = %v, want %v (A then B, each once)", started, want)
		}
		if len(landed) != 2 {
			t.Fatalf("Land calls = %d, want 2: %+v", len(landed), landed)
		}

		// Verify drain_passes recorded stage_ms == 0 and collect final item states.
		st, err := store.OpenRead(ctx, f.storePath)
		if err != nil {
			t.Fatalf("OpenRead: %v", err)
		}
		defer st.Close()
		var states []string
		err = st.ReadTx(ctx, func(r *store.Reader) error {
			var maxStageMS int64
			if err := r.QueryRow(`SELECT COALESCE(MAX(stage_ms), 0) FROM drain_passes`).Scan(&maxStageMS); err != nil {
				return err
			}
			if maxStageMS != 0 {
				t.Errorf("drain_passes max(stage_ms) = %d, want 0", maxStageMS)
			}
			rows, err := r.Query(`SELECT item_id, state FROM items ORDER BY item_id`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, state string
				if err := rows.Scan(&id, &state); err != nil {
					return err
				}
				states = append(states, id+":"+state)
			}
			return rows.Err()
		})
		if err != nil {
			t.Fatalf("ReadTx: %v", err)
		}
		if want := []string{"item-a:landed", "item-b:landed"}; !slices.Equal(states, want) {
			t.Fatalf("recorded item states = %v, want %v", states, want)
		}
		for i, want := range []string{"item-a", "item-b"} {
			got := landed[i]
			if got.ItemID != want {
				t.Fatalf("landing %d item = %q, want %q", i, got.ItemID, want)
			}
			// Each landing must come from that item's own worker commit on the base it
			// was examined against: B must not carry A's work or sit on A's uncleaned head.
			if subject := runGit(t, f.root, "log", "-1", "--format=%s", got.HeadSHA); subject != want+" work" {
				t.Fatalf("landing %d head %s subject = %q, want %q", i, got.HeadSHA, subject, want+" work")
			}
			if parent := runGit(t, f.root, "rev-parse", got.HeadSHA+"^"); parent != got.BaseSHA {
				t.Fatalf("landing %d head %s parent = %s, want base %s", i, got.HeadSHA, parent, got.BaseSHA)
			}
			if body := runGit(t, f.root, "show", got.HeadSHA+":tools/"+want+"/work.txt"); body != want {
				t.Fatalf("landing %d head %s work.txt = %q, want %q", i, got.HeadSHA, body, want)
			}
		}
		return states
	}

	var notifyStates, pollStates []string
	// Non-firing 1-hour fallback poll proves notifications alone drive slot refill.
	t.Run("notify-enabled", func(t *testing.T) {
		notifyStates = runCase(t, false, time.Hour)
	})
	t.Run("no-notify-fallback", func(t *testing.T) {
		pollStates = runCase(t, true, 50*time.Millisecond)
	})
	// A targeted -run may select only one mode; each mode also checks the
	// exact expected states above. Compare parity when both modes ran.
	if notifyStates != nil && pollStates != nil && !slices.Equal(notifyStates, pollStates) {
		t.Fatalf("recorded item state parity mismatch: notify=%v, no-notify=%v", notifyStates, pollStates)
	}
}

func TestSeedActorCachesNonLandingSkipsGitAndVantage(t *testing.T) {
	t.Setenv("TILLR_LOOP_STORE", "")
	ctx := context.Background()
	_, l := passFixture(t, "item-a")
	l.nonLanding = true
	l.cfg.Report = io.Discard
	l.cfg.QuestionsCmd = []string{"vantage-trap"}

	trapDir := t.TempDir()
	trapLog := filepath.Join(trapDir, "invoked.log")
	for _, bin := range []string{"git", "uvx", "vantage-trap"} {
		script := "#!/bin/sh\necho " + bin + " \"$@\" >> " + trapLog + "\nexit 99\n"
		if err := os.WriteFile(filepath.Join(trapDir, bin), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", trapDir)

	if err := l.seedActorCaches(ctx, &LoopResult{}); err != nil {
		t.Fatalf("seedActorCaches(nonLanding): %v", err)
	}
	if invoked, err := os.ReadFile(trapLog); err == nil && len(invoked) > 0 {
		t.Fatalf("non-landing seedActorCaches invoked external subprocesses:\n%s", invoked)
	}
}

func TestRefreshSyncPlannerCachesSkipsFinishedDesignDocs(t *testing.T) {
	t.Setenv("TILLR_LOOP_STORE", "")
	ctx := context.Background()
	f, l := passFixture(t, "item-a", "item-done")
	l.cfg.Report = io.Discard
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'landed', design_doc = 'docs/design/done.md' WHERE item_id = 'item-done'`)
		return err
	})
	countFile := filepath.Join(t.TempDir(), "vantage-calls")
	l.cfg.QuestionsCmd = []string{"sh", "-c", `echo x >> "$1"; printf '{"index":{"documents":[]}}'`, "_", countFile}

	if _, err := l.refreshSyncPlannerCaches(ctx); err != nil {
		t.Fatalf("refreshSyncPlannerCaches: %v", err)
	}
	if raw, err := os.ReadFile(countFile); err == nil && len(raw) > 0 {
		t.Fatalf("refreshSyncPlannerCaches invoked QuestionsCmd for finished item design_doc")
	}
}

func TestConflictFixCoordinatorReturnRefreshesTrunkCacheAndSignalsTrunkProofWake(t *testing.T) {
	t.Setenv("TILLR_LOOP_STORE", "")
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Report = io.Discard
	l.gateLand.Land.Active = true

	oldBase := runGit(t, f.root, "rev-parse", "main")
	l.actors.SetCachedTrunk(bgactors.TrunkCache{Tip: oldBase, Valid: true})
	select {
	case <-l.actors.TrunkProofWakeChan():
	default:
	}

	// Commit a candidate change on lane-1 from oldBase.
	wt := l.laneTarget("lane-1")
	writeForkFile(t, filepath.Join(wt, "base.txt"), "candidate\n")
	runGit(t, wt, "add", "base.txt")
	runGit(t, wt, "commit", "-qm", "candidate")
	headSHA := runGit(t, wt, "rev-parse", "HEAD")

	// Advance trunk on the same file so the replay conflicts.
	writeForkFile(t, filepath.Join(f.root, "base.txt"), "trunk\n")
	runGit(t, f.root, "add", "base.txt")
	runGit(t, f.root, "commit", "-qm", "trunk move")
	newTip := runGit(t, f.root, "rev-parse", "main")

	cand := Candidate{
		ItemID:   "item-a",
		RunID:    "run-item-a-a1",
		LaneID:   "lane-1",
		Worktree: wt,
		BaseSHA:  oldBase,
		HeadSHA:  headSHA,
	}
	seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), cand.RunID, "", oldBase)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		req := run.Request{RunID: cand.RunID, ItemID: cand.ItemID, LaneID: cand.LaneID, Backend: "fixture"}
		return appendEffect(tx, dispatchStartedKind, req.RunID, pendingWork{
			Decision: Decision{ItemID: cand.ItemID, LaneID: cand.LaneID, RunRequest: &req},
			BaseSHA:  oldBase,
		}, l.cfg.Now())
	})
	if _, _, err := l.conflictFix(ctx, cand, LandOutcome{
		Result:        LandSquashConflict,
		ConflictPaths: []string{"CONFLICT (content): Merge conflict in base.txt"},
	}, &LoopResult{}, &PassTiming{}); err != nil {
		t.Fatalf("conflictFix: %v", err)
	}
	if got := l.actors.CachedTrunk().Tip; got != newTip {
		t.Fatalf("CachedTrunk().Tip = %q, want %q", got, newTip)
	}
	select {
	case <-l.actors.TrunkProofWakeChan():
	default:
		t.Fatal("conflictFix did not signal TrunkProofWake")
	}
}

func TestAnswerBlockRefreshesTrunkCacheAndSignalsTrunkProofWake(t *testing.T) {
	t.Setenv("TILLR_LOOP_STORE", "")
	ctx := context.Background()
	f, l, _, base := designAnswerFixture(t)
	l.cfg.Report = io.Discard

	l.actors.SetCachedTrunk(bgactors.TrunkCache{Tip: base, Valid: true})
	select {
	case <-l.actors.TrunkProofWakeChan():
	default:
	}

	doc := "# Doc\n\n### Build item a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** the amended criterion\n"
	newTip := commitBriefs(t, f, doc)

	if err := l.answerBlock(ctx, landedAnswer(t, newTip, "item-a")); err != nil {
		t.Fatalf("answerBlock: %v", err)
	}
	if got := l.actors.CachedTrunk().Tip; got != newTip {
		t.Fatalf("CachedTrunk().Tip = %q, want %q", got, newTip)
	}
	select {
	case <-l.actors.TrunkProofWakeChan():
	default:
		t.Fatal("answerBlock did not signal TrunkProofWake")
	}
}
