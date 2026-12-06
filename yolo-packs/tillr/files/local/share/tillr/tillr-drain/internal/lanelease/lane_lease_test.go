package lanelease

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

type stubHandlers struct {
	allowGuard bool
	epoch      atomic.Int64
	calls      sync.Map
}

func (s *stubHandlers) nextEpoch() int64 {
	return s.epoch.Add(1)
}

func (s *stubHandlers) record(name string) {
	v, _ := s.calls.LoadOrStore(name, &atomic.Int64{})
	v.(*atomic.Int64).Add(1)
}

func (s *stubHandlers) count(name string) int64 {
	v, ok := s.calls.Load(name)
	if !ok {
		return 0
	}
	return v.(*atomic.Int64).Load()
}

func (s *stubHandlers) CanAcquireLease(_ context.Context, _ LeaseInput) (bool, error) {
	return s.allowGuard, nil
}

func (s *stubHandlers) AcquireWorkerLease(_ context.Context, _ LeaseInput) (LeaseOutput, error) {
	s.record("AcquireWorkerLease")
	return LeaseOutput{LeaseEpoch: s.nextEpoch()}, nil
}

func (s *stubHandlers) HasPendingCandidate(_ context.Context, _ RetainCandidateInput) (bool, error) {
	return s.allowGuard, nil
}

func (s *stubHandlers) RetainCandidateLease(_ context.Context, _ RetainCandidateInput) (RetainCandidateOutput, error) {
	s.record("RetainCandidateLease")
	return RetainCandidateOutput{LeaseEpoch: s.nextEpoch()}, nil
}

func (s *stubHandlers) ShouldPreserveLane(_ context.Context, _ PreserveInput) (bool, error) {
	return s.allowGuard, nil
}

func (s *stubHandlers) PreserveLaneCheckout(_ context.Context, _ PreserveInput) (PreserveOutput, error) {
	s.record("PreserveLaneCheckout")
	return PreserveOutput{LeaseEpoch: s.nextEpoch()}, nil
}

func (s *stubHandlers) LeaseMatchesHolder(_ context.Context, _ ReleaseInput) (bool, error) {
	return s.allowGuard, nil
}

func (s *stubHandlers) ReleaseLaneToFree(_ context.Context, _ ReleaseInput) (ReleaseOutput, error) {
	s.record("ReleaseLaneToFree")
	return ReleaseOutput{Released: true, LeaseEpoch: s.nextEpoch()}, nil
}

func (s *stubHandlers) CanClaimExamination(_ context.Context, _ ClaimExaminationInput) (bool, error) {
	return s.allowGuard, nil
}

func (s *stubHandlers) AcquireExaminationLease(_ context.Context, _ ClaimExaminationInput) (ClaimExaminationOutput, error) {
	s.record("AcquireExaminationLease")
	return ClaimExaminationOutput{LeaseEpoch: s.nextEpoch()}, nil
}

func (s *stubHandlers) LeaseHeldByCandidateRun(_ context.Context, _ HandoffReadOnlyGroupInput) (bool, error) {
	return s.allowGuard, nil
}

func (s *stubHandlers) TransferLeaseToReadOnlyGroup(_ context.Context, _ HandoffReadOnlyGroupInput) (HandoffReadOnlyGroupOutput, error) {
	s.record("TransferLeaseToReadOnlyGroup")
	return HandoffReadOnlyGroupOutput{Transferred: true, LeaseEpoch: s.nextEpoch()}, nil
}

func (s *stubHandlers) LeaseHeldByReadOnlyGroup(_ context.Context, _ RestoreExaminationInput) (bool, error) {
	return s.allowGuard, nil
}

func (s *stubHandlers) LaneFreedAfterReadOnlyGroup(_ context.Context, _ RestoreExaminationInput) (bool, error) {
	return s.allowGuard, nil
}

func (s *stubHandlers) RestoreCandidateExaminationLease(_ context.Context, _ RestoreExaminationInput) (RestoreExaminationOutput, error) {
	s.record("RestoreCandidateExaminationLease")
	return RestoreExaminationOutput{Restored: true, LeaseEpoch: s.nextEpoch()}, nil
}

func (s *stubHandlers) LaneEligibleForReclaim(_ context.Context, _ BeginReclaimInput) (bool, error) {
	return s.allowGuard, nil
}

func (s *stubHandlers) MarkLaneReclaiming(_ context.Context, _ BeginReclaimInput) (BeginReclaimOutput, error) {
	s.record("MarkLaneReclaiming")
	return BeginReclaimOutput{LeaseEpoch: s.nextEpoch()}, nil
}

func (s *stubHandlers) ReclaimDeletionReady(_ context.Context, _ CompleteReclaimInput) (bool, error) {
	return s.allowGuard, nil
}

func (s *stubHandlers) DeleteReclaimedLane(_ context.Context, _ CompleteReclaimInput) (CompleteReclaimOutput, error) {
	s.record("DeleteReclaimedLane")
	return CompleteReclaimOutput{Deleted: true}, nil
}

func (s *stubHandlers) ReclaimAborted(_ context.Context, _ AbortReclaimInput) (bool, error) {
	return s.allowGuard, nil
}

func (s *stubHandlers) RestoreReclaimingLaneToFree(_ context.Context, _ AbortReclaimInput) (AbortReclaimOutput, error) {
	s.record("RestoreReclaimingLaneToFree")
	return AbortReclaimOutput{LeaseEpoch: s.nextEpoch()}, nil
}

type labelVisitor struct{}

func (labelVisitor) OnFree() string               { return "free" }
func (labelVisitor) OnLeased() string             { return "leased" }
func (labelVisitor) OnRetainingCandidate() string { return "retaining-candidate" }
func (labelVisitor) OnExamining() string          { return "examining" }
func (labelVisitor) OnReadOnlyGroup() string      { return "read-only-group" }
func (labelVisitor) OnPreserved() string          { return "preserved" }
func (labelVisitor) OnReclaiming() string         { return "reclaiming" }
func (labelVisitor) OnReclaimed() string          { return "reclaimed" }

func TestAllStatesValidAndVisited(t *testing.T) {
	t.Parallel()
	for _, st := range AllStates {
		if !st.Valid() {
			t.Fatalf("state %q reported invalid", st)
		}
		got, err := Visit(st, labelVisitor{})
		if err != nil {
			t.Fatalf("Visit(%q) err = %v", st, err)
		}
		if got != string(st) {
			t.Fatalf("Visit(%q) = %q, want %q", st, got, st)
		}
		wantTerm := st == StateReclaimed
		if st.IsTerminal() != wantTerm {
			t.Fatalf("state %q IsTerminal() = %v, want %v", st, st.IsTerminal(), wantTerm)
		}
	}
	if _, err := Visit(State("bogus"), labelVisitor{}); err == nil {
		t.Fatal("Visit(bogus) succeeded, want error")
	}
}

func TestValidLifecycleTransitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := &stubHandlers{allowGuard: true}

	steps := []struct {
		from  State
		event Event
		input any
		want  State
	}{
		{StateFree, EventLease, LeaseInput{LaneID: "l1", RunID: "r1", HasExpiry: true}, StateLeased},
		{StateLeased, EventRetainCandidate, RetainCandidateInput{LaneID: "l1", RunID: "r1"}, StateRetainingCandidate},
		{StateRetainingCandidate, EventClaimExamination, ClaimExaminationInput{LaneID: "l1", RunID: "r1", OwnerID: "o1"}, StateExamining},
		{StateExamining, EventHandoffReadOnlyGroup, HandoffReadOnlyGroupInput{LaneID: "l1", CandidateRunID: "r1", GroupID: "g1"}, StateReadOnlyGroup},
		{StateReadOnlyGroup, EventRestoreExamination, RestoreExaminationInput{LaneID: "l1", CandidateRunID: "r1", GroupID: "g1"}, StateExamining},
		{StateExamining, EventPreserve, PreserveInput{LaneID: "l1", RunID: "r1", Reason: "inspect"}, StatePreserved},
		{StatePreserved, EventRelease, ReleaseInput{LaneID: "l1", RunID: "r1"}, StateFree},
		{StateFree, EventRestoreExamination, RestoreExaminationInput{LaneID: "l1", CandidateRunID: "r1", GroupID: "g1"}, StateExamining},
		{StateExamining, EventRelease, ReleaseInput{LaneID: "l1", RunID: "r1"}, StateFree},
		{StateFree, EventBeginReclaim, BeginReclaimInput{LaneID: "l1"}, StateReclaiming},
		{StateReclaiming, EventAbortReclaim, AbortReclaimInput{LaneID: "l1"}, StateFree},
		{StateFree, EventBeginReclaim, BeginReclaimInput{LaneID: "l1"}, StateReclaiming},
		{StateReclaiming, EventCompleteReclaim, CompleteReclaimInput{LaneID: "l1"}, StateReclaimed},
	}

	cur := StateFree
	for i, tc := range steps {
		if cur != tc.from {
			t.Fatalf("step %d: cur=%s, test expects from=%s", i, cur, tc.from)
		}
		res, err := Step(ctx, tc.from, tc.event, tc.input, h)
		if err != nil {
			t.Fatalf("step %d: Step(%s, %s) failed: %v", i, tc.from, tc.event, err)
		}
		if res.To != tc.want {
			t.Fatalf("step %d: Step(%s, %s) -> %s, want %s", i, tc.from, tc.event, res.To, tc.want)
		}
		cur = res.To
	}
	if h.count("DeleteReclaimedLane") != 1 {
		t.Fatalf("DeleteReclaimedLane calls = %d, want 1", h.count("DeleteReclaimedLane"))
	}
}

func TestRefusedTransitionsAndTerminalMonotonicity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := &stubHandlers{allowGuard: true}

	refused := []struct {
		from  State
		event Event
		input any
	}{
		{StateFree, EventHandoffReadOnlyGroup, HandoffReadOnlyGroupInput{LaneID: "l1", CandidateRunID: "r1", GroupID: "g1"}},
		{StateFree, EventRelease, ReleaseInput{LaneID: "l1", RunID: "r1"}},
		{StateFree, EventPreserve, PreserveInput{LaneID: "l1", RunID: "r1"}},
		{StateFree, EventRetainCandidate, RetainCandidateInput{LaneID: "l1", RunID: "r1"}},
		{StateRetainingCandidate, EventHandoffReadOnlyGroup, HandoffReadOnlyGroupInput{LaneID: "l1", CandidateRunID: "r1", GroupID: "g1"}},
		{StatePreserved, EventHandoffReadOnlyGroup, HandoffReadOnlyGroupInput{LaneID: "l1", CandidateRunID: "r1", GroupID: "g1"}},
		{StateReadOnlyGroup, EventLease, LeaseInput{LaneID: "l1", RunID: "r2", HasExpiry: true}},
		{StateReadOnlyGroup, EventRetainCandidate, RetainCandidateInput{LaneID: "l1", RunID: "r1"}},
		{StateReadOnlyGroup, EventPreserve, PreserveInput{LaneID: "l1", RunID: "r1"}},
		{StateReadOnlyGroup, EventBeginReclaim, BeginReclaimInput{LaneID: "l1"}},
		{StateReclaiming, EventLease, LeaseInput{LaneID: "l1", RunID: "r1", HasExpiry: true}},
		{StateReclaiming, EventClaimExamination, ClaimExaminationInput{LaneID: "l1", RunID: "r1"}},
		{StateReclaiming, EventHandoffReadOnlyGroup, HandoffReadOnlyGroupInput{LaneID: "l1", CandidateRunID: "r1", GroupID: "g1"}},
		{StateReclaimed, EventLease, LeaseInput{LaneID: "l1", RunID: "r1"}},
		{StateReclaimed, EventRelease, ReleaseInput{LaneID: "l1", RunID: "r1"}},
		{StateReclaimed, EventRestoreExamination, RestoreExaminationInput{LaneID: "l1", CandidateRunID: "r1", GroupID: "g1"}},
		{StateReclaimed, EventBeginReclaim, BeginReclaimInput{LaneID: "l1"}},
	}
	for _, tc := range refused {
		_, err := Step(ctx, tc.from, tc.event, tc.input, h)
		if !errors.Is(err, ErrUndeclaredTransition) {
			t.Fatalf("Step(%s, %s) err = %v, want ErrUndeclaredTransition", tc.from, tc.event, err)
		}
	}

	// False guards also refuse the transition without running effects.
	denied := &stubHandlers{allowGuard: false}
	_, err := Step(ctx, StateExamining, EventHandoffReadOnlyGroup, HandoffReadOnlyGroupInput{LaneID: "l1", CandidateRunID: "r1", GroupID: "g1"}, denied)
	if !errors.Is(err, ErrUndeclaredTransition) {
		t.Fatalf("denied guard err = %v, want ErrUndeclaredTransition", err)
	}
	if denied.count("TransferLeaseToReadOnlyGroup") != 0 {
		t.Fatalf("TransferLeaseToReadOnlyGroup called when guard returned false")
	}
}

func TestStateFromLaneRow(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		retState  string
		legacy    string
		hasExpiry bool
		isROGroup bool
		want      State
	}{
		{"free-idle", "free", "idle", false, false, StateFree},
		{"leased-with-expiry", "leased", "leased", true, false, StateLeased},
		{"leased-no-expiry-is-examining", "leased", "leased", false, false, StateExamining},
		{"legacy-leased-no-expiry", "", "leased", false, false, StateExamining},
		{"legacy-leased-with-expiry", "", "leased", true, false, StateLeased},
		{"read-only-group-override", "leased", "leased", false, true, StateReadOnlyGroup},
		{"retaining-candidate", "retaining-candidate", "idle", false, false, StateRetainingCandidate},
		{"examining", "examining", "idle", false, false, StateExamining},
		{"preserved", "preserved", "idle", false, false, StatePreserved},
		{"reclaiming", "reclaiming", "idle", false, false, StateReclaiming},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := StateFromLaneRow(tc.retState, tc.legacy, tc.hasExpiry, tc.isROGroup); got != tc.want {
				t.Fatalf("StateFromLaneRow(%q, %q, %v, %v) = %q, want %q", tc.retState, tc.legacy, tc.hasExpiry, tc.isROGroup, got, tc.want)
			}
		})
	}
}

func TestStepConcurrentRace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := &stubHandlers{allowGuard: true}

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := Step(ctx, StateExamining, EventHandoffReadOnlyGroup, HandoffReadOnlyGroupInput{LaneID: "l1", CandidateRunID: "r1", GroupID: "g1"}, h); err != nil {
					t.Errorf("handoff failed: %v", err)
					return
				}
				if _, err := Step(ctx, StateReadOnlyGroup, EventRestoreExamination, RestoreExaminationInput{LaneID: "l1", CandidateRunID: "r1", GroupID: "g1"}, h); err != nil {
					t.Errorf("restore failed: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if got := h.count("TransferLeaseToReadOnlyGroup"); got != 320 {
		t.Fatalf("TransferLeaseToReadOnlyGroup count = %d, want 320", got)
	}
	if got := h.count("RestoreCandidateExaminationLease"); got != 320 {
		t.Fatalf("RestoreCandidateExaminationLease count = %d, want 320", got)
	}
}
