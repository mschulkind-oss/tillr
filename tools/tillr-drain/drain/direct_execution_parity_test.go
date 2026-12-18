package drain

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/trunkproof"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestFilingReadSkipsAlreadyScopedItemsAndScoutsUnscoped verifies Operating Ruling 3.7:
// already-scoped filed requests (naming concrete repo file/symbol targets, linking a
// design/spec doc, or carrying an explicit scope/plan) skip the pre-worker filing-read
// scout pass and dispatch straight to build, while vague/unscoped items still scout.
func TestFilingReadSkipsAlreadyScopedItemsAndScoutsUnscoped(t *testing.T) {
	t.Run("unit table for filingReadAlreadyScoped", func(t *testing.T) {
		cases := []struct {
			name  string
			row   itemRow
			words string
			want  bool
		}{
			{
				name:  "concrete go file path in words",
				words: "Fix nil dereference in tools/tillr-drain/drain/split.go.\n",
				want:  true,
			},
			{
				name:  "concrete ts file path in words",
				words: "Update handler in web/src/app.ts to handle retries.\n",
				want:  true,
			},
			{
				name:  "concrete docs file path in words",
				words: "Clarify section in docs/notes.md.\n",
				want:  true,
			},
			{
				name:  "linked design doc in words",
				words: "Implement slice 1 from docs/design/proportionate-ceremony-and-drain-velocity.md.\n",
				want:  true,
			},
			{
				name:  "DesignDoc field set on item",
				row:   itemRow{DesignDoc: "docs/design/foo.md"},
				words: "Implement the settled contract.\n",
				want:  true,
			},
			{
				name:  "BodyRef field set on item",
				row:   itemRow{BodyRef: "docs/plans/foo.md#task-1"},
				words: "Implement task 1.\n",
				want:  true,
			},
			{
				name:  "explicit plan section in words",
				words: "Tighten queue behavior.\n\n## Plan\n1. Skip scout when scoped.\n",
				want:  true,
			},
			{
				name:  "explicit scope marker in words",
				words: "- **Scope:** update the retry path.\n",
				want:  true,
			},
			{
				name:  "concrete symbol target in backticks",
				words: "Adjust `(*Loop).verifyStep` to cancel stale gates.\n",
				want:  true,
			},
			{
				name:  "concrete file in allowed_paths",
				row:   itemRow{Allowed: []string{"tools/tillr-drain/drain/split.go"}},
				words: "Clean up helper.\n",
				want:  true,
			},
			{
				name:  "directory-only allowed_paths with vague words still scouts",
				row:   itemRow{Allowed: []string{"tools/tillr-drain/"}},
				words: "Improve error handling across the queue.\n",
				want:  false,
			},
			{
				name:  "URL in vague words does not count as repo file path",
				words: "Investigate issue from https://example.com/reports/failure.html and improve retries.\n",
				want:  false,
			},
			{
				name:  "vague unscoped request still scouts",
				words: "Make the drain faster and cleaner.\n",
				want:  false,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := filingReadAlreadyScoped(tc.row, tc.words); got != tc.want {
					t.Fatalf("filingReadAlreadyScoped(%+v, %q) = %v, want %v", tc.row, tc.words, got, tc.want)
				}
			})
		}
	})

	t.Run("already-scoped filed requests dispatch straight to build", func(t *testing.T) {
		scopedWords := []struct {
			name  string
			words string
		}{
			{"repo file path", "Update tools/tillr-drain/drain/split.go to skip redundant scout.\n"},
			{"ts file path", "Fix formatting in ui/src/status.ts.\n"},
			{"design doc link", "Implement Operating Ruling 3.7 per docs/design/proportionate-ceremony-and-drain-velocity.md.\n"},
			{"explicit scope heading", "Tighten gate cancellation.\n\n## Scope\nCancel stale-base gates on trunk advance.\n"},
		}
		for _, tc := range scopedWords {
			t.Run(tc.name, func(t *testing.T) {
				f, l := generatedFixture(t)
				l.cfg.Policy.Seats["scout"] = "fixture"
				id := fileFixtureRequestWith(t, f, tc.words, "build", item.SingleWorkerWorkflow, []string{"tools/"}, false)
				d := planFor(t, l, id)
				if d.Action != ActionDispatch || d.Seat != "build" || d.FilingRead || d.Reason == ReasonFilingRead {
					t.Fatalf("already-scoped item (%s) must skip filing-read and dispatch build directly, got %+v", tc.name, d)
				}
			})
		}
	})

	t.Run("vague unscoped filed request still runs filing-read on scout", func(t *testing.T) {
		f, l := generatedFixture(t)
		installWorkflowDefinition(t, f)
		l.cfg.Policy.Seats["scout"] = "fixture"
		id := fileFixtureRequestWith(t, f, "Improve error handling across the queue.\n", "build", item.SingleWorkerWorkflow, []string{"tools/"}, false)
		d := planFor(t, l, id)
		if d.Action != ActionDispatch || d.Seat != item.SeatScout || !d.FilingRead || d.Reason != ReasonFilingRead {
			t.Fatalf("unscoped item must still dispatch filing-read on scout, got %+v", d)
		}
	})
}

// TestToolingDefectAutoReleasesWhenTrunkAdvances verifies Operating Ruling 3.7:
// when an item is blocked behind a tooling-defect (waiting_on item:defect-*), it stays
// held while trunk HEAD remains at the recorded SHA, and automatically unblocks back
// to in-queue (clearing waiting_on and its after edge) as soon as trunk HEAD advances
// past the SHA where the tooling defect was recorded.
func TestToolingDefectAutoReleasesWhenTrunkAdvances(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)
	l.cfg.Steps = &obstacleRequestSteps{t: t, f: f}

	waiting := fileFixtureRequestWith(t, f, "Update tools/tillr-drain/drain/trunk_release.go cleanly.\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	defect, err := l.fileDefectItem(ctx, waiting, Obstacle{
		Kind: ObstacleTooling,
		Fields: map[string]string{
			"COMMAND":  "go test ./drain",
			"EVIDENCE": "broken test binary on base",
			"PATHS":    "tools/tillr-drain/drain/trunk_release.go",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.holdBehindDefect(ctx, Candidate{ItemID: waiting, LaneID: "lane-1", RunID: "run-1", BaseSHA: base}, defect, "go test ./drain"); err != nil {
		t.Fatal(err)
	}

	// While trunk is still at the recorded SHA and defect is open, waiting remains blocked.
	if err := l.releaseTrunkAcquittals(ctx); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, waiting).Scan(&state); err != nil {
			return err
		}
		if state != StateBlocked {
			t.Fatalf("while trunk unchanged at %s, state = %q, want %q", shortSHA(base), state, StateBlocked)
		}
		return nil
	})

	// Advance trunk HEAD past the recorded SHA while defect-* is still open (in-queue).
	ownerCommit(t, f.root, "trunk-fix.txt")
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
			t.Fatalf("after trunk advanced past recorded defect SHA, state=%q waiting_on=%+v; want %q and nil", state, w, StateInQueue)
		}
		var edgeCount int
		if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id=? AND blocked_by=?`, waiting, defect).Scan(&edgeCount); err != nil {
			return err
		}
		if edgeCount != 0 {
			t.Fatalf("stale defect edge count = %d, want 0", edgeCount)
		}
		return nil
	})

	// Released item is immediately dispatchable on build when a lane is available.
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	if d := planFor(t, l, waiting); d.Action != ActionDispatch || d.Seat != "build" {
		t.Fatalf("released item plan = %+v, want build dispatch", d)
	}
}

// TestStaleBaseGateSupervisorCanceledWhenTrunkFixesBrokenBase verifies Operating Ruling 3.7:
// when trunk advances past a known-broken base SHA, in-flight gate supervisors running
// against that superseded broken base are immediately canceled (and rebased onto the
// repaired tip for re-gate) instead of burning gate slots and triggering base-replay
// acquittals, while healthy-base gates and trunk-fixer gates are left untouched.
func TestStaleBaseGateSupervisorCanceledWhenTrunkFixesBrokenBase(t *testing.T) {
	ctx := context.Background()

	t.Run("checkActiveGatesOnTrunkMove cancels only broken-base non-fixer gates", func(t *testing.T) {
		f, l := passFixture(t, "item-broken-base", "item-healthy-base")
		healthyBase := runGit(t, f.root, "rev-parse", TrunkRef)

		// Commit a broken trunk tip and record it as failed in trunk_proofs (store-backed).
		brokenBase := ownerCommit(t, f.root, "broken-base.txt")
		l.recordTrunkProofState(ctx, brokenBase, trunkproof.StateFailed)
		// Clear in-memory cache to verify store-backed lookup also works across restarts.
		l.clearBrokenBase(brokenBase)

		// Build non-conflicting candidates on brokenBase, healthyBase, and a fixer on brokenBase.
		mkCand := func(itemID, baseSHA, file string) Candidate {
			wt := filepath.Join(t.TempDir(), itemID)
			runGit(t, f.root, "worktree", "add", "--detach", wt, baseSHA)
			t.Cleanup(func() { runGit(t, f.root, "worktree", "remove", "--force", wt) })
			if err := os.WriteFile(filepath.Join(wt, file), []byte(itemID+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			runGit(t, wt, "add", file)
			runGit(t, wt, "commit", "-qm", itemID)
			head := runGit(t, wt, "rev-parse", "HEAD")
			return Candidate{ItemID: itemID, RunID: "run-" + itemID, BaseSHA: baseSHA, HeadSHA: head, Worktree: wt}
		}

		candBroken := mkCand("item-broken-base", brokenBase, "b.txt")
		candHealthy := mkCand("item-healthy-base", healthyBase, "h.txt")
		candFixer := mkCand(TrunkFixerID(brokenBase), brokenBase, "f.txt")

		ctxBroken, cancelBroken := context.WithCancel(ctx)
		defer cancelBroken()
		gBroken, conflicts, _, err := l.prepareActiveGate(ctxBroken, candBroken, cancelBroken)
		if err != nil || len(conflicts) > 0 || gBroken == nil {
			t.Fatalf("prepareActiveGate broken: g=%v conflicts=%v err=%v", gBroken, conflicts, err)
		}
		defer l.unregisterActiveGate(gBroken)

		ctxHealthy, cancelHealthy := context.WithCancel(ctx)
		defer cancelHealthy()
		gHealthy, conflicts, _, err := l.prepareActiveGate(ctxHealthy, candHealthy, cancelHealthy)
		if err != nil || len(conflicts) > 0 || gHealthy == nil {
			t.Fatalf("prepareActiveGate healthy: g=%v conflicts=%v err=%v", gHealthy, conflicts, err)
		}
		defer l.unregisterActiveGate(gHealthy)

		ctxFixer, cancelFixer := context.WithCancel(ctx)
		defer cancelFixer()
		gFixer, conflicts, _, err := l.prepareActiveGate(ctxFixer, candFixer, cancelFixer)
		if err != nil || len(conflicts) > 0 || gFixer == nil {
			t.Fatalf("prepareActiveGate fixer: g=%v conflicts=%v err=%v", gFixer, conflicts, err)
		}
		defer l.unregisterActiveGate(gFixer)

		// Advance trunk with a disjoint fix commit.
		fixedTip := ownerCommit(t, f.root, "fix-trunk.txt")
		l.checkActiveGatesOnTrunkMove(ctx, fixedTip)

		if ctxBroken.Err() == nil || gBroken.staleBase() != fixedTip || gBroken.hasConflict() {
			t.Fatalf("broken-base gate should be canceled with staleBase=%s, got ctxErr=%v staleBase=%q conflict=%v",
				shortSHA(fixedTip), ctxBroken.Err(), gBroken.staleBase(), gBroken.hasConflict())
		}
		if ctxHealthy.Err() != nil || gHealthy.staleBase() != "" {
			t.Fatalf("healthy-base gate must not be canceled, got ctxErr=%v staleBase=%q", ctxHealthy.Err(), gHealthy.staleBase())
		}
		if ctxFixer.Err() != nil || gFixer.staleBase() != "" {
			t.Fatalf("trunk-fixer gate must not be canceled by stale-base check, got ctxErr=%v staleBase=%q", ctxFixer.Err(), gFixer.staleBase())
		}
	})

	t.Run("verifyStep cancels in-flight stale-base gate and rebases onto repaired tip without base-replay", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		brokenBase := runGit(t, f.root, "rev-parse", TrunkRef)
		l.recordTrunkProofState(ctx, brokenBase, trunkproof.StateFailed)

		lane := "lane-1"
		wt := filepath.Join(f.laneRoot, lane, WorktreeDir)
		runGit(t, wt, "checkout", "--detach", brokenBase)
		if err := os.WriteFile(filepath.Join(f.laneRoot, lane, BaseSHAFile), []byte(brokenBase+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wt, "feature.txt"), []byte("hello\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, wt, "add", "feature.txt")
		runGit(t, wt, "commit", "-qm", "feature on broken base")
		head := runGit(t, wt, "rev-parse", "HEAD")

		var (
			mu         sync.Mutex
			gateBases  []string
			entered    = make(chan string, 2)
			replayRuns int
		)
		l.cfg.Steps = &staleBaseGateTestSteps{
			onGate: func(gateCtx context.Context, c Candidate) (GateOutcome, error) {
				mu.Lock()
				gateBases = append(gateBases, c.BaseSHA)
				call := len(gateBases)
				mu.Unlock()
				entered <- c.BaseSHA
				if call == 1 {
					<-gateCtx.Done()
					return GateOutcome{}, gateCtx.Err()
				}
				return GateOutcome{Outcome: GatePassed}, nil
			},
			onReplay: func() {
				mu.Lock()
				replayRuns++
				mu.Unlock()
			},
		}

		cand := Candidate{
			ItemID: "item-a", LaneID: lane, RunID: "run-item-a-a1",
			BaseSHA: brokenBase, HeadSHA: head, Worktree: wt,
		}
		runDir := RunDir(f.root, cand.RunID)
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(runDir, BaseSHAFile), brokenBase+"\n")
		writeForkFile(t, filepath.Join(runDir, ItemBaseSHAFile), brokenBase+"\n")
		writeForkFile(t, filepath.Join(runDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, dispatchStartedKind, cand.RunID, pendingWork{
				Decision: Decision{
					ItemID: cand.ItemID, LaneID: lane,
					RunRequest: &run.Request{RunID: cand.RunID, ItemID: cand.ItemID, LaneID: lane, Attempt: 1},
				},
				BaseSHA: brokenBase,
			}, l.cfg.Now())
		})
		doneCh := make(chan error, 1)
		go func() {
			_, _, err := l.verifyStep(ctx, &cand, &LoopResult{}, &PassTiming{}, true)
			doneCh <- err
		}()

		// Wait for the first gate on brokenBase to start, then advance trunk past brokenBase.
		select {
		case gotBase := <-entered:
			if gotBase != brokenBase {
				t.Fatalf("first gate BaseSHA = %s, want %s", shortSHA(gotBase), shortSHA(brokenBase))
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for first gate to start")
		}

		fixedTip := ownerCommit(t, f.root, "trunk-repaired.txt")
		l.checkActiveGatesOnTrunkMove(ctx, fixedTip)

		select {
		case err := <-doneCh:
			if err != nil {
				t.Fatalf("verifyStep returned error: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("timed out waiting for verifyStep to re-gate on repaired tip")
		}

		mu.Lock()
		gotBases := append([]string(nil), gateBases...)
		gotReplays := replayRuns
		mu.Unlock()
		if len(gotBases) != 2 || gotBases[0] != brokenBase || gotBases[1] != fixedTip {
			t.Fatalf("gate bases = %v, want [%s, %s]", gotBases, shortSHA(brokenBase), shortSHA(fixedTip))
		}
		if gotReplays != 0 {
			t.Fatalf("base-replay count = %d, want 0", gotReplays)
		}
		if cand.BaseSHA != fixedTip {
			t.Fatalf("final candidate BaseSHA = %s, want %s", shortSHA(cand.BaseSHA), shortSHA(fixedTip))
		}
	})
}

type staleBaseGateTestSteps struct {
	stubSteps
	onGate   func(context.Context, Candidate) (GateOutcome, error)
	onReplay func()
}

func (s *staleBaseGateTestSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	return s.onGate(ctx, c)
}

func (s *staleBaseGateTestSteps) Replay(context.Context, Candidate, string, []string) (ReplayOutcome, error) {
	if s.onReplay != nil {
		s.onReplay()
	}
	return ReplayOutcome{Known: true}, nil
}
