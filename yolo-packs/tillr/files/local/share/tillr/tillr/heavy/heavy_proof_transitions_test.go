package heavy

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/checkresult"
)

func TestHeavyProofStatemapTrunkProofLifecycle(t *testing.T) {
	ctx := context.Background()
	h := DefaultHandlers{}

	// Start proof when eligible.
	tr, err := Step(ctx, StateUnjudged, EventBeginProof, BeginProofInput{
		TipSHA:     "tip-1",
		BaseSHA:    "base-0",
		CadenceDue: true,
	}, h)
	if err != nil {
		t.Fatalf("begin_proof eligible: %v", err)
	}
	if tr.To != StateRunning {
		t.Fatalf("begin_proof To = %s, want %s", tr.To, StateRunning)
	}
	if out := tr.Output.(BeginProofOutput); !out.Proceed || out.Result != "running" {
		t.Fatalf("begin_proof output = %+v, want Proceed=true Result=running", out)
	}

	// Defer when lock is busy.
	tr, err = Step(ctx, StateUnjudged, EventBeginProof, BeginProofInput{
		TipSHA:     "tip-1",
		CadenceDue: true,
		LockBusy:   true,
	}, h)
	if err != nil {
		t.Fatalf("begin_proof busy: %v", err)
	}
	if tr.To != StateUnjudged {
		t.Fatalf("begin_proof busy To = %s, want %s", tr.To, StateUnjudged)
	}
	if out := tr.Output.(BeginProofOutput); out.Proceed {
		t.Fatalf("begin_proof busy Proceed = true, want false")
	}

	// Unconfirmed cleanup -> faulted.
	tr, err = Step(ctx, StateUnjudged, EventBeginProof, BeginProofInput{
		TipSHA:             "tip-1",
		CleanupUnconfirmed: true,
	}, h)
	if err != nil {
		t.Fatalf("begin_proof cleanup unconfirmed: %v", err)
	}
	if tr.To != StateFaulted {
		t.Fatalf("begin_proof cleanup unconfirmed To = %s, want %s", tr.To, StateFaulted)
	}

	// Reused completed red -> red.
	tr, err = Step(ctx, StateUnjudged, EventBeginProof, BeginProofInput{
		TipSHA:    "tip-1",
		ReusedRed: true,
	}, h)
	if err != nil {
		t.Fatalf("begin_proof reused red: %v", err)
	}
	if tr.To != StateRed {
		t.Fatalf("begin_proof reused red To = %s, want %s", tr.To, StateRed)
	}

	// Finish proof outcomes from running.
	cases := []struct {
		name      string
		in        FinishProofInput
		wantState State
		wantRes   string
		wantClear bool
	}{
		{
			name:      "green",
			in:        FinishProofInput{TipSHA: "tip-1", RunResult: "green"},
			wantState: StateGreen,
			wantRes:   "green",
			wantClear: true,
		},
		{
			name:      "red",
			in:        FinishProofInput{TipSHA: "tip-1", RunResult: "red"},
			wantState: StateRed,
			wantRes:   "red",
		},
		{
			name:      "superseded",
			in:        FinishProofInput{TipSHA: "tip-1", Cancelled: true, Superseded: true},
			wantState: StateSuperseded,
			wantRes:   "superseded",
		},
		{
			name:      "faulted",
			in:        FinishProofInput{TipSHA: "tip-1", RunnerFault: true},
			wantState: StateFaulted,
			wantRes:   "faulted",
		},
		{
			name:      "unknown",
			in:        FinishProofInput{TipSHA: "tip-1", RunResult: "unknown"},
			wantState: StateUnknown,
			wantRes:   "unknown",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr, err := Step(ctx, StateRunning, EventFinishProof, tc.in, h)
			if err != nil {
				t.Fatalf("finish_proof %s: %v", tc.name, err)
			}
			if tr.To != tc.wantState {
				t.Fatalf("finish_proof %s To = %s, want %s", tc.name, tr.To, tc.wantState)
			}
			out := tr.Output.(FinishProofOutput)
			if out.Result != tc.wantRes || out.ShouldClearReleaseMode != tc.wantClear {
				t.Fatalf("finish_proof %s output = %+v", tc.name, out)
			}
		})
	}

	// ProjectStatus routing.
	tr, err = Step(ctx, StateUnjudged, EventProjectStatus, ProjectStatusInput{
		ActiveRunning: true,
		RunningTip:    "0123456789abcdef",
	}, h)
	if err != nil {
		t.Fatalf("project_status running: %v", err)
	}
	if tr.To != StateRunning {
		t.Fatalf("project_status running To = %s, want %s", tr.To, StateRunning)
	}
	if out := tr.Output.(ProjectStatusOutput); out.Result != "running" || out.Detail != "proving 0123456789ab" {
		t.Fatalf("project_status running output = %+v", out)
	}
}

func TestBeginProofRequiresUnjudgedAttempt(t *testing.T) {
	ctx := context.Background()
	eligible := BeginProofInput{CadenceDue: true}
	for _, tc := range []struct {
		prior State
		in    BeginProofInput
		want  State
	}{
		{StateGreen, eligible, StateRunning},
		{StateGreen, BeginProofInput{TipEqualsBase: true, CadenceDue: true}, StateUnjudged},
		{StateRed, eligible, StateRunning},
		{StateRed, BeginProofInput{ReusedRed: true}, StateRed},
		{StateUnknown, eligible, StateRunning},
		{StateSuperseded, eligible, StateRunning},
		{StateFaulted, eligible, StateRunning},
	} {
		if _, err := Step(ctx, tc.prior, EventBeginProof, tc.in, DefaultHandlers{}); !errors.Is(err, ErrUndeclaredTransition) {
			t.Errorf("begin from %s with %+v: got %v, want undeclared transition", tc.prior, tc.in, err)
		}
		tr, err := Step(ctx, StateUnjudged, EventBeginProof, tc.in, DefaultHandlers{})
		if err != nil || tr.To != tc.want {
			t.Errorf("fresh attempt after %s with %+v: got %s, %v; want %s", tc.prior, tc.in, tr.To, err, tc.want)
		}
	}
}

func TestHeavyProofStatemapGreenRefLifecycle(t *testing.T) {
	ctx := context.Background()
	h := DefaultHandlers{}

	// Absent -> evaluate_green_ref -> green_ref_rewritten when not ancestor.
	tr, err := Step(ctx, StateGreenRefAbsent, EventEvaluateGreenRef, EvaluateGreenRefInput{
		GreenCommit: "old-green",
		TipCommit:   "tip-2",
		IsAncestor:  false,
	}, h)
	if err != nil {
		t.Fatalf("evaluate_green_ref rewritten: %v", err)
	}
	if tr.To != StateGreenRefRewritten {
		t.Fatalf("To = %s, want %s", tr.To, StateGreenRefRewritten)
	}
	if out := tr.Output.(EvaluateGreenRefOutput); out.Detail == "" {
		t.Fatalf("expected non-empty rewritten detail")
	}

	// Absent -> advance_green_ref -> green_ref_at_tip with zero CASOld.
	tr, err = Step(ctx, StateGreenRefAbsent, EventAdvanceGreenRef, AdvanceGreenRefInput{
		OldGreen:       "",
		CandidateGreen: "tip1",
		TipCommit:      "tip1",
	}, h)
	if err != nil {
		t.Fatalf("advance_green_ref from absent: %v", err)
	}
	if tr.To != StateGreenRefAtTip {
		t.Fatalf("To = %s, want %s", tr.To, StateGreenRefAtTip)
	}
	if out := tr.Output.(AdvanceGreenRefOutput); !out.ShouldAdvance || out.CASOld != "0000" {
		t.Fatalf("advance_green_ref output = %+v", out)
	}

	// Behind -> advance_green_ref blocked when not ancestor of old.
	tr, err = Step(ctx, StateGreenRefBehind, EventAdvanceGreenRef, AdvanceGreenRefInput{
		OldGreen:        "old1",
		CandidateGreen:  "new1",
		TipCommit:       "tip1",
		IsAncestorOfOld: false,
	}, h)
	if err != nil {
		t.Fatalf("advance_green_ref non-ancestor: %v", err)
	}
	if tr.To != StateGreenRefBehind {
		t.Fatalf("To = %s, want %s", tr.To, StateGreenRefBehind)
	}
	if out := tr.Output.(AdvanceGreenRefOutput); out.ShouldAdvance {
		t.Fatalf("expected ShouldAdvance=false for non-ancestor")
	}
}

func TestHeavyProofStatemapReleaseModeLifecycle(t *testing.T) {
	ctx := context.Background()

	// Enable release mode from inactive.
	out, next, err := TransitionReleaseMode(ctx, false, true, "operator", "alice", "")
	if err != nil {
		t.Fatalf("enable release mode: %v", err)
	}
	if next != StateReleaseActive || !out.Enabled || !out.Changed {
		t.Fatalf("enable got next=%s out=%+v", next, out)
	}

	// Idempotent enable while already active.
	out, next, err = TransitionReleaseMode(ctx, true, true, "operator", "alice", "")
	if err != nil {
		t.Fatalf("idempotent enable: %v", err)
	}
	if next != StateReleaseActive || !out.Enabled || out.Changed {
		t.Fatalf("idempotent enable got next=%s out=%+v", next, out)
	}

	// Evaluate gate while active: ordinary held, stabilization allowed, decouple disabled.
	gateOrd, err := EvaluateReleaseGate(ctx, true, false, true)
	if err != nil {
		t.Fatalf("evaluate ordinary gate: %v", err)
	}
	if !gateOrd.HoldLanding || gateOrd.DecoupleHeavyFailures {
		t.Fatalf("ordinary gate while active = %+v", gateOrd)
	}
	gateStab, err := EvaluateReleaseGate(ctx, true, true, true)
	if err != nil {
		t.Fatalf("evaluate stabilization gate: %v", err)
	}
	if gateStab.HoldLanding || gateStab.DecoupleHeavyFailures {
		t.Fatalf("stabilization gate while active = %+v", gateStab)
	}

	// Clear on green vs retain on red.
	shouldClear, next, err := ShouldClearReleaseModeOnGreen(ctx, true, "red", "tip-1")
	if err != nil || shouldClear || next != StateReleaseActive {
		t.Fatalf("clear on red got clear=%v next=%s err=%v", shouldClear, next, err)
	}
	shouldClear, next, err = ShouldClearReleaseModeOnGreen(ctx, true, "green", "tip-1")
	if err != nil || !shouldClear || next != StateReleaseInactive {
		t.Fatalf("clear on green got clear=%v next=%s err=%v", shouldClear, next, err)
	}

	// Outside release mode, decouple follows policy.
	gateInactive, err := EvaluateReleaseGate(ctx, false, false, true)
	if err != nil || gateInactive.HoldLanding || !gateInactive.DecoupleHeavyFailures {
		t.Fatalf("inactive gate = %+v err=%v", gateInactive, err)
	}
}

func TestHeavyProofStatemapWatermarkAndTerminalImmutability(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)

	wm := AdvanceWatermark(CheckWatermark{CheckID: "unit"}, "c1", "t1", nil, WatermarkVerdict{
		CheckID: "unit",
		Outcome: checkresult.Pass,
		Reads:   []string{"tools/tillr"},
	}, now)
	if wm.Status != "green" || wm.GreenCommit != "c1" {
		t.Fatalf("pass watermark = %+v", wm)
	}

	// Non-overlapping carry-forward advances GreenCommit.
	carried := AdvanceWatermark(wm, "c2", "t2", []string{"docs/readme.md"}, WatermarkVerdict{}, now.Add(time.Minute))
	if carried.GreenCommit != "c2" || carried.CarriedFrom != "c1" {
		t.Fatalf("carried watermark = %+v", carried)
	}

	// Retire lifecycle reaches terminal state, and further transitions are rejected.
	tr, err := Step(ctx, StateUnjudged, EventRetireLifecycle, RetireLifecycleInput{Reason: "shutdown"}, DefaultHandlers{})
	if err != nil {
		t.Fatalf("retire_lifecycle: %v", err)
	}
	if !tr.To.IsTerminal() || tr.To != StateRetired {
		t.Fatalf("retire_lifecycle To = %s", tr.To)
	}
	if _, err := Step(ctx, StateRetired, EventBeginProof, BeginProofInput{CadenceDue: true}, DefaultHandlers{}); err == nil {
		t.Fatalf("expected error transitioning out of terminal retired state")
	}
}

func TestHeavyProofHeldStatesAndLocks(t *testing.T) {
	locks := StateRunning.HeldLocks()
	if len(locks) != 2 || locks[0] != "heavy_lock" || locks[1] != "heavy_running_lock" {
		t.Fatalf("StateRunning.HeldLocks() = %v, want [heavy_lock heavy_running_lock]", locks)
	}
	if StateRunning.IsHeld() {
		t.Fatalf("StateRunning.IsHeld() = true, want false")
	}
	if !StateFaulted.IsHeld() {
		t.Fatalf("StateFaulted.IsHeld() = false, want true")
	}
	if StateGreen.IsHeld() {
		t.Fatalf("StateGreen.IsHeld() = true, want false")
	}
	if l := StateFaulted.HeldLocks(); l != nil {
		t.Fatalf("StateFaulted.HeldLocks() = %v, want nil", l)
	}
}
