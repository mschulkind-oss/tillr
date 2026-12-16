package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// capClosingCommits puts a fixing commit on trunk and advances the base past it, so
// the already-on-trunk claim has an ancestor fix to verify.
func capClosingCommits(t *testing.T, f refusalLoopFixture) (fixSHA, baseSHA string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.root, "fix.txt"), []byte("fixed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", "fix.txt")
	runGit(t, f.root, "commit", "-qm", "fix: resolve reported failure")
	fixSHA = runGit(t, f.root, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(f.root, "later.txt"), []byte("later\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", "later.txt")
	runGit(t, f.root, "commit", "-qm", "chore: advance base past fix")
	baseSHA = runGit(t, f.root, "rev-parse", TrunkRef)
	return fixSHA, baseSHA
}

// capOccupancyForTest reads the live occupancy the way an ad-hoc cap check does.
func capOccupancyForTest(t *testing.T, f refusalLoopFixture, l *Loop) (byBackend, bySeat map[string]int, runs []string) {
	t.Helper()
	fixtureRead(t, f, func(r *store.Reader) error {
		works, designHistory, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		items, err := readItems(r)
		if err != nil {
			return err
		}
		snap, err := collectOccupancySnapshot(r, time.Now(), works, designHistory, expressByIDFromRows(items), l.cfg.ItemWorktrees, l.extraActiveRuns())
		if err != nil {
			return err
		}
		for id := range snap.Runs {
			runs = append(runs, id)
		}
		byBackend, bySeat = snap.ByBackend, snap.BySeat
		return nil
	})
	return byBackend, bySeat, runs
}

// capClosingOutcome is what one already-on-trunk closing check produced.
type capClosingOutcome struct {
	state  string
	claims int
	// claimByBackend, claimBySeat and claimRuns are the occupancy seen by the verify
	// run while it was live.
	claimByBackend map[string]int
	claimBySeat    map[string]int
	claimRuns      []string
}

// runCapClosingScenario drives an already-on-trunk obstacle through ActionSettle under
// the caps set by setCaps. The worker's obstacle names a fix already on trunk, so the
// closing check runs a verify run on the same backend and seat as the worker.
func runCapClosingScenario(t *testing.T, setCaps func(ctx context.Context, f refusalLoopFixture) error) capClosingOutcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()

	f, l, _ := workflowLoopFixture(t, "")
	l.cfg.Policy.Seats["design"] = "fixture"
	l.cfg.Policy.Seats["verify"] = "fixture"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	fixSHA, baseSHA := capClosingCommits(t, f)
	if err := setCaps(ctx, f); err != nil {
		t.Fatal(err)
	}

	id := fileFixtureRequestWith(t, f, "Fix TestOperatorStopBackoff failure seen in unrelated gate\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	reportBody := "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: The reported failure is already fixed and deterministically tested on the base commit (" + shortSHA(baseSHA) + "); commit " + shortSHA(fixSHA) + " already fixes it and TestOperatorStopBackoff passes on the base.\nRESULT: blocked\n"
	var out capClosingOutcome
	steps := &obstacleRequestSteps{
		t: t, f: f,
		report: func(req run.Request) (string, *landingOffer) {
			if strings.HasPrefix(req.RunID, "claim-") {
				out.claimByBackend, out.claimBySeat, out.claimRuns = capOccupancyForTest(t, f, l)
				writeClaimVerdict(t, f, req, baseSHA, "")
				return "RESULT: done\n", nil
			}
			return wrapExtractedReport(req.RunID, reportBody), nil
		},
	}
	l.cfg.Steps = steps

	result := &LoopResult{}
	for i := 0; i < 4 && len(steps.runs) == 0; i++ {
		if _, err := l.pass(ctx, result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	for _, runID := range steps.runs {
		if strings.HasPrefix(runID, "claim-") {
			out.claims++
		}
	}

	r, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT state FROM items WHERE item_id = ?`, id).Scan(&out.state)
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestBackendCapClosingCheckAlreadyOnTrunkSameBackendCapOne runs the closing check on
// the worker's own backend with backend_caps[fixture]=1. It must finish: the verify run
// is admitted and is the only fixture occupant while it is live.
func TestBackendCapClosingCheckAlreadyOnTrunkSameBackendCapOne(t *testing.T) {
	got := runCapClosingScenario(t, func(ctx context.Context, f refusalLoopFixture) error {
		_, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.BackendCaps, map[string]any{"fixture": 1}, "owner", time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC), false)
		return err
	})
	if got.claims != 1 {
		t.Fatalf("closing-check runs = %d, want 1", got.claims)
	}
	if got.state != StateResolvedElsewhere {
		t.Fatalf("item state = %q, want %q", got.state, StateResolvedElsewhere)
	}
	if got.claimByBackend["fixture"] != 1 {
		t.Fatalf("fixture occupancy while verify live = %d runs %v, want 1", got.claimByBackend["fixture"], got.claimRuns)
	}
}

// TestBackendCapClosingCheckAlreadyOnTrunkCountsVerifyOnce uses backend_caps[fixture]=2.
// While the verify run is live it holds exactly one fixture slot and no other run is
// counted against the backend.
func TestBackendCapClosingCheckAlreadyOnTrunkCountsVerifyOnce(t *testing.T) {
	got := runCapClosingScenario(t, func(ctx context.Context, f refusalLoopFixture) error {
		_, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.BackendCaps, map[string]any{"fixture": 2}, "owner", time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC), false)
		return err
	})
	if got.claims != 1 {
		t.Fatalf("closing-check runs = %d, want 1", got.claims)
	}
	if got.state != StateResolvedElsewhere {
		t.Fatalf("item state = %q, want %q", got.state, StateResolvedElsewhere)
	}
	if got.claimByBackend["fixture"] != 1 {
		t.Fatalf("fixture occupancy while verify live = %d, want 1", got.claimByBackend["fixture"])
	}
	if len(got.claimRuns) != 1 || !strings.HasPrefix(got.claimRuns[0], "claim-") {
		t.Fatalf("occupied runs while verify live = %v, want only the claim- verify run", got.claimRuns)
	}
}

// TestSeatCapClosingCheckAlreadyOnTrunkVerifySeatOne holds the verify seat to one slot.
// The verify run takes the only verify slot and the check completes.
func TestSeatCapClosingCheckAlreadyOnTrunkVerifySeatOne(t *testing.T) {
	got := runCapClosingScenario(t, func(ctx context.Context, f refusalLoopFixture) error {
		_, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.SeatCaps, map[string]any{"verify": 1}, "owner", time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC), false)
		return err
	})
	if got.claims != 1 {
		t.Fatalf("closing-check runs = %d, want 1", got.claims)
	}
	if got.state != StateResolvedElsewhere {
		t.Fatalf("item state = %q, want %q", got.state, StateResolvedElsewhere)
	}
	if got.claimBySeat["verify"] != 1 {
		t.Fatalf("verify occupancy while verify live = %d, want 1", got.claimBySeat["verify"])
	}
}

// TestCapAdHocSlotReplacesExitedParent checks the slot swap directly: a child slot
// that names its exited parent takes the parent's backend and seat slot, and a child
// without that name is refused at the same caps.
func TestCapAdHocSlotReplacesExitedParent(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.BackendCaps, map[string]any{"fixture": 1}, "owner", time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC), false); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.SeatCaps, map[string]any{"verify": 1}, "owner", time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC), false); err != nil {
		t.Fatal(err)
	}
	okParent, _, err := l.tryAcquireAdHocCapSlot(ctx, "parent-run", "lane-parent", "item-parent", "fixture", "verify", "other", "")
	if err != nil || !okParent {
		t.Fatalf("parent slot = (%v, %v), want (true, nil)", okParent, err)
	}

	okRefused, hold, err := l.tryAcquireAdHocCapSlot(ctx, "child-run", "lane-child", "item-parent", "fixture", "verify", "other", "")
	if err != nil || okRefused || hold == "" {
		t.Fatalf("child without replacement = (%v, %q, %v), want refused by cap", okRefused, hold, err)
	}

	okChild, hold, err := l.tryAcquireAdHocCapSlot(ctx, "child-run", "lane-child", "item-parent", "fixture", "verify", "other", "parent-run")
	if err != nil || !okChild {
		t.Fatalf("child replacing parent = (%v, %q, %v), want (true, nil)", okChild, hold, err)
	}
	byBackend, bySeat, runs := capOccupancyForTest(t, f, l)
	if byBackend["fixture"] != 1 || bySeat["verify"] != 1 {
		t.Fatalf("occupancy with child replacing parent = backend %v seat %v, want fixture=1 verify=1", byBackend, bySeat)
	}
	if len(runs) != 1 || runs[0] != "child-run" {
		t.Fatalf("occupied runs = %v, want only child-run", runs)
	}
	l.releaseAdHocCapSlot("child-run")
}

// TestSplitClosingRunWaitsForFullCap starts a split-closing run while its backend is at
// its cap. The run launches only after the held slot is released, and then finishes
// and frees its own slot.
func TestSplitClosingRunWaitsForFullCap(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	f, l, _ := workflowLoopFixture(t, "")
	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.BackendCaps, map[string]any{"fixture": 1}, "owner", time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC), false); err != nil {
		t.Fatal(err)
	}
	var launched atomic.Int32
	steps := &obstacleRequestSteps{
		t: t, f: f,
		report: func(req run.Request) (string, *landingOffer) {
			launched.Add(1)
			return "RESULT: done\n", nil
		},
	}
	l.cfg.Steps = steps
	waiting := make(chan struct{}, 1)
	l.scale.onAdHocCapWait = func(runID string) {
		if runID != "split-close-1" {
			return
		}
		select {
		case waiting <- struct{}{}:
		default:
		}
	}

	okHold, _, err := l.tryAcquireAdHocCapSlot(ctx, "hold-split", "lane-hold", "item-alpha", "fixture", "build", "other", "")
	if err != nil || !okHold {
		t.Fatalf("hold slot = (%v, %v), want (true, nil)", okHold, err)
	}
	req := run.Request{RunID: "split-close-1", LaneID: "lane-split", ItemID: "item-alpha", Backend: "fixture", Seat: "verify"}
	if err := l.startSplitClosingRun(ctx, req); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatalf("split run never reached the cap wait: %v", ctx.Err())
	}
	if res, state, err := l.checkSplitClosingRun(ctx, req.RunID); err != nil || state != splitclosing.RunStateRunning {
		t.Fatalf("split run under full cap = (%+v, %v, %v), want running", res, state, err)
	}
	if n := launched.Load(); n != 0 {
		t.Fatalf("split run launched under full cap: %d runs", n)
	}

	l.releaseAdHocCapSlot("hold-split")
	var res splitclosing.RunResult
	for {
		var state splitclosing.RunState
		res, state, err = l.checkSplitClosingRun(ctx, req.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if state == splitclosing.RunStateFinished {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("split run did not finish after cap release: %v", ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	if res.Err != nil {
		t.Fatalf("split run error = %v, want nil", res.Err)
	}
	if n := launched.Load(); n != 1 {
		t.Fatalf("split runs launched after release = %d, want 1", n)
	}
	if byBackend, _, runs := capOccupancyForTest(t, f, l); byBackend["fixture"] != 0 || len(runs) != 0 {
		t.Fatalf("occupancy after split run finished = %v runs %v, want empty", byBackend, runs)
	}
}
