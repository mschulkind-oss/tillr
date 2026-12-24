package candland

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

func TestEvaluateCandidateMissingVerifyKeepsLaneRetainingCandidate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.sqlite3"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Unix(1700000300, 0).UTC()
	runID := "run-final-1"
	until := now.Add(5 * time.Minute).UnixMilli()

	// Seed a leased lane for the worker run.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO lanes (lane_id, state, retention_state, lease_epoch, run_id, leased_until) VALUES ('lane-1', 'idle', 'free', 0, NULL, NULL)`,
		); err != nil {
			return err
		}
		_, err := run.TransitionLane(tx, "lane-1", run.LaneRetentionFree, run.LaneRetentionLeased, 0, &runID, &until, now)
		return err
	}); err != nil {
		t.Fatalf("seeding lane: %v", err)
	}

	// Capture a final candidate with gate verdict but NO verify verdict.
	cand, err := EvaluateCandidateAndRetainLane(ctx, s, "lane-1", land.CandidateRecord{
		ItemID:        "item-1",
		RunID:         runID,
		BaseSHA:       "base-1",
		HeadSHA:       "head-1",
		TreeSHA:       "tree-1",
		Kind:          land.KindFinal,
		GateVerdictID: "gv-1",
	}, now.Add(time.Second))
	var refusal *statemachine.RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("EvaluateCandidateAndRetainLane err = %v, want *statemachine.RefusalError", err)
	}
	if cand.State != land.CandidateStateAwaitingEvidence {
		t.Fatalf("candidate state = %q, want awaiting-evidence", cand.State)
	}

	// Verify Lane is in retaining-candidate.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		state, _, _, _, found, err := run.ReadLaneEpoch(r, "lane-1")
		if err != nil || !found {
			t.Fatalf("ReadLaneEpoch: found=%v err=%v", found, err)
		}
		if state != run.LaneRetentionRetainingCandidate {
			t.Fatalf("lane retention_state = %q, want retaining-candidate", state)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type rejectLandingGuards struct{ DefaultHandlers }

func (rejectLandingGuards) IsEarlyCutConflict(context.Context, ResolveLandOutcomeInput) (bool, error) {
	return false, errors.New("ordinary guard reached before non-retryable refusal")
}

func TestResolveLandOutcomeHoldsBeforeGuards(t *testing.T) {
	for _, reason := range []string{land.ReasonTrunkRewritten, land.ReasonTrunkUncommitted} {
		t.Run(reason, func(t *testing.T) {
			in := ResolveLandOutcomeInput{LandingKind: "final", LandResult: land.ResultRefused, LandReason: reason}
			res, err := Step(context.Background(), StateCandidateGated, EventResolveLandOutcome, in, rejectLandingGuards{})
			if err != nil {
				t.Fatal(err)
			}
			if string(res.ErrorClass) != reason || !res.ErrorClass.IsNonRetryable() || res.ErrorClass.EscalateState() != StateCandidateHeld {
				t.Fatalf("expected non-retryable %q escalating to candidate_held, got %q", reason, res.ErrorClass)
			}
			if res.To != StateCandidateHeld || res.Guard != "" ||
				res.Effect != "HoldLandingRefusal" || res.Actor != "operator" || res.Output.(ResolveLandOutcomeOutput).Action != "hold" {
				t.Fatalf("expected direct operator hold for %q, got %+v", reason, res)
			}
		})
	}
}

func TestCandidateLandingEarlyVsFinalTransitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}

	t.Run("post-gate stage routing", func(t *testing.T) {
		res, err := Step(ctx, StateCandidateReady, EventRoutePostGate, RoutePostGateInput{LandingKind: "early"}, h)
		if err != nil {
			t.Fatalf("early post-gate step failed: %v", err)
		}
		if res.To != StateCandidateGated || res.Output.(RoutePostGateOutput).Stage != "early_cut" {
			t.Fatalf("got %+v, want candidate_gated / early_cut", res)
		}

		res, err = Step(ctx, StateCandidateReady, EventRoutePostGate, RoutePostGateInput{LandingKind: "final", IsDesignItem: false}, h)
		if err != nil {
			t.Fatalf("final post-gate step failed: %v", err)
		}
		if res.To != StateCandidateGated || res.Output.(RoutePostGateOutput).Stage != "final_merge" {
			t.Fatalf("got %+v, want candidate_gated / final_merge", res)
		}
	})

	t.Run("gate refusal routing", func(t *testing.T) {
		res, err := Step(ctx, StateCandidateReady, EventGateRefused, GateRefusedInput{LandingKind: "early"}, h)
		if err != nil {
			t.Fatalf("early gate refusal failed: %v", err)
		}
		if res.To != StateCandidateRefused || !res.Output.(GateRefusedOutput).HandleEarlyCutGateRefusal {
			t.Fatalf("got %+v, want candidate_refused with HandleEarlyCutGateRefusal=true", res)
		}

		res, err = Step(ctx, StateCandidateReady, EventGateRefused, GateRefusedInput{LandingKind: "final"}, h)
		if err != nil {
			t.Fatalf("final gate refusal failed: %v", err)
		}
		if res.To != StateCandidateRefused || res.Output.(GateRefusedOutput).HandleEarlyCutGateRefusal {
			t.Fatalf("got %+v, want candidate_refused with HandleEarlyCutGateRefusal=false", res)
		}
	})

	t.Run("resolve land outcome early vs final", func(t *testing.T) {
		cases := []struct {
			name string
			in   ResolveLandOutcomeInput
			want State
			act  string
		}{
			{
				name: "spec identifier is not a wire reason",
				in:   ResolveLandOutcomeInput{LandingKind: "final", LandResult: "refused", LandReason: "trunk_rewritten"},
				want: StateCandidateRefused,
				act:  "refuse",
			},
			{
				name: "already on trunk",
				in:   ResolveLandOutcomeInput{LandingKind: "final", LandResult: "refused", LandReason: "already-on-trunk"},
				want: StateCandidateFinalLanded,
				act:  "already_on_trunk",
			},
			{
				name: "early cut landed",
				in:   ResolveLandOutcomeInput{LandingKind: "early", LandResult: "landed", HasBlockConflict: true, QuestionRef: "q-1"},
				want: StateCandidateEarlyLanded,
				act:  "complete_early",
			},
			{
				name: "final landed",
				in:   ResolveLandOutcomeInput{LandingKind: "final", LandResult: "landed"},
				want: StateCandidateFinalLanded,
				act:  "complete_final",
			},
			{
				name: "other refusal",
				in:   ResolveLandOutcomeInput{LandingKind: "final", LandResult: "refused", LandReason: "gate-missing"},
				want: StateCandidateRefused,
				act:  "refuse",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res, err := Step(ctx, StateCandidateGated, EventResolveLandOutcome, tc.in, h)
				if err != nil {
					t.Fatalf("Step failed: %v", err)
				}
				if res.To != tc.want {
					t.Fatalf("To = %q, want %q", res.To, tc.want)
				}
				out := res.Output.(ResolveLandOutcomeOutput)
				if out.Action != tc.act {
					t.Fatalf("Action = %q, want %q", out.Action, tc.act)
				}
			})
		}
	})

	t.Run("complete landed candidate", func(t *testing.T) {
		res, err := Step(ctx, StateCandidateGated, EventCompleteLandedCandidate, CompleteLandedCandidateInput{
			LandingKind:      "early",
			HasBlockConflict: true,
			QuestionRef:      "q-1",
		}, h)
		if err != nil {
			t.Fatalf("early complete failed: %v", err)
		}
		out := res.Output.(CompleteLandedCandidateOutput)
		if res.To != StateCandidateEarlyLanded || !out.EarlyCut || !out.AnswerBlock || out.MarkItemLanded {
			t.Fatalf("unexpected early complete: res=%+v out=%+v", res, out)
		}

		res, err = Step(ctx, StateCandidateGated, EventCompleteLandedCandidate, CompleteLandedCandidateInput{
			LandingKind: "final",
		}, h)
		if err != nil {
			t.Fatalf("final complete failed: %v", err)
		}
		out = res.Output.(CompleteLandedCandidateOutput)
		if res.To != StateCandidateFinalLanded || out.EarlyCut || !out.MarkItemLanded {
			t.Fatalf("unexpected final complete: res=%+v out=%+v", res, out)
		}
	})
}

func TestResolveLandOutcomeHandsOffSquashConflict(t *testing.T) {
	ctx := context.Background()
	early := ResolveLandOutcomeOutput{Action: "early_cut_conflict", CleanupEarlyCut: true}
	final := ResolveLandOutcomeOutput{Action: "conflict_fix"}
	for _, tc := range []struct {
		name           string
		kind           string
		block, request bool
		want           State
		output         ResolveLandOutcomeOutput
	}{
		{"early cut", land.KindEarly, true, true, StateCandidateEarlyConflictPending, early},
		{"early without request", land.KindEarly, true, false, StateCandidateFinalConflictPending, final},
		{"early without block", land.KindEarly, false, true, StateCandidateFinalConflictPending, final},
		{"final with block and request", land.KindFinal, true, true, StateCandidateFinalConflictPending, final},
		{"default final", "", false, false, StateCandidateFinalConflictPending, final},
		{"final", land.KindFinal, false, false, StateCandidateFinalConflictPending, final},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := ResolveLandOutcomeInput{
				LandingKind: tc.kind, HasBlockConflict: tc.block, HasRequest: tc.request,
				LandResult: land.ResultSquashConflict,
			}
			res, err := Step(ctx, StateCandidateGated, EventResolveLandOutcome, in, DefaultHandlers{})
			if err != nil {
				t.Fatal(err)
			}
			if res.To != tc.want || !res.To.IsTerminal() || res.To.IsHeld() || res.Output != tc.output {
				t.Fatalf("want terminal handoff to %s (%s), got %+v", tc.want, tc.output.Action, res)
			}
			if _, err := Step(ctx, res.To, EventResolveLandOutcome, in, DefaultHandlers{}); !errors.Is(err, ErrUndeclaredTransition) {
				t.Fatalf("retry from %s: got %v, want ErrUndeclaredTransition", res.To, err)
			}
		})
	}
}

func TestSplitParentCompletionTransitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}

	t.Run("advance split parent", func(t *testing.T) {
		res, err := Step(ctx, StateSplitWaitingParts, EventAdvanceSplitParent, AdvanceSplitParentInput{
			AllPartsLanded: true, CanStart: true, HasReviewSeat: true,
		}, h)
		if err != nil || res.To != StateSplitChecking {
			t.Fatalf("advance to check = (%+v, %v), want split_checking", res, err)
		}

		res, err = Step(ctx, StateSplitWaitingParts, EventAdvanceSplitParent, AdvanceSplitParentInput{
			HasDefectiveParts: true, CanStart: true, HasDesignSeat: true,
		}, h)
		if err != nil || res.To != StateSplitDefectiveExtending {
			t.Fatalf("advance to defective = (%+v, %v), want split_defective_extending", res, err)
		}

		res, err = Step(ctx, StateSplitFindingRecorded, EventAdvanceSplitParent, AdvanceSplitParentInput{
			HasFinding: true, CanStart: true, HasDesignSeat: true,
		}, h)
		if err != nil || res.To != StateSplitExtending {
			t.Fatalf("advance from finding to extend = (%+v, %v), want split_extending", res, err)
		}

		res, err = Step(ctx, StateSplitExtendRefused, EventAdvanceSplitParent, AdvanceSplitParentInput{
			CanStart: false, HasDesignSeat: true,
		}, h)
		if err == nil {
			t.Fatalf("capacity poll produced transition %+v", res)
		}
	})

	t.Run("settle split check", func(t *testing.T) {
		res, err := Step(ctx, StateSplitChecking, EventSettleSplitCheck, SettleSplitCheckInput{Outcome: "pass"}, h)
		if err != nil || res.To != StateSplitLanded {
			t.Fatalf("pass check = (%+v, %v), want split_landed", res, err)
		}
		res, err = Step(ctx, StateSplitChecking, EventSettleSplitCheck, SettleSplitCheckInput{Outcome: "not-done"}, h)
		if err != nil || res.To != StateSplitFindingRecorded {
			t.Fatalf("not-done check = (%+v, %v), want split_finding_recorded", res, err)
		}
		res, err = Step(ctx, StateSplitChecking, EventSettleSplitCheck, SettleSplitCheckInput{Outcome: "defective"}, h)
		if err != nil || res.To != StateSplitHeld || res.Output.(SettleSplitCheckOutput).HeldMover != "owner" {
			t.Fatalf("defective check = (%+v, %v), want split_held owner", res, err)
		}
	})

	t.Run("no progress without durable evidence", func(t *testing.T) {
		for _, state := range []State{StateSplitExtending, StateSplitDefectiveExtending} {
			for _, in := range []SettleSplitExtendInput{
				{},
				{InvalidExtension: true},
				{PreviousPartCount: 3, PartCount: 3},
				{PreviousPartCount: 3, PartCount: 2},
				{InvalidExtension: true, PreviousRefusalSeq: 5, RefusalSeq: 5},
				{InvalidExtension: true, PreviousRefusalSeq: 5, RefusalSeq: 4},
			} {
				if res, err := Step(ctx, state, EventSettleSplitExtend, in, h); err == nil {
					t.Errorf("%s accepted %+v without progress: %+v", state, in, res)
				}
			}
		}
	})
	t.Run("defective repair refusal and repeat", func(t *testing.T) {
		in := SettleSplitExtendInput{MissingReplaces: true, PreviousRefusalSeq: 5, RefusalSeq: 8}
		res, err := Step(ctx, StateSplitDefectiveExtending, EventSettleSplitExtend, in, h)
		if err != nil || res.To != StateSplitExtendRefused {
			t.Fatalf("missing replacement: %+v, %v", res, err)
		}
		in = SettleSplitExtendInput{MissingReplaces: true, RepeatSameRefusal: true}
		res, err = Step(ctx, StateSplitDefectiveExtending, EventSettleSplitExtend, in, h)
		if err != nil || res.To != StateSplitHeld || res.Output.(SettleSplitExtendOutput).HeldMover != "operator" {
			t.Fatalf("repeated missing replacement: %+v, %v", res, err)
		}
	})
	t.Run("split extend circuit breaker holds on the third refusal", func(t *testing.T) {
		in := SettleSplitExtendInput{InvalidExtension: true, PreviousRefusalSeq: 5, RefusalSeq: 8, ConsecutiveRefusals: 2}
		res, err := Step(ctx, StateSplitExtending, EventSettleSplitExtend, in, h)
		if err != nil || res.To != StateSplitExtendRefused {
			t.Fatalf("second consecutive refusal: %+v, %v, want split_extend_refused", res, err)
		}
		in.ConsecutiveRefusals = 3
		res, err = Step(ctx, StateSplitExtending, EventSettleSplitExtend, in, h)
		if err != nil || res.To != StateSplitHeld || res.Guard != "SplitExtendCircuitBreaker" || res.Output.(SettleSplitExtendOutput).HeldMover != "operator" {
			t.Fatalf("third consecutive refusal: %+v, %v, want split_held operator", res, err)
		}
		// The breaker is for split-closing-extend only; defective repair keeps its own rules.
		res, err = Step(ctx, StateSplitDefectiveExtending, EventSettleSplitExtend, SettleSplitExtendInput{InvalidExtension: true, MissingReplaces: true, PreviousRefusalSeq: 5, RefusalSeq: 8, ConsecutiveRefusals: 3}, h)
		if err != nil || res.To != StateSplitExtendRefused {
			t.Fatalf("defective refusal with count 3: %+v, %v, want split_extend_refused", res, err)
		}
	})
	t.Run("settle split extend", func(t *testing.T) {
		res, err := Step(ctx, StateSplitExtending, EventSettleSplitExtend, SettleSplitExtendInput{OwnerDecision: true, RefusalSeq: 1}, h)
		if err != nil || res.To != StateSplitExtendRefused {
			t.Fatalf("owner_decision on non-defective extend = (%+v, %v), want split_extend_refused", res, err)
		}
		res, err = Step(ctx, StateSplitDefectiveExtending, EventSettleSplitExtend, SettleSplitExtendInput{OwnerDecision: true}, h)
		if err != nil || res.To != StateSplitHeld || res.Output.(SettleSplitExtendOutput).HeldMover != "owner" {
			t.Fatalf("owner_decision on defective extend = (%+v, %v), want split_held owner", res, err)
		}
		res, err = Step(ctx, StateSplitExtending, EventSettleSplitExtend, SettleSplitExtendInput{Superseded: true}, h)
		if err != nil || res.To != StateSplitClosed || res.Output.(SettleSplitExtendOutput).Action != "close-superseded" {
			t.Fatalf("superseded extend = (%+v, %v), want split_closed", res, err)
		}
		res, err = Step(ctx, StateSplitDefectiveExtending, EventSettleSplitExtend, SettleSplitExtendInput{Superseded: true, RefusalSeq: 1}, h)
		if err != nil || res.To != StateSplitExtendRefused {
			t.Fatalf("superseded defective repair = (%+v, %v), want split_extend_refused", res, err)
		}
		res, err = Step(ctx, StateSplitExtending, EventSettleSplitExtend, SettleSplitExtendInput{PreviousPartCount: 2, PartCount: 3}, h)
		if err != nil || res.To != StateSplitWaitingParts {
			t.Fatalf("applied extend = (%+v, %v), want split_waiting_parts", res, err)
		}
	})
}

func TestCandidateLandingRefusesUndeclaredAndTerminalTransitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}

	refused := []struct {
		from  State
		event Event
		in    any
	}{
		{StateCandidateEarlyLanded, EventResolveLandOutcome, ResolveLandOutcomeInput{LandResult: "landed"}},
		{StateCandidateFinalLanded, EventCompleteLandedCandidate, CompleteLandedCandidateInput{LandingKind: "final"}},
		{StateCandidateRefused, EventRoutePostGate, RoutePostGateInput{}},
		{StateCandidateHeld, EventRoutePostGate, RoutePostGateInput{}},
		{StateCandidateReady, EventResolveLandOutcome, ResolveLandOutcomeInput{LandResult: "landed"}},
		{StateSplitHeld, EventAdvanceSplitParent, AdvanceSplitParentInput{AllPartsLanded: true, CanStart: true, HasReviewSeat: true}},
		{StateSplitLanded, EventAdvanceSplitParent, AdvanceSplitParentInput{AllPartsLanded: true, CanStart: true, HasReviewSeat: true}},
		{StateSplitWaitingParts, EventSettleSplitCheck, SettleSplitCheckInput{Outcome: "pass"}},
		{StateSplitChecking, EventAdvanceSplitParent, AdvanceSplitParentInput{AllPartsLanded: true, CanStart: true, HasReviewSeat: true}},
	}
	for _, tc := range refused {
		_, err := Step(ctx, tc.from, tc.event, tc.in, h)
		if !errors.Is(err, ErrUndeclaredTransition) {
			t.Fatalf("Step(%q, %q) err = %v, want ErrUndeclaredTransition", tc.from, tc.event, err)
		}
	}
}

func TestCandidateLandingRouterConcurrentRace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := DefaultHandlers{}

	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				kind := "final"
				if (id+i)%2 == 0 {
					kind = "early"
				}
				if _, err := Step(ctx, StateCandidateReady, EventRoutePostGate, RoutePostGateInput{LandingKind: kind}, h); err != nil {
					t.Errorf("concurrent route_post_gate failed: %v", err)
				}
				if _, err := Step(ctx, StateCandidateGated, EventCompleteLandedCandidate, CompleteLandedCandidateInput{LandingKind: kind}, h); err != nil {
					t.Errorf("concurrent complete_landed_candidate failed: %v", err)
				}
				if _, err := Step(ctx, StateSplitWaitingParts, EventAdvanceSplitParent, AdvanceSplitParentInput{AllPartsLanded: true, CanStart: true, HasReviewSeat: true}, h); err != nil {
					t.Errorf("concurrent advance_split_parent failed: %v", err)
				}
				if _, err := Step(ctx, StateSplitChecking, EventSettleSplitCheck, SettleSplitCheckInput{Outcome: "pass"}, h); err != nil {
					t.Errorf("concurrent settle_split_check failed: %v", err)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestCandidateLandingHeldStates(t *testing.T) {
	for _, st := range []State{StateCandidateHeld, StateSplitHeld} {
		if !st.IsHeld() {
			t.Fatalf("state %q IsHeld() = false, want true", st)
		}
		if locks := st.HeldLocks(); locks != nil {
			t.Fatalf("state %q HeldLocks() = %v, want nil", st, locks)
		}
	}
	if StateSplitLanded.IsHeld() {
		t.Fatalf("state %q IsHeld() = true, want false", StateSplitLanded)
	}
}
