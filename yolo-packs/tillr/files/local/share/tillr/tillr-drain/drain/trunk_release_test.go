package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// scaleRounds is how many interleaved rounds each store runs in the scale-invariance test.
const scaleRounds = 20

// scaleBoundError fails when the fastest large-store sample exceeds the greater of
// 2x the fastest small-store sample and 5ms. Load can only add time to a run, so the
// fastest sample is the closest reading of what the pass costs. See
// docs/design/constant-time-critical-paths.md, "Wall-time sampling" (D-CT3).
func scaleBoundError(small, large []time.Duration) error {
	smallBest, largeBest := minDuration(small), minDuration(large)
	limit := max(2*smallBest, 5*time.Millisecond)
	if largeBest > limit {
		return fmt.Errorf("fastest large sample %v exceeds %v (2x fastest small %v, 5ms floor)", largeBest, limit, smallBest)
	}
	return nil
}

func minDuration(samples []time.Duration) time.Duration {
	best := samples[0]
	for _, s := range samples[1:] {
		if s < best {
			best = s
		}
	}
	return best
}

func TestScaleBoundErrorDirections(t *testing.T) {
	ms := time.Millisecond
	cases := []struct {
		name         string
		small, large []time.Duration
		wantErr      bool
	}{
		{"undisturbed large sample among slow ones passes", []time.Duration{10 * ms, 11 * ms}, []time.Duration{90 * ms, 14 * ms, 80 * ms}, false},
		{"large list slow throughout fails", []time.Duration{10 * ms, 11 * ms}, []time.Duration{90 * ms, 70 * ms, 80 * ms}, true},
		{"floor keeps sub-millisecond small store from failing on jitter", []time.Duration{100_000}, []time.Duration{4 * ms}, false},
		{"growth past the floor and 2x fails", []time.Duration{1 * ms}, []time.Duration{6 * ms}, true},
		{"exactly 2x the small store passes", []time.Duration{10 * ms}, []time.Duration{20 * ms}, false},
	}
	for _, tc := range cases {
		err := scaleBoundError(tc.small, tc.large)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err=%v, wantErr=%v", tc.name, err, tc.wantErr)
		}
	}
}

func TestPrincipleZeroDrainHotPathScaleInvariance(t *testing.T) {
	ctx := context.Background()
	// build seeds one store with 20 blocked rows and the given terminal history, and
	// returns a run that times one releaseTrunkAcquittals pass over it.
	build := func(terminal int) func() (int, time.Duration) {
		t.Helper()
		f, l := passFixture(t, "active")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state = 'blocked', waiting_on = ? WHERE item_id = 'active'`, `{"waiter":"owner","reason":"scale fixture"}`); err != nil {
				return err
			}
			for i := 1; i < 20; i++ {
				id := fmt.Sprintf("blocked-%02d", i)
				if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, workflow_args, updated_at) VALUES (?, ?, 'in-queue', 'build', '{', 1)`, id, id); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE items SET state = 'blocked', waiting_on = ? WHERE item_id = ?`, `{"waiter":"owner","reason":"scale fixture"}`, id); err != nil {
					return err
				}
			}
			for i := 0; i < terminal; i++ {
				id := fmt.Sprintf("terminal-history-%04d", i)
				if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, workflow_args, updated_at) VALUES (?, ?, 'in-queue', 'build', '{', 1)`, id, id); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, id); err != nil {
					return err
				}
			}
			return nil
		})
		return func() (int, time.Duration) {
			var hydrated int
			releaseTrunkHydratedRows = func(n int) { hydrated = n }
			defer func() { releaseTrunkHydratedRows = nil }()
			start := time.Now()
			if err := l.releaseTrunkAcquittals(ctx); err != nil {
				t.Fatalf("terminal=%d releaseTrunkAcquittals: %v", terminal, err)
			}
			elapsed := time.Since(start)
			if hydrated != 20 {
				t.Fatalf("terminal=%d hydrated blocked rows=%d, want 20", terminal, hydrated)
			}
			return hydrated, elapsed
		}
	}

	runSmall := build(100)
	runLarge := build(3000)
	smallSamples := make([]time.Duration, 0, scaleRounds)
	largeSamples := make([]time.Duration, 0, scaleRounds)
	// Every round runs each store once, so the samples for one store are spread across the run.
	for round := 0; round < scaleRounds; round++ {
		smallRows, smallElapsed := runSmall()
		largeRows, largeElapsed := runLarge()
		if smallRows != 20 || largeRows != 20 {
			t.Fatalf("round %d: release rows scale with history: 100=%d 3000=%d", round, smallRows, largeRows)
		}
		smallSamples = append(smallSamples, smallElapsed)
		largeSamples = append(largeSamples, largeElapsed)
	}
	if err := scaleBoundError(smallSamples, largeSamples); err != nil {
		t.Fatalf("30x terminal growth: %v", err)
	}
	t.Logf("releaseTrunkAcquittals 20 blocked items over %d rounds: fastest terminal 100=%v, fastest terminal 3000=%v; hydrated=20",
		scaleRounds, minDuration(smallSamples), minDuration(largeSamples))
}

func TestReleaseTrunkAcquittalsDoesNotHydrateInertTerminalHistory(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "active")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for i := 0; i < 2000; i++ {
			id := fmt.Sprintf("terminal-history-%04d", i)
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, workflow_args, updated_at) VALUES (?, ?, 'in-queue', 'build', '{', 1)`, id, id); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatalf("inert terminal history was hydrated or scanned: %v", err)
	}
}

func TestTrunkAcquittalWaitsUntilTheSelectedBaseContainsTheRepair(t *testing.T) {
	ctx := context.Background()
	fixer := TrunkFixerID("abcdef123456")
	f, l := passFixture(t, "acquitted", fixer)
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "fixer landed")
	repaired := runGit(t, f.root, "rev-parse", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// The wait exists before the fixer lands, as it does in production: the trunk-broken
		// hold is recorded while the fixer is still open.
		if _, err := item.SetState(ctx, tx, "acquitted", StateBlocked, l.cfg.Now(), item.WaitingOn{
			Waiter: "item:" + fixer, Reason: RefusalTrunkAlreadyRed + ": scratch on " + base,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, fixer); err != nil {
			return err
		}
		return recordFixtureLanding(tx, fixer, "fixture-run", repaired, 1)
	})
	assertState := func(want string, waiter bool) {
		t.Helper()
		s, err := store.OpenRead(ctx, f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var state string
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id='acquitted'`).Scan(&state); err != nil {
				return err
			}
			waiting, _, err := item.ReadWaitingOn(r, "acquitted")
			if err != nil {
				return err
			}
			if state != want || (waiting != nil) != waiter {
				t.Fatalf("state=%s waiting=%+v; want %s waiter=%t", state, waiting, want, waiter)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatal(err)
	}
	assertState(StateBlocked, true)
	runGit(t, f.root, "update-ref", GreenRef, repaired)
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatal(err)
	}
	assertState(StateInQueue, false)
	for _, plan := range mustPlan(t, l) {
		if plan.decision.ItemID == "acquitted" {
			if plan.decision.Action != ActionDispatch {
				t.Fatalf("repaired item still held: %+v", plan.decision)
			}
			return
		}
	}
	t.Fatal("released item missing from plan")
}

// A tooling obstacle's wait holds the item, named for its defect item, until that item
// lands in the base staging selects; then the item is released and dispatched fresh.
func TestAToolingWaitHoldsUntilTheDefectItemLands(t *testing.T) {
	ctx := context.Background()
	defect := DefectItemID("go test ./...")
	f, l := passFixture(t, "waiting", defect)
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, "waiting", StateBlocked, l.cfg.Now(), item.WaitingOn{
			Waiter: "item:" + defect, Reason: RefusalToolingDefect + ": go test ./...",
		})
		return err
	})
	held := func() Decision {
		t.Helper()
		for _, plan := range mustPlan(t, l) {
			if plan.decision.ItemID == "waiting" {
				return plan.decision
			}
		}
		t.Fatal("the waiting item is missing from the plan")
		return Decision{}
	}
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatal(err)
	}
	if d := held(); d.Action != ActionHold || d.Reason != ReasonToolingDefect || d.DeferredBy != defect {
		t.Fatalf("an open defect item did not hold its waiter: %+v", d)
	}
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "defect repaired")
	repaired := runGit(t, f.root, "rev-parse", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, defect); err != nil {
			return err
		}
		return recordFixtureLanding(tx, defect, "fixture-run", repaired, 1)
	})
	runGit(t, f.root, "update-ref", GreenRef, repaired)
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatal(err)
	}
	if d := held(); d.Action != ActionDispatch {
		t.Fatalf("the repaired tooling still holds its waiter: %+v", d)
	}
}

func TestTrunkReleaseKeepsToolingBlockerAcrossUnrelatedAdvance(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	l.cfg.Steps = &obstacleRequestSteps{t: t, f: f}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)
	red := ownerCommit(t, f.root, "red.txt")
	if _, err := l.observeTrunk(ctx, ""); err != nil {
		t.Fatal(err)
	}
	fixer, err := l.fileTrunkFixer(ctx, red, []string{"go-test-fixture"}, GateOutcome{SuspectPaths: []string{"tools/fixture/test.go"}})
	if err != nil {
		t.Fatal(err)
	}
	toolingWait := fileFixtureRequestWith(t, f, "Request held behind a missing tool\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	codeWait := fileFixtureRequestWith(t, f, "Request held behind broken trunk\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	defect, err := l.fileDefectItem(ctx, toolingWait, Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "missing-tool --check",
			"EVIDENCE": "tool is unavailable in the environment",
			"PATHS":    "tools/tillr-drain/drain/trunk_release.go",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.holdBehindDefect(ctx, Candidate{ItemID: toolingWait, LaneID: "lane-1", RunID: "run-tooling", BaseSHA: red}, defect, "missing-tool --check"); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, codeWait, StateBlocked, l.cfg.Now(), item.WaitingOn{
			Waiter: "item:" + fixer,
			Reason: RefusalTrunkAlreadyRed + ": go-test-fixture on " + red[:12],
		})
		return err
	})

	unrelated := ownerCommit(t, f.root, "unrelated.txt")
	runGit(t, f.root, "update-ref", GreenRef, unrelated)
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, toolingWait).Scan(&state); err != nil {
			return err
		}
		waiting, _, err := item.ReadWaitingOn(r, toolingWait)
		if err != nil {
			return err
		}
		if state != StateBlocked || waiting == nil || waiting.Waiter != "item:"+defect {
			t.Fatalf("tooling waiter after unrelated trunk advance: state=%s waiting=%+v", state, waiting)
		}
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, codeWait).Scan(&state); err != nil {
			return err
		}
		waiting, _, err = item.ReadWaitingOn(r, codeWait)
		if err != nil {
			return err
		}
		if state != StateInQueue || waiting != nil {
			t.Fatalf("code-conflict waiter after trunk became green: state=%s waiting=%+v", state, waiting)
		}
		return nil
	})
}

func TestToolingDefectTerminalStateReleasesStickyWaitOnNextPass(t *testing.T) {
	ctx := context.Background()
	for _, state := range []string{"closed", StateResolvedElsewhere, StateLanded} {
		t.Run(state, func(t *testing.T) {
			defect := DefectItemID("sticky defect " + state)
			f, l := passFixture(t, "waiting", defect)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := item.SetState(ctx, tx, "waiting", StateBlocked, l.cfg.Now(), item.WaitingOn{
					Waiter: "item:" + defect,
					Reason: RefusalToolingDefect + ": named repair",
				}); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT OR IGNORE INTO item_edges(item_id, blocked_by, kind) VALUES('waiting', ?, 'blocked_by')`, defect); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, state, defect)
				return err
			})

			if err := l.releaseTrunkAcquittals(ctx); err != nil {
				t.Fatal(err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var got string
				if err := r.QueryRow(`SELECT state FROM items WHERE item_id='waiting'`).Scan(&got); err != nil {
					return err
				}
				if got != StateInQueue {
					t.Fatalf("state after defect became %s = %q, want %q", state, got, StateInQueue)
				}
				wait, _, err := item.ReadWaitingOn(r, "waiting")
				if err != nil {
					return err
				}
				if wait != nil {
					t.Fatalf("waiting_on remained after defect became %s: %+v", state, wait)
				}
				var edges int
				if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id='waiting' AND blocked_by=?`, defect).Scan(&edges); err != nil {
					return err
				}
				if edges != 0 {
					t.Fatalf("stale edge remained after defect became %s", state)
				}
				return nil
			})
		})
	}
}

// Closing the fixer a trunk-broken hold names releases every item held for that red on
// the next pass without an operator retry or a separate proof step.
func TestTrunkBrokenHoldReleasesOnPassWhenFixerIsClosed(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)
	red := ownerCommit(t, f.root, "red.txt")
	fixer, err := l.fileTrunkFixer(ctx, red, []string{"go-substrate/tools-tillr-s-whole-suite-passes"}, GateOutcome{SuspectPaths: []string{"tools/item-a/a.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	heldA := fileFixtureRequestWith(t, f, "First request held behind trunk fixer\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	heldB := fileFixtureRequestWith(t, f, "Second request held behind trunk fixer\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, id := range []string{heldA, heldB} {
			if _, err := item.SetState(ctx, tx, id, StateBlocked, l.cfg.Now(), item.WaitingOn{
				Waiter: "item:" + fixer,
				Reason: RefusalTrunkAlreadyRed + ": go-substrate/tools-tillr-s-whole-suite-passes on " + red[:12],
			}); err != nil {
				return err
			}
		}
		return nil
	})
	for _, id := range []string{heldA, heldB} {
		if d := planFor(t, l, id); d.Action != ActionHold || d.Reason != ReasonTrunkBroken || d.DeferredBy != fixer {
			t.Fatalf("before closing fixer, %s plan = %+v", id, d)
		}
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, fixer, "fix landed by hand", "operator", l.cfg.Now())
		return err
	})
	steps := &obstacleRequestSteps{
		t: t, f: f,
		report: func(req run.Request) (string, *landingOffer) {
			return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
		},
	}
	l.cfg.Steps = steps
	result := &LoopResult{}
	if _, err := l.pass(ctx, result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)
	fixtureRead(t, f, func(r *store.Reader) error {
		for _, id := range []string{heldA, heldB} {
			var state string
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&state); err != nil {
				return err
			}
			waiting, _, err := item.ReadWaitingOn(r, id)
			if err != nil {
				return err
			}
			if state == StateBlocked || waiting != nil {
				t.Fatalf("%s stayed held after fixer closed: state=%s waiting=%+v", id, state, waiting)
			}
		}
		return nil
	})
}

// Proving the trunk past the red commit releases items held trunk-broken on the next
// pass, both on a linear trunk and after the red commit was rebased onto a moved base
// (including when trunk_rewrites has no row for an older accepted rewrite).
func TestTrunkBrokenHoldReleasesOnPassWhenTrunkIsProvedPastRedCommit(t *testing.T) {
	for _, tc := range []struct {
		name            string
		rebase          bool
		clearRewrites   bool
		closeFixerFirst bool
	}{
		{name: "linear"},
		{name: "rebased-accepted", rebase: true},
		{name: "rebased-without-rewrite-row", rebase: true, clearRewrites: true, closeFixerFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l, _ := workflowLoopFixture(t, "")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state='closed'`)
				return err
			})
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			runGit(t, f.root, "update-ref", GreenRef, base)
			red := ownerCommit(t, f.root, "red.txt")
			if _, err := l.observeTrunk(ctx, ""); err != nil {
				t.Fatal(err)
			}
			fixer, err := l.fileTrunkFixer(ctx, red, []string{"go-substrate/tools-tillr-s-whole-suite-passes"}, GateOutcome{SuspectPaths: []string{"tools/item-a/a.txt"}})
			if err != nil {
				t.Fatal(err)
			}
			held := fileFixtureRequestWith(t, f, "Request held behind trunk red\n", "build", item.SingleWorkerWorkflow, requestFence, false)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := item.SetState(ctx, tx, held, StateBlocked, l.cfg.Now(), item.WaitingOn{
					Waiter: "item:" + fixer,
					Reason: RefusalTrunkAlreadyRed + ": go-substrate/tools-tillr-s-whole-suite-passes on " + red[:12],
				})
				return err
			})

			later := l.cfg.Now().UTC().Add(time.Minute)
			belowRed := base
			if tc.rebase {
				rebased := rebaseOnto(t, f.root, base, red)
				if _, err := acceptRewrite(f, red, rebased); err != nil {
					t.Fatalf("acceptRewrite: %v", err)
				}
				if tc.clearRewrites {
					fixtureWrite(t, f, func(tx *store.Tx) error {
						_, err := tx.Exec(`DELETE FROM trunk_rewrites`)
						return err
					})
				}
				belowRed = runGit(t, f.root, "rev-parse", rebased+"^")
			}

			// A proof below the red commit (or below its rebased replacement) must not release the hold.
			writeGreenProof(t, l, belowRed, later, []string{"go-substrate/tools-tillr-s-whole-suite-passes"})
			if err := l.resolveProvedFixers(ctx); err != nil {
				t.Fatal(err)
			}
			if err := l.releaseTrunkAcquittals(ctx); err != nil {
				t.Fatal(err)
			}
			if got := fixerState(t, f, held); got != StateBlocked {
				t.Fatalf("proof below red released held item early: %s", got)
			}

			if tc.closeFixerFirst {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := item.Close(ctx, tx, fixer, "landed by hand", "operator", l.cfg.Now())
					return err
				})
			}

			repaired := ownerCommit(t, f.root, "repaired.txt")
			writeGreenProof(t, l, repaired, later.Add(time.Minute), []string{"go-substrate/tools-tillr-s-whole-suite-passes"})
			steps := &obstacleRequestSteps{
				t: t, f: f,
				report: func(req run.Request) (string, *landingOffer) {
					return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
				},
			}
			l.cfg.Steps = steps
			result := &LoopResult{}
			if _, err := l.pass(ctx, result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)

			if !tc.closeFixerFirst {
				if got := fixerState(t, f, fixer); got != StateResolvedElsewhere {
					t.Fatalf("fixer state = %s, want %s", got, StateResolvedElsewhere)
				}
			} else {
				fixtureRead(t, f, func(r *store.Reader) error {
					proved, err := fixerProvedGreen(r, fixer)
					if err != nil {
						return err
					}
					if proved != repaired {
						t.Fatalf("closed fixer proof = %q, want %q", proved, repaired)
					}
					return nil
				})
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var state string
				if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, held).Scan(&state); err != nil {
					return err
				}
				waiting, _, err := item.ReadWaitingOn(r, held)
				if err != nil {
					return err
				}
				if state == StateBlocked || waiting != nil {
					t.Fatalf("%s stayed held after trunk proved past red: state=%s waiting=%+v", held, state, waiting)
				}
				return nil
			})
		})
	}
}

type acquittalRegateSteps struct {
	obstacleRequestSteps
	mu        sync.Mutex
	gateCalls []Candidate
	runIDs    []string
	gateFn    func(c Candidate) (GateOutcome, error)
	replays   map[string]ReplayOutcome
	commitSeq int
}

func (s *acquittalRegateSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.mu.Lock()
	s.commitSeq++
	seq := s.commitSeq
	s.runIDs = append(s.runIDs, req.RunID)
	s.mu.Unlock()
	if req.ItemID != "" && !IsTrunkFixer(req.ItemID) {
		target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
		path := filepath.Join(target, "request.txt")
		if err := os.WriteFile(path, []byte("change "+string(rune('0'+seq))+"\n"), 0o644); err != nil {
			return run.Record{}, "", err
		}
		runGit(s.t, target, "add", "request.txt")
		runGit(s.t, target, "commit", "-qm", "candidate commit")
	}
	return s.obstacleRequestSteps.Run(ctx, req)
}

func (s *acquittalRegateSteps) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.mu.Lock()
	s.gateCalls = append(s.gateCalls, c)
	fn := s.gateFn
	s.mu.Unlock()
	return fn(c)
}

func (s *acquittalRegateSteps) Replay(_ context.Context, _ Candidate, rev string, _ []string) (ReplayOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if out, ok := s.replays[rev]; ok {
		return out, nil
	}
	return ReplayOutcome{Rev: rev, Known: true}, nil
}

func acquittedCandidateFixture(t *testing.T) (refusalLoopFixture, *Loop, *acquittalRegateSteps, string, string, Candidate) {
	t.Helper()
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)
	reqID := fileFixtureRequestWith(t, f, "Acquitted candidate re-gate test\n", "build", item.SingleWorkerWorkflow, []string{"request.txt"}, false)
	steps := &acquittalRegateSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
		replays: map[string]ReplayOutcome{
			base: {Rev: base, Red: []string{"unit"}, Known: true},
		},
		gateFn: func(c Candidate) (GateOutcome, error) {
			return GateOutcome{
				Outcome:       GateFailed,
				FailingChecks: []string{"unit"},
				SuspectPaths:  []string{"request.txt"},
				CheckWatches:  map[string][]string{"unit": {"request.txt"}},
			}, nil
		},
	}
	l.cfg.Steps = steps

	result := &LoopResult{}
	if _, err := l.pass(ctx, result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)
	if result.TrunkAcquitted != 1 {
		t.Fatalf("TrunkAcquitted = %d, want 1", result.TrunkAcquitted)
	}
	fixer := TrunkFixerID(base)
	if got := fixerState(t, f, reqID); got != StateBlocked {
		t.Fatalf("acquitted item state = %s, want %s", got, StateBlocked)
	}
	if len(steps.runIDs) != 1 || len(steps.gateCalls) != 1 {
		t.Fatalf("runs=%d gates=%d, want 1 and 1", len(steps.runIDs), len(steps.gateCalls))
	}
	if d := planFor(t, l, reqID); d.Action != ActionHold || d.Reason != ReasonTrunkBroken || d.DeferredBy != fixer {
		t.Fatalf("held plan = %+v, want hold/%s deferred by %s", d, ReasonTrunkBroken, fixer)
	}
	return f, l, steps, reqID, fixer, steps.gateCalls[0]
}

// An acquitted candidate released by its fixer's close reaches the gate with the same
// commit and no new worker run.
func TestAcquittedCandidateReleasedByFixerCloseGatesSameCommitWithoutNewRun(t *testing.T) {
	ctx := context.Background()
	f, l, steps, reqID, fixer, firstCand := acquittedCandidateFixture(t)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, fixer, "false red", "operator", l.cfg.Now())
		return err
	})
	steps.mu.Lock()
	steps.gateFn = func(c Candidate) (GateOutcome, error) {
		return GateOutcome{Outcome: GatePassed}, nil
	}
	steps.mu.Unlock()

	result := &LoopResult{}
	if _, err := l.pass(ctx, result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)

	if len(steps.runIDs) != 1 {
		t.Fatalf("worker runs = %v, want 1 (no new worker run)", steps.runIDs)
	}
	if len(steps.gateCalls) != 2 {
		t.Fatalf("gate calls = %d, want 2", len(steps.gateCalls))
	}
	if steps.gateCalls[1].HeadSHA != firstCand.HeadSHA {
		t.Fatalf("re-gated head = %s, want same commit %s", steps.gateCalls[1].HeadSHA, firstCand.HeadSHA)
	}
	if steps.gateCalls[1].RunID != firstCand.RunID {
		t.Fatalf("re-gated run = %s, want same run %s", steps.gateCalls[1].RunID, firstCand.RunID)
	}
	if got := fixerState(t, f, reqID); got != StateLanded {
		t.Fatalf("released item state = %s, want %s", got, StateLanded)
	}
}

func TestRevertRepairResolvesFixerAndReleasesAcquittedCandidate(t *testing.T) {
	ctx := context.Background()
	f, l, _, reqID, fixer, _ := acquittedCandidateFixture(t)
	repaired := ownerCommit(t, f.root, "revert-repair.txt")
	if err := l.resolveFixersClearedByChecks(ctx, repaired, []string{"unit"}, "automatic revert repaired unit"); err != nil {
		t.Fatal(err)
	}
	if got := fixerState(t, f, fixer); got != StateResolvedElsewhere {
		t.Fatalf("cleared fixer state = %s, want %s", got, StateResolvedElsewhere)
	}
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatal(err)
	}
	if got := fixerState(t, f, reqID); got != StateInQueue {
		t.Fatalf("acquitted candidate state = %s, want %s", got, StateInQueue)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var green string
		if err := r.QueryRow(`SELECT json_extract(payload,'$.green') FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, FixerProvedKind, fixer).Scan(&green); err != nil {
			return err
		}
		if green != repaired {
			t.Fatalf("fixer proof green = %s, want %s", green, repaired)
		}
		return nil
	})
}

// An acquitted candidate released when its fixer lands reaches the gate without a new
// worker run.
func TestAcquittedCandidateReleasedByFixerLandingGatesKeptCandidateWithoutNewRun(t *testing.T) {
	ctx := context.Background()
	f, l, steps, reqID, fixer, firstCand := acquittedCandidateFixture(t)

	repaired := ownerCommit(t, f.root, "repair.txt")
	runGit(t, f.root, "update-ref", GreenRef, repaired)
	if err := recordTrunkRepair(ctx, f.root, repaired, "fixer landed"); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, fixer); err != nil {
			return err
		}
		return recordFixtureLanding(tx, fixer, "fixer-run-1", repaired, 1)
	})
	steps.mu.Lock()
	steps.gateFn = func(c Candidate) (GateOutcome, error) {
		return GateOutcome{Outcome: GatePassed}, nil
	}
	steps.mu.Unlock()

	result := &LoopResult{}
	if _, err := l.pass(ctx, result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)

	if len(steps.runIDs) != 1 {
		t.Fatalf("worker runs = %v, want 1 (no new worker run)", steps.runIDs)
	}
	if len(steps.gateCalls) != 2 {
		t.Fatalf("gate calls = %d, want 2", len(steps.gateCalls))
	}
	if steps.gateCalls[1].RunID != firstCand.RunID {
		t.Fatalf("re-gated run = %s, want same run %s", steps.gateCalls[1].RunID, firstCand.RunID)
	}
	if got := fixerState(t, f, reqID); got != StateLanded {
		t.Fatalf("released item state = %s, want %s", got, StateLanded)
	}
}

// An acquitted item whose candidate commit is gone is redone with a new worker run when
// released.
func TestAcquittedCandidateWithGoneCommitIsRedone(t *testing.T) {
	ctx := context.Background()
	f, l, steps, reqID, fixer, firstCand := acquittedCandidateFixture(t)

	// Remove the kept candidate's pin ref so the candidate commit is gone.
	runGit(t, f.root, "update-ref", "-d", pinRef(firstCand.RunID))
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, fixer, "false red", "operator", l.cfg.Now())
		return err
	})
	steps.mu.Lock()
	steps.gateFn = func(c Candidate) (GateOutcome, error) {
		return GateOutcome{Outcome: GatePassed}, nil
	}
	steps.mu.Unlock()

	result := &LoopResult{}
	if _, err := l.pass(ctx, result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)

	if len(steps.runIDs) != 2 {
		t.Fatalf("worker runs = %v, want 2 (redone after gone candidate)", steps.runIDs)
	}
	if steps.runIDs[1] == firstCand.RunID {
		t.Fatalf("second run reused %s, want a new worker run", firstCand.RunID)
	}
	if got := fixerState(t, f, reqID); got != StateLanded {
		t.Fatalf("redone item state = %s, want %s", got, StateLanded)
	}
}

func TestStaleBlockedDefectAutoResolvesOnTrunkCheckProofAndUnblocksDownstream(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)
	l.cfg.Steps = &obstacleRequestSteps{t: t, f: f}

	waiting := fileFixtureRequestWith(t, f, "Item held behind stale defect\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	defect, err := l.fileDefectItem(ctx, waiting, Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "go-test-tillr-drain",
			"EVIDENCE": "/tmp/tc-123-1: no such file or directory",
			"PATHS":    "tools/tillr-drain/drain/trunk_release.go",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.holdBehindDefect(ctx, Candidate{ItemID: waiting, LaneID: "lane-1", RunID: "run-1"}, defect, "go-test-tillr-drain"); err != nil {
		t.Fatal(err)
	}
	// Park the defect item in StateBlocked with blocked_by: [] (stale blocked defect).
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, defect, StateBlocked, l.cfg.Now(), item.WaitingOn{Waiter: "owner", Reason: "hold"})
		return err
	})

	// Proof recorded before the defect was observed must not resolve it.
	earlier := l.cfg.Now().UTC().Add(-time.Minute)
	writeGreenProof(t, l, base, earlier, []string{"go-test-tillr-drain"})
	if err := l.resolveProvedFixers(ctx); err != nil {
		t.Fatal(err)
	}
	if got := fixerState(t, f, defect); got != StateBlocked {
		t.Fatalf("defect resolved early from pre-observation proof: state=%s", got)
	}

	// Proof recorded after the defect was observed resolves the defect and releases the waiter + after edge.
	later := l.cfg.Now().UTC().Add(time.Minute)
	repaired := ownerCommit(t, f.root, "repaired.txt")
	writeGreenProof(t, l, repaired, later, []string{"go-test-tillr-drain"})
	if err := l.resolveProvedFixers(ctx); err != nil {
		t.Fatal(err)
	}
	if got := fixerState(t, f, defect); got != StateResolvedElsewhere {
		t.Fatalf("defect state = %s, want %s", got, StateResolvedElsewhere)
	}
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, waiting).Scan(&state); err != nil {
			return err
		}
		w, _, err := item.ReadWaitingOn(r, waiting)
		if err != nil {
			return err
		}
		if state != StateInQueue || w != nil {
			t.Fatalf("waiting state=%s waiting_on=%+v, want %s and nil", state, w, StateInQueue)
		}
		var edgeCount int
		if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id=? AND blocked_by=?`, waiting, defect).Scan(&edgeCount); err != nil {
			return err
		}
		if edgeCount != 0 {
			t.Fatalf("after edge count = %d, want 0", edgeCount)
		}
		return nil
	})
	if d := planFor(t, l, waiting); d.Action != ActionDispatch {
		t.Fatalf("released item plan = %+v, want dispatch", d)
	}
}

type defectProbeTestSteps struct {
	obstacleRequestSteps
	mu     sync.Mutex
	calls  []string
	passed bool
}

func (s *defectProbeTestSteps) ProbeDefectCommand(_ context.Context, _, tipSHA, command string) (bool, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, tipSHA+":"+command)
	return s.passed, "", nil
}

func TestStaleBlockedDefectAutoResolvesOnTargetedTrunkReprobeAndUnblocksDownstream(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)

	steps := &defectProbeTestSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
		passed: false,
	}
	l.cfg.Steps = steps

	waiting := fileFixtureRequestWith(t, f, "Item held behind transient check-ci defect\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	defect, err := l.fileDefectItem(ctx, waiting, Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "just check-ci",
			"EVIDENCE": "/tmp/tc-999-1: no such file or directory",
			"PATHS":    "tools/tillr-drain/drain/trunk_release.go",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.holdBehindDefect(ctx, Candidate{ItemID: waiting, LaneID: "lane-1", RunID: "run-1"}, defect, "just check-ci"); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, defect, StateBlocked, l.cfg.Now(), item.WaitingOn{Waiter: "owner", Reason: "hold"})
		return err
	})

	// Failing probe keeps defect blocked; repeated call on same tip is throttled.
	if err := l.resolveProvedFixers(ctx); err != nil {
		t.Fatal(err)
	}
	if err := l.resolveProvedFixers(ctx); err != nil {
		t.Fatal(err)
	}
	steps.mu.Lock()
	callCount := len(steps.calls)
	steps.mu.Unlock()
	if callCount != 1 {
		t.Fatalf("probe calls on unchanged tip = %d, want 1", callCount)
	}
	if got := fixerState(t, f, defect); got != StateBlocked {
		t.Fatalf("defect state after failing probe = %s, want %s", got, StateBlocked)
	}

	// New trunk commit triggers re-probe; passing probe resolves defect and releases waiter + after edge.
	ownerCommit(t, f.root, "trunk-moved.txt")
	steps.mu.Lock()
	steps.passed = true
	steps.mu.Unlock()

	if err := l.resolveProvedFixers(ctx); err != nil {
		t.Fatal(err)
	}
	if got := fixerState(t, f, defect); got != StateResolvedElsewhere {
		t.Fatalf("defect state after passing probe = %s, want %s", got, StateResolvedElsewhere)
	}
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, waiting).Scan(&state); err != nil {
			return err
		}
		w, _, err := item.ReadWaitingOn(r, waiting)
		if err != nil {
			return err
		}
		if state != StateInQueue || w != nil {
			t.Fatalf("waiting state=%s waiting_on=%+v, want %s and nil", state, w, StateInQueue)
		}
		var edgeCount int
		if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id=? AND blocked_by=?`, waiting, defect).Scan(&edgeCount); err != nil {
			return err
		}
		if edgeCount != 0 {
			t.Fatalf("after edge count = %d, want 0", edgeCount)
		}
		return nil
	})
}

func TestManualDefectCloseStillUnblocksDownstreamAndRemovesAfterEdges(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)
	l.cfg.Steps = &obstacleRequestSteps{t: t, f: f}

	waiting := fileFixtureRequestWith(t, f, "Item held behind manually closed defect\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	defect, err := l.fileDefectItem(ctx, waiting, Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "just check-ci",
			"EVIDENCE": "/tmp/tc-555-1: no such file or directory",
			"PATHS":    "tools/tillr-drain/drain/trunk_release.go",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.holdBehindDefect(ctx, Candidate{ItemID: waiting, LaneID: "lane-1", RunID: "run-1"}, defect, "just check-ci"); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, defect, "cleared manually", "operator", l.cfg.Now())
		return err
	})
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, waiting).Scan(&state); err != nil {
			return err
		}
		w, _, err := item.ReadWaitingOn(r, waiting)
		if err != nil {
			return err
		}
		if state != StateInQueue || w != nil {
			t.Fatalf("waiting state=%s waiting_on=%+v, want %s and nil", state, w, StateInQueue)
		}
		var edgeCount int
		if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id=? AND blocked_by=?`, waiting, defect).Scan(&edgeCount); err != nil {
			return err
		}
		if edgeCount != 0 {
			t.Fatalf("after edge count = %d, want 0", edgeCount)
		}
		return nil
	})
}

func TestProcessStepsProbeDefectCommand(t *testing.T) {
	ctx := context.Background()
	f, _, _ := workflowLoopFixture(t, "")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	ps := &ProcessSteps{Root: f.root, LaneRoot: f.laneRoot}

	passed, _, err := ps.ProbeDefectCommand(ctx, f.root, tip, "true")
	if err != nil {
		t.Fatalf("ProbeDefectCommand(true) error: %v", err)
	}
	if !passed {
		t.Fatal("ProbeDefectCommand(true) = false, want true")
	}

	passed, _, err = ps.ProbeDefectCommand(ctx, f.root, tip, "false")
	if err != nil {
		t.Fatalf("ProbeDefectCommand(false) error: %v", err)
	}
	if passed {
		t.Fatal("ProbeDefectCommand(false) = true, want false")
	}
}

func TestReleaseTrunkAcquittalsSkipsLandedBlockerAndBusyExaminationInQueue(t *testing.T) {
	ctx := context.Background()

	t.Run("landed blocker already released", func(t *testing.T) {
		f, l, _, reqID, fixer, firstCand := acquittedCandidateFixture(t)
		repaired := ownerCommit(t, f.root, "repair.txt")
		runGit(t, f.root, "update-ref", GreenRef, repaired)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, fixer); err != nil {
				return err
			}
			return recordFixtureLanding(tx, fixer, "fixer-run-1", repaired, 1)
		})
		if err := l.releaseTrunkAcquittals(ctx); err != nil {
			t.Fatalf("first releaseTrunkAcquittals: %v", err)
		}
		if got := fixerState(t, f, reqID); got != StateInQueue {
			t.Fatalf("after first release: state = %s, want %s", got, StateInQueue)
		}

		// Simulate preRebaseRepairedTrunk moving the worktree HEAD before candidatePreparedKind is written.
		ownerCommit(t, firstCand.Worktree, "rebased.txt")
		if err := l.releaseTrunkAcquittals(ctx); err != nil {
			t.Fatalf("second releaseTrunkAcquittals: %v", err)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			works, err := readPending(r)
			if err != nil {
				return err
			}
			w := works[reqID]
			if w == nil || w.Done {
				t.Fatalf("pending work after second release = %+v, want kept (!Done)", w)
			}
			return nil
		})
	})

	t.Run("closed blocker while run is busy", func(t *testing.T) {
		f, l, _, reqID, fixer, firstCand := acquittedCandidateFixture(t)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := item.Close(ctx, tx, fixer, "false red", "operator", l.cfg.Now())
			return err
		})
		l.mu.Lock()
		if l.examiningRuns == nil {
			l.examiningRuns = map[string]bool{}
		}
		l.examiningRuns[firstCand.RunID] = true
		l.mu.Unlock()
		defer func() {
			l.mu.Lock()
			delete(l.examiningRuns, firstCand.RunID)
			l.mu.Unlock()
		}()

		ownerCommit(t, firstCand.Worktree, "rebased.txt")
		if err := l.releaseTrunkAcquittals(ctx); err != nil {
			t.Fatalf("releaseTrunkAcquittals: %v", err)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			works, err := readPending(r)
			if err != nil {
				return err
			}
			w := works[reqID]
			if w == nil || w.Done {
				t.Fatalf("pending work while run busy = %+v, want kept (!Done)", w)
			}
			return nil
		})
	})
}

func TestOpenFixerProofOutsideTipDoesNotReleaseWaiter(t *testing.T) {
	ctx := context.Background()
	f, l, fixerID, red := fixerRoutingFixture(t)
	l.gatePolicy.LaneBase = "tip"
	trunk := l.trunkRef()
	parent := runGit(t, f.root, "rev-parse", red+"^")
	runGit(t, f.root, "checkout", "-q", "-b", "proof-branch", parent)
	writeForkFile(t, filepath.Join(f.root, "proof-only.txt"), "not on selected tip\n")
	runGit(t, f.root, "add", "proof-only.txt")
	runGit(t, f.root, "commit", "-qm", "proof on divergent branch")
	proof := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", trunk)

	trunkGreen, err := l.trunkGreenForFixer(ctx, fixerID)
	if err != nil {
		t.Fatal(err)
	}
	if trunkGreen {
		t.Fatal("test fixture unexpectedly has a globally green proof for the fixer")
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(trunkHistoryDDL); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO trunk_history(id, observed_tip, lost_tip) VALUES(1, ?, ?)`, red, red); err != nil {
			return err
		}
		return appendEffect(tx, FixerProvedKind, fixerID, fixerProof{
			FixerItem: fixerID,
			Green:     proof,
			Checks:    []string{"go-tool/unit"},
		}, l.cfg.Now().Add(time.Minute))
	})

	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		released, err := l.repairedTrunkWaiter(ctx, r, "item-spare", fixerID, StateInQueue, false)
		if err != nil {
			return err
		}
		if released != "" {
			t.Fatalf("repairedTrunkWaiter released %q with proof %s outside selected tip %s", released, proof, red)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTrunkFixerWaiterUnblocksOnResolvedElsewhereOrClosedWithoutProofEvent(t *testing.T) {
	ctx := context.Background()
	for _, terminalState := range []string{StateResolvedElsewhere, "closed"} {
		t.Run(terminalState, func(t *testing.T) {
			fixerID := TrunkFixerID("1234567890ab")
			f, l := passFixture(t, "held-item", fixerID)
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			runGit(t, f.root, "update-ref", GreenRef, base)
			red := ownerCommit(t, f.root, "red.txt")

			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := item.SetState(ctx, tx, "held-item", StateBlocked, l.cfg.Now(), item.WaitingOn{
					Waiter: "item:" + fixerID,
					Reason: RefusalTrunkAlreadyRed + ": unit on " + red[:12],
				}); err != nil {
					return err
				}
				// Directly set fixer to terminal state without emitting drain.fixer-proved
				// (simulating an orphaned waiter whose fixer became resolved-elsewhere or closed).
				_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, terminalState, fixerID)
				return err
			})

			if err := l.releaseTrunkAcquittals(ctx); err != nil {
				t.Fatalf("releaseTrunkAcquittals: %v", err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var state string
				if err := r.QueryRow(`SELECT state FROM items WHERE item_id='held-item'`).Scan(&state); err != nil {
					return err
				}
				waiting, _, err := item.ReadWaitingOn(r, "held-item")
				if err != nil {
					return err
				}
				if state != StateInQueue || waiting != nil {
					t.Fatalf("held-item after fixer %s: state=%q waiting=%+v, want %q nil", terminalState, state, waiting, StateInQueue)
				}
				return nil
			})
		})
	}
}

func TestTrunkFixerWaiterUnblocksWhenTrunkGoesGreen(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "held-item")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)
	red := ownerCommit(t, f.root, "red.txt")
	fixerID := TrunkFixerID(red)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,seat) VALUES(?,?,'in-queue',?,'build')`,
			fixerID, "Fix trunk", l.cfg.Now().UnixMilli()); err != nil {
			return err
		}
		_, err := item.SetState(ctx, tx, "held-item", StateBlocked, l.cfg.Now(), item.WaitingOn{
			Waiter: "item:" + fixerID,
			Reason: RefusalTrunkAlreadyRed + ": unit on " + red[:12],
		})
		return err
	})

	// While refs/tillr/green is behind red main and fixer is open, item stays blocked.
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatalf("releaseTrunkAcquittals (while red): %v", err)
	}
	if got := fixerState(t, f, "held-item"); got != StateBlocked {
		t.Fatalf("held-item while trunk red = %q, want %q", got, StateBlocked)
	}

	// Trunk goes green (refs/tillr/green catches up to repaired main) even while fixer stays open.
	repaired := ownerCommit(t, f.root, "repaired.txt")
	runGit(t, f.root, "update-ref", GreenRef, repaired)

	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatalf("releaseTrunkAcquittals (when green): %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id='held-item'`).Scan(&state); err != nil {
			return err
		}
		waiting, _, err := item.ReadWaitingOn(r, "held-item")
		if err != nil {
			return err
		}
		if state != StateInQueue || waiting != nil {
			t.Fatalf("held-item after trunk green: state=%q waiting=%+v, want %q nil", state, waiting, StateInQueue)
		}
		return nil
	})
}

func acquittedItemWorktreeFixture(t *testing.T, withRetirement bool) (refusalLoopFixture, *Loop, *acquittalRegateSteps, string, string, Candidate) {
	t.Helper()
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	// Keep the fixture's ordinary capacity; the request still runs in its item worktree.
	l.cfg.ItemWorktrees = true
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)
	reqID := fileFixtureRequestWith(t, f, "Acquitted item-worktree candidate re-gate test\n", "build", item.SingleWorkerWorkflow, []string{"request.txt"}, false)
	steps := &acquittalRegateSteps{
		obstacleRequestSteps: obstacleRequestSteps{
			t: t, f: f,
			report: func(req run.Request) (string, *landingOffer) {
				return wrapExtractedReport(req.RunID, "RESULT: done\n"), nil
			},
		},
		replays: map[string]ReplayOutcome{
			base: {Rev: base, Red: []string{"unit"}, Known: true},
		},
		gateFn: func(c Candidate) (GateOutcome, error) {
			return GateOutcome{
				Outcome:       GateFailed,
				FailingChecks: []string{"unit"},
				SuspectPaths:  []string{"request.txt"},
				CheckWatches:  map[string][]string{"unit": {"request.txt"}},
			}, nil
		},
	}
	l.cfg.Steps = steps

	result := &LoopResult{}
	if _, err := l.pass(ctx, result); err != nil {
		t.Fatal(err)
	}
	drainOwned(t, l, result)
	if result.TrunkAcquitted != 1 {
		t.Fatalf("TrunkAcquitted = %d, want 1", result.TrunkAcquitted)
	}
	fixer := TrunkFixerID(base)
	if got := fixerState(t, f, reqID); got != StateBlocked {
		t.Fatalf("acquitted item state = %s, want %s", got, StateBlocked)
	}
	if len(steps.runIDs) != 1 || len(steps.gateCalls) != 1 {
		t.Fatalf("runs=%d gates=%d, want 1 and 1", len(steps.runIDs), len(steps.gateCalls))
	}
	firstCand := steps.gateCalls[0]
	if withRetirement {
		// Simulate prepareCandidate having committed a bound maintenance/retirement commit
		// on top of the worker head, while ItemWorktrees releaseCandidateMode pinned
		// WorkerHeadSHA and left LaneReleased=false with worktree HEAD at the retirement commit.
		workerHead := firstCand.HeadSHA
		writeForkFile(t, filepath.Join(firstCand.Worktree, "retired-doc.md"), "retired\n")
		runGit(t, firstCand.Worktree, "add", "retired-doc.md")
		runGit(t, firstCand.Worktree, "commit", "-qm", "chore: retire landed document block")
		retireTree := runGit(t, firstCand.Worktree, "rev-parse", "HEAD^{tree}")
		retiredCand := firstCand
		retiredCand.HeadSHA = workerHead
		retiredCand.WorkerHeadSHA = workerHead
		retiredCand.RetirementTreeSHA = retireTree
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, candidateRetirementKind, firstCand.RunID, retiredCand, l.cfg.Now().UTC())
		})
	}
	return f, l, steps, reqID, fixer, firstCand
}

// Regression test for TILLR-107: an acquitted item-worktree candidate released by
// fixer landing, resolved-elsewhere, or trunk-green must re-gate its kept candidate
// instead of retiring it and allocating a fresh -a2-n1 worker run.
func TestItemWorktreeAcquittedCandidateReGatesWithoutNewAttempt(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name    string
		release func(t *testing.T, f refusalLoopFixture, l *Loop, fixer string)
	}{
		{
			name: "fixer-landed-with-retirement",
			release: func(t *testing.T, f refusalLoopFixture, l *Loop, fixer string) {
				repaired := ownerCommit(t, f.root, "repair.txt")
				runGit(t, f.root, "update-ref", GreenRef, repaired)
				if err := recordTrunkRepair(ctx, f.root, repaired, "fixer landed"); err != nil {
					t.Fatal(err)
				}
				fixtureWrite(t, f, func(tx *store.Tx) error {
					if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, fixer); err != nil {
						return err
					}
					return recordFixtureLanding(tx, fixer, "fixer-run-1", repaired, 1)
				})
			},
		},
		{
			name: "fixer-resolved-elsewhere-with-retirement",
			release: func(t *testing.T, f refusalLoopFixture, l *Loop, fixer string) {
				repaired := ownerCommit(t, f.root, "repair.txt")
				runGit(t, f.root, "update-ref", GreenRef, repaired)
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := item.SetStateWithReceipt(ctx, tx, fixer, StateResolvedElsewhere, l.cfg.Now(), item.MoveReceipt{
						Reason:      "fixed on main",
						By:          "operator",
						ResolvesVia: "commit:" + repaired[:12],
					})
					return err
				})
			},
		},
		{
			name: "trunk-green-with-retirement",
			release: func(t *testing.T, f refusalLoopFixture, l *Loop, fixer string) {
				repaired := ownerCommit(t, f.root, "repair.txt")
				runGit(t, f.root, "update-ref", GreenRef, repaired)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, steps, reqID, fixer, firstCand := acquittedItemWorktreeFixture(t, true)
			tc.release(t, f, l, fixer)

			steps.mu.Lock()
			steps.gateFn = func(c Candidate) (GateOutcome, error) {
				return GateOutcome{Outcome: GatePassed}, nil
			}
			steps.mu.Unlock()

			result := &LoopResult{}
			if _, err := l.pass(ctx, result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)

			if len(steps.runIDs) != 1 {
				t.Fatalf("worker runs = %v, want 1 (no fresh -a2-n1 worker run)", steps.runIDs)
			}
			if len(steps.gateCalls) != 2 {
				t.Fatalf("gate calls = %d, want 2", len(steps.gateCalls))
			}
			if steps.gateCalls[1].RunID != firstCand.RunID {
				t.Fatalf("re-gated run = %s, want same run %s", steps.gateCalls[1].RunID, firstCand.RunID)
			}
			if got := fixerState(t, f, reqID); got != StateLanded {
				t.Fatalf("released item state = %s, want %s", got, StateLanded)
			}
		})
	}
}

func TestItemWorktreeReleaseTrunkAcquittalsSkipsLandedBlockerAndPreRebasedPin(t *testing.T) {
	ctx := context.Background()

	t.Run("landed blocker already released in item worktree", func(t *testing.T) {
		f, l, _, reqID, fixer, firstCand := acquittedItemWorktreeFixture(t, false)
		repaired := ownerCommit(t, f.root, "repair.txt")
		runGit(t, f.root, "update-ref", GreenRef, repaired)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, fixer); err != nil {
				return err
			}
			return recordFixtureLanding(tx, fixer, "fixer-run-1", repaired, 1)
		})
		if err := l.releaseTrunkAcquittals(ctx); err != nil {
			t.Fatalf("first releaseTrunkAcquittals: %v", err)
		}
		if got := fixerState(t, f, reqID); got != StateInQueue {
			t.Fatalf("after first release: state = %s, want %s", got, StateInQueue)
		}

		// Simulate preRebaseRepairedTrunk moving the item worktree HEAD before candidatePreparedKind is written.
		ownerCommit(t, firstCand.Worktree, "rebased.txt")
		if err := l.releaseTrunkAcquittals(ctx); err != nil {
			t.Fatalf("second releaseTrunkAcquittals: %v", err)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			works, err := readPending(r)
			if err != nil {
				return err
			}
			w := works[reqID]
			if w == nil || w.Done {
				t.Fatalf("pending work after second release = %+v, want kept (!Done)", w)
			}
			return nil
		})
	})

	t.Run("pre-rebased candidate with pre-rebase run pin", func(t *testing.T) {
		f, l, _, reqID, _, firstCand := acquittedItemWorktreeFixture(t, false)
		origHead := firstCand.HeadSHA
		rebasedHead := ownerCommit(t, firstCand.Worktree, "rebased.txt")
		// preRebaseRepairedTrunk intentionally keeps refs/tillr/runs/<runID> at origHead
		// while recording candidatePreparedKind with HeadSHA=rebasedHead, RebasedFromHead=origHead.
		runGit(t, f.root, "update-ref", pinRef(firstCand.RunID), origHead)
		rebasedCand := firstCand
		rebasedCand.HeadSHA = rebasedHead
		rebasedCand.RebasedFromHead = origHead
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, candidatePreparedKind, firstCand.RunID, rebasedCand, l.cfg.Now().UTC())
		})

		repaired := ownerCommit(t, f.root, "repair.txt")
		runGit(t, f.root, "update-ref", GreenRef, repaired)
		if err := l.releaseTrunkAcquittals(ctx); err != nil {
			t.Fatalf("releaseTrunkAcquittals: %v", err)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			works, err := readPending(r)
			if err != nil {
				return err
			}
			w := works[reqID]
			if w == nil || w.Done {
				t.Fatalf("pending work after release = %+v, want kept (!Done)", w)
			}
			return nil
		})
	})
}

func TestTrunkBrokenHoldAutoClearsWhenLandedFixerCheckIsGreenAtTip(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(t *testing.T, dir, base, tip string, at time.Time)
	}{
		{
			name: "heavy-progress-green-at-tip",
			write: func(t *testing.T, dir, _, tip string, at time.Time) {
				t.Helper()
				raw, err := json.Marshal(heavyProgress{
					TipSHA: tip,
					Checks: map[string]HeavyCheck{
						"go-tool-unit": {CheckID: "go-tool-unit", Result: "pass"},
					},
					PassedAt: map[string]time.Time{
						"go-tool-unit": at,
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "heavy-progress.json"), raw, 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "heavy-json-check-green-while-other-check-red",
			write: func(t *testing.T, dir, base, tip string, _ time.Time) {
				t.Helper()
				raw, err := json.Marshal(HeavyRun{
					BaseSHA: base,
					TipSHA:  tip,
					Result:  "red",
					Checks: []HeavyCheck{
						{CheckID: "go-tool-unit", Result: "pass"},
						{CheckID: "unrelated-e2e", Result: "fail"},
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "heavy.json"), raw, 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "heavy-watermarks-check-green-at-tip",
			write: func(t *testing.T, dir, _, tip string, at time.Time) {
				t.Helper()
				raw, err := json.Marshal(heavy.CheckWatermarks{
					Version: heavy.CheckWatermarksVersion,
					Checks: map[string]heavy.CheckWatermark{
						"go-tool-unit": {
							CheckID:     "go-tool-unit",
							Status:      "green",
							GreenCommit: tip,
							ProvedAt:    at,
						},
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, heavy.CheckWatermarksFile), raw, 0o644); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			fixerID := TrunkFixerID("abcdef123456")
			f, l := passFixture(t, "item-held", fixerID)
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			runGit(t, f.root, "update-ref", GreenRef, base)
			runGit(t, f.root, "commit", "--allow-empty", "-qm", "fixer landed")
			repaired := runGit(t, f.root, "rev-parse", TrunkRef)

			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT OR REPLACE INTO item_criteria(item_id, criterion_id, text, state) VALUES(?, 'trunk-green', 'the full gate is green at abcdef123456 (red: go-tool-unit)', 'not-done')`, fixerID); err != nil {
					return err
				}
				// The wait exists before the fixer lands, as it does in production.
				if _, err := item.SetState(ctx, tx, "item-held", StateBlocked, l.cfg.Now(), item.WaitingOn{
					Waiter: "item:" + fixerID,
					Reason: RefusalTrunkAlreadyRed + ": go-tool-unit on " + base[:12],
				}); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, fixerID); err != nil {
					return err
				}
				return recordFixtureLanding(tx, fixerID, "fixture-run", repaired, 1)
			})

			assertHeld := func(wantState string, wantWaiting bool) {
				t.Helper()
				fixtureRead(t, f, func(r *store.Reader) error {
					var state string
					if err := r.QueryRow(`SELECT state FROM items WHERE item_id='item-held'`).Scan(&state); err != nil {
						return err
					}
					waiting, _, err := item.ReadWaitingOn(r, "item-held")
					if err != nil {
						return err
					}
					if state != wantState || (waiting != nil) != wantWaiting {
						t.Fatalf("item-held state=%s waiting=%+v; want %s waiting=%t", state, waiting, wantState, wantWaiting)
					}
					return nil
				})
			}

			// Before the fixer's check is green at tip (and with refs/tillr/green still at base),
			// the trunk-broken hold stays in place.
			if err := l.releaseTrunkAcquittals(ctx); err != nil {
				t.Fatalf("releaseTrunkAcquittals before tip proof: %v", err)
			}
			assertHeld(StateBlocked, true)

			// Once the fixer's check is green at tip, releaseTrunkAcquittals clears the stale
			// trunk-broken hold even though refs/tillr/green is still at base.
			dir, err := heavyDirectory(ctx, f.root)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			tc.write(t, dir, base, repaired, l.cfg.Now().UTC().Add(time.Minute))

			if err := l.releaseTrunkAcquittals(ctx); err != nil {
				t.Fatalf("releaseTrunkAcquittals after tip proof: %v", err)
			}
			assertHeld(StateInQueue, false)
		})
	}
}

// A dependent already blocked on item:<blocker> is released by the next acquittal pass once the
// blocker's item:<target> resolution fulfils: the target lands after the blocker resolved, so the
// blocker's own transition could not release the waiter.
func TestItemWaiterUnblocksWhenResolvedElsewhereChainLandsLater(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "held-item", "blocker-item", "target-item")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := item.SetState(ctx, tx, "held-item", StateBlocked, l.cfg.Now(), item.WaitingOn{
			Waiter: "item:blocker-item",
			Reason: "needs blocker",
		}); err != nil {
			return err
		}
		_, err := item.SetStateWithReceipt(ctx, tx, "blocker-item", StateResolvedElsewhere, l.cfg.Now(), item.MoveReceipt{
			Reason: "landed upstream", By: "tillr-drain/origin-reconcile", ResolvesVia: "item:target-item",
		})
		return err
	})
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id='held-item'`).Scan(&state); err != nil {
			return err
		}
		if state != StateBlocked {
			t.Fatalf("held-item before target lands: state=%q, want %q", state, StateBlocked)
		}
		return nil
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id='target-item'`, "landed")
		return err
	})
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatalf("releaseTrunkAcquittals: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id='held-item'`).Scan(&state); err != nil {
			return err
		}
		waiting, _, err := item.ReadWaitingOn(r, "held-item")
		if err != nil {
			return err
		}
		if state != StateInQueue || waiting != nil {
			t.Fatalf("held-item after target landed: state=%q waiting=%+v, want %q nil", state, waiting, StateInQueue)
		}
		return nil
	})
}

func TestReleaseTrunkAcquittalsRechecksLeafGoCheckScope(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)
	red := ownerCommit(t, f.root, "red.txt")
	const check = "go-test:tools/tillr-drain:./drain:TestRed"
	fixer, err := l.fileTrunkFixer(ctx, red, []string{check}, GateOutcome{SuspectPaths: []string{"tools/tillr-drain/drain/red_test.go"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, recorded, allowed string
		release                 bool
	}{
		{name: "disjoint recorded paths", recorded: "docs/guide.md, tools/tillr-item/item/item.go", allowed: `["."]`, release: true},
		{name: "intersecting recorded paths", recorded: "tools/tillr-drain/drain/red_test.go", allowed: `["docs/guide.md"]`},
		{name: "disjoint allowed paths", allowed: `["docs/"]`, release: true},
		{name: "ancestor fence", allowed: `["tools/"]`},
		{name: "unrestricted fence", allowed: `["."]`},
		{name: "unknown paths", allowed: `[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := fileFixtureRequestWith(t, f, tc.name+"\n", "build", item.SingleWorkerWorkflow, requestFence, false)
			reason := RefusalTrunkAlreadyRed + ": " + check
			if tc.recorded != "" {
				reason += " (fixer " + fixer + "; paths: " + tc.recorded + ")"
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`UPDATE items SET allowed_paths=? WHERE item_id=?`, tc.allowed, id); err != nil {
					return err
				}
				_, err := item.SetState(ctx, tx, id, StateBlocked, l.cfg.Now(), item.WaitingOn{Waiter: "item:" + fixer, Reason: reason})
				return err
			})
			if err := l.releaseTrunkAcquittals(ctx); err != nil {
				t.Fatal(err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var state string
				if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&state); err != nil {
					return err
				}
				wait, _, err := item.ReadWaitingOn(r, id)
				if err != nil {
					return err
				}
				if tc.release && (state != StateInQueue || wait != nil) || !tc.release && (state != StateBlocked || wait == nil || wait.Waiter != "item:"+fixer) {
					t.Fatalf("release=%v: state=%s, wait=%+v", tc.release, state, wait)
				}
				return nil
			})
		})
	}
}
