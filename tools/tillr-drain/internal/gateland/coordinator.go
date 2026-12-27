package gateland

import (
	"context"
	"sort"
	"sync/atomic"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
)

// LaneState holds the in-memory tracking state for one outside-pass
// coordinator (either Step 4 gate or Step 5 land). Callers guard mutations
// under the loop mutex.
type LaneState struct {
	Wake        chan struct{}
	Active      bool
	Runs        map[string]bool
	Items       map[string]int
	Completions uint64
	Timer       func(time.Duration) (<-chan time.Time, func())
}

// Ensure initializes nil channels and maps on a zero-valued LaneState.
func (s *LaneState) Ensure() {
	if s.Wake == nil {
		s.Wake = make(chan struct{}, 1)
	}
	if s.Runs == nil {
		s.Runs = map[string]bool{}
	}
	if s.Items == nil {
		s.Items = map[string]int{}
	}
}

// MarkStart records (itemID, runID) as in flight on this coordinator.
func (s *LaneState) MarkStart(itemID, runID string) {
	s.Ensure()
	s.Runs[runID] = true
	s.Items[itemID]++
}

// MarkDone clears (itemID, runID) from this coordinator's in-flight tracking
// and advances Completions so a pass can detect snapshots taken before the
// coordinator finished.
func (s *LaneState) MarkDone(itemID, runID string) {
	s.MarkUnclaimed(itemID, runID)
	s.Completions++
}

// MarkUnclaimed clears (itemID, runID) from in-flight tracking without advancing
// Completions. A coordinator that exits before claiming its candidate did no work,
// so a pass must not treat its exit as a completion to re-plan against.
func (s *LaneState) MarkUnclaimed(itemID, runID string) {
	delete(s.Runs, runID)
	if n := s.Items[itemID]; n <= 1 {
		delete(s.Items, itemID)
	} else {
		s.Items[itemID] = n - 1
	}
}

// State groups both Step 4 (Gate) and Step 5 (Land) coordinator states so
// drain.Loop holds a single field for both coordinators.
type State struct {
	Gate               LaneState
	Land               LaneState
	GateSem            *GateSemaphore
	preAcquiredPermits map[string]GatePermit
	faultExit          uint32
}

// SetPreAcquiredPermit stores a gate permit acquired ahead of launching an
// examination (e.g., when adopting a live detached gate) so judgeCandidate
// consumes it instead of racing with newly dispatched items. Callers guard
// mutations under the loop mutex.
func (s *State) SetPreAcquiredPermit(runID string, permit GatePermit) {
	if runID == "" {
		return
	}
	if s.preAcquiredPermits == nil {
		s.preAcquiredPermits = map[string]GatePermit{}
	}
	if prev, ok := s.preAcquiredPermits[runID]; ok {
		prev.Release()
	}
	s.preAcquiredPermits[runID] = permit
}

// TakePreAcquiredPermit removes and returns any pre-acquired gate permit for
// runID. Callers guard mutations under the loop mutex.
func (s *State) TakePreAcquiredPermit(runID string) (GatePermit, bool) {
	if runID == "" || s.preAcquiredPermits == nil {
		return GatePermit{}, false
	}
	p, ok := s.preAcquiredPermits[runID]
	if ok {
		delete(s.preAcquiredPermits, runID)
	}
	return p, ok
}

// MarkFaultExit records that the loop is exiting on a fault rather than an
// operator stop, so in-flight detached candidate gates are handed off instead
// of terminated.
func (s *State) MarkFaultExit() {
	atomic.StoreUint32(&s.faultExit, 1)
}

// IsFaultExit reports whether MarkFaultExit has been called on this loop state.
func (s *State) IsFaultExit() bool {
	return atomic.LoadUint32(&s.faultExit) != 0
}

// NewState returns an initialized State with ready wake channels and maps.
func NewState() State {
	var st State
	st.Gate.Ensure()
	st.Land.Ensure()
	return st
}

// HasRun reports whether runID is currently tracked by either coordinator.
func (s *State) HasRun(runID string) bool {
	return s.Gate.Runs[runID] || s.Land.Runs[runID]
}

// HasItem reports whether itemID has an in-flight run on either coordinator.
func (s *State) HasItem(itemID string) bool {
	return s.Gate.Items[itemID] > 0 || s.Land.Items[itemID] > 0
}

// AnyRunning reports whether either coordinator has any in-flight runs.
func (s *State) AnyRunning() bool {
	return len(s.Gate.Runs) > 0 || len(s.Land.Runs) > 0
}

// RunCount returns the sum of tracked run map sizes across both coordinators
// (for capacity hints).
func (s *State) RunCount() int {
	return len(s.Gate.Runs) + len(s.Land.Runs)
}

// SignalWake performs a non-blocking send on ch if non-nil.
func SignalWake(ch chan struct{}) {
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

// RunLoop executes scan immediately, then repeats scan whenever wakeFn's
// channel fires or wait elapses, until ctx is canceled.
func RunLoop(
	ctx context.Context,
	wait time.Duration,
	timerFn func(time.Duration) (<-chan time.Time, func()),
	wakeFn func() <-chan struct{},
	scan func(),
) {
	RunLoopWithSource(ctx, wait, timerFn, wakeFn, func(bool) { scan() })
}

// RunLoopWithSource executes scan(false) immediately, then repeats scan(false)
// when wakeFn's channel fires and scan(true) when the fallback timer elapses,
// until ctx is canceled.
func RunLoopWithSource(
	ctx context.Context,
	wait time.Duration,
	timerFn func(time.Duration) (<-chan time.Time, func()),
	wakeFn func() <-chan struct{},
	scan func(fromFallback bool),
	shouldScan ...func(fromFallback bool) bool,
) {
	scan(false)
	for ctx.Err() == nil {
		var timerC <-chan time.Time
		var stopTimer func()
		if timerFn != nil {
			timerC, stopTimer = timerFn(wait)
		} else {
			timer := time.NewTimer(wait)
			timerC, stopTimer = timer.C, func() { timer.Stop() }
		}

		var wake <-chan struct{}
		if wakeFn != nil {
			wake = wakeFn()
		}

		select {
		case <-ctx.Done():
			stopTimer()
			return
		case <-wake:
			stopTimer()
			if len(shouldScan) == 0 || shouldScan[0](false) {
				scan(false)
			}
		case <-timerC:
			stopTimer()
			if len(shouldScan) == 0 || shouldScan[0](true) {
				scan(true)
			}
		}
	}
}

// Eligibility carries the pure boolean and identifier fields needed to decide
// whether a pending candidate is eligible for Step 4 (gate) or Step 5 (land).
type Eligibility struct {
	Done                bool
	HasCandidate        bool
	Gated               bool
	HasDirtyHold        bool
	HasRedCapHold       bool
	HasRepairHold       bool
	LaneReleased        bool
	NeedsStage          bool
	ReopenedPausedJudge bool
	HasNoChange         bool
	HasExaminer         bool
	Examining           bool
	RunID               string
	LaneID              string
}

// GateEligible reports whether e describes an unclaimed, un-gated candidate
// ready for Step 4 (tillr-gate) on its own worktree.
func GateEligible(e Eligibility, wantRunID string) bool {
	if e.Done || !e.HasCandidate {
		return false
	}
	if e.Gated || e.HasDirtyHold || e.HasRedCapHold || e.HasRepairHold {
		return false
	}
	if e.LaneReleased || e.NeedsStage || e.ReopenedPausedJudge {
		return false
	}
	if e.HasNoChange {
		return false
	}
	if e.HasExaminer || e.Examining {
		return false
	}
	if e.RunID == "" || e.LaneID == "" {
		return false
	}
	if wantRunID != "" && e.RunID != wantRunID {
		return false
	}
	return true
}

// LandEligible reports whether e describes an unclaimed, already-gated
// candidate ready for Step 5 (tillr-land) on its own worktree.
func LandEligible(e Eligibility, wantRunID string) bool {
	if e.Done || !e.HasCandidate {
		return false
	}
	if !e.Gated && !e.HasDirtyHold && !e.HasRedCapHold {
		return false
	}
	if e.HasRepairHold {
		return false
	}
	if e.LaneReleased || e.NeedsStage || e.ReopenedPausedJudge {
		return false
	}
	if e.HasExaminer || e.Examining {
		return false
	}
	if e.RunID == "" || e.LaneID == "" {
		return false
	}
	if wantRunID != "" && e.RunID != wantRunID {
		return false
	}
	return true
}

// GateCandidate identifies a candidate ready for Step 4 gating.
type GateCandidate struct {
	ItemID   string
	RunID    string
	ReadySeq int64
}

// SortGateCandidates sorts candidates in FIFO order by ReadySeq (when > 0),
// then deterministically by ItemID and RunID.
func SortGateCandidates(candidates []GateCandidate) {
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.ReadySeq != b.ReadySeq {
			if a.ReadySeq > 0 && b.ReadySeq > 0 {
				return a.ReadySeq < b.ReadySeq
			}
			if a.ReadySeq > 0 || b.ReadySeq > 0 {
				return a.ReadySeq > 0
			}
		}
		if a.ItemID != b.ItemID {
			return a.ItemID < b.ItemID
		}
		return a.RunID < b.RunID
	})
}

// LandCandidate identifies a gated candidate ready for FIFO Step 5 landing.
type LandCandidate struct {
	ItemID   string
	RunID    string
	GatedSeq int64
}

// SortLandCandidates orders gated candidates FIFO by GatedSeq, breaking ties
// by ItemID then RunID.
func SortLandCandidates(candidates []LandCandidate) {
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].GatedSeq != candidates[j].GatedSeq {
			return candidates[i].GatedSeq < candidates[j].GatedSeq
		}
		if candidates[i].ItemID != candidates[j].ItemID {
			return candidates[i].ItemID < candidates[j].ItemID
		}
		return candidates[i].RunID < candidates[j].RunID
	})
}

// ReadItemStates reads item_id -> state for all items in the store.
func ReadItemStates(r *store.Reader) (map[string]string, error) {
	rows, err := r.Query(`SELECT item_id, state FROM items`)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	defer rows.Close()
	states := map[string]string{}
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			return nil, storelog.ReadFailure(err)
		}
		states[id] = state
	}
	if err := rows.Err(); err != nil {
		return nil, storelog.ReadFailure(err)
	}
	return states, nil
}

// ReadGatedSeqs returns the latest event sequence number for each run with an
// event of the given kind (candidateGatedKind), used for FIFO landing order.
func ReadGatedSeqs(r *store.Reader, kind string) (map[string]int64, error) {
	events, err := r.EventsOfKind(0, kind)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	seqs := make(map[string]int64, len(events))
	for _, e := range events {
		if e.Kind == kind && e.ObjectType == "run" && e.ObjectID != nil {
			seqs[*e.ObjectID] = e.Seq
		}
	}
	return seqs, nil
}

// ReadCandidateReadySeqs returns the earliest event sequence number for each
// run across the given candidate-readiness event kinds, used for FIFO gate order.
func ReadCandidateReadySeqs(r *store.Reader, kinds ...string) (map[string]int64, error) {
	seqs := make(map[string]int64)
	for _, kind := range kinds {
		events, err := r.EventsOfKind(0, kind)
		if err != nil {
			return nil, storelog.ReadFailure(err)
		}
		for _, e := range events {
			if e.Kind == kind && e.ObjectType == "run" && e.ObjectID != nil {
				if prev, ok := seqs[*e.ObjectID]; !ok || e.Seq < prev {
					seqs[*e.ObjectID] = e.Seq
				}
			}
		}
	}
	return seqs, nil
}
