package drain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr/store"
)

func TestHeavyFirstRedChecksActualParentOfWatchCandidate(t *testing.T) {
	ctx := context.Background()
	h := newRevertHarness(t, func(ctx context.Context, dir, only string) ([]HeavyCheck, error) {
		checks, err := fileRed("a")(ctx, dir, only)
		checks[0].Reads = []string{"b"} // The actual failing input was omitted.
		return checks, err
	})
	culprit := h.land("item-cause", "a", "broken\n")
	tip := h.land("item-later", "b", "unrelated\n")
	r := heavyFixture(t, h.root, h.steps.judge)
	check := HeavyCheck{CheckID: "unit", Result: "fail", Reads: []string{"b"}}
	red, fault, reason, err := r.FindFirstRed(ctx, HeavyRun{BaseSHA: h.base, TipSHA: tip}, check)
	if err != nil || fault || red != culprit {
		t.Fatalf("FindFirstRed = (%q, fault=%t, reason=%q, err=%v), want %s", red, fault, reason, err, culprit)
	}
	replay := func(ctx context.Context, sha, id string) (bool, error) {
		return r.Replay(ctx, sha, id, "revert")
	}
	out, err := h.loop.revertLanding(ctx, tip, red, []HeavyCheck{check}, replay)
	if err != nil || out.Reverted == "" {
		t.Fatalf("revertLanding = (%+v, %v), want reverted", out, err)
	}
	if events := h.reverts(); len(events) != 1 || events[0].Landing != culprit || events[0].Result != "reverted" {
		t.Fatalf("wanted only the actual green-to-red landing reverted, got %+v\n%s", events, h.report)
	}
}

func TestHeavyAttributionReuseNeedsSameFailureAndFirstParentRange(t *testing.T) {
	ctx := context.Background()
	h := newRevertHarness(t, fileRed("a"))
	culprit := h.land("item-cause", "a", "broken\n")
	tip := h.land("item-later", "b", "unrelated\n")
	r := heavyFixture(t, h.root, fileRed("a"))
	r.Now = time.Now
	dir, err := heavyDirectory(ctx, h.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	var progress strings.Builder
	r.Progress = func(line string) { progress.WriteString(line) }
	run := HeavyRun{BaseSHA: h.base, TipSHA: tip}
	check := HeavyCheck{CheckID: "unit", Result: "fail", Reads: []string{"a", "b"}, Detail: "first failure"}
	find := func(reuse bool) {
		t.Helper()
		progress.Reset()
		red, fault, _, err := r.FindFirstRed(ctx, run, check)
		if err != nil || fault || red != culprit || strings.Contains(progress.String(), "reused first red commit") != reuse {
			t.Fatalf("want first red %s, reuse=%t; got %s fault=%t err=%v\n%s", culprit, reuse, red, fault, err, &progress)
		}
	}
	find(false)
	run.TipSHA = h.land("item-descendant", "c", "unrelated again\n")
	find(true)
	check.Detail = "different failure"
	find(false)
	find(true)
	check.Detail = ""
	check.LogRef = filepath.Join(scratchUnderDurable(t), "failure.log")
	if err := os.WriteFile(check.LogRef, []byte("first diagnostic\n"), 0600); err != nil {
		t.Fatal(err)
	}
	find(false)
	find(true)
	if err := os.WriteFile(check.LogRef, []byte("different diagnostic\n"), 0600); err != nil {
		t.Fatal(err)
	}
	find(false)
	records := readHeavyAttributions(dir)
	prior := records[check.CheckID]
	prior.FirstRed = run.BaseSHA // An ancestor, but not a change in the range.
	records[check.CheckID] = prior
	if err := publishHeavyJSON(dir, heavyAttributionsFile, records); err != nil {
		t.Fatal(err)
	}
	find(false)
}

// The fast gate happens to include the same failing check, as in the incident.
// A fast-gate refusal must not prevent the focused inverse from refuting the blame.
type sameCheckGate struct{ *revertSteps }

func (s sameCheckGate) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	if _, err := os.Stat(filepath.Join(c.Worktree, "a")); err == nil {
		return GateOutcome{Outcome: GateFailed, FailingChecks: []string{"unit"}}, nil
	}
	return s.revertSteps.Gate(ctx, c)
}

func TestHeavyStillRedRevertDiscardsAttributionAndSearchesAgain(t *testing.T) {
	ctx := context.Background()
	h := newRevertHarness(t, fileRed("a"))
	h.loop.cfg.Steps = sameCheckGate{h.steps}
	culprit := h.land("item-cause", "a", "broken\n")
	tip := h.land("item-later", "b", "unrelated\n")
	// Simulate a stale focused verdict that makes the unrelated landing
	// appear to have a green parent. Its inverse disproves that story.
	dir, err := heavyDirectory(ctx, h.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := saveHeavyReplay(dir, culprit, "unit", false); err != nil {
		t.Fatal(err)
	}
	r := heavyFixture(t, h.root, h.steps.judge)
	check := HeavyCheck{CheckID: "unit", Result: "fail", Reads: []string{"a", "b"}}
	first, fault, reason, err := r.FindFirstRed(ctx, HeavyRun{BaseSHA: h.base, TipSHA: tip}, check)
	if err != nil || fault || first != tip {
		t.Fatalf("stale FindFirstRed = (%q, fault=%t, reason=%q, err=%v), want %s", first, fault, reason, err, tip)
	}
	replay := func(ctx context.Context, sha, id string) (bool, error) {
		return r.Replay(ctx, sha, id, "revert")
	}
	out1, err := h.loop.revertLanding(ctx, tip, first, []HeavyCheck{check}, replay)
	if err != nil || !out1.StillRed {
		t.Fatalf("first revertLanding = (%+v, %v), want StillRed", out1, err)
	}
	// Discard the disproved attribution and search again without stale replays.
	second, fault, reason, err := r.SearchFirstRed(ctx, h.base, tip, check.Reads, func(sha, _ string) (bool, error) {
		red, _, err := r.OneLogged(ctx, sha, check.CheckID)
		return red, err
	})
	if err != nil || fault || second != culprit {
		t.Fatalf("fresh SearchFirstRed = (%q, fault=%t, reason=%q, err=%v), want %s", second, fault, reason, err, culprit)
	}
	out2, err := h.loop.revertLanding(ctx, tip, second, []HeavyCheck{check}, replay)
	if err != nil || out2.Reverted == "" {
		t.Fatalf("second revertLanding = (%+v, %v), want reverted", out2, err)
	}
	events := h.reverts()
	if len(events) != 2 || events[0].Landing != tip || !events[0].StillRed || events[1].Landing != culprit || events[1].Result != "reverted" {
		t.Fatalf("wanted disproved attribution then corrected revert; got %+v\n%s", events, h.report)
	}
	if f := h.fixers(); len(f) != 0 {
		t.Fatalf("corrected revert still filed fixers: %v", f)
	}
	if body := heavyGit(t, h.root, "ls-tree", "--name-only", TrunkRef); body != "b\nvalue" {
		t.Fatalf("wanted to keep unrelated file and remove failing input: %s", body)
	}
	if !strings.Contains(events[0].Reason, "the fast gate did not pass") || !strings.Contains(h.report.String(), "discarding attribution and searching again") {
		t.Fatalf("missing evidence that the fast gate did not hide a still-red revert: %+v\n%s", events, h.report)
	}
}

func TestReportHeavyRunAndSettleRecordGateTierOnFirstRedLanding(t *testing.T) {
	ctx := context.Background()
	h := newRevertHarness(t, fileRed("a"))
	checksDir := filepath.Join(h.root, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(checksDir, "fast-check.json"), `{"id":"fast-check","scope":"tree","tier":"fast"}`)
	writeForkFile(t, filepath.Join(checksDir, "unit.json"), `{"id":"unit","scope":"tree","tier":"heavy"}`)
	heavyGit(t, h.root, "add", "tools/gate/checks")
	heavyGit(t, h.root, "commit", "-qm", "chore: declare checks")
	h.base = heavyGit(t, h.root, "rev-parse", TrunkRef)
	heavyGit(t, h.root, "update-ref", GreenRef, h.base)

	culprit := h.land("item-cause", "a", "broken\n")
	dir, err := heavyDirectory(ctx, h.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	done := heavyrun.HeavyProofDone{
		Attempt: HeavyAttempt{
			HeavyOutcome: HeavyOutcome{
				Runs: []HeavyRun{{
					BaseSHA: h.base,
					TipSHA:  culprit,
					Result:  "red",
					Checks: []HeavyCheck{
						{CheckID: "fast-check", Result: "fail", FirstRedLanding: culprit, Detail: "fast_test.go:1: fail"},
						{CheckID: "unit", Result: "fail", FirstRedLanding: culprit, Detail: "unit_test.go:1: fail"},
					},
				}},
			},
			PendingTip: culprit,
		},
	}
	if err := h.loop.settleDetachedHeavyProof(ctx, dir, done); err != nil {
		t.Fatalf("settleDetachedHeavyProof: %v", err)
	}
	report := h.report.String()
	if !strings.Contains(report, "loop: heavy fast-check (tier fast) first red landing "+shortSHA(culprit)) {
		t.Fatalf("report missing fast tier on first red landing:\n%s", report)
	}
	if !strings.Contains(report, "loop: heavy unit (tier heavy) first red landing "+shortSHA(culprit)) {
		t.Fatalf("report missing heavy tier on first red landing:\n%s", report)
	}
	status, err := ReadHeavyStatus(ctx, h.root, h.path)
	if err != nil {
		t.Fatalf("ReadHeavyStatus: %v", err)
	}
	gotTiers := map[string]string{}
	for _, c := range status.FailingChecks {
		gotTiers[c.CheckID] = c.Tier
	}
	if gotTiers["fast-check"] != "fast" || gotTiers["unit"] != "heavy" {
		t.Fatalf("status failing check tiers = %+v, want fast-check=fast, unit=heavy", gotTiers)
	}
}

func TestFinishedRedVerdictProducesFixerOrRevertWhenLaterLandingArrives(t *testing.T) {
	ctx := context.Background()
	h := newRevertHarness(t, func(ctx context.Context, dir, only string) ([]HeavyCheck, error) {
		if _, err := os.Stat(filepath.Join(dir, "a")); err == nil {
			return []HeavyCheck{{CheckID: "unit", Result: "fail", Detail: "unit_test.go:1: a is broken", Reads: []string{"a"}}}, nil
		}
		return []HeavyCheck{{CheckID: "unit", Result: "pass", Reads: []string{"a"}}}, nil
	})
	culprit := h.land("item-cause", "a", "broken\n")
	// A later unrelated landing arrives before the finished red verdict for culprit is processed.
	later := h.land("item-later", "b", "unrelated\n")

	dir, err := heavyDirectory(ctx, h.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	redCheck := HeavyCheck{
		CheckID:         "unit",
		Result:          "fail",
		Detail:          "unit_test.go:1: a is broken",
		Reads:           []string{"a"},
		FirstRedLanding: culprit,
	}
	done := heavyrun.HeavyProofDone{
		Attempt: HeavyAttempt{
			HeavyOutcome: HeavyOutcome{
				Runs: []HeavyRun{{
					BaseSHA: h.base,
					TipSHA:  culprit,
					Result:  "red",
					Checks:  []HeavyCheck{redCheck},
				}},
			},
			PendingTip: culprit,
		},
		FixPlans: []heavyrun.HeavyFixPlan{{
			TipSHA:    culprit,
			Order:     []string{culprit},
			ByLanding: map[string][]HeavyCheck{culprit: {redCheck}},
		}},
	}
	if err := h.loop.settleDetachedHeavyProof(ctx, dir, done); err != nil {
		t.Fatalf("settleDetachedHeavyProof: %v", err)
	}
	fixers := h.fixers()
	if len(fixers) != 1 || fixers[0] != TrunkFixerID(culprit) {
		t.Fatalf("fixers = %v, want [%s] even after later landing %s", fixers, TrunkFixerID(culprit), shortSHA(later))
	}
	if !strings.Contains(h.report.String(), "loop: filed "+TrunkFixerID(culprit)) {
		t.Fatalf("expected filed fixer item logged, got:\n%s", h.report.String())
	}

	// Processing the same red verdict again creates no second fixer and logs why.
	h.report.Reset()
	if err := h.loop.fixHeavyChecks(ctx, culprit, []HeavyCheck{redCheck}); err != nil {
		t.Fatalf("second fixHeavyChecks: %v", err)
	}
	if !strings.Contains(h.report.String(), "no new fixer created") {
		t.Fatalf("expected reason no new fixer was created, got:\n%s", h.report.String())
	}

	// A finished red verdict also still produces a revert when a later unrelated landing arrived first.
	r := heavyFixture(t, h.root, h.steps.judge)
	replay := func(ctx context.Context, sha, id string) (bool, error) {
		return r.Replay(ctx, sha, id, "revert")
	}
	// Clear open fixer so revertLanding is not blocked by the fixer test above.
	if err := h.loop.resolveProvedFixers(ctx); err != nil {
		t.Fatal(err)
	}
	// Close the open fixer manually so revertLanding exercises the moved-trunk revert path.
	if s, err := store.Open(ctx, h.path, true); err == nil {
		_ = s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = ?`, TrunkFixerID(culprit))
			return err
		})
		s.Close()
	}
	out, err := h.loop.revertLanding(ctx, culprit, culprit, []HeavyCheck{redCheck}, replay)
	if err != nil || out.Reverted == "" {
		t.Fatalf("revertLanding with later landing = (%+v, %v), want reverted", out, err)
	}
	if body := heavyGit(t, h.root, "ls-tree", "--name-only", TrunkRef); strings.Contains(body, "a\n") || !strings.Contains(body, "b") {
		t.Fatalf("wanted culprit reverted while keeping later landing, got %q", body)
	}
}

func TestSettleDetachedHeavyProofWaitsForBusyLoopLock(t *testing.T) {
	ctx := context.Background()
	h := newRevertHarness(t, func(ctx context.Context, dir, only string) ([]HeavyCheck, error) {
		return []HeavyCheck{{CheckID: "unit", Result: "pass", Reads: []string{"a"}}}, nil
	})
	tip := h.land("item-good", "a", "good\n")
	dir, err := heavyDirectory(ctx, h.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	done := heavyrun.HeavyProofDone{
		Attempt: HeavyAttempt{
			HeavyOutcome: HeavyOutcome{
				Runs: []HeavyRun{{
					BaseSHA: h.base,
					TipSHA:  tip,
					Result:  "green",
					Checks:  []HeavyCheck{{CheckID: "unit", Result: "pass"}},
				}},
			},
			PendingTip: tip,
		},
	}

	hold, busy, err := acquireLoopLock(ctx, h.root)
	if err != nil || busy || hold == nil {
		t.Fatalf("acquireLoopLock = (%v, %v, %v), want lock acquired", hold, busy, err)
	}
	origAcquire := acquireLoopLock
	busyObserved := make(chan struct{})
	var signalled bool
	acquireLoopLock = func(c context.Context, root string) (*heavyrun.LoopLock, bool, error) {
		l, b, e := origAcquire(c, root)
		if b && !signalled {
			signalled = true
			close(busyObserved)
		}
		return l, b, e
	}
	t.Cleanup(func() { acquireLoopLock = origAcquire })

	settleErrCh := make(chan error, 1)
	go func() {
		settleErrCh <- h.loop.settleDetachedHeavyProof(ctx, dir, done)
	}()

	<-busyObserved
	hold.Close()

	if err := <-settleErrCh; err != nil {
		t.Fatalf("settleDetachedHeavyProof after lock release: %v", err)
	}
	green, err := heavyGreen(ctx, h.root)
	if err != nil {
		t.Fatalf("heavyGreen: %v", err)
	}
	if green != tip {
		t.Fatalf("refs/tillr/green = %q, want %q", green, tip)
	}

	// If context is cancelled while the loop lock is held, settlement returns the cancellation error
	// instead of silently succeeding without advancing refs/tillr/green.
	tip2 := h.land("item-good-2", "b", "good2\n")
	done.Attempt.Runs[0].TipSHA = tip2
	done.Attempt.PendingTip = tip2
	hold2, busy2, err := acquireLoopLock(ctx, h.root)
	if err != nil || busy2 || hold2 == nil {
		t.Fatalf("second acquireLoopLock = (%v, %v, %v), want lock acquired", hold2, busy2, err)
	}
	defer hold2.Close()

	cancelCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := h.loop.settleDetachedHeavyProof(cancelCtx, dir, done); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("settleDetachedHeavyProof on cancelled ctx while lock busy = %v, want context.DeadlineExceeded", err)
	}
}
