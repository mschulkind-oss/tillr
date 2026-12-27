package drain

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type restartWorkflowSteps struct {
	*workflowSteps
	heads []string
}

func (s *restartWorkflowSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.runs = append(s.runs, req)
	target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
	if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
		return run.Record{}, "", err
	}
	s.heads = append(s.heads, runGit(s.t, target, "rev-parse", "HEAD"))
	if s.firstHead == "" {
		s.firstHead = s.heads[0]
	}
	writeForkFile(s.t, filepath.Join(target, "tools/item-a/"+req.RunID+".txt"), "finished\n")
	runGit(s.t, target, "add", ".")
	runGit(s.t, target, "commit", "-qm", "node")
	report := filepath.Join(s.f.laneRoot, req.LaneID, "report.md")
	if err := os.WriteFile(report, []byte("RESULT: done\n"), 0644); err != nil {
		return run.Record{}, "", err
	}
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: report}}}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, "", err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, "RESULT: done\n", err
}
func restartGraphFixture(t *testing.T) (refusalLoopFixture, *Loop, *restartWorkflowSteps) {
	f, l, old := workflowLoopFixture(t, "")
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), `{"name":"scout-then-build","version":1,"stages":[{"id":"one","kind":"agent","seat":"build","access":"write"},{"id":"two","kind":"agent","seat":"build","access":"write"},{"id":"three","kind":"agent","seat":"build","access":"write"}],"edges":[{"from_node":"one","to_node":"two"},{"from_node":"two","to_node":"three"}]}`)
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "three nodes")
	steps := &restartWorkflowSteps{workflowSteps: old}
	l.cfg.Steps = steps
	return f, l, steps
}
func graphPass(t *testing.T, l *Loop, result *LoopResult) {
	t.Helper()
	if _, err := l.pass(context.Background(), result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)
}

func graphRestartPass(t *testing.T, l *Loop) string {
	t.Helper()
	return graphRestartPassResult(t, l, &LoopResult{})
}

// graphRestartPassResult waits for pass-owned staging as well as registered runs.
// A pass may return before an asynchronous stage has registered its run in active.
func graphRestartPassResult(t *testing.T, l *Loop, result *LoopResult) string {
	t.Helper()
	report := &lockedBuffer{}
	l.cfg.Report = report
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	if _, err := l.pass(ctx, result); err != nil {
		t.Fatalf("restart pass: %v\n%s", err, report.String())
	}
	done := make(chan struct{})
	go func() {
		l.workers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("restart staging or run did not finish: %v\n%s", ctx.Err(), report.String())
	}
	if stop, err := l.drainCompletions(ctx, result); stop != "" || err != nil {
		t.Fatalf("restart completion: stop=%q err=%v\n%s", stop, err, report.String())
	}
	return report.String()
}

func replaceGraphLoop(t *testing.T, f refusalLoopFixture, l *Loop, steps Steps) *Loop {
	next := f.loop(t, steps, l.cfg.Stage)
	next.cfg.Lanes = l.cfg.Lanes
	next.cfg.Policy = l.cfg.Policy
	return next
}
func TestWorkflowRestartAfterTwoNodesLandsOnce(t *testing.T) {
	f, l, steps := restartGraphFixture(t)
	result := &LoopResult{}
	before, _ := strconv.Atoi(runGit(t, f.root, "rev-list", "--count", "HEAD"))
	for i := 0; i < 4; i++ {
		graphPass(t, l, result)
	}
	if len(steps.runs) != 2 {
		t.Fatalf("runs before stop: %+v", steps.runs)
	}
	head := runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD")
	next := replaceGraphLoop(t, f, l, steps)
	for i := 0; i < 4 && result.Landed == 0; i++ {
		graphPass(t, next, result)
	}
	if len(steps.runs) != 3 || steps.runs[2].RunID != "run-item-a-a1-n3" || steps.runs[2].LaneID != "lane-1" || steps.heads[2] != head {
		t.Fatalf("restart reran nodes or lost head: %+v heads %v", steps.runs, steps.heads)
	}
	after, _ := strconv.Atoi(runGit(t, f.root, "rev-list", "--count", "HEAD"))
	if result.Landed != 1 || steps.gates != 1 || after != before+1 {
		t.Fatalf("landing %+v gates %d commits %d -> %d", result, steps.gates, before, after)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=?`, RefusalKind).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("owned commits refused: %d", n)
		}
		return nil
	})
}
func singleItemRestartGraphFixture(t *testing.T) (refusalLoopFixture, *Loop, *restartWorkflowSteps) {
	t.Helper()
	f, l, steps := restartGraphFixture(t)
	// Keep the unrelated sibling from making restart staging asynchronous.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-b'`)
		return err
	})
	return f, l, steps
}

func TestWorkflowRestartReplaysOnlyUnfinishedNode(t *testing.T) {
	for _, index := range []int{0, 1} {
		for _, committed := range []bool{false, true} {
			t.Run(fmt.Sprintf("node%d/commit%v", index, committed), func(t *testing.T) {
				f, l, steps := singleItemRestartGraphFixture(t)
				result := &LoopResult{}
				for i := 0; i < index*2; i++ {
					graphPass(t, l, result)
				}
				p := mustPlan(t, l)[0]
				deadOwnerClaim(t, f, l, p)
				work := pendingForTest(t, f, "item-a")
				staged, err := l.stageDispatches(context.Background(), []Decision{work.Decision}, work.BaseSHA, result)
				if err != nil || len(staged) != 1 {
					t.Fatalf("stage %v %v", staged, err)
				}
				target := l.laneTarget("lane-1")
				head := runGit(t, target, "rev-parse", "HEAD")
				if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
					t.Fatal(err)
				}
				writeForkFile(t, filepath.Join(target, "tools/item-a/unfinished.txt"), "discard\n")
				if committed {
					runGit(t, target, "add", ".")
					runGit(t, target, "commit", "-qm", "unfinished")
					head = runGit(t, target, "rev-parse", "HEAD")
				}
				writeForkFile(t, filepath.Join(target, "tools/item-a/untracked.txt"), "discard\n")
				next := replaceGraphLoop(t, f, l, steps)
				graphPass(t, next, result)
				if len(steps.runs) != index+1 {
					t.Fatalf("unfinished node not replayed: %+v", steps.runs)
				}
				got := steps.runs[index]
				if got.RunID == p.decision.RunRequest.RunID || !strings.HasPrefix(got.RunID, p.decision.RunRequest.RunID) || got.LaneID != "lane-1" || steps.heads[index] != head {
					t.Fatalf("restart identity/head %+v %v want %s", got, steps.heads, head)
				}
				names := runGit(t, target, "ls-files", "--others", "--exclude-standard")
				tracked := runGit(t, target, "ls-files")
				if strings.Contains(names, "untracked.txt") || strings.Contains(tracked, "unfinished.txt") != committed {
					t.Fatalf("restart did not keep exactly the committed work: untracked=%s tracked=%s", names, tracked)
				}
				if w := pendingForTest(t, f, "item-a"); w.Decision.Attempt != 1 || w.Decision.NodeIndex != index {
					t.Fatalf("attempt/node changed: %+v", w)
				}
			})
		}
	}
}
func pendingForTest(t *testing.T, f refusalLoopFixture, id string) *pendingWork {
	t.Helper()
	s := openFixture(t, f.storePath)
	defer s.Close()
	var work *pendingWork
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error { works, err := readPending(r); work = works[id]; return err }); err != nil {
		t.Fatal(err)
	}
	if work == nil {
		t.Fatal("missing pending work")
	}
	return work
}

// An edit to the item's definition is not among these: the owner ruled on 2026-11-17 that
// it releases nothing (TestAnInFlightWorkflowIsNotInvalidatedByABlockOrFenceEdit).
func TestWorkflowRestartReleasesInvalidItem(t *testing.T) {
	for _, mode := range []string{"closed", "blocked"} {
		t.Run(mode, func(t *testing.T) {
			f, l, steps := restartGraphFixture(t)
			result := &LoopResult{}
			for i := 0; i < 4; i++ {
				graphPass(t, l, result)
			}
			old := pendingForTest(t, f, "item-a")
			head := runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id='item-a'`, mode)
				return err
			})
			next := replaceGraphLoop(t, f, l, steps)
			graphPass(t, next, result)
			if len(steps.runs) != 2 {
				t.Fatalf("invalid item ran: %+v", steps.runs)
			}
			if !pendingForTest(t, f, "item-a").Done {
				t.Fatal("invalid graph still owns lane")
			}
			if mode == "closed" {
				if got := optionalCommit(context.Background(), f.root, pinRef(old.Decision.RunRequest.RunID)); got != "" && got != head {
					t.Fatalf("terminal item run pin = %s, want absent after GC or original head %s", got, head)
				}
			} else if got := runGit(t, f.root, "rev-parse", pinRef(old.Decision.RunRequest.RunID)); got != head {
				t.Fatalf("unlanded head not pinned %s / %s", got, head)
			}
		})
	}
}
func TestWorkflowBetweenNodesShowsCurrentNode(t *testing.T) {
	f, l, _ := restartGraphFixture(t)
	result := &LoopResult{}
	graphPass(t, l, result)
	graphPass(t, l, result)
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		answer, err := Why(r, Pass{Build: l.plannerBuild(), AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, &VantageQuestions{Root: f.root})
		if err != nil {
			return err
		}
		row := answer.Rows[0]
		if row.Class != "moving" || !strings.Contains(row.Where, "two") || row.Mover == "—" || answer.Summary.Running != 1 {
			t.Fatalf("between nodes waiting on nothing: %+v", row)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkflowRestartMissingGitWorktreeRestagesFresh(t *testing.T) {
	for _, mode := range []string{"dir-without-git"} {
		for _, index := range []int{0, 1} {
			t.Run(fmt.Sprintf("%s/node%d", mode, index), func(t *testing.T) {
				f, l, steps := singleItemRestartGraphFixture(t)
				result := &LoopResult{}
				for i := 0; i < index*2; i++ {
					graphPass(t, l, result)
				}
				p := mustPlan(t, l)[0]
				deadOwnerClaim(t, f, l, p)
				work := pendingForTest(t, f, "item-a")
				staged, err := l.stageDispatches(context.Background(), []Decision{work.Decision}, work.BaseSHA, result)
				if err != nil || len(staged) != 1 {
					t.Fatalf("stage %v %v", staged, err)
				}
				target := l.laneTarget("lane-1")
				wantHead := runGit(t, target, "rev-parse", "HEAD")

				// Simulate the lane worktree losing its .git after a timeout or relaunch: a directory without .git.
				runGit(t, f.root, "worktree", "remove", "--force", target)
				if err := os.MkdirAll(target, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", target, err)
				}
				if _, err := os.Stat(filepath.Join(target, ".git")); !os.IsNotExist(err) {
					t.Fatalf("expected directory without .git, got %v", err)
				}

				next := replaceGraphLoop(t, f, l, steps)
				graphPass(t, next, result)

				// Must not hold the item with stage-failed.
				fixtureRead(t, f, func(r *store.Reader) error {
					faults, err := ReadItemFaults(r)
					if err != nil {
						return err
					}
					if fault, held := faults["item-a"]; held {
						t.Fatalf("unexpected item fault on restart recovery: %+v", fault)
					}
					return nil
				})

				if len(steps.runs) != index+1 {
					t.Fatalf("restarted node did not run: %+v", steps.runs)
				}
				got := steps.runs[index]
				if got.RunID == p.decision.RunRequest.RunID || !strings.HasPrefix(got.RunID, p.decision.RunRequest.RunID) || got.LaneID != "lane-1" {
					t.Fatalf("unexpected restart run: %+v (prior %s)", got, p.decision.RunRequest.RunID)
				}
				if steps.heads[index] != wantHead {
					t.Fatalf("restarted head = %s, want %s", steps.heads[index], wantHead)
				}
				if _, err := os.Stat(filepath.Join(target, ".git")); err != nil {
					t.Fatalf("re-staged worktree missing .git: %v", err)
				}
				if mode == "dangling-pool-symlink" {
					info, err := os.Lstat(target)
					if err != nil {
						t.Fatalf("Lstat(%s): %v", target, err)
					}
					if info.Mode()&os.ModeSymlink == 0 {
						t.Fatalf("expected warm-pool symlink after recovery, got mode %v", info.Mode())
					}
				}
			})
		}
	}
}

type recordingStageWrapper struct {
	inner Stager
	specs []StageSpec
	errOn func(StageSpec) error
}

func (s *recordingStageWrapper) Stage(ctx context.Context, spec StageSpec) error {
	s.specs = append(s.specs, spec)
	if s.errOn != nil {
		if err := s.errOn(spec); err != nil {
			return err
		}
	}
	return s.inner.Stage(ctx, spec)
}

func TestWorkflowRestartInheritsPinnedBaseSHAAndPreservesCommits(t *testing.T) {
	f, l, _ := restartGraphFixture(t)
	base1 := runGit(t, f.root, "rev-parse", "HEAD")

	recStager := &recordingStageWrapper{inner: l.cfg.Stage}
	l.cfg.Stage = recStager

	ctx := context.Background()
	result := &LoopResult{}
	p := mustPlanItem(t, l, "item-a")
	deadOwnerClaim(t, f, l, p)
	initialWork := pendingForTest(t, f, "item-a")
	staged, err := l.stageDispatches(ctx, []Decision{initialWork.Decision}, base1, result)
	if err != nil || len(staged) != 1 {
		t.Fatalf("initial stageDispatches = (%v, %v), want 1", len(staged), err)
	}
	d := staged[0]
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{Decision: d, BaseSHA: base1}, l.cfg.Now())
	})

	target := l.laneTarget(d.LaneID)
	if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(target, "tools/item-a/work.txt"), "committed before silent exit\n")
	runGit(t, target, "add", ".")
	runGit(t, target, "commit", "-qm", "work before silent exit")
	commit1 := runGit(t, target, "rev-parse", "HEAD")

	// Simulate an exit-0 run with missing-output (no readable RESULT footer).
	rec := run.Record{
		RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend,
		State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: countPtr(0),
		StartedAt: "2026-12-17T00:00:00Z", FinishedAt: "2026-12-17T00:00:10Z",
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	if handled, err := l.settleNode(ctx, d, rec, "Stopped without footer.\n", base1, result, false); err != nil || !handled {
		t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
	}

	// Advance main to a newer commit after the interrupted run.
	writeForkFile(t, filepath.Join(f.root, "unrelated.txt"), "trunk moved\n")
	runGit(t, f.root, "add", "unrelated.txt")
	runGit(t, f.root, "commit", "-qm", "advance main")
	base2 := runGit(t, f.root, "rev-parse", "HEAD")

	work := pendingForTest(t, f, "item-a")
	if !work.Decision.WorkflowRestart || !strings.HasSuffix(work.Decision.RunRequest.RunID, "-restart") {
		t.Fatalf("expected -restart decision, got %+v", work.Decision)
	}
	// Even when NodeBaseSHA is empty while NodeStartRunID is set, staging must inherit
	// the pinned base_sha from the interrupted run instead of clearing spec.BaseSHA.
	work.Decision.NodeBaseSHA = ""

	recStager.specs = nil
	reStaged, err := l.stageDispatches(ctx, []Decision{work.Decision}, base2, result)
	if err != nil || len(reStaged) != 1 {
		t.Fatalf("restart stageDispatches = (%d, %v), want 1 staged without needs-a-base-sha error", len(reStaged), err)
	}
	if len(recStager.specs) != 1 {
		t.Fatalf("recorded specs = %d, want 1", len(recStager.specs))
	}
	gotSpec := recStager.specs[0]
	if gotSpec.BaseSHA != base1 {
		t.Fatalf("restart spec.BaseSHA = %q, want pinned base1 %q (not empty or main %q)", gotSpec.BaseSHA, base1, base2)
	}
	if gotSpec.KeptItemBaseSHA != base1 {
		t.Fatalf("restart spec.KeptItemBaseSHA = %q, want %q", gotSpec.KeptItemBaseSHA, base1)
	}
	if gotHead := runGit(t, target, "rev-parse", "HEAD"); gotHead != commit1 {
		t.Fatalf("restart worktree HEAD = %s, want preserved commit %s", gotHead, commit1)
	}
}

func TestWorkflowRestartDoesNotResetCommitsWhenStageFails(t *testing.T) {
	for _, failover := range []bool{false, true} {
		name := "restart_write_node"
		if failover {
			name = "failover_non_committed_restart"
		}
		t.Run(name, func(t *testing.T) {
			f, l, _ := workflowLoopFixtureSetup(t, 2, "", func(f refusalLoopFixture) {
				writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/write-test@v1.json"), `{"name":"write-test","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"}],"edges":[]}`)
			}, `UPDATE items SET workflow='write-test@v1', body_ref='' WHERE item_id='item-a'`)
			base1 := runGit(t, f.root, "rev-parse", "HEAD")

			recStager := &recordingStageWrapper{
				inner: l.cfg.Stage,
				errOn: func(spec StageSpec) error {
					if strings.HasSuffix(spec.RunID, "-restart") || strings.HasSuffix(spec.RunID, "-failover") {
						return Usagef("simulated staging failure")
					}
					return nil
				},
			}
			l.cfg.Stage = recStager

			ctx := context.Background()
			result := &LoopResult{}
			p := mustPlanItem(t, l, "item-a")
			deadOwnerClaim(t, f, l, p)
			initialWork := pendingForTest(t, f, "item-a")
			staged, err := l.stageDispatches(ctx, []Decision{initialWork.Decision}, base1, result)
			if err != nil || len(staged) != 1 {
				t.Fatalf("initial stageDispatches = (%v, %v), want 1", len(staged), err)
			}
			d := staged[0]
			fixtureWrite(t, f, func(tx *store.Tx) error {
				return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{Decision: d, BaseSHA: base1}, l.cfg.Now())
			})

			target := l.laneTarget(d.LaneID)
			if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(target, "tools/item-a/work.txt"), "commit before failed restart stage\n")
			runGit(t, target, "add", ".")
			runGit(t, target, "commit", "-qm", "commit before failed restart stage")
			commit1 := runGit(t, target, "rev-parse", "HEAD")
			untracked := filepath.Join(target, "tools/item-a/untracked.txt")
			writeForkFile(t, untracked, "keep if stage fails\n")

			rec := run.Record{
				RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend,
				State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: countPtr(0),
				StartedAt: "2026-12-17T00:00:00Z", FinishedAt: "2026-12-17T00:00:10Z",
			}
			fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
			if handled, err := l.settleNode(ctx, d, rec, "Stopped without footer.\n", base1, result, false); err != nil || !handled {
				t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
			}

			work := pendingForTest(t, f, "item-a")
			if failover {
				work.Decision.RunRequest.RunID = d.RunRequest.RunID + "-failover"
			}
			reStaged, err := l.stageDispatches(ctx, []Decision{work.Decision}, base1, result)
			if err != nil {
				t.Fatalf("stageDispatches unexpected error: %v", err)
			}
			if len(reStaged) != 0 {
				t.Fatalf("expected 0 staged on simulated stage failure, got %d", len(reStaged))
			}
			if gotHead := runGit(t, target, "rev-parse", "HEAD"); gotHead != commit1 {
				t.Fatalf("worktree HEAD after failed restart staging = %s, want preserved commit %s", gotHead, commit1)
			}
			if _, err := os.Stat(untracked); err != nil {
				t.Fatalf("untracked file should not be cleaned before staging succeeds: %v", err)
			}
		})
	}
}

func TestWorkflowRestartNonCommittedResetUpdatesBaseSHA(t *testing.T) {
	f, l, _ := workflowLoopFixtureSetup(t, 2, "", func(f refusalLoopFixture) {
		writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/write-test@v1.json"), `{"name":"write-test","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"}],"edges":[]}`)
	}, `UPDATE items SET workflow='write-test@v1', body_ref='' WHERE item_id='item-a'`)
	base1 := runGit(t, f.root, "rev-parse", "HEAD")

	ctx := context.Background()
	result := &LoopResult{}
	p := mustPlanItem(t, l, "item-a")
	deadOwnerClaim(t, f, l, p)
	initialWork := pendingForTest(t, f, "item-a")
	staged, err := l.stageDispatches(ctx, []Decision{initialWork.Decision}, base1, result)
	if err != nil || len(staged) != 1 {
		t.Fatalf("initial stageDispatches = (%v, %v), want 1", len(staged), err)
	}
	d := staged[0]
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{Decision: d, BaseSHA: base1}, l.cfg.Now())
	})

	target := l.laneTarget(d.LaneID)
	if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(target, "tools/item-a/stray.txt"), "stray commit on non-committed restart\n")
	runGit(t, target, "add", ".")
	runGit(t, target, "commit", "-qm", "stray commit")

	rec := run.Record{
		RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend,
		State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: countPtr(0),
		StartedAt: "2026-12-17T00:00:00Z", FinishedAt: "2026-12-17T00:00:10Z",
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	if handled, err := l.settleNode(ctx, d, rec, "Stopped without footer.\n", base1, result, false); err != nil || !handled {
		t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
	}

	work := pendingForTest(t, f, "item-a")
	work.Decision.RunRequest.RunID = d.RunRequest.RunID + "-failover"
	reStaged, err := l.stageDispatches(ctx, []Decision{work.Decision}, base1, result)
	if err != nil || len(reStaged) != 1 {
		t.Fatalf("restart stageDispatches = (%d, %v), want 1", len(reStaged), err)
	}
	if gotHead := runGit(t, target, "rev-parse", "HEAD"); gotHead != base1 {
		t.Fatalf("worktree HEAD = %s, want reset to %s", gotHead, base1)
	}
	rawBase, err := os.ReadFile(filepath.Join(l.laneDirPath(d.LaneID), BaseSHAFile))
	if err != nil {
		t.Fatalf("read lane base_sha: %v", err)
	}
	if got := strings.TrimSpace(string(rawBase)); got != base1 {
		t.Fatalf("lane BaseSHAFile = %q, want %q", got, base1)
	}
	rawRunBase, err := os.ReadFile(filepath.Join(RunDir(l.cfg.Root, reStaged[0].RunRequest.RunID), BaseSHAFile))
	if err != nil {
		t.Fatalf("read archived run base_sha: %v", err)
	}
	if got := strings.TrimSpace(string(rawRunBase)); got != base1 {
		t.Fatalf("archived run BaseSHAFile = %q, want %q", got, base1)
	}
}

func TestWorkflowRestartNonCommittedWithLandedBlockerAdvancesToBlockerSHA(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-blocker", "item-restart")
	oldBase := runGit(t, f.root, "rev-parse", TrunkRef)

	wf := &Workflow{
		Name: "ro-piece", Version: 1,
		Stages: []WorkflowStage{
			{ID: "piece1", Kind: "agent", Seat: "build", Access: "read_only"},
		},
	}
	stager := &LaneStager{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      l.cfg.Now,
	}
	l.cfg.Stage = stager
	if err := stager.Stage(ctx, StageSpec{
		LaneID:     "item-restart",
		ItemID:     "item-restart",
		RunID:      "run-restart-1",
		Backend:    "fixture",
		BaseSHA:    oldBase,
		WorkingDir: WorktreeDir,
		TimeoutMS:  60000,
		Node:       &wf.Stages[0],
	}); err != nil {
		t.Fatalf("initial Stage at oldBase: %v", err)
	}

	writeForkFile(t, filepath.Join(f.root, "blocker.txt"), "blocker landed\n")
	runGit(t, f.root, "add", "blocker.txt")
	runGit(t, f.root, "commit", "-qm", "item-blocker landed")
	blockerSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-blocker'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES('item-restart','item-blocker','blocked_by')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('l-blocker','item-blocker','run-blocker','v-blocker','landed',?,?,?,?,1)`,
			oldBase, blockerSHA, oldBase, blockerSHA)
		return err
	})

	d := Decision{
		Action:          ActionDispatch,
		ItemID:          "item-restart",
		LaneID:          "item-restart",
		Workflow:        wf,
		NodeIndex:       0,
		NodeBaseSHA:     oldBase,
		NodeStartRunID:  "run-restart-1",
		WorkflowRestart: true,
		Attempt:         1,
		RunRequest: &run.Request{
			RunID:      "run-restart-1-restart",
			ItemID:     "item-restart",
			LaneID:     "item-restart",
			Backend:    "fixture",
			WorkingDir: WorktreeDir,
			Command:    []string{"true"},
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{
			Decision: d,
			BaseSHA:  oldBase,
		}, l.cfg.Now())
	})

	staged, err := l.stageDispatches(ctx, []Decision{d}, blockerSHA, &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches = (%d, %v), want 1", len(staged), err)
	}
	if staged[0].NodeBaseSHA != blockerSHA {
		t.Fatalf("staged NodeBaseSHA = %s, want %s", staged[0].NodeBaseSHA, blockerSHA)
	}
	if got := runGit(t, l.laneTarget("item-restart"), "rev-parse", "HEAD"); got != blockerSHA {
		t.Fatalf("worktree HEAD = %s, want %s (must not revert to oldBase %s)", got, blockerSHA, oldBase)
	}
	rawBase, err := os.ReadFile(filepath.Join(l.laneDirPath("item-restart"), BaseSHAFile))
	if err != nil {
		t.Fatalf("read lane base_sha: %v", err)
	}
	if got := strings.TrimSpace(string(rawBase)); got != blockerSHA {
		t.Fatalf("lane BaseSHAFile = %q, want %q", got, blockerSHA)
	}
}

func TestCommittedRestartBasesFallsBackToNodeBaseWhenLaneBaseMissing(t *testing.T) {
	f, l, _ := restartGraphFixture(t)
	ctx := context.Background()
	result := &LoopResult{}
	p := mustPlan(t, l)[0]
	deadOwnerClaim(t, f, l, p)
	work := pendingForTest(t, f, "item-a")
	base1 := runGit(t, f.root, "rev-parse", "HEAD")
	staged, err := l.stageDispatches(ctx, []Decision{work.Decision}, base1, result)
	if err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches = (%v, %v)", len(staged), err)
	}
	target := l.laneTarget("lane-1")
	if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(target, "tools/item-a/work.txt"), "commit\n")
	runGit(t, target, "add", ".")
	runGit(t, target, "commit", "-qm", "commit")

	_ = os.Remove(filepath.Join(l.laneDirPath("lane-1"), BaseSHAFile))
	_ = os.Remove(filepath.Join(l.laneDirPath("lane-1"), ItemBaseSHAFile))

	itemBase, scopeBase, err := l.committedRestartBases(ctx, "lane-1", base1)
	if err != nil {
		t.Fatalf("committedRestartBases: %v", err)
	}
	if itemBase != base1 || scopeBase != base1 {
		t.Fatalf("committedRestartBases = (%q, %q), want (%q, %q)", itemBase, scopeBase, base1, base1)
	}
}
