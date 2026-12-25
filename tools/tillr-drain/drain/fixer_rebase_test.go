package drain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/proctest"
	"github.com/mschulkind-oss/tillr/store"
)

// conflictingFixer puts a fixer commit on lane-1 and a conflicting repair on the trunk,
// the shape seen live on 2026-11-18: another commit repaired the trunk by removing the
// region the fixer edited.
func conflictingFixer(t *testing.T) (refusalLoopFixture, *Loop, Candidate, string, *strings.Builder) {
	t.Helper()
	f, l, fixer, red := fixerRoutingFixture(t)
	report := &strings.Builder{}
	l.cfg.Report = report
	lane := l.laneTarget("lane-1")
	runGit(t, lane, "reset", "-q", "--hard", red)
	writeForkFile(t, filepath.Join(lane, "base.txt"), "the fixer's edit\n")
	runGit(t, lane, "commit", "-qam", "fixer edits base")
	head := runGit(t, lane, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(f.root, "base.txt"), "the trunk's repair\n")
	runGit(t, f.root, "commit", "-qam", "repair lands")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	laneDir := l.laneDirPath("lane-1")
	writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), red+"\n")
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), red+"\n")
	runDir := RunDir(f.root, "run-fixer-1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(runDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(runDir, BaseSHAFile), red+"\n")
	writeForkFile(t, filepath.Join(runDir, ItemBaseSHAFile), red+"\n")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		req := run.Request{RunID: "run-fixer-1", ItemID: fixer, LaneID: "lane-1", Backend: "fixture"}
		return appendEffect(tx, dispatchStartedKind, req.RunID, pendingWork{
			Decision: Decision{ItemID: fixer, LaneID: "lane-1", RunRequest: &req},
			BaseSHA:  red,
		}, l.cfg.Now())
	})
	c := Candidate{ItemID: fixer, LaneID: "lane-1", RunID: "run-fixer-1", Worktree: lane, BaseSHA: red, HeadSHA: head}
	return f, l, c, tip, report
}

// assertLaneClean fails when a lane is mid-rebase, carries changes, or left its head.
func assertLaneClean(t *testing.T, dir, head string) {
	t.Helper()
	if got := runGit(t, dir, "status", "--porcelain"); got != "" {
		t.Fatalf("lane is not clean: %s", got)
	}
	for _, name := range []string{"rebase-merge", "rebase-apply"} {
		path := runGit(t, dir, "rev-parse", "--git-path", name)
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		if _, err := os.Stat(path); err == nil {
			t.Fatalf("lane left mid-rebase (%s exists)", name)
		}
	}
	if head != "" {
		if got := runGit(t, dir, "rev-parse", "HEAD"); got != head {
			t.Fatalf("lane head %s, want %s", got, head)
		}
	}
}

// A fixer whose pre-landing rebase conflicts is aborted in the same step, with the lane
// back on the fixer's head. When the fixer's named check already passes on the tip, the
// fixer is stale: it is resolved elsewhere, its waiters are released, and the run settles
// as one whose item is terminal — not a loop fault.
func TestAFixerWhoseRebaseConflictsIsResolvedWhenItsCheckPassesOnTheTip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, l, c, tip, report := conflictingFixer(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, "item-spare", StateBlocked, l.cfg.Now(), item.WaitingOn{Waiter: "item:" + c.ItemID, Reason: RefusalTrunkAlreadyRed + ": go-tool/unit"})
		return err
	})
	writeTipProgress(t, l, tip, nil, map[string]time.Time{"go-tool/unit": l.cfg.Now().UTC().Add(time.Minute)})

	_, err := l.preRebaseFixer(ctx, c)
	conflict := asFixerRebaseConflict(err)
	if conflict == nil {
		t.Fatalf("a conflicting fixer rebase answered %v", err)
	}
	assertLaneClean(t, c.Worktree, c.HeadSHA)
	if got := conflictPaths(conflict.Reports); len(got) != 1 || got[0] != "base.txt" {
		t.Fatalf("conflict paths %v", conflict.Reports)
	}

	stop, landed, err := l.fixerRebaseConflicted(ctx, c, conflict, &LoopResult{}, &PassTiming{})
	if asItemTerminal(err) == nil || stop != "" || landed {
		t.Fatalf("a stale fixer did not settle as terminal: %q/%v/%v", stop, landed, err)
	}
	if got := fixerState(t, f, c.ItemID); got != StateResolvedElsewhere {
		t.Fatalf("stale fixer is %s", got)
	}
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatal(err)
	}
	if got := fixerState(t, f, "item-spare"); got != StateInQueue {
		t.Fatalf("the stale fixer's waiter was not released: %s", got)
	}
	assertLaneClean(t, c.Worktree, c.HeadSHA)
	if out := report.String(); !strings.Contains(out, c.ItemID+" resolved: every check the fixer names (go-tool/unit) passes on the trunk tip "+tip) {
		t.Fatalf("log lacks the resolution: %s", out)
	}
}

// When the fixer's check is not shown green on the tip, its rebase conflict is a landing
// conflict like any other (conflictFix): recorded with its paths for the producer, under
// the evidence key the identical-repeat rule compares, and never a loop stop.
func TestAFixerWhoseRebaseConflictsIsALandingConflictWhenStillNeeded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, l, c, tip, report := conflictingFixer(t)
	_, err := l.preRebaseFixer(ctx, c)
	conflict := asFixerRebaseConflict(err)
	if conflict == nil {
		t.Fatalf("a conflicting fixer rebase answered %v", err)
	}
	assertLaneClean(t, c.Worktree, c.HeadSHA)
	stop, landed, err := l.fixerRebaseConflicted(ctx, c, conflict, &LoopResult{}, &PassTiming{})
	if err != nil || stop != "" || landed {
		t.Fatalf("a fixer conflict stopped the loop: %q/%v/%v", stop, landed, err)
	}
	assertConflictLaneResetAndPinned(t, f, l, c, tip)
	if got := runGit(t, f.root, "rev-parse", preservedPrefix+c.RunID+"^1"); got != c.HeadSHA {
		t.Fatalf("preserved work parent %s, want fixer candidate %s", got, c.HeadSHA)
	}
	if got := fixerState(t, f, c.ItemID); got == StateResolvedElsewhere {
		t.Fatal("a fixer with no tip proof was resolved")
	}
	var conflicts int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND payload LIKE '%"evidence":"conflict:paths=base.txt,hunks=%'`, RefusalKind, c.RunID).Scan(&conflicts)
	})
	if conflicts == 0 {
		t.Fatalf("no conflict keyed on base.txt was recorded for the producer: %s", report.String())
	}
}

// A lane whose run's item is already terminal and whose state cannot be preserved — here
// left mid-rebase with unmerged paths, as on 2026-11-18 — is not a loop fault: what it held
// is recorded and discarded, the run pin retired, and the lane reset and returned to rotation.
func TestATerminalItemsUnpreservableLaneIsDiscardedNotAFault(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, l, d, rec := savedFixture(t)
	lane := l.laneTarget(d.LaneID)
	runGit(t, lane, "checkout", "-q", "--", ".")
	writeForkFile(t, filepath.Join(lane, "base.txt"), "lane edit\n")
	runGit(t, lane, "commit", "-qam", "lane edit")
	laneHead := runGit(t, lane, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(f.root, "base.txt"), "trunk edit\n")
	runGit(t, f.root, "commit", "-qam", "trunk edit")
	cmd := exec.Command("git", "-C", lane, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "rebase", TrunkRef)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("fixture rebase did not conflict: %s", out)
	}
	if got := runGit(t, lane, "status", "--porcelain"); !strings.Contains(got, "UU base.txt") {
		t.Fatalf("fixture lane not mid-rebase with an unmerged path: %s", got)
	}
	// An unmerged index is preservable since 2026-11-18 (preserved_index_test.go). What
	// cannot be preserved is dirty work an earlier saved ref for this run does not cover:
	// replaying would reset it away.
	ref := preservedPrefix + rec.RunID
	tree := runGit(t, f.root, "rev-parse", TrunkRef+"^{tree}")
	saved := runGit(t, f.root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit-tree", tree, "-m", `{"run_id":"`+rec.RunID+`","ref":"`+ref+`"}`)
	runGit(t, f.root, "update-ref", ref, saved)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.SetStateWithReceipt(ctx, tx, d.ItemID, StateResolvedElsewhere, l.cfg.Now(), item.MoveReceipt{ResolvesVia: "doc:docs/elsewhere.md"}, item.WaitingOn{})
		return err
	})
	report := &strings.Builder{}
	l.cfg.Report = report

	p := mustPlan(t, l)[0]
	ok, work, err := l.applyPlan(ctx, p, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("claim examination: %v/%v", ok, err)
	}
	l.launchExamination(ctx, p.decision, work, l.cfg.Now(), &PassTiming{}, nil)
	done, _ := l.recvCompletion(ctx)
	l.examinations.Wait()
	if done.outcome.err != nil || done.outcome.stop != "" {
		t.Fatalf("a terminal item's unpreservable lane stopped the loop: %q/%v\n%s", done.outcome.stop, done.outcome.err, report.String())
	}
	var result LoopResult
	if stop, err := l.takeCompletion(done, &result); stop != "" || err != nil {
		t.Fatalf("the loop stopped: %q/%v", stop, err)
	}
	assertLaneClean(t, lane, "")
	if got := runGit(t, lane, "rev-parse", "HEAD"); got != runGit(t, f.root, "rev-parse", TrunkRef) {
		t.Fatalf("lane not reset to the trunk: %s", got)
	}
	if got := runGit(t, f.root, "rev-parse", pinRef(rec.RunID)); got != laneHead {
		t.Fatalf("terminal item's run pin = %s, want unlanded head %s", got, laneHead)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var payload string
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=?`, laneDiscardedKind, rec.RunID).Scan(&payload); err != nil {
			t.Fatalf("no record of what was discarded: %v", err)
		}
		if !strings.Contains(payload, "UU base.txt") {
			t.Fatalf("the discard record lacks the unmerged path: %s", payload)
		}
		var state string
		if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id = ?`, d.LaneID).Scan(&state); err != nil {
			return err
		}
		if state != "idle" {
			t.Fatalf("lane not returned to rotation: %s", state)
		}
		return nil
	})
}

// A settlement step that cannot return a stop carries a retained lane as an error; the
// completion turns it back into the lane's stop, and only a store failure stays a fault.
func TestARetainedLaneFromASettlementStepIsTheLanesStop(t *testing.T) {
	t.Parallel()
	if got := retainedOutcome(laneOutcome{err: retainedAfter("lane-3", stopLaneRetained)}); got.err != nil || got.stop != stopLaneRetained {
		t.Fatalf("a retained lane stayed an error: %+v", got)
	}
	fault := retainedAfter("lane-3", StopFault)
	var retained *laneRetainedError
	if errors.As(fault, &retained) {
		t.Fatal("a hold that could not be recorded was treated as the lane's condition")
	}
	if got := retainedOutcome(laneOutcome{err: fault}); got.err == nil {
		t.Fatal("a store failure was dropped")
	}
}

func TestPreRebaseFixerSkipsDisjointTrunkMovesAndRebasesOnOverlap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	setupFixer := func(t *testing.T, trunkMove func(t *testing.T, root string)) (*Loop, Candidate, string, string, string) {
		t.Helper()
		f, l, fixer, _ := fixerRoutingFixture(t)
		writeTree := func(rel, content string) {
			p := filepath.Join(f.root, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, p, content)
		}
		writeTree("tools/gate/checks/go-tool-unit.json",
			`{"id":"go-tool-unit","label":"unit","scope":"tree","tier":"heavy","reads":["tools/unit/"]}`)
		writeTree("tools/unit/target.txt", "initial\n")
		writeTree("docs/unrelated.md", "initial doc\n")
		runGit(t, f.root, "add", "tools/gate/checks/go-tool-unit.json", "tools/unit/target.txt", "docs/unrelated.md")
		runGit(t, f.root, "commit", "-qm", "seed check and files")
		red := runGit(t, f.root, "rev-parse", TrunkRef)

		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE item_criteria SET text='the full gate is green at `+red+` (red: go-tool-unit)' WHERE item_id=? AND criterion_id='trunk-green'`, fixer)
			return err
		})

		lane := l.laneTarget("lane-1")
		runGit(t, lane, "reset", "-q", "--hard", red)
		writeForkFile(t, filepath.Join(lane, "tools", "unit", "target.txt"), "fixed by fixer\n")
		runGit(t, lane, "commit", "-qam", "fixer edits target")
		head := runGit(t, lane, "rev-parse", "HEAD")

		trunkMove(t, f.root)
		tip := runGit(t, f.root, "rev-parse", TrunkRef)

		runDir := RunDir(f.root, "run-fixer-1")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			req := run.Request{RunID: "run-fixer-1", ItemID: fixer, LaneID: "lane-1", Backend: "fixture"}
			return appendEffect(tx, dispatchStartedKind, req.RunID, pendingWork{
				Decision: Decision{ItemID: fixer, LaneID: "lane-1", RunRequest: &req},
				BaseSHA:  red,
			}, l.cfg.Now())
		})
		c := Candidate{ItemID: fixer, LaneID: "lane-1", RunID: "run-fixer-1", Worktree: lane, BaseSHA: red, HeadSHA: head}
		return l, c, red, head, tip
	}

	t.Run("disjoint_trunk_move", func(t *testing.T) {
		l, c, red, head, _ := setupFixer(t, func(t *testing.T, root string) {
			writeForkFile(t, filepath.Join(root, "docs", "unrelated.md"), "trunk moved on docs\n")
			runGit(t, root, "commit", "-qam", "unrelated docs change")
		})
		got, err := l.preRebaseFixer(ctx, c)
		if err != nil {
			t.Fatalf("preRebaseFixer on disjoint trunk move: %v", err)
		}
		if got.BaseSHA != red || got.HeadSHA != head {
			t.Fatalf("disjoint trunk move rebased fixer: got (%s, %s), want (%s, %s)", got.BaseSHA, got.HeadSHA, red, head)
		}
		assertLaneClean(t, c.Worktree, head)
	})

	t.Run("overlapping_diff", func(t *testing.T) {
		l, c, _, head, tip := setupFixer(t, func(t *testing.T, root string) {
			writeForkFile(t, filepath.Join(root, "tools", "unit", "target.txt"), "line 1\nline 2\n")
			runGit(t, root, "commit", "-qam", "trunk edits target")
		})
		_, err := l.preRebaseFixer(ctx, c)
		if asFixerRebaseConflict(err) == nil {
			t.Fatalf("overlapping diff did not rebase/conflict as expected: %v", err)
		}
		assertLaneClean(t, c.Worktree, head)
		_ = tip
	})

	t.Run("overlapping_check_reads", func(t *testing.T) {
		l, c, _, head, tip := setupFixer(t, func(t *testing.T, root string) {
			p := filepath.Join(root, "tools", "unit", "sibling.txt")
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, p, "sibling change\n")
			runGit(t, root, "add", "tools/unit/sibling.txt")
			runGit(t, root, "commit", "-qm", "trunk touches check reads")
		})
		got, err := l.preRebaseFixer(ctx, c)
		if err != nil {
			t.Fatalf("preRebaseFixer on overlapping reads: %v", err)
		}
		if got.BaseSHA != tip || got.HeadSHA == head {
			t.Fatalf("overlapping check reads did not rebase onto %s: got (%s, %s)", tip, got.BaseSHA, got.HeadSHA)
		}
		assertLaneClean(t, c.Worktree, got.HeadSHA)
	})
}

func TestTrunkFixerDetachedGateSurvivesLoopRestartAndConcurrentDisjointLanding(t *testing.T) {
	t.Parallel()

	f, _, fixer, _ := fixerRoutingFixture(t)
	holdWALKeeper(t, f.storePath)

	writeTree := func(dir, rel, content string) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, p, content)
	}
	writeTree(f.root, "tools/gate/checks/go-tool-unit.json",
		`{"id":"go-tool-unit","label":"unit","scope":"tree","tier":"fast","reads":["tools/unit/"]}`)
	writeTree(f.root, "tools/unit/fix.txt", "broken\n")
	writeTree(f.root, "docs/unrelated.md", "base doc\n")
	runGit(t, f.root, "add", "tools/gate/checks/go-tool-unit.json", "tools/unit/fix.txt", "docs/unrelated.md")
	runGit(t, f.root, "commit", "-qm", "seed fixer check and files")
	red := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE item_criteria SET text='the full gate is green at `+red+` (red: go-tool-unit)' WHERE item_id=? AND criterion_id='trunk-green'`, fixer)
		return err
	})

	work := scratchUnderDurable(t)
	phase1CountFile := filepath.Join(work, "phase1-count")
	gateCountFile := filepath.Join(work, "gate-count")
	enteredFile := filepath.Join(work, "gate-entered")
	releaseFile := filepath.Join(work, "gate-release")
	gateProg := blockingCounterGateProgram(t, work, gateCountFile, enteredFile, releaseFile)
	fixerGateProg := executable(t, fmt.Sprintf(`exec python3 - <<'PY'
import fcntl, pathlib, sys
counter = pathlib.Path(%q)
with counter.open("a+") as f:
    fcntl.flock(f.fileno(), fcntl.LOCK_EX)
    f.seek(0)
    raw = f.read().strip()
    n = int(raw) if raw else 0
    f.seek(0)
    f.truncate()
    f.write(str(n + 1) + "\n")
    f.flush()
    fcntl.flock(f.fileno(), fcntl.LOCK_UN)
sys.exit(0)
PY
`, phase1CountFile))

	steps1 := detachedGateTestSteps(t, f, time.Now, gateProg)
	steps1.FixerGateProgram = fixerGateProg
	l1 := configureDetachedGateLoop(t, f, steps1)

	// Stage the fixer's committed candidate in lane-1 at base=red.
	lane := l1.laneTarget("lane-1")
	runGit(t, lane, "reset", "-q", "--hard", red)
	writeForkFile(t, filepath.Join(lane, "tools", "unit", "fix.txt"), "fixed\n")
	runGit(t, lane, "commit", "-qam", "fix go-tool-unit")
	head := runGit(t, lane, "rev-parse", "HEAD")

	laneDir := l1.laneDirPath("lane-1")
	writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), red+"\n")
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), red+"\n")
	runID := "run-" + fixer + "-a1"
	runDir := RunDir(f.root, runID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(runDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(runDir, BaseSHAFile), red+"\n")
	writeForkFile(t, filepath.Join(runDir, ItemBaseSHAFile), red+"\n")
	c := Candidate{ItemID: fixer, LaneID: "lane-1", RunID: runID, Worktree: lane, BaseSHA: red, HeadSHA: head}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		now := l1.cfg.Now()
		req := run.Request{RunID: runID, ItemID: fixer, LaneID: "lane-1", Backend: "fixture"}
		if err := appendEffect(tx, dispatchStartedKind, runID, pendingWork{
			Decision: Decision{ItemID: fixer, LaneID: "lane-1", RunRequest: &req},
			BaseSHA:  red,
		}, now); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES(?, ?, 'lane-1', 'fixture', 'ended', ?, ?)`,
			runID, fixer, now.UnixMilli(), now.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE lanes SET state='leased', retention_state='leased', run_id=?, leased_until=NULL WHERE lane_id='lane-1'`, runID); err != nil {
			return err
		}
		return nil
	})

	exe := filepath.Join(work, "tillr-drain-next")
	if err := writeForkSafe(exe, []byte("replacement-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	var execMu sync.Mutex
	var capturedEnv []string
	l1.cfg.Restart = fixtureRestartConfig(t, exe, nil, func(_ string, _ []string, env []string) error {
		execMu.Lock()
		capturedEnv = append([]string(nil), env...)
		execMu.Unlock()
		return nil
	})

	var reportBuf bytes.Buffer
	l1.cfg.Report = &reportBuf
	ctx1, cancel1 := context.WithTimeout(context.Background(), hangGuard)
	defer cancel1()
	done1 := make(chan struct{})
	var res1 LoopResult
	var err1 error
	go func() {
		defer close(done1)
		res1, err1 = l1.Run(ctx1)
	}()

	waitForPath(t, enteredFile, done1)
	face, ok := readDetachedGateFace(runDir)
	if !ok {
		t.Fatalf("missing %s in %s while fixer gate blocked", GateFaceFile, runDir)
	}
	t.Cleanup(func() {
		_ = os.WriteFile(releaseFile, []byte("cleanup\n"), 0o644)
		proctest.Kill(t, face.PID)
	})

	// Simulate an unrelated commit landing on trunk while the detached fixer gate is in flight,
	// followed by a loop restart/roll.
	writeForkFile(t, filepath.Join(f.root, "docs", "unrelated.md"), "concurrent unrelated landing\n")
	runGit(t, f.root, "commit", "-qam", "concurrent unrelated landing")
	movedTrunk := runGit(t, f.root, "rev-parse", TrunkRef)

	_, err := restart.File(ctx1, f.storePath, restart.RoleDrain, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-done1:
	case <-time.After(hangGuard):
		t.Fatalf("l1 did not replace itself while detached fixer gate was blocked")
	}
	if err1 != nil || res1.Stop != StopRestarted {
		t.Fatalf("l1 stopped with %+v, %v; want %q", res1, err1, StopRestarted)
	}
	if !processAlive(face.PID) {
		t.Fatalf("detached fixer gate supervisor pid %d died when l1 exited", face.PID)
	}

	execMu.Lock()
	reqEnv := readRestartEnvValue(capturedEnv, restart.RequestEnv)
	fromEnv := readRestartEnvValue(capturedEnv, restart.FromEnv)
	execMu.Unlock()

	steps2 := detachedGateTestSteps(t, f, time.Now, gateProg)
	steps2.FixerGateProgram = fixerGateProg
	l2 := configureDetachedGateLoop(t, f, steps2)
	l2.cfg.GetEnv = mapEnv(map[string]string{restart.RequestEnv: reqEnv, restart.FromEnv: fromEnv})
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	l2.cfg.Restart = &RestartConfig{Executable: selfExe, Check: func(context.Context, string) error { return nil }}

	ctx2, cancel2 := context.WithTimeout(context.Background(), hangGuard)
	defer cancel2()
	if err := l2.adoptRestart(ctx2); err != nil {
		t.Fatal(err)
	}

	// Release the in-flight detached fixer gate after the successor starts.
	if err := os.WriteFile(releaseFile, []byte("go\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var reportBuf2 bytes.Buffer
	l2.cfg.Report = &reportBuf2
	done2 := make(chan struct{})
	var res2 LoopResult
	var err2 error
	go func() {
		defer close(done2)
		res2, err2 = l2.Run(ctx2)
	}()

	select {
	case <-done2:
	case <-time.After(hangGuard):
		t.Fatalf("l2 did not finish settling fixer %s", fixer)
	}
	if err2 != nil {
		t.Fatalf("l2 Run error: %v (step=%s detail=%s)\nreport:\n%s", err2, res2.StopStep, res2.Detail, reportBuf2.String())
	}
	if res2.Landed != 1 {
		t.Fatalf("l2 Landed = %d, want 1 (result=%+v)\nreport:\n%s", res2.Landed, res2, reportBuf2.String())
	}
	if got := readCounterFile(t, phase1CountFile); got != 1 {
		t.Fatalf("fixer phase 1 invocation count = %d, want 1", got)
	}
	if got := readCounterFile(t, gateCountFile); got != 1 {
		t.Fatalf("fixer detached gate invocation count = %d, want 1", got)
	}
	if got := itemStateOf(t, f.storePath, fixer); got != StateLanded {
		t.Fatalf("fixer state = %q, want %q", got, StateLanded)
	}
	if combined := reportBuf.String() + reportBuf2.String(); strings.Contains(combined, "pre-rebased") {
		t.Fatalf("unexpected pre-rebase in loop report:\n%s", combined)
	}
	_ = c
	_ = movedTrunk
}
