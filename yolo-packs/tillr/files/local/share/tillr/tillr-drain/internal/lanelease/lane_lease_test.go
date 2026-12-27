package lanelease

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tools/statemap/check"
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
		{StateFree, EventLease, LeaseInput{LaneID: "l1", LeaseEpoch: 1, RunID: "r1", HasExpiry: true}, StateLeased},
		{StateLeased, EventRetainCandidate, RetainCandidateInput{LaneID: "l1", LeaseEpoch: 1, RunID: "r1"}, StateRetainingCandidate},
		{StateRetainingCandidate, EventClaimExamination, ClaimExaminationInput{LaneID: "l1", LeaseEpoch: 1, RunID: "r1", OwnerID: "o1"}, StateExamining},
		{StateExamining, EventHandoffReadOnlyGroup, HandoffReadOnlyGroupInput{LaneID: "l1", LeaseEpoch: 1, CandidateRunID: "r1", GroupID: "g1"}, StateReadOnlyGroup},
		{StateReadOnlyGroup, EventRestoreExamination, RestoreExaminationInput{LaneID: "l1", LeaseEpoch: 1, CandidateRunID: "r1", GroupID: "g1"}, StateExamining},
		{StateExamining, EventPreserve, PreserveInput{LaneID: "l1", LeaseEpoch: 1, RunID: "r1", Reason: "inspect"}, StatePreserved},
		{StatePreserved, EventRelease, ReleaseInput{LaneID: "l1", LeaseEpoch: 1, RunID: "r1"}, StateFree},
		{StateFree, EventRestoreExamination, RestoreExaminationInput{LaneID: "l1", LeaseEpoch: 1, CandidateRunID: "r1", GroupID: "g1"}, StateExamining},
		{StateExamining, EventRelease, ReleaseInput{LaneID: "l1", LeaseEpoch: 1, RunID: "r1"}, StateFree},
		{StateFree, EventBeginReclaim, BeginReclaimInput{LaneID: "l1", LeaseEpoch: 1}, StateReclaiming},
		{StateReclaiming, EventAbortReclaim, AbortReclaimInput{LaneID: "l1", LeaseEpoch: 1}, StateFree},
		{StateFree, EventBeginReclaim, BeginReclaimInput{LaneID: "l1", LeaseEpoch: 1}, StateReclaiming},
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
				if _, err := Step(ctx, StateExamining, EventHandoffReadOnlyGroup, HandoffReadOnlyGroupInput{LaneID: "l1", CandidateRunID: "r1", GroupID: "g1", LeaseEpoch: 1}, h); err != nil {
					t.Errorf("handoff failed: %v", err)
					return
				}
				if _, err := Step(ctx, StateReadOnlyGroup, EventRestoreExamination, RestoreExaminationInput{LaneID: "l1", CandidateRunID: "r1", GroupID: "g1", LeaseEpoch: 1}, h); err != nil {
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

func TestLeasedHoldsLaneLock(t *testing.T) {
	t.Parallel()
	if got := StateLeased.HeldLocks(); len(got) != 1 || got[0] != "lane_lock" {
		t.Fatalf("StateLeased.HeldLocks() = %v, want [lane_lock]", got)
	}
	for _, st := range []State{StateFree, StateRetainingCandidate, StateExamining, StateReadOnlyGroup, StatePreserved, StateReclaiming, StateReclaimed} {
		if got := st.HeldLocks(); got != nil {
			t.Fatalf("%s.HeldLocks() = %v, want nil", st, got)
		}
	}
}

func TestLaneLeaseLivenessRejectsMissingTimeoutExit(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile("lane-lease.sm")
	if err != nil {
		t.Fatal(err)
	}
	const timedLease = "state leased wait owner=drain timeout=30m escalate=free locks=lane_lock"
	if strings.Count(string(source), timedLease) != 1 {
		t.Fatalf("expected one timed lease declaration: %q", timedLease)
	}
	mutant := strings.Replace(string(source), timedLease, "state leased locks=lane_lock", 1)
	path := filepath.Join(t.TempDir(), "lane-lease.sm")
	if err := os.WriteFile(path, []byte(mutant), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "go", "run", "-C", "../../../statemap", "./cmd/statemap", "check", "--liveness", "--json", path)
	out, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("mutant check: %v, want exit 1; output: %s", err, out)
	}
	var result check.Result
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("decode check result: %v; stdout: %s; stderr: %s", err, out, exit.Stderr)
	}
	for _, d := range result.Diagnostics {
		if d.Rule == check.RuleLockLiveness && strings.Contains(d.Message, `lock-holding state "leased" requires a timed wait`) {
			return
		}
	}
	t.Fatalf("mutant diagnostics = %+v, want SM007 for leased's missing timeout", result.Diagnostics)
}

func TestLaneLeaseTimeoutSettlesBeforeReclaim(t *testing.T) {
	ctx := t.Context()
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "tillr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	started := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	claim := func(laneID string, timeout time.Duration) (epoch, expiry int64) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			expiry, err = run.ClaimLease(ctx, tx, run.Request{
				RunID: laneID + "-run", ItemID: "item_042", LaneID: laneID, Backend: "muse",
				Command: []string{"/bin/true"}, WorkingDir: ".", TimeoutMS: int(timeout.Milliseconds()),
			}, laneID, started)
			if err != nil {
				return err
			}
			_, h, err := ReadTxSnapshot(tx, laneID, "")
			if err != nil {
				return err
			}
			epoch = h.Epoch
			return nil
		}); err != nil {
			t.Fatalf("claim %s: %v", laneID, err)
		}
		return epoch, expiry
	}
	expiredEpoch, expiry := claim("expired", time.Minute)
	liveEpoch, liveExpiry := claim("live", time.Hour)
	now := time.UnixMilli(expiry)
	write := func(f func(*store.Tx) error) {
		t.Helper()
		if err := s.WriteTx(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	write(func(tx *store.Tx) error {
		releases, err := run.ReapExpiredLeases(ctx, tx, now)
		if err != nil {
			return err
		}
		if len(releases) != 1 || releases[0].LaneID != "expired" || releases[0].Reason != run.ReasonLeaseExpired || releases[0].Result != run.ReleaseReleased || !releases[0].TerminalRecord {
			t.Fatalf("releases = %+v, want the expired lease and its terminal run record only", releases)
		}
		return nil
	})

	// The lane is now free, so only the old generation should reject this move.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := run.TransitionLane(tx, "expired", run.LaneRetentionFree, run.LaneRetentionReclaiming, expiredEpoch, nil, nil, now)
		return err
	})
	var refusal *statemachine.RefusalError
	if !errors.As(err, &refusal) || refusal.Reason != "row is not at the expected state and generation" {
		t.Fatalf("reclaim with pre-reap generation: %v, want generation refusal", err)
	}
	write(func(tx *store.Tx) error {
		st, h, err := ReadTxSnapshot(tx, "expired", "")
		if err != nil {
			return err
		}
		if st != StateFree || h.Epoch != expiredEpoch+1 || h.CurRunID != nil || h.LeasedUntil != nil {
			t.Fatalf("expired lane after reap: state=%s epoch=%d holder=%v expiry=%v", st, h.Epoch, h.CurRunID, h.LeasedUntil)
		}
		for _, laneID := range []string{"live", "expired"} {
			deleted, err := run.ReclaimIdleLane(tx, laneID, now)
			if err != nil {
				return err
			}
			if deleted != (laneID == "expired") {
				t.Fatalf("reclaim %s: deleted=%t, want only expired lane deleted", laneID, deleted)
			}
		}
		return nil
	})
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		_, _, _, _, found, err := run.ReadLaneEpoch(r, "expired")
		if err != nil {
			return err
		}
		if found {
			t.Fatal("expired lane survived committed reclamation")
		}
		state, epoch, holder, until, _, err := run.ReadLaneEpoch(r, "live")
		if err != nil {
			return err
		}
		if state != run.LaneRetentionLeased || epoch != liveEpoch || holder == nil || *holder != "live-run" || until == nil || *until != liveExpiry {
			t.Fatalf("live lease changed: state=%s epoch=%d holder=%v expiry=%v", state, epoch, holder, until)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCyclicStepRefusesNonIncreasingLeaseEpoch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const epoch = 5
	cases := []struct {
		name     string
		from     State
		retState string
		event    Event
		input    func(e int64) any
	}{
		{"lease", StateFree, run.LaneRetentionFree, EventLease, func(e int64) any { return LeaseInput{LaneID: "l1", RunID: "r1", LeaseEpoch: e} }},
		{"retain_candidate", StateLeased, run.LaneRetentionLeased, EventRetainCandidate, func(e int64) any { return RetainCandidateInput{LaneID: "l1", RunID: "r1", LeaseEpoch: e} }},
		{"claim_examination", StateRetainingCandidate, run.LaneRetentionRetainingCandidate, EventClaimExamination, func(e int64) any {
			return ClaimExaminationInput{LaneID: "l1", RunID: "r1", OwnerID: "o1", LeaseEpoch: e}
		}},
		{"handoff_read_only_group", StateExamining, run.LaneRetentionLeased, EventHandoffReadOnlyGroup, func(e int64) any {
			return HandoffReadOnlyGroupInput{LaneID: "l1", CandidateRunID: "r1", GroupID: "g1", LeaseEpoch: e}
		}},
		{"restore_examination", StateReadOnlyGroup, run.LaneRetentionLeased, EventRestoreExamination, func(e int64) any {
			return RestoreExaminationInput{LaneID: "l1", CandidateRunID: "r1", GroupID: "g1", LeaseEpoch: e}
		}},
		{"preserve", StateExamining, run.LaneRetentionExamining, EventPreserve, func(e int64) any { return PreserveInput{LaneID: "l1", RunID: "r1", Reason: "inspect", LeaseEpoch: e} }},
		{"release", StatePreserved, run.LaneRetentionPreserved, EventRelease, func(e int64) any { return ReleaseInput{LaneID: "l1", RunID: "r1", LeaseEpoch: e} }},
		{"begin_reclaim", StateFree, run.LaneRetentionFree, EventBeginReclaim, func(e int64) any { return BeginReclaimInput{LaneID: "l1", LeaseEpoch: e} }},
		{"abort_reclaim", StateReclaiming, run.LaneRetentionReclaiming, EventAbortReclaim, func(e int64) any { return AbortReclaimInput{LaneID: "l1", LeaseEpoch: e} }},
	}
	for _, tc := range cases {
		r1 := "r1"
		for _, stale := range []int64{epoch - 1, epoch} {
			h := &TxHandlers{Found: true, Epoch: epoch, RetState: tc.retState, CurRunID: &r1}
			if tc.name == "restore_examination" {
				h.CurRunID = ptrString("g1")
			}
			if _, err := Step(ctx, tc.from, tc.event, tc.input(stale), h); !errors.Is(err, ErrUndeclaredTransition) {
				t.Fatalf("%s with LeaseEpoch %d: err = %v, want ErrUndeclaredTransition", tc.name, stale, err)
			}
		}
		// A strictly increasing epoch passes the guard; the guard is the only check exercised here.
		h := &TxHandlers{Found: true, Epoch: epoch, RetState: tc.retState, CurRunID: &r1}
		if tc.name == "restore_examination" {
			h.CurRunID = ptrString("g1")
		}
		in := tc.input(epoch + 1)
		if ok := guardFor(t, h, tc.name, in); !ok {
			t.Fatalf("%s with LeaseEpoch %d: guard refused, want accepted", tc.name, epoch+1)
		}
	}
}

func ptrString(s string) *string { return &s }

func guardFor(t *testing.T, h *TxHandlers, name string, in any) bool {
	t.Helper()
	ctx := context.Background()
	var ok bool
	var err error
	switch v := in.(type) {
	case LeaseInput:
		ok, err = h.CanAcquireLease(ctx, v)
	case RetainCandidateInput:
		ok, err = h.HasPendingCandidate(ctx, v)
	case ClaimExaminationInput:
		ok, err = h.CanClaimExamination(ctx, v)
	case HandoffReadOnlyGroupInput:
		ok, err = h.LeaseHeldByCandidateRun(ctx, v)
	case RestoreExaminationInput:
		ok, err = h.LeaseHeldByReadOnlyGroup(ctx, v)
	case PreserveInput:
		ok, err = h.ShouldPreserveLane(ctx, v)
	case ReleaseInput:
		ok, err = h.LeaseMatchesHolder(ctx, v)
	case BeginReclaimInput:
		ok, err = h.LaneEligibleForReclaim(ctx, v)
	case AbortReclaimInput:
		ok, err = h.ReclaimAborted(ctx, v)
	default:
		t.Fatalf("%s: unexpected input %T", name, in)
	}
	if err != nil {
		t.Fatalf("%s guard error: %v", name, err)
	}
	return ok
}
