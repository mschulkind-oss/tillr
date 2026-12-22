package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type conflictGateSteps struct {
	recordingSteps
	db       *store.Store
	root     string
	now      func() time.Time
	trees    map[string]string
	mu       sync.Mutex
	gateRuns []string
	landRuns []string
	onGate   func(ctx context.Context, c Candidate) (GateOutcome, error)
}

func (s *conflictGateSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	s.mu.Lock()
	s.gateRuns = append(s.gateRuns, c.RunID)
	s.mu.Unlock()
	if s.onGate != nil {
		return s.onGate(ctx, c)
	}
	return GateOutcome{Outcome: GatePassed}, nil
}

func (s *conflictGateSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	s.mu.Lock()
	s.landRuns = append(s.landRuns, c.RunID)
	tree := s.trees[c.RunID]
	s.mu.Unlock()
	if tree == "" {
		out, err := exec.CommandContext(ctx, "git", "-C", c.Worktree, "rev-parse", c.HeadSHA+"^{tree}").Output()
		if err != nil {
			return LandOutcome{}, err
		}
		tree = strings.TrimSpace(string(out))
	}
	trunk, err := land.OpenTrunk(s.root)
	if err != nil {
		return LandOutcome{}, err
	}
	out, err := land.Land(ctx, s.db, trunk, land.LandingRequest{
		ItemID: c.ItemID, RunID: c.RunID, BaseRef: TrunkRef, BaseSHA: c.BaseSHA, HeadSHA: c.HeadSHA,
		ObservedTrunk: c.ObservedTrunk, At: s.now(),
		Verdict: land.Verdict{VerdictID: c.RunID + "-gate", BaseSHA: c.BaseSHA, TreeSHA: tree, Result: land.VerdictPass},
	})
	if err != nil {
		return LandOutcome{}, err
	}
	if out.Result == land.ResultSquashConflict {
		return LandOutcome{Result: LandSquashConflict, ConflictPaths: out.ConflictPaths}, nil
	}
	if !out.Landed() {
		return LandOutcome{Result: LandRefused, Reason: out.Reason}, nil
	}
	return LandOutcome{Result: LandLanded, TrunkAfter: out.TrunkAfter}, nil
}

type syncCaptureStager struct {
	mu    sync.Mutex
	specs []StageSpec
}

func (s *syncCaptureStager) Stage(_ context.Context, spec StageSpec) error {
	s.mu.Lock()
	s.specs = append(s.specs, spec)
	s.mu.Unlock()
	return errors.New("sync capture stager: stop after recording the spec")
}

func (s *syncCaptureStager) snapshot() []StageSpec {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]StageSpec(nil), s.specs...)
}

func worktreeCount(t *testing.T, root string) int {
	t.Helper()
	out := runGit(t, root, "worktree", "list", "--porcelain")
	count := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "worktree ") {
			count++
		}
	}
	return count
}

// TestConflictingCandidateGoesToConflictRepairBeforeGateStarts verifies that a
// candidate whose squash no longer applies to the trunk tip is sent to conflict
// repair before any gate starts, without creating a worktree.
func TestConflictingCandidateGoesToConflictRepairBeforeGateStarts(t *testing.T) {
	t.Parallel()
	l, c, _, stager := conflictBaseFixture(t, true)
	var gateStarted atomic.Int32
	steps := &conflictGateSteps{
		root: l.cfg.Root,
		now:  l.cfg.Now,
		onGate: func(_ context.Context, _ Candidate) (GateOutcome, error) {
			gateStarted.Add(1)
			return GateOutcome{Outcome: GatePassed}, nil
		},
	}
	l.cfg.Steps = steps
	worktreesBefore := worktreeCount(t, l.cfg.Root)

	result := &LoopResult{}
	_, landed, err := l.verify(context.Background(), &c, result, &PassTiming{})
	if err != nil && !errors.Is(err, errRepairHeld) {
		t.Fatalf("verify failed: %v", err)
	}
	if landed {
		t.Fatal("conflicting candidate should not land")
	}
	if got := gateStarted.Load(); got != 0 {
		t.Fatalf("gate started %d times, want 0", got)
	}
	if got := worktreeCount(t, l.cfg.Root); got != worktreesBefore {
		t.Fatalf("worktree count changed from %d to %d", worktreesBefore, got)
	}
	if len(stager.specs) != 0 {
		t.Fatalf("staged %d specs, want 0: a conflict returns to its producer at the next pass", len(stager.specs))
	}
	if !conflictReturnRecorded(t, l, c.ItemID) {
		t.Fatalf("no conflict return recorded for %s", c.ItemID)
	}
}

// conflictReturnRecorded reports whether a conflict refusal is recorded for the item,
// the evidence the planner returns it to its producer on.
func conflictReturnRecorded(t *testing.T, l *Loop, itemID string) bool {
	t.Helper()
	st := openFixture(t, l.cfg.Store)
	defer st.Close()
	var got bool
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		var n int
		err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND json_extract(payload, '$.step') = ? AND json_extract(payload, '$.item_id') = ?`, RefusalKind, RefusalConflict, itemID).Scan(&n)
		got = n > 0
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestActiveGateDoesNotCancelRecordedFailureRemovedAtTip(t *testing.T) {
	f, l := designSeatFixture(t)
	root := f.root
	checksDir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(checksDir, "unit.json"), `{"id":"unit","kind":"unit"}`)
	writeForkFile(t, filepath.Join(checksDir, "lint.json"), `{"id":"lint","kind":"unit"}`)
	writeForkFile(t, filepath.Join(root, "shared.txt"), "base\n")
	runGit(t, root, "add", "tools/gate/checks/unit.json", "tools/gate/checks/lint.json", "shared.txt")
	runGit(t, root, "commit", "-qm", "declare unit on base")
	base := runGit(t, root, "rev-parse", "HEAD")

	lane := "lane-1"
	worktree := l.laneTarget(lane)
	runGit(t, worktree, "reset", "--hard", base)
	writeForkFile(t, filepath.Join(worktree, "shared.txt"), "worker\n")
	runGit(t, worktree, "add", "shared.txt")
	runGit(t, worktree, "commit", "-qm", "worker changes shared")
	head := runGit(t, worktree, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(l.laneDirPath(lane), BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(l.laneDirPath(lane), ItemBaseSHAFile), base+"\n")

	runGit(t, root, "rm", "-q", "tools/gate/checks/unit.json")
	writeForkFile(t, filepath.Join(root, "shared.txt"), "trunk\n")
	runGit(t, root, "add", "shared.txt")
	runGit(t, root, "commit", "-qm", "remove unit and conflict")
	tip := runGit(t, root, "rev-parse", "HEAD")

	candidate := Candidate{
		ItemID: "item-a", RunID: "run-item-a-gate", LaneID: lane,
		Worktree: worktree, BaseSHA: base, HeadSHA: head,
	}
	conflicts, err := l.checkTrunkSquashConflict(t.Context(), tip, candidate)
	if err != nil || len(conflicts) == 0 {
		t.Fatalf("fixture does not conflict at %s: conflicts=%v err=%v", shortSHA(tip), conflicts, err)
	}

	runDir := RunDir(root, candidate.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(runDir, GateVerdictRecord), `{"record_version":1,"kind":"gate.verdict","id":"verdict-1","producer":{"system":"tillr","utility":"gate","version":"0.1.0"},"created_at":"2026-11-13T06:21:56Z","payload":{"plan_id":"plan-1","registry_digest":"d1","base_sha":"b1","tree_sha":"t1","result":"fail","checks":[{"check_id":"unit","result":"fail","duration_ms":1,"log_ref":""}]}}`)
	if checks := gateFailingChecks(runDir, candidate.RunID); len(checks) != 1 || checks[0].CheckID != "unit" {
		t.Fatalf("recorded verdict is not readable: %+v", checks)
	}

	if !l.canHandleUndeclaredAtTip(&candidate) {
		t.Fatal("candidate is not eligible for removed-check handling")
	}
	if removed, _, ok := l.failingChecksRemovedAtTip(t.Context(), base, tip, []string{"unit"}); !ok || len(removed) != 1 {
		t.Fatalf("fixture does not classify unit as removed: removed=%v ok=%v", removed, ok)
	}
	if !l.gateCouldFailCheckRemovedAtTip(t.Context(), &candidate, tip) {
		t.Fatal("gate is not bound to a check removed at tip")
	}
	canceled := false
	active := &activeGate{candidate: candidate, cancel: func() { canceled = true }}
	l.activeGatesMu.Lock()
	l.activeGates = map[*activeGate]struct{}{active: {}}
	l.activeGatesMu.Unlock()
	l.checkActiveGatesOnTrunkMove(t.Context(), tip)

	if active.hasConflict() || canceled {
		conflicts, conflictTip := active.conflict()
		t.Fatalf("removed-check failure was canceled as a trunk conflict: canceled=%v tip=%s conflicts=%v", canceled, conflictTip, conflicts)
	}
	if removed, _, ok := l.failingChecksRemovedAtTip(t.Context(), base, tip, []string{"unit"}); !ok || len(removed) != 1 {
		t.Fatalf("fixture does not classify unit as removed: removed=%v ok=%v", removed, ok)
	}
}

// TestRunningGateStopsImmediatelyWhenTrunkLandingConflicts verifies that when a
// landing moves the trunk while sibling gates are running, a candidate whose
// squash no longer applies has its gate stopped immediately and goes to conflict
// repair, while a disjoint sibling's gate keeps running and lands.
func TestRunningGateStopsImmediatelyWhenTrunkLandingConflicts(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	t.Parallel()
	items := []string{"item-winner", "item-loser", "item-disjoint"}
	lanes := []string{"lane-1", "lane-2", "lane-3"}
	f := newRefusalLoopFixtureWithLanes(t, len(lanes), items...)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = ''`)
		return err
	})
	writeForkFile(t, filepath.Join(f.root, ".git", "info", "exclude"), ".tillr/\n")
	writeForkFile(t, filepath.Join(f.root, "shared.go"), "package fixture\n// initial\n")
	writeForkFile(t, filepath.Join(f.root, "other.go"), "package fixture\n// initial\n")
	runGit(t, f.root, "add", "shared.go", "other.go")
	runGit(t, f.root, "commit", "-qm", "seed shared and other")
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	entered := make(chan string, len(items))
	loserCanceled := make(chan struct{})
	releaseDisjoint := make(chan struct{})
	var disjointCanceled atomic.Bool

	steps := &conflictGateSteps{
		db:    db,
		root:  f.root,
		trees: map[string]string{},
		onGate: func(gctx context.Context, c Candidate) (GateOutcome, error) {
			entered <- c.ItemID
			switch c.ItemID {
			case "item-loser":
				// Never released by the test: only trunk-move cancellation stops it.
				<-gctx.Done()
				close(loserCanceled)
				return GateOutcome{}, gctx.Err()
			case "item-disjoint":
				select {
				case <-releaseDisjoint:
					return GateOutcome{Outcome: GatePassed}, nil
				case <-gctx.Done():
					disjointCanceled.Store(true)
					return GateOutcome{}, gctx.Err()
				}
			default:
				return GateOutcome{Outcome: GatePassed}, nil
			}
		},
	}
	stager := &syncCaptureStager{}
	var report bytes.Buffer
	l, err := NewLoop(LoopConfig{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot,
		Lanes: lanes, Steps: steps, Stage: stager, Report: &report,
		Policy: &Policy{DefaultBackend: "fixture", Backends: map[string]Backend{"fixture": {Adapter: "fixture"}}},
		Now:    func() time.Time { return time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		l.examinations.Wait()
		if t.Failed() {
			t.Log(report.String())
		}
	}()
	steps.now = l.cfg.Now

	type laneSetup struct {
		item, lane, file, content string
	}
	setups := []laneSetup{
		{"item-winner", "lane-1", "shared.go", "package fixture\n// winner change\n"},
		{"item-loser", "lane-2", "shared.go", "package fixture\n// loser change\n"},
		{"item-disjoint", "lane-3", "other.go", "package fixture\n// disjoint change\n"},
	}
	works := make([]pendingWork, len(setups))
	for i, s := range setups {
		wt := l.lanePath(s.lane)
		runGit(t, wt, "reset", "--hard", base)
		writeForkFile(t, filepath.Join(wt, s.file), s.content)
		laneDir := l.laneDirPath(s.lane)
		writeForkFile(t, filepath.Join(laneDir, FenceFile), s.file+"\n")
		writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), base+"\n")
		writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), base+"\n")
		writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
		runGit(t, wt, "add", s.file)
		runGit(t, wt, "commit", "-qm", "test: "+s.item)
		head := runGit(t, wt, "rev-parse", "HEAD")
		runID := "run-" + s.item
		runDir := RunDir(f.root, runID)
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(runDir, BaseSHAFile), base+"\n")
		writeForkFile(t, filepath.Join(runDir, ItemBaseSHAFile), base+"\n")
		writeForkFile(t, filepath.Join(runDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
		req := &run.Request{RunID: runID, ItemID: s.item, LaneID: s.lane, Backend: "fixture"}
		cand := &Candidate{ItemID: s.item, RunID: runID, LaneID: s.lane, Worktree: wt, BaseSHA: base, HeadSHA: head, Request: req}
		steps.trees[runID] = runGit(t, wt, "rev-parse", "HEAD^{tree}")
		works[i] = pendingWork{
			Decision:  Decision{Action: ActionJudge, ItemID: s.item, LaneID: s.lane, RunRequest: req},
			Candidate: cand,
			BaseSHA:   base,
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, dispatchStartedKind, runID, pendingWork{
				Decision: Decision{ItemID: s.item, LaneID: s.lane, RunRequest: req},
				BaseSHA:  base,
			}, l.cfg.Now())
		})
	}

	// Start loser and disjoint gates first and wait until both are running.
	l.launchExamination(ctx, works[1].Decision, &works[1], l.cfg.Now(), &PassTiming{}, nil)
	l.launchExamination(ctx, works[2].Decision, &works[2], l.cfg.Now(), &PassTiming{}, nil)
	guard := time.NewTimer(hangGuard)
	defer guard.Stop()
	seen := map[string]bool{}
	for len(seen) < 2 {
		select {
		case id := <-entered:
			seen[id] = true
		case <-guard.C:
			t.Fatalf("timed out waiting for loser and disjoint gates to start; saw %v", seen)
		}
	}

	// Now launch winner, which passes its gate and lands on shared.txt.
	l.launchExamination(ctx, works[0].Decision, &works[0], l.cfg.Now(), &PassTiming{}, nil)

	// Wait for loser's gate to be canceled by winner's landing.
	select {
	case <-loserCanceled:
	case <-guard.C:
		t.Fatal("loser gate was not stopped when conflicting trunk landing moved main")
	}

	// Release disjoint gate; it must still be running and land cleanly.
	close(releaseDisjoint)

	completed := map[string]runCompletion{}
	for len(completed) < 3 {
		done, ok := l.waitCompletion(hangGuard)
		if !ok {
			t.Fatalf("timed out waiting for examinations to finish; completed %d/3", len(completed))
		}
		delete(l.active, done.id)
		completed[done.id] = done
	}

	if disjointCanceled.Load() {
		t.Fatal("disjoint sibling gate was canceled even though its squash still applied")
	}
	if w := completed["run-item-winner"]; w.outcome.err != nil || w.result.Landed != 1 {
		t.Fatalf("winner did not land: %+v", w)
	}
	if d := completed["run-item-disjoint"]; d.outcome.err != nil || d.result.Landed != 1 {
		t.Fatalf("disjoint sibling did not land: %+v", d)
	}
	if lo := completed["run-item-loser"]; lo.outcome.err != nil || lo.result.Landed != 0 {
		t.Fatalf("loser unexpected outcome: %+v", lo)
	}

	for _, spec := range stager.snapshot() {
		if spec.Conflict != nil {
			t.Fatalf("a conflict-fix spec was staged for %s; the conflict returns to its producer", spec.ItemID)
		}
	}
	if !conflictReturnRecorded(t, l, "item-loser") {
		t.Fatal("no conflict return recorded for item-loser")
	}
}

// TestDetachedGateStopsWhenTrunkLandingConflicts verifies that a real detached
// gate supervisor process is stopped promptly when a trunk landing invalidates
// its candidate's squash.
func TestDetachedGateStopsWhenTrunkLandingConflicts(t *testing.T) {
	t.Parallel()
	l, c, _, stager := conflictBaseFixture(t, false)
	if s, err := store.Open(context.Background(), l.cfg.Store, true); err != nil {
		t.Fatal(err)
	} else {
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET body_ref = ''`)
			return err
		}); err != nil {
			s.Close()
			t.Fatal(err)
		}
		s.Close()
	}
	// conflictBaseFixture(false) moved trunk on other.txt, so c still applies before gate.
	gateScript := filepath.Join(t.TempDir(), "slow-gate.sh")
	startedFile := filepath.Join(t.TempDir(), "gate-started")
	script := fmt.Sprintf("#!/bin/sh\necho started > %q\nexec sleep 60\n", startedFile)
	if err := os.WriteFile(gateScript, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	l.cfg.Steps = &ProcessSteps{
		Root:        l.cfg.Root,
		Store:       l.cfg.Store,
		GateProgram: gateScript,
	}

	doneCh := make(chan error, 1)
	go func() {
		_, _, err := l.verify(context.Background(), &c, &LoopResult{}, &PassTiming{})
		doneCh <- err
	}()

	// Wait for the detached gate script to actually start.
	deadline := time.Now().Add(hangGuard)
	for {
		if _, err := os.Stat(startedFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("detached gate script did not start in time")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Now move trunk with a conflicting change on shared.txt and notify active gates.
	writeForkFile(t, filepath.Join(l.cfg.Root, "shared.txt"), "conflicting trunk change\n")
	runGit(t, l.cfg.Root, "add", "shared.txt")
	runGit(t, l.cfg.Root, "commit", "-qm", "conflicting trunk landing")
	newTip := runGit(t, l.cfg.Root, "rev-parse", TrunkRef)
	l.checkActiveGatesOnTrunkMove(context.Background(), newTip)

	select {
	case err := <-doneCh:
		if err != nil && !errors.Is(err, errRepairHeld) {
			t.Fatalf("verify returned error: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("detached gate did not stop promptly on conflicting trunk move")
	}
	if len(stager.specs) != 0 {
		t.Fatalf("staged %d specs, want 0: a conflict returns to its producer", len(stager.specs))
	}
}

// TestTrunkSquashCheckRunsOneGitProcessPerCandidatePerTrunkMove verifies that
// checking active gates on a trunk move spawns exactly one git process per
// candidate per trunk move and starts no worktree.
func TestTrunkSquashCheckRunsOneGitProcessPerCandidatePerTrunkMove(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixtureWithLanes(t, 2, "item-1", "item-2")
	writeForkFile(t, filepath.Join(f.root, "a.txt"), "base\n")
	writeForkFile(t, filepath.Join(f.root, "b.txt"), "base\n")
	runGit(t, f.root, "add", "a.txt", "b.txt")
	runGit(t, f.root, "commit", "-qm", "seed")
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	l, err := NewLoop(LoopConfig{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot,
		Lanes:  []string{"lane-1", "lane-2"},
		Steps:  &recordingSteps{},
		Stage:  &captureStager{},
		Policy: &Policy{DefaultBackend: "fixture", Backends: map[string]Backend{"fixture": {Adapter: "fixture"}}},
		Now:    func() time.Time { return time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}

	makeCand := func(itemID, lane, file, content string) Candidate {
		wt := l.lanePath(lane)
		runGit(t, wt, "reset", "--hard", base)
		writeForkFile(t, filepath.Join(wt, file), content)
		runGit(t, wt, "add", file)
		runGit(t, wt, "commit", "-qm", itemID)
		return Candidate{
			ItemID: itemID, RunID: "run-" + itemID, LaneID: lane,
			Worktree: wt, BaseSHA: base, HeadSHA: runGit(t, wt, "rev-parse", "HEAD"),
		}
	}
	c1 := makeCand("item-1", "lane-1", "a.txt", "cand1\n")
	c2 := makeCand("item-2", "lane-2", "b.txt", "cand2\n")

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	g1, conflicts1, _, err := l.prepareActiveGate(ctx1, c1, cancel1)
	if err != nil || len(conflicts1) != 0 || g1 == nil {
		t.Fatalf("prepareActiveGate c1: g=%v conflicts=%v err=%v", g1, conflicts1, err)
	}
	defer l.unregisterActiveGate(g1)
	g2, conflicts2, _, err := l.prepareActiveGate(ctx2, c2, cancel2)
	if err != nil || len(conflicts2) != 0 || g2 == nil {
		t.Fatalf("prepareActiveGate c2: g=%v conflicts=%v err=%v", g2, conflicts2, err)
	}
	defer l.unregisterActiveGate(g2)

	// Advance trunk on a.txt (conflicts with c1, clean for c2).
	writeForkFile(t, filepath.Join(f.root, "a.txt"), "trunk\n")
	runGit(t, f.root, "add", "a.txt")
	runGit(t, f.root, "commit", "-qm", "trunk move")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	// Wrap git in PATH to record each git process as its exact argv, one file
	// per process so concurrent gate checks cannot interleave their records.
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	argvDir := t.TempDir()
	wrapper := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\0' \"$@\" > %q/$$.argv\nexec %q \"$@\"\n", argvDir, realGit)
	if err := os.WriteFile(filepath.Join(binDir, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	l.cfg.ChildEnv = []string{"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH")}

	l.checkActiveGatesOnTrunkMove(context.Background(), tip)
	afterFirst := readGitInvocations(t, argvDir)
	if len(afterFirst) != 4 {
		t.Fatalf("expected 4 git processes (effective-base + merge-tree per candidate per trunk move), got %d: %q", len(afterFirst), afterFirst)
	}
	// Duplicate notification for the same tip must spawn zero additional processes.
	l.checkActiveGatesOnTrunkMove(context.Background(), tip)
	lines := readGitInvocations(t, argvDir)
	if len(lines) != len(afterFirst) {
		t.Fatalf("duplicate notification spawned %d extra git processes: %q", len(lines)-len(afterFirst), lines[len(afterFirst):])
	}

	var parentQueries, mergeTrees int
	for _, argv := range lines {
		if len(argv) < 2 || argv[0] != "-C" || argv[1] != l.cfg.Root {
			t.Fatalf("git process must run with -C and the repository root as separate argv entries: %q", argv)
		}
		switch verb := gitVerb(argv); {
		case verb == "merge-tree" && slices.Contains(argv, "--write-tree"):
			mergeTrees++
		case verb == "show" && slices.Contains(argv, "--format=%P"):
			parentQueries++
		default:
			t.Fatalf("unexpected git command: %q", argv)
		}
		if gitVerb(argv) == "worktree" {
			t.Fatalf("squash check must not touch worktrees: %q", argv)
		}
	}
	if parentQueries != 2 {
		t.Fatalf("expected 2 parent queries, got %d: %q", parentQueries, lines)
	}
	if mergeTrees != 2 {
		t.Fatalf("expected 2 merge-tree --write-tree processes, got %d: %q", mergeTrees, lines)
	}
	if ctx1.Err() == nil {
		t.Fatal("conflicting candidate c1 gate was not canceled")
	}
	if ctx2.Err() != nil {
		t.Fatal("non-conflicting candidate c2 gate was canceled")
	}
}

// readGitInvocations returns the argv of every git process the wrapper
// recorded in argvDir. Each argument is NUL-terminated, so an argument
// containing spaces or the word "worktree" stays one entry.
func readGitInvocations(t *testing.T, argvDir string) [][]string {
	t.Helper()
	entries, err := os.ReadDir(argvDir)
	if err != nil {
		t.Fatalf("reading git argv records: %v", err)
	}
	var invocations [][]string
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(argvDir, entry.Name()))
		if err != nil {
			t.Fatalf("reading git argv record %s: %v", entry.Name(), err)
		}
		invocations = append(invocations, strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00"))
	}
	return invocations
}

// gitVerb returns the git subcommand in argv, skipping any leading `-C <dir>`
// pairs so that a directory operand such as ".../worktree/repo" is never read
// as a verb.
func gitVerb(argv []string) string {
	i := 0
	for i+1 < len(argv) && argv[i] == "-C" {
		i += 2
	}
	if i < len(argv) {
		return argv[i]
	}
	return ""
}

// TestGitVerbSkipsDirectoryOperand is the negative control for the git argv
// checks: a -C directory containing spaces and "worktree" is not a verb, while
// a real worktree subcommand is.
func TestGitVerbSkipsDirectoryOperand(t *testing.T) {
	t.Parallel()
	dir := "/tmp/scratch worktree/repo"
	if got := gitVerb([]string{"-C", dir, "show", "-s", "--format=%P", "abc"}); got != "show" {
		t.Fatalf("verb with worktree directory operand = %q, want show", got)
	}
	if got := gitVerb([]string{"-C", dir, "worktree", "add", "/x"}); got != "worktree" {
		t.Fatalf("real worktree verb = %q, want worktree", got)
	}
}

// TestActiveGateIgnoresSupportRevisionAndPackMirrorConflicts verifies that when
// trunk moves tools/tillr/buildstamp/support-revision and its pack mirror, an
// unrelated candidate touching disjoint support files (and its own regenerated
// support-revision) is neither refused in prepareActiveGate nor aborted in
// checkActiveGatesOnTrunkMove, while a candidate with a real non-mirror
// conflict is still aborted with only the non-mirror conflict reported.
func TestActiveGateIgnoresSupportRevisionAndPackMirrorConflicts(t *testing.T) {
	t.Parallel()
	items := []string{"item-1", "item-2", "item-3"}
	f := newRefusalLoopFixtureWithLanes(t, 3, items...)
	writeForkFile(t, filepath.Join(f.root, ".git", "info", "exclude"), ".tillr/\n")
	l, err := NewLoop(LoopConfig{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot,
		Lanes:  []string{"lane-1", "lane-2", "lane-3"},
		Steps:  &recordingSteps{},
		Stage:  &captureStager{},
		Policy: &Policy{DefaultBackend: "fixture", Backends: map[string]Backend{"fixture": {Adapter: "fixture"}}},
		Now:    func() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	const (
		revPath       = "tools/tillr/buildstamp/support-revision"
		revMirrorPath = tillrMirrorRoot + "tillr/buildstamp/support-revision"
	)
	for path, body := range map[string]string{
		"yolo-packs/tillr/pack.json": "{}",
		revPath:                      "sha256:0000000000000000000000000000000000000000000000000000000000000000\n",
		revMirrorPath:                "sha256:0000000000000000000000000000000000000000000000000000000000000000\n",
		"a.txt":                      "base\n",
		"b.txt":                      "base\n",
	} {
		writePackFixture(t, f.root, path, body)
	}
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "seed support-revision and pack manifest")
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	makeCand := func(itemID, lane, file, content, rev string) Candidate {
		wt := l.lanePath(lane)
		runGit(t, wt, "reset", "--hard", base)
		writePackFixture(t, wt, file, content)
		writePackFixture(t, wt, revPath, rev+"\n")
		writePackFixture(t, wt, revMirrorPath, rev+"\n")
		runGit(t, wt, "add", file, revPath, revMirrorPath)
		runGit(t, wt, "commit", "-qm", itemID)
		return Candidate{
			ItemID: itemID, RunID: "run-" + itemID, LaneID: lane,
			Worktree: wt, BaseSHA: base, HeadSHA: runGit(t, wt, "rev-parse", "HEAD"),
		}
	}
	// c2 is disjoint from trunk's change (b.txt vs a.txt) and only conflicts on support-revision.
	c2 := makeCand("item-2", "lane-2", "b.txt", "cand2\n", "sha256:2222222222222222222222222222222222222222222222222222222222222222")
	// c3 conflicts on both a.txt and support-revision.
	c3 := makeCand("item-3", "lane-3", "a.txt", "cand3\n", "sha256:3333333333333333333333333333333333333333333333333333333333333333")

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	g2, conflicts2, _, err := l.prepareActiveGate(ctx2, c2, cancel2)
	if err != nil || len(conflicts2) != 0 || g2 == nil {
		t.Fatalf("prepareActiveGate c2 before trunk move: g=%v conflicts=%v err=%v", g2, conflicts2, err)
	}
	defer l.unregisterActiveGate(g2)

	ctx3, cancel3 := context.WithCancel(context.Background())
	defer cancel3()
	g3, conflicts3, _, err := l.prepareActiveGate(ctx3, c3, cancel3)
	if err != nil || len(conflicts3) != 0 || g3 == nil {
		t.Fatalf("prepareActiveGate c3 before trunk move: g=%v conflicts=%v err=%v", g3, conflicts3, err)
	}
	defer l.unregisterActiveGate(g3)

	// Advance trunk on a.txt and support-revision (mirroring a concurrent support-file landing).
	writeForkFile(t, filepath.Join(f.root, "a.txt"), "trunk\n")
	writeForkFile(t, filepath.Join(f.root, revPath), "sha256:1111111111111111111111111111111111111111111111111111111111111111\n")
	writeForkFile(t, filepath.Join(f.root, revMirrorPath), "sha256:1111111111111111111111111111111111111111111111111111111111111111\n")
	runGit(t, f.root, "add", "a.txt", revPath, revMirrorPath)
	runGit(t, f.root, "commit", "-qm", "trunk move support-revision")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	l.checkActiveGatesOnTrunkMove(context.Background(), tip)

	if ctx2.Err() != nil {
		t.Fatal("c2 gate was aborted solely because support-revision changed on trunk")
	}
	if conflicts, _ := g2.conflict(); len(conflicts) != 0 {
		t.Fatalf("c2 recorded conflicts %v, want none", conflicts)
	}
	if ctx3.Err() == nil {
		t.Fatal("c3 gate with real non-mirror conflict on a.txt was not aborted")
	}
	gotC3Conflicts, _ := g3.conflict()
	if len(gotC3Conflicts) != 1 || !strings.Contains(gotC3Conflicts[0], "a.txt") {
		t.Fatalf("c3 conflicts = %v, want only a.txt (mirror/support-revision filtered out)", gotC3Conflicts)
	}

	// prepareActiveGate on the moved tip must also admit c2 without bouncing to conflict repair.
	ctx2b, cancel2b := context.WithCancel(context.Background())
	defer cancel2b()
	g2b, conflicts2b, _, err := l.prepareActiveGate(ctx2b, c2, cancel2b)
	if err != nil || len(conflicts2b) != 0 || g2b == nil {
		t.Fatalf("prepareActiveGate c2 after trunk move: g=%v conflicts=%v err=%v", g2b, conflicts2b, err)
	}
	l.unregisterActiveGate(g2b)
}

// TestReattachedLiveDetachedGateRegistersAndCancelsOnTrunkMove verifies that
// when verifyStepOnce reattaches to an already-running detached gate
// (liveGate && !doneGate), it registers the gate in l.activeGates via
// prepareActiveGate and cancels immediately when checkActiveGatesOnTrunkMove
// observes a conflicting trunk move.
func TestReattachedLiveDetachedGateRegistersAndCancelsOnTrunkMove(t *testing.T) {
	t.Parallel()
	l, c, _, stager := conflictBaseFixture(t, false)
	if s, err := store.Open(context.Background(), l.cfg.Store, true); err != nil {
		t.Fatal(err)
	} else {
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET body_ref = ''`)
			return err
		}); err != nil {
			s.Close()
			t.Fatal(err)
		}
		s.Close()
	}
	gateScript := filepath.Join(t.TempDir(), "slow-gate.sh")
	startedFile := filepath.Join(t.TempDir(), "gate-started")
	script := fmt.Sprintf("#!/bin/sh\necho started > %q\nexec sleep 60\n", startedFile)
	if err := os.WriteFile(gateScript, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	procSteps := &ProcessSteps{
		Root:        l.cfg.Root,
		Store:       l.cfg.Store,
		GateProgram: gateScript,
		Now:         l.cfg.Now,
	}
	l.cfg.Steps = procSteps

	// Start the detached gate before verifyStepOnce runs so verifyStepOnce enters
	// the reattaching (liveGate && !doneGate) branch.
	h, err := procSteps.startOrAttachDetachedGate(context.Background(), c)
	if err != nil {
		t.Fatalf("startOrAttachDetachedGate: %v", err)
	}
	defer procSteps.stopDetachedGate(h)

	startedTimer := time.NewTimer(hangGuard)
	defer startedTimer.Stop()
	startedTick := time.NewTicker(20 * time.Millisecond)
	defer startedTick.Stop()
	for {
		if _, err := os.Stat(startedFile); err == nil {
			break
		}
		select {
		case <-startedTimer.C:
			t.Fatal("detached gate script did not start in time")
		case <-startedTick.C:
		}
	}
	if live, done := procSteps.hasDetachedGate(c); !live || done {
		t.Fatalf("hasDetachedGate = (live=%v, done=%v), want (true, false)", live, done)
	}

	type verifyOut struct {
		landed bool
		err    error
	}
	doneCh := make(chan verifyOut, 1)
	go func() {
		_, landed, err := l.verifyStepOnce(context.Background(), &c, &LoopResult{}, &PassTiming{}, false, false)
		doneCh <- verifyOut{landed: landed, err: err}
	}()

	// Wait for the reattached gate to register in l.activeGates via prepareActiveGate.
	regTimer := time.NewTimer(hangGuard)
	defer regTimer.Stop()
	regTick := time.NewTicker(10 * time.Millisecond)
	defer regTick.Stop()
	for {
		l.activeGatesMu.Lock()
		n := len(l.activeGates)
		l.activeGatesMu.Unlock()
		if n == 1 {
			break
		}
		select {
		case <-regTimer.C:
			t.Fatalf("reattached live detached gate did not register in l.activeGates (count=%d)", n)
		case <-regTick.C:
		}
	}

	// Move trunk with a conflicting change on shared.txt and notify active gates.
	writeForkFile(t, filepath.Join(l.cfg.Root, "shared.txt"), "conflicting trunk change\n")
	runGit(t, l.cfg.Root, "add", "shared.txt")
	runGit(t, l.cfg.Root, "commit", "-qm", "conflicting trunk landing")
	newTip := runGit(t, l.cfg.Root, "rev-parse", TrunkRef)
	l.checkActiveGatesOnTrunkMove(context.Background(), newTip)

	cancelTimer := time.NewTimer(hangGuard)
	defer cancelTimer.Stop()
	select {
	case out := <-doneCh:
		if out.err != nil && !errors.Is(out.err, errRepairHeld) {
			t.Fatalf("verifyStepOnce returned error: %v", out.err)
		}
		if out.landed {
			t.Fatal("conflicting reattached detached gate should not land")
		}
	case <-cancelTimer.C:
		t.Fatal("reattached live detached gate did not cancel promptly on conflicting trunk move")
	}
	if !conflictReturnRecorded(t, l, c.ItemID) {
		t.Fatalf("no conflict return recorded for %s", c.ItemID)
	}
	if len(stager.specs) != 0 {
		t.Fatalf("staged %d specs, want 0", len(stager.specs))
	}
}

type preVerifySteps struct {
	conflictGateSteps
	laneRoot     string
	judgeStarted *atomic.Int32
	gateStarted  *atomic.Int32
	t            *testing.T
}

func (s *preVerifySteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.judgeStarted.Add(1)
	if req.Node == "judge" || req.NodeID == "evaluate" || req.Seat == "review" {
		laneDir := filepath.Join(s.laneRoot, req.LaneID)
		wt := filepath.Join(laneDir, WorktreeDir)
		head := runGit(s.t, wt, "rev-parse", "HEAD")
		tree := runGit(s.t, wt, "rev-parse", head+"^{tree}")
		output := item.JudgeOutput{
			EvaluatedHead: head,
			EvaluatedTree: tree,
			Outcome:       "pass",
			Verdicts: []item.JudgeEntry{{
				CriterionID:   "c1",
				CriterionHash: item.CriterionHash("the first criterion of " + req.ItemID),
				Verdict:       "done",
				ClaimClass:    item.ClaimVerification,
				Reason:        "passed",
				Evidence:      []string{"commit:" + head},
			}},
		}
		raw, _ := json.Marshal(output)
		writeForkFile(s.t, filepath.Join(run.DurableDir(laneDir, req.RunID), "eval.output"), string(raw))
	}
	reportPath := filepath.Join(s.laneRoot, req.LaneID, "report.md")
	writeForkFile(s.t, reportPath, "RESULT: done\n")
	rec := run.Record{
		RunID:        req.RunID,
		ItemID:       req.ItemID,
		LaneID:       req.LaneID,
		Backend:      req.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    "2026-12-08T00:00:00Z",
		FinishedAt:   "2026-12-08T00:00:00Z",
		EndCause:     run.EndNormalExit,
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
	}
	if s.db != nil {
		if err := s.db.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) }); err != nil {
			return rec, "", err
		}
	}
	return rec, "RESULT: done\n", nil
}

func (s *preVerifySteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	s.gateStarted.Add(1)
	return s.conflictGateSteps.Gate(ctx, c)
}

// TestPreVerifyLoopJudgeCandidateConflictAndDisjoint verifies that before
// judgeCandidate in verifyStepOnce (!reattaching), a conflicting trunk move
// routes directly to conflictFix without launching a verify run, while a
// disjoint trunk move proceeds to verify with zero rebases.
func TestPreVerifyLoopJudgeCandidateConflictAndDisjoint(t *testing.T) {
	t.Parallel()
	t.Run("conflict_skips_verify", func(t *testing.T) {
		t.Parallel()
		l, c, _, stager := conflictBaseFixture(t, true)
		fixtureWrite(t, refusalLoopFixture{root: l.cfg.Root, storePath: l.cfg.Store, laneRoot: l.cfg.LaneRoot}, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET judge_mode='agent', body_ref='' WHERE item_id=?`, c.ItemID)
			return err
		})
		var judgeStarted, gateStarted atomic.Int32
		l.cfg.Steps = &preVerifySteps{
			conflictGateSteps: conflictGateSteps{root: l.cfg.Root, now: l.cfg.Now},
			laneRoot:          l.cfg.LaneRoot,
			judgeStarted:      &judgeStarted,
			gateStarted:       &gateStarted,
			t:                 t,
		}
		stop, landed, err := l.verifyStepOnce(context.Background(), &c, &LoopResult{}, &PassTiming{}, false, false)
		if err != nil && !errors.Is(err, errRepairHeld) {
			t.Fatalf("verifyStepOnce failed: %v", err)
		}
		if stop != "" || landed {
			t.Fatalf("verifyStepOnce = (stop=%q, landed=%v), want (\"\", false)", stop, landed)
		}
		if got := judgeStarted.Load(); got != 0 {
			t.Fatalf("verify/judge started %d times, want 0 on pre-verify conflict", got)
		}
		if got := gateStarted.Load(); got != 0 {
			t.Fatalf("gate started %d times, want 0 on pre-verify conflict", got)
		}
		if len(stager.specs) != 0 {
			t.Fatalf("staged %d specs, want 0", len(stager.specs))
		}
		if !conflictReturnRecorded(t, l, c.ItemID) {
			t.Fatalf("no conflict return recorded for %s", c.ItemID)
		}
	})

	t.Run("disjoint_runs_verify_without_rebase", func(t *testing.T) {
		t.Parallel()
		l, c, _, _ := conflictBaseFixture(t, false)
		db, err := store.Open(context.Background(), l.cfg.Store, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET judge_mode='agent', body_ref='' WHERE item_id=?`, c.ItemID)
			return err
		}); err != nil {
			db.Close()
			t.Fatal(err)
		}
		l.currentPolicy().Seats["review"] = "reviewer"
		l.currentPolicy().Backends["reviewer"] = Backend{Adapter: "fixture", Model: "review-model"}
		origBase, origHead := c.BaseSHA, c.HeadSHA
		writeForkFile(t, filepath.Join(RunDir(l.cfg.Root, c.RunID), ItemBaseSHAFile), origBase+"\n")
		writeForkFile(t, filepath.Join(RunDir(l.cfg.Root, c.RunID), BaseSHAFile), origBase+"\n")
		var judgeStarted, gateStarted atomic.Int32
		l.cfg.Steps = &preVerifySteps{
			conflictGateSteps: conflictGateSteps{
				db:    db,
				root:  l.cfg.Root,
				now:   l.cfg.Now,
				trees: map[string]string{},
			},
			laneRoot:     l.cfg.LaneRoot,
			judgeStarted: &judgeStarted,
			gateStarted:  &gateStarted,
			t:            t,
		}
		defer db.Close()

		res := &LoopResult{}
		stop, landed, err := l.verifyStepOnce(context.Background(), &c, res, &PassTiming{}, false, false)
		if err != nil {
			t.Fatalf("verifyStepOnce failed: %v", err)
		}
		if stop != "" || !landed {
			t.Fatalf("verifyStepOnce = (stop=%q, landed=%v, refused=%v detail=%q), want (\"\", true)", stop, landed, res.RefusedSteps, res.Detail)
		}
		if got := judgeStarted.Load(); got != 1 {
			t.Fatalf("verify/judge started %d times, want 1 on disjoint trunk move", got)
		}
		if got := gateStarted.Load(); got != 1 {
			t.Fatalf("gate started %d times, want 1", got)
		}
		if c.RebasedFromHead != "" || c.BaseSHA != origBase || c.HeadSHA != origHead {
			t.Fatalf("candidate was rebased on disjoint trunk move: base=%s->%s head=%s->%s rebasedFrom=%s",
				origBase, c.BaseSHA, origHead, c.HeadSHA, c.RebasedFromHead)
		}
	})
}

// TestPreVerifyWorkflowEvaluatorConflictAndDisjoint verifies that before
// launching verify in settleEvaluator, a conflicting trunk move skips verify
// and routes directly to conflictFix, while a disjoint trunk move runs verify
// with zero rebases.
func TestPreVerifyWorkflowEvaluatorConflictAndDisjoint(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (refusalLoopFixture, *Loop, *judgeRouteSteps, string, string) {
		t.Helper()
		f, l, s := judgeRouteFixture(t, "pass")
		writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), evaluatorWorkflow)
		runGit(t, f.root, "add", "config/tillr/workflows")
		runGit(t, f.root, "commit", "-qm", "evaluator workflow")
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET workflow='scout-then-build@v1' WHERE item_id='item-a'`)
			return err
		})
		res := &LoopResult{}
		for i := 0; i < 6 && len(s.runs) < 2; i++ {
			graphPass(t, l, res)
		}
		if len(s.runs) != 2 {
			t.Fatalf("expected 2 producer runs before evaluator, got %+v", s.runs)
		}
		head := runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD")
		return f, l, s, base, head
	}

	t.Run("conflict_skips_verify", func(t *testing.T) {
		t.Parallel()
		f, l, s, _, _ := setup(t)
		// Move trunk on the exact file written by the work stage (tools/item-a/result.txt).
		if err := os.MkdirAll(filepath.Join(f.root, "tools/item-a"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "tools/item-a/result.txt"), "conflicting trunk edit\n")
		runGit(t, f.root, "add", "tools/item-a/result.txt")
		runGit(t, f.root, "commit", "-qm", "conflicting trunk move")

		res := &LoopResult{}
		// Settle the second producer run and dispatch the evaluator node, which hits
		// the pre-verify conflict check without launching evaluate/verify and routes
		// to conflictFix.
		for i := 0; i < 4 && !conflictReturnRecorded(t, l, "item-a"); i++ {
			graphPass(t, l, res)
		}
		if len(s.runs) != 2 {
			t.Fatalf("evaluator/verify launched despite pre-verify conflict: runs=%+v", s.runs)
		}
		if res.Landed != 0 {
			t.Fatalf("conflicting candidate should not land, got Landed=%d", res.Landed)
		}
		if !conflictReturnRecorded(t, l, "item-a") {
			t.Fatal("no conflict return recorded for item-a")
		}
		// Verify the next planning pass routes item-a directly to in-place conflict repair
		// at the build stage (ActionDispatch / ReasonReturned / RefusalConflict / !Restart).
		plans := mustPlan(t, l)
		var next Decision
		found := false
		for _, p := range plans {
			if p.decision.ItemID == "item-a" {
				next = p.decision
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("item-a not in planned decisions (%d): %+v", len(plans), plans)
		}
		if next.Action != ActionDispatch || next.Reason != ReasonReturned {
			t.Fatalf("next decision = %s/%s (%+v), want dispatch/returned", next.Action, next.Reason, next)
		}
		if next.Returned == nil || next.Returned.Cause != RefusalConflict || next.Returned.Restart {
			t.Fatalf("next returned = %+v, want non-restart RefusalConflict", next.Returned)
		}
		if next.Workflow == nil || next.NodeIndex < 0 || next.NodeIndex >= len(next.Workflow.Stages) || next.Workflow.Stages[next.NodeIndex].Seat != "build" || next.Workflow.Stages[next.NodeIndex].Access != "write" {
			t.Fatalf("next stage = (wf=%v, idx=%d), want build write stage for in-place conflict repair", next.Workflow, next.NodeIndex)
		}
	})

	t.Run("disjoint_runs_verify_without_rebase", func(t *testing.T) {
		t.Parallel()
		f, l, s, origBase, origHead := setup(t)
		writeForkFile(t, filepath.Join(f.root, "disjoint.txt"), "unrelated trunk edit\n")
		runGit(t, f.root, "add", "disjoint.txt")
		runGit(t, f.root, "commit", "-qm", "disjoint trunk move")
		trunkTip := runGit(t, f.root, "rev-parse", TrunkRef)

		res := &LoopResult{}
		for i := 0; i < 6 && res.Landed == 0; i++ {
			graphPass(t, l, res)
		}
		if len(s.runs) != 3 || s.runs[2].NodeID != "evaluate" {
			t.Fatalf("expected evaluate run on disjoint trunk move, got runs=%+v", s.runs)
		}
		if res.Landed != 1 {
			t.Fatalf("disjoint candidate did not land: %+v", res)
		}
		// Verify no rebase occurred before evaluate ran: origHead is still based on origBase, not trunkTip.
		if mb := runGit(t, f.root, "merge-base", trunkTip, origHead); mb != origBase {
			t.Fatalf("merge-base(trunkTip, origHead) = %s, want %s (zero rebases)", mb, origBase)
		}
	})
}
