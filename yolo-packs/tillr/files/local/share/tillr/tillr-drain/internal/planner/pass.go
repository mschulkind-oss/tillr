package planner

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"slices"
	"sync/atomic"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/heavyproof"
	"github.com/mschulkind-oss/tillr-drain/internal/judgesettle"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/pendingprojection"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/stager"
	"github.com/mschulkind-oss/tillr-drain/internal/steps"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// ResumedSegment is set only by the validated, deduplicated run.resume fold.
// The runs row still describes the previous finish until this segment ends.
type ResumedSegment struct {
	Seq                 int64
	At                  time.Time
	ItemID, RunID, Lane string
}

type PendingWork struct {
	Resumes        map[string]ResumedSegment `json:"-"`
	LoopID         string                    `json:"loop_id,omitempty"`
	Examining      bool                      `json:"examining,omitempty"`
	Ready          bool                      `json:"ready,omitempty"`
	Staged         bool                      `json:"staged,omitempty"`
	Gated          bool                      `json:"-"`
	JudgeLanded    bool                      `json:"-"`
	ParentRunID    string                    `json:"parent_run_id,omitempty"`
	GateStall      *GateStallHold            `json:"gate_stall,omitempty"`
	DirtyHold      *DirtyHold                `json:"dirty_hold,omitempty"`
	RedCapHold     *RedCapHold               `json:"red_cap_hold,omitempty"`
	RepairHold     *RepairHold               `json:"repair_hold,omitempty"`
	Decision       Decision                  `json:"decision"`
	Examiner       *procguard.LoopOwner      `json:"examination_owner,omitempty"`
	Owner          *procguard.LoopOwner      `json:"loop_owner,omitempty"`
	BaseSHA        string                    `json:"base_sha"`
	Candidate      *judgesettle.Candidate    `json:"candidate,omitempty"`
	Done           bool                      `json:"-"`
	Orphaned       bool                      `json:"-"`
	BoundaryFailed bool                      `json:"boundary_failed,omitempty"`
	LaneReleased   bool                      `json:"lane_released,omitempty"`
	Optimistic     bool                      `json:"-"` // shadow claim, not folded from the store
	LaneKeepReason string                    `json:"lane_keep_reason,omitempty"`
	HeldFence      string                    `json:"held_fence,omitempty"`
	HeldStage      *stager.HeldLaneStage     `json:"held_stage,omitempty"`
	NeedsStage     bool                      `json:"needs_stage,omitempty"`
	ReleasePending string                    `json:"release_pending,omitempty"`
	// CutoffHold is the milestone-cutoff hold for this item, precomputed by the planning pass
	// from the cutoff it already loaded. Nil means not precomputed: the pending decision then
	// reads the stored cutoff for this one item.
	CutoffHold *string `json:"-"`

	ResumeAfterRestart    bool      `json:"-"`
	InterruptedProvenance string    `json:"-"`
	RunLost               string    `json:"-"`
	DesignQuotaBackend    string    `json:"-"`
	ReopenedPausedJudge   bool      `json:"-"`
	LaneBusyByOther       bool      `json:"-"`
	ReopenedHeadSHA       string    `json:"-"`
	ReopenedBaseSHA       string    `json:"-"`
	ReopenedWriterRunID   string    `json:"-"`
	ConflictHeadSHA       string    `json:"-"`
	ConflictTrunkSHA      string    `json:"-"`
	ConflictPaths         []string  `json:"-"`
	StagedWorktree        string    `json:"-"`
	StagedRequestPath     string    `json:"-"`
	ExaminationStartedAt  time.Time `json:"-"`
	ClaimSeq              int64     `json:"-"`
}

func ReadPending(r *store.Reader) (map[string]*PendingWork, error) {
	works, _, err := ReadPendingHistory(r)
	return works, err
}

// PendingHistoryKinds are the kinds ReadPendingHistory folds, and the only ones it reads: it
// runs inside write transactions, where a read of the whole log (mostly worker records) held
// the write lock past a landing's busy timeout on 2026-11-19 (whole_log_test.go).
// TestEveryFoldReadsTheKindsItSelects holds this list to the fold's cases.
var PendingHistoryKinds = pendingprojection.Kinds

// PendingFolds counts full pending-history folds in this process: observation
// for tests that keep an application's fold in its read phase.
var PendingFolds atomic.Int64

// countPendingFold counts one full fold globally and on the store's cache entry.
func countPendingFold(r *store.Reader) {
	PendingFolds.Add(1)
	path := r.StorePath()
	if path == "" {
		path, _ = runhistory.ReaderStorePath(r)
	}
	if path != "" {
		PendingHistoryCacheFor(path).Folds.Add(1)
	}
}

// PendingDeltaFoldHook observes the fold itself, including incremental reads.
var PendingDeltaFoldHook func()

var (
	reopenPausedJudgeUnreadableSnapshotFn func(*store.Reader, *PendingHistoryState, bool) (*PendingHistoryState, []string, error)
	reopenPausedJudgeUnreadableForItemsFn func(*store.Reader, *PendingHistoryState, []string) error
)

// RegisterReopenPausedJudgeUnreadable wires the paused-judge-unreadable reopening
// callbacks from drain until paused_judge_unreadable.go is extracted.
func RegisterReopenPausedJudgeUnreadable(
	snapshot func(*store.Reader, *PendingHistoryState, bool) (*PendingHistoryState, []string, error),
	forItems func(*store.Reader, *PendingHistoryState, []string) error,
) {
	reopenPausedJudgeUnreadableSnapshotFn = snapshot
	reopenPausedJudgeUnreadableForItemsFn = forItems
}

func readProjectedPendingEvents(r *store.Reader, itemIDs, runIDs []string) ([]event.Event, error) {
	events, err := pendingprojection.ReadEvents(r, itemIDs)
	if err != nil || len(events) != 0 {
		return events, err
	}
	if len(itemIDs) != 0 || len(runIDs) != 0 {
		objectIDs := append(append([]string(nil), itemIDs...), runIDs...)
		return r.EventsForObjects(0, objectIDs, PendingHistoryKinds...)
	}
	// The unscoped read is complete as ReadEvents returns it: the active items' work and their
	// unprojected history, read per item. That holds even without a projection watermark, so
	// the log is never folded from seq 0 here, which would revisit terminal history.
	return events, nil
}

// ReadPendingHistory returns the folded pending-work maps keyed by item and by run.
func ReadPendingHistory(r *store.Reader) (map[string]*PendingWork, map[string]*PendingWork, error) {
	state, err := ReadPendingHistoryState(r)
	if err != nil {
		return nil, nil, err
	}
	return state.Works, state.ByRun, nil
}

func ReadPendingHistoryWithClassifier(r *store.Reader, classify func(checkresult.Observation) checkresult.Result) (map[string]*PendingWork, map[string]*PendingWork, error) {
	if classify == nil {
		return ReadPendingHistory(r)
	}
	state := NewPendingHistoryState()
	events, err := readProjectedPendingEvents(r, nil, nil)
	if err != nil {
		return nil, nil, err
	}
	if err := FoldPendingHistoryWithMeta(r, 0, state, events, &PendingFoldMeta{Classify: classify}); err != nil {
		return nil, nil, err
	}
	return state.Works, state.ByRun, nil
}

// PendingCheckoutLanes uses only the current dispatch for each open item.
// A resumed segment can own the checkout before it publishes a new candidate.
func PendingCheckoutLanes(r *store.Reader, itemIDs []string) (map[string]bool, error) {
	if len(itemIDs) == 0 {
		return nil, nil
	}
	runIDs, err := readScopedRunIDs(r, itemIDs, true)
	if err != nil {
		return nil, err
	}
	works, _, err := ReadPendingHistoryForItems(r, itemIDs, runIDs)
	if err != nil {
		return nil, err
	}
	lanes := map[string]bool{}
	for _, id := range itemIDs {
		if w := works[id]; w != nil && w.Decision.LaneID == id && !w.Done && !w.LaneReleased && !w.NeedsStage {
			lanes[id] = true
		}
	}
	return lanes, nil
}

// ReadPendingHistoryForItems folds active work and outstanding terminal work for
// itemIDs. runIDs supports callers using the legacy event lookup.
func ReadPendingHistoryForItems(r *store.Reader, itemIDs, runIDs []string) (map[string]*PendingWork, map[string]*PendingWork, error) {
	countPendingFold(r)
	state := NewPendingHistoryState()
	if len(itemIDs) == 0 && len(runIDs) == 0 {
		return state.Works, state.ByRun, nil
	}
	events, err := readProjectedPendingEvents(r, itemIDs, runIDs)
	if err != nil {
		return nil, nil, err
	}
	if len(events) > 0 {
		if err := FoldPendingHistory(r, 0, state, events); err != nil {
			return nil, nil, err
		}
	}
	if reopenPausedJudgeUnreadableForItemsFn != nil {
		if err := reopenPausedJudgeUnreadableForItemsFn(r, state, itemIDs); err != nil {
			return nil, nil, err
		}
	}
	return state.Works, state.ByRun, nil
}

type PendingHistoryState struct {
	Works, ByRun       map[string]*PendingWork
	ByParent           map[string][]*PendingWork
	Judged, Discarded  map[string]bool
	Segments           map[[32]byte]struct{}
	ClearedSettleFault map[string]bool
}

func NewPendingHistoryState() *PendingHistoryState {
	return &PendingHistoryState{
		Works: map[string]*PendingWork{}, ByRun: map[string]*PendingWork{},
		ByParent: map[string][]*PendingWork{},
		Judged:   map[string]bool{}, Segments: map[[32]byte]struct{}{}, Discarded: map[string]bool{},
		ClearedSettleFault: map[string]bool{},
	}
}

func resumeSegmentKey(objectID string, tsMillis int64, payload []byte) [32]byte {
	h := sha256.New()
	_, _ = h.Write([]byte(objectID))
	var ts [8]byte
	binary.LittleEndian.PutUint64(ts[:], uint64(tsMillis))
	_, _ = h.Write(ts[:])
	_, _ = h.Write(payload)
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func removeByParent(byParent map[string][]*PendingWork, work *PendingWork) {
	if work == nil || work.ParentRunID == "" {
		return
	}
	list := byParent[work.ParentRunID]
	if len(list) == 0 {
		return
	}
	out := list[:0]
	for _, item := range list {
		if item != work {
			out = append(out, item)
		}
	}
	if len(out) == 0 {
		delete(byParent, work.ParentRunID)
		return
	}
	clear(list[len(out):])
	byParent[work.ParentRunID] = out
}

// compactDoneWork strips heavy transient, report, and prompt fields from a completed
// PendingWork while keeping all identity, attempt, seat, lane, workflow-stage-shape,
// and candidate metadata needed by history lookups and reopen paths.
func compactDoneWork(work *PendingWork) {
	if work == nil {
		return
	}
	work.Resumes = nil
	work.ConflictPaths = nil
	work.GateStall = nil
	work.DirtyHold = nil
	work.RedCapHold = nil
	work.RepairHold = nil
	work.HeldStage = nil
	work.StagedWorktree = ""
	work.StagedRequestPath = ""
	d := &work.Decision
	d.PreviousReport = ""
	d.RewritePreviousReport = ""
	d.UnreadFooter = ""
	d.Returned = nil
	d.RetryCandidate = nil
	d.RepeatedUnfixed = nil
	d.Cause = nil
	d.DiagnosisProbeFailure = nil
	d.LeftUndone = nil
	d.LeftUndoneCandidate = nil
	d.LeftUndoneWorkflow = nil
	d.RewriteWorkflow = nil
	d.RewriteCandidate = nil
	d.SplitCall = nil
	d.RewriteCall = nil
	d.SplitDonor = nil
	d.Inputs = nil
	if d.RunRequest != nil && d.RunRequest.ResumePrompt != "" {
		req := *d.RunRequest
		req.ResumePrompt = ""
		d.RunRequest = &req
	}
	d.Workflow = DehydrateWorkflowPrompts(d.Workflow)
	for i := range d.Parallel {
		d.Parallel[i].PreviousReport = ""
		d.Parallel[i].RewritePreviousReport = ""
		d.Parallel[i].UnreadFooter = ""
		d.Parallel[i].Returned = nil
		d.Parallel[i].RetryCandidate = nil
		d.Parallel[i].RepeatedUnfixed = nil
		d.Parallel[i].Cause = nil
		d.Parallel[i].DiagnosisProbeFailure = nil
		d.Parallel[i].Inputs = nil
		if d.Parallel[i].RunRequest != nil && d.Parallel[i].RunRequest.ResumePrompt != "" {
			req := *d.Parallel[i].RunRequest
			req.ResumePrompt = ""
			d.Parallel[i].RunRequest = &req
		}
		d.Parallel[i].Workflow = DehydrateWorkflowPrompts(d.Parallel[i].Workflow)
	}
	if work.Candidate != nil {
		work.Candidate.RefusalDetail = ""
		work.Candidate.FlakeClaims = nil
		work.Candidate.BlockConflict = nil
		work.Candidate.SplitCall = nil
		work.Candidate.RewriteCall = nil
		work.Candidate.RedHeavyPassed = nil
		work.Candidate.RedHeavyFixers = nil
		work.Candidate.ReplayCheckLogs = nil
		work.Candidate.FastReturnGate = nil
		work.Candidate.EvaluatorInputs = nil
		work.Candidate.RequiredFailures = nil
		work.Candidate.ArtifactLocators = nil
		work.Candidate.WorkPaths = nil
	}
}

func ReadPendingHistoryState(r *store.Reader) (*PendingHistoryState, error) {
	return ReadPendingHistoryStateWithHook(r, nil)
}

func ReadPendingHistoryStateWithHook(r *store.Reader, hook func()) (*PendingHistoryState, error) {
	countPendingFold(r)
	if hook != nil {
		hook()
	}
	return ReadPendingHistoryStateCached(r)
}

// FoldPendingHistory extends a private state with ordered events, or reads the
// relevant kinds after seq if no events were supplied.
func FoldPendingHistory(r *store.Reader, seq int64, s *PendingHistoryState, events []event.Event) error {
	return FoldPendingHistoryWithMeta(r, seq, s, events, nil)
}

type PendingFoldMeta struct {
	COW      bool
	State    *PendingHistoryState
	Last     event.Event
	Count    int
	Classify func(checkresult.Observation) checkresult.Result
}

func FoldPendingHistoryWithMeta(r *store.Reader, seq int64, s *PendingHistoryState, events []event.Event, meta *PendingFoldMeta) error {
	if PendingDeltaFoldHook != nil {
		PendingDeltaFoldHook()
	}
	if events == nil {
		var err error
		if seq == 0 {
			events, err = readProjectedPendingEvents(r, nil, nil)
		} else {
			events, err = r.EventsOfKind(seq, PendingHistoryKinds...)
		}
		if err != nil {
			return err
		}
	}
	if len(events) == 0 {
		if meta != nil {
			meta.State = s
		}
		return nil
	}
	if meta != nil && meta.COW {
		s = ClonePendingHistoryForDelta(s, events)
	}
	if s.ByParent == nil {
		s.ByParent = map[string][]*PendingWork{}
		for _, w := range s.Works {
			if w != nil && !w.Done && w.Ready && w.ParentRunID != "" {
				s.ByParent[w.ParentRunID] = append(s.ByParent[w.ParentRunID], w)
			}
		}
	}
	runhistory.PendingEventsFolded.Add(int64(len(events)))
	if path, err := runhistory.ReaderStorePath(r); err == nil && path != "" {
		PendingHistoryCacheFor(path).EventsFolded.Add(int64(len(events)))
	}
	if s.ClearedSettleFault == nil {
		s.ClearedSettleFault = map[string]bool{}
	}
	if s.Segments == nil {
		s.Segments = map[[32]byte]struct{}{}
	}
	works, byRun, byParent, judged, segments, discarded, clearedSettleFault := s.Works, s.ByRun, s.ByParent, s.Judged, s.Segments, s.Discarded, s.ClearedSettleFault
	var needsHydrate map[*PendingWork]struct{}
	markHydrate := func(w *PendingWork) {
		if w == nil {
			return
		}
		if needsHydrate == nil {
			needsHydrate = map[*PendingWork]struct{}{}
		}
		needsHydrate[w] = struct{}{}
	}
	for _, e := range events {
		if e.ObjectID == nil {
			continue
		}
		switch e.Kind {
		case runhistory.DispatchStartedKind, flowgraph.NodeAdvancedKind, flowgraph.GraphChangedKind:
			var work PendingWork
			if err := json.Unmarshal(e.Payload, &work); err != nil {
				return err
			}
			if work.Candidate != nil {
				work.Candidate.Request, work.Candidate.Seat = work.Decision.RunRequest, work.Decision.Seat
			}
			if work.Examining || work.Examiner != nil {
				work.ExaminationStartedAt = e.At
			}
			if prev := works[work.Decision.ItemID]; prev != nil && !prev.Done && prev.Decision.Attempt == work.Decision.Attempt && prev.ClaimSeq > 0 {
				work.ClaimSeq = prev.ClaimSeq
			} else {
				work.ClaimSeq = e.Seq
			}
			works[work.Decision.ItemID] = &work
			byRun[*e.ObjectID] = &work
			if !work.Done && work.Ready && work.ParentRunID != "" {
				byParent[work.ParentRunID] = append(byParent[work.ParentRunID], &work)
			}
			if work.Done {
				compactDoneWork(&work)
			} else {
				markHydrate(&work)
			}
			// Every sibling belongs to this pending set. Standalone continuation
			// may name any one of them, not just the primary dispatch run.
			for _, node := range ParallelNodes(work.Decision) {
				if node.RunRequest != nil {
					byRun[node.RunRequest.RunID] = &work
				}
			}
		case storelog.GateVerdictKind, storelog.LegacyGateVerdictKind:
			if e.ObjectType == "run" {
				judged[*e.ObjectID] = true
				if work := byRun[*e.ObjectID]; work != nil && work.GateStall != nil {
					var verdict struct {
						Result string                       `json:"result"`
						Checks []gatespans.StallObservation `json:"checks"`
					}
					if err := json.Unmarshal(e.Payload, &verdict); err != nil {
						return err
					}
					classify := checkresult.Classify
					if meta != nil && meta.Classify != nil {
						classify = meta.Classify
					}
					runRes := classify(checkresult.Observation{
						Source: checkresult.ResultWord,
						Word:   verdict.Result,
					})
					if runRes.Outcome == checkresult.Unknown && runRes.Detail == checkresult.DetailStalled {
						for _, check := range verdict.Checks {
							res := classify(checkresult.Observation{
								Check:  check.CheckID,
								Source: checkresult.ResultWord,
								Word:   check.Result,
							})
							if res.Outcome == checkresult.Unknown && res.Detail == checkresult.DetailStalled {
								work.GateStall.SecondObservations = append(work.GateStall.SecondObservations, check)
							}
						}
					}
				}
			}
		case "land.landing":
			var landing struct {
				RunID         string   `json:"run_id"`
				Result        string   `json:"result"`
				HeadSHA       string   `json:"head_sha"`
				TrunkBefore   string   `json:"trunk_before"`
				TrunkAfter    string   `json:"trunk_after"`
				ConflictPaths []string `json:"conflict_paths"`
			}
			if err := json.Unmarshal(e.Payload, &landing); err != nil {
				return err
			}
			judged[landing.RunID] = true
			if work := byRun[landing.RunID]; work != nil {
				if landing.Result == steps.LandSquashConflict {
					trunk := landing.TrunkAfter
					if trunk == "" {
						trunk = landing.TrunkBefore
					}
					work.ConflictHeadSHA = landing.HeadSHA
					work.ConflictTrunkSHA = trunk
					work.ConflictPaths = slices.Clone(landing.ConflictPaths)
				} else {
					work.ConflictHeadSHA = ""
					work.ConflictTrunkSHA = ""
					work.ConflictPaths = nil
				}
			}
		case run.ResumeKind:
			// Exec emits this in the claim transaction, after run.allocate and
			// before the continued process starts. A terminal record alone is
			// not continuation authorization. Replayed segment events must not
			// undo a later examination of that same segment.
			var segment struct {
				Request   *run.Request `json:"request,omitempty"`
				RunID     string       `json:"run_id"`
				ItemID    string       `json:"item_id"`
				LaneID    string       `json:"lane_id"`
				Backend   string       `json:"backend"`
				SessionID string       `json:"session_id"`
				ResumedAt string       `json:"resumed_at"`
			}
			if err := json.Unmarshal(e.Payload, &segment); err != nil {
				return err
			}
			key := resumeSegmentKey(*e.ObjectID, e.At.UnixMilli(), e.Payload)
			if _, seen := segments[key]; seen {
				continue
			}
			segments[key] = struct{}{}
			work := byRun[*e.ObjectID]
			if e.ObjectType != "run" || work == nil || judged[*e.ObjectID] || work.Gated || work.Decision.RunRequest == nil {
				continue
			}
			req := work.Decision.RunRequest
			for _, node := range ParallelNodes(work.Decision) {
				if node.RunRequest != nil && node.RunRequest.RunID == *e.ObjectID {
					req = node.RunRequest
					break
				}
			}
			if segment.RunID != req.RunID || segment.ItemID != req.ItemID || segment.LaneID != work.Decision.LaneID || !run.IsSessionID(segment.SessionID) || segment.ResumedAt == "" {
				continue
			}
			if segment.Request != nil && segment.Backend != req.Backend && QuotaSingleRun(work.Decision) {
				next := *segment.Request
				if next.RunID == req.RunID && next.ItemID == req.ItemID && next.LaneID == req.LaneID && next.Backend == segment.Backend && next.Resume && next.FreshSession {
					next.Resume, next.FreshSession, next.ResumePrompt = false, false, ""
					work.Decision.RunRequest = &next
					req = &next
				}
			}
			if segment.Backend != req.Backend {
				continue
			}
			if work.Resumes == nil {
				work.Resumes = map[string]ResumedSegment{}
			}
			work.Resumes[req.RunID] = ResumedSegment{Seq: e.Seq, At: e.At, ItemID: segment.ItemID, RunID: segment.RunID, Lane: segment.LaneID}
			resumingOwner := work.Examiner
			if resumingOwner == nil {
				resumingOwner = work.Owner
			}
			if work.Done {
				// Standalone resume after examination settled stays unowned.
				resumingOwner = nil
			}
			work.Done, work.Orphaned, work.Examining, work.ResumeAfterRestart, work.InterruptedProvenance, work.RunLost = false, false, false, false, "", ""
			work.Owner, work.Examiner, work.Candidate, work.DirtyHold, work.RepairHold, work.GateStall = resumingOwner, nil, nil, nil, nil, nil
			work.ExaminationStartedAt = time.Time{}
			markHydrate(work)
		case runhistory.ExaminationClaimedKind:
			if work := byRun[*e.ObjectID]; work != nil {
				if err := json.Unmarshal(e.Payload, &work.Owner); err != nil {
					return err
				}
				work.Examining = true
				work.ExaminationStartedAt = e.At
			}
		case runhistory.ExaminationReleasedKind:
			if work := byRun[*e.ObjectID]; work != nil {
				work.Examining = false
				if work.Examiner == nil {
					work.ExaminationStartedAt = time.Time{}
				}
			}
			for _, work := range byParent[*e.ObjectID] {
				if works[work.Decision.ItemID] == work && work.Ready && work.ParentRunID == *e.ObjectID {
					work.Examining = false
					if work.Examiner == nil {
						work.ExaminationStartedAt = time.Time{}
					}
				}
			}
		case runhistory.CandidateReadyKind, runhistory.CandidateRetirementKind, runhistory.CandidatePreparedKind:
			if work := byRun[*e.ObjectID]; work != nil {
				var c judgesettle.Candidate
				if err := json.Unmarshal(e.Payload, &c); err != nil {
					return err
				}
				c.Request = work.Decision.RunRequest
				c.Seat = work.Decision.Seat
				work.Candidate = &c
				// A newer candidate record is a rebased or re-prepared candidate; an
				// earlier gate or judge verdict was for the pre-rebase head.
				work.Gated, work.JudgeLanded = false, false
				if clearedSettleFault[*e.ObjectID] {
					work.Done = false
					work.Examining = false
					work.Examiner = nil
					work.ExaminationStartedAt = time.Time{}
					markHydrate(work)
				}
			}
		case runhistory.CandidateCarriedKind:
			// A carried candidate is the same work on a rewritten trunk. Older events from
			// rewrite-history omit gate_binding_changed and retain the historical full-reset
			// behavior. A false marker only advances observed_trunk because the base/head pair
			// did not change; preserve its gate instead of scheduling a redundant post-rewrite gate.
			if work := byRun[*e.ObjectID]; work != nil {
				var c judgesettle.Candidate
				if err := json.Unmarshal(e.Payload, &c); err != nil {
					return err
				}
				var marker struct {
					GateBindingChanged *bool `json:"gate_binding_changed"`
				}
				if err := json.Unmarshal(e.Payload, &marker); err != nil {
					return err
				}
				c.Request, c.Seat = work.Decision.RunRequest, work.Decision.Seat
				work.BaseSHA = c.BaseSHA
				work.Candidate = &c
				work.Examining, work.Examiner, work.ExaminationStartedAt = false, nil, time.Time{}
				if marker.GateBindingChanged != nil && !*marker.GateBindingChanged {
					break
				}
				work.Gated, work.JudgeLanded = false, false
				// Pre-rewrite holds and conflict/reopen bindings described the old trunk and
				// gate; clearing them lets the carried pair start a fresh gate/land evaluation (D-RHV2).
				work.DirtyHold, work.RedCapHold, work.RepairHold, work.GateStall = nil, nil, nil, nil
				work.ConflictHeadSHA, work.ConflictTrunkSHA, work.ConflictPaths = "", "", nil
				work.ReopenedHeadSHA, work.ReopenedBaseSHA = "", ""
			}
		case runhistory.CandidateRewriteConflictKind:
			// A candidate that conflicted during trunk-history rewrite replay is discarded
			// so only that item returns to a worker on the new trunk.
			if work := byRun[*e.ObjectID]; work != nil {
				work.Done = true
				work.Candidate = nil
				work.Gated, work.JudgeLanded, work.Examining, work.Examiner = false, false, false, nil
				work.ExaminationStartedAt = time.Time{}
				removeByParent(byParent, work)
				compactDoneWork(work)
				delete(needsHydrate, work)
			}
		case JudgeLandedKind:
			if work := byRun[*e.ObjectID]; work != nil {
				var c judgesettle.Candidate
				if err := json.Unmarshal(e.Payload, &c); err != nil {
					return err
				}
				c.Request, c.Seat = work.Decision.RunRequest, work.Decision.Seat
				work.Candidate, work.Gated, work.JudgeLanded = &c, true, true
				work.DirtyHold, work.RedCapHold, work.RepairHold = nil, nil, nil
			}
		case CandidateGatedKind:
			if work := byRun[*e.ObjectID]; work != nil {
				var c judgesettle.Candidate
				if err := json.Unmarshal(e.Payload, &c); err != nil {
					return err
				}
				c.Request, c.Seat = work.Decision.RunRequest, work.Decision.Seat
				work.Candidate, work.Gated, work.GateStall = &c, true, nil
			}
		case storelog.BoundaryCheckKind:
			var check storelog.BoundaryCheckPayload
			if err := json.Unmarshal(e.Payload, &check); err != nil {
				return err
			}
			if !check.Clean {
				// Continuation checks have segment identities; the payload retains
				// the attempt's run identity, including standalone resume checks.
				for _, ref := range check.Runs {
					if work := byRun[ref.RunID]; work != nil {
						work.BoundaryFailed = true
					}
				}
			}
		case runhistory.LoopOrphanedKind:
			if work := byRun[*e.ObjectID]; work != nil {
				var interrupted runhistory.OrphanedRunEffect
				if err := json.Unmarshal(e.Payload, &interrupted); err != nil {
					return err
				}
				work.Orphaned, work.ResumeAfterRestart, work.InterruptedProvenance, work.RunLost = true, interrupted.ResumeAfterRestart, interrupted.Provenance, interrupted.RunLost
			}
		case heavyproof.RedCapHeldKind:
			if work := byRun[*e.ObjectID]; work != nil {
				var hold RedCapHold
				if err := json.Unmarshal(e.Payload, &hold); err != nil {
					return err
				}
				hold.Candidate.Request, hold.Candidate.Seat = work.Decision.RunRequest, work.Decision.Seat
				work.RedCapHold, work.Candidate, work.Gated = &hold, &hold.Candidate, true
			}
		case CandidateDiscardedKind:
			// A discarded candidate's holds speak no more, including a replayed one.
			discarded[*e.ObjectID] = true
			if work := byRun[*e.ObjectID]; work != nil {
				work.DirtyHold, work.RedCapHold, work.RepairHold, work.GateStall = nil, nil, nil, nil
			}
		case lanepool.DirtyHeldKind:
			if work := byRun[*e.ObjectID]; work != nil && !discarded[*e.ObjectID] {
				var hold DirtyHold
				if err := json.Unmarshal(e.Payload, &hold); err != nil {
					return err
				}
				work.DirtyHold = &hold
				work.Candidate = &hold.Candidate
			}
		case gatespans.GateStallHeldKind:
			if work := byRun[*e.ObjectID]; work != nil {
				var hold GateStallHold
				if err := json.Unmarshal(e.Payload, &hold); err != nil {
					return err
				}
				hold.Candidate.Request, hold.Candidate.Seat = work.Decision.RunRequest, work.Decision.Seat
				work.GateStall, work.Candidate = &hold, &hold.Candidate
			}
		case RepairHeldKind:
			if work := byRun[*e.ObjectID]; work != nil && !discarded[*e.ObjectID] {
				var hold RepairHold
				if err := json.Unmarshal(e.Payload, &hold); err != nil {
					return err
				}
				work.RepairHold = &hold
			}
		case runhistory.ItemFaultClearedKind:
			var fault runhistory.ItemFault
			if err := json.Unmarshal(e.Payload, &fault); err != nil {
				return err
			}
			if work := byRun[fault.RunID]; work != nil && fault.Reason == drainmodel.StopHostBoundaryViolation {
				work.BoundaryFailed = false
			}
			if work := byRun[fault.RunID]; work != nil && fault.Reason == gatespans.ReasonGateStalled {
				work.GateStall = nil
			}
			if fault.Reason == runhistory.ReasonSettleFailed && fault.RunID != "" {
				// A run settled as item-already-terminal stays settled: clearing its hold
				// never reopens its examination.
				terminal := false
				if r != nil {
					var err error
					if terminal, err = runhistory.RunTerminalSettled(r, fault.RunID); err != nil {
						return err
					}
				}
				if !terminal {
					clearedSettleFault[fault.RunID] = true
					if work := byRun[fault.RunID]; work != nil && work.Candidate != nil {
						work.Examining = false
						work.Examiner = nil
						work.ExaminationStartedAt = time.Time{}
						work.Gated = false
						if work.Done {
							work.Done = false
							work.LaneReleased = true
							markHydrate(work)
						}
					}
				}
			}
		case runhistory.ExaminationOwnerKind:
			if work := byRun[*e.ObjectID]; work != nil {
				if err := json.Unmarshal(e.Payload, &work.Examiner); err != nil {
					return err
				}
				if work.Examiner != nil {
					work.ExaminationStartedAt = e.At
				} else if !work.Examining {
					work.ExaminationStartedAt = time.Time{}
				}
			}
		case stager.CandidateReleaseStartedKind, stager.CandidateLaneKind:
			if work := byRun[*e.ObjectID]; work != nil {
				var lane CandidateLane
				if err := json.Unmarshal(e.Payload, &lane); err != nil {
					return err
				}
				lane.Candidate.Request, lane.Candidate.Seat = work.Decision.RunRequest, work.Decision.Seat
				work.Candidate = &lane.Candidate
				work.LaneReleased, work.LaneKeepReason, work.HeldFence, work.HeldStage = lane.Released, lane.Reason, lane.Fence, lane.Stage
				if e.Kind == stager.CandidateReleaseStartedKind {
					work.ReleasePending = lane.ResetSHA
				} else if lane.Released {
					work.ReleasePending = ""
				}
				if clearedSettleFault[*e.ObjectID] {
					work.Done = false
					work.Gated = false
					work.Examining = false
					work.Examiner = nil
					work.ExaminationStartedAt = time.Time{}
					markHydrate(work)
				}
			}
		case stager.CandidateAssignedKind:
			if work := byRun[*e.ObjectID]; work != nil {
				work.LaneReleased, work.LaneKeepReason, work.ReleasePending = false, "", ""
				if err := json.Unmarshal(e.Payload, work); err != nil {
					return err
				}
				if !work.Done && work.Ready && work.ParentRunID != "" {
					byParent[work.ParentRunID] = append(byParent[work.ParentRunID], work)
				}
				if work.Candidate != nil {
					work.Candidate.Request, work.Candidate.Seat = work.Decision.RunRequest, work.Decision.Seat
				}
				if work.Examining || work.Examiner != nil {
					if work.ExaminationStartedAt.IsZero() {
						work.ExaminationStartedAt = e.At
					}
				} else {
					work.ExaminationStartedAt = time.Time{}
				}
				if !work.Done {
					markHydrate(work)
				}
			}
		case stager.CandidateStagedKind:
			if work := byRun[*e.ObjectID]; work != nil {
				work.NeedsStage = false
			}
		case runhistory.DispatchStagedKind:
			if work := byRun[*e.ObjectID]; work != nil {
				var staged DispatchStaged
				if err := json.Unmarshal(e.Payload, &staged); err != nil {
					return err
				}
				work.Staged = true
				if staged.BaseSHA != "" {
					work.BaseSHA = staged.BaseSHA
				}
				if staged.Decision.RunRequest != nil {
					work.Decision = staged.Decision
				}
				work.StagedWorktree = staged.WorktreePath
				work.StagedRequestPath = staged.RequestPath
				if work.Done {
					compactDoneWork(work)
				} else {
					markHydrate(work)
				}
			}
		case runhistory.DesignQuotaRefusedKind:
			if work := byRun[*e.ObjectID]; work != nil {
				if err := json.Unmarshal(e.Payload, &work.DesignQuotaBackend); err != nil {
					return err
				}
			}
		case runhistory.ExaminationDoneKind:
			if work := byRun[*e.ObjectID]; work != nil {
				work.Done = true
				work.ExaminationStartedAt = time.Time{}
				removeByParent(byParent, work)
				compactDoneWork(work)
				delete(needsHydrate, work)
			}
			delete(clearedSettleFault, *e.ObjectID)
		case storelog.CandidateRegateKind:
			if work := byRun[*e.ObjectID]; work != nil && work.Candidate != nil {
				work.Done = false
				work.Gated = false
				work.JudgeLanded = false
				work.Examining = false
				work.Examiner = nil
				work.Orphaned = false
				work.ExaminationStartedAt = time.Time{}
				work.GateStall = nil
				work.DirtyHold = nil
				work.RedCapHold = nil
				work.RepairHold = nil
				if work.Decision.ItemID != "" {
					works[work.Decision.ItemID] = work
				}
				markHydrate(work)
			}
		}
	}
	for w := range needsHydrate {
		if w.Done {
			continue
		}
		if err := HydrateDecision(r, &w.Decision); err != nil {
			return err
		}
	}
	if meta != nil {
		meta.State = s
		meta.Last = events[len(events)-1]
		meta.Count = len(events)
	}
	return nil
}
