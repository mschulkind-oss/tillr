package procguard

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// Event kind constants shared between orphan reaping, worker listing, and lane-children checks.
const (
	DispatchStartedKind     = "drain.started"
	NodeAdvancedKind        = "drain.node-advanced"
	GraphChangedKind        = "drain.graph-changed"
	ExaminationClaimedKind  = "drain.examination-claimed"
	ExaminationOwnerKind    = "drain.examination.owner"
	ExaminationReleasedKind = "drain.examination-released"
	ExaminationDoneKind     = "drain.examined"
	LaneReleasedKind        = "drain.lane-released"
	LoopOrphanedKind        = "drain.orphaned"
	LaneReleaseReap         = "reap"
)

type laneReleasedPayload struct {
	LaneID   string `json:"lane_id"`
	RunID    string `json:"run_id,omitempty"`
	Cause    string `json:"cause,omitempty"`
	Evidence string `json:"evidence,omitempty"`
}

// StaleLease describes a lane leased with no expiry whose run has no live
// process, no open output streams, and either no run row or an ended one.
type StaleLease struct {
	LaneID        string
	RunID         string
	Evidence      string
	AllowExpiring bool
}

// DeadBlockedRun describes a running attempt (runs.state='running' or
// node_runs.outcome='running') on a blocked or paused item whose worker
// process is proven dead/exited.
type DeadBlockedRun struct {
	RunID       string
	ItemID      string
	LaneID      string
	NodeID      string
	RunnerPID   int
	RunnerStart string
	HasPID      bool
}

// OrphanedTriageRun describes a triage run in runs.state='running' with no
// live lane lease in lanes and no live worker process.
type OrphanedTriageRun struct {
	RunID  string
	ItemID string
	LaneID string
}

// OrphanedReadOnlyRun describes a read-only / review / compliance run in
// runs.state='running' with no live lane lease (neither directly nor via its
// read_only_runs group_id) and no live worker process.
type OrphanedReadOnlyRun struct {
	RunID   string
	ItemID  string
	LaneID  string
	GroupID string
}

// DeadPIDRun describes a runs.state='running' row in the current domain whose recorded
// runner_pid/runner_start OS process is dead (or recycled), with no live process in
// /proc and no open output streams. Reaping it closes the dead row, releases any lane
// lease it still holds, and marks any matching unfinished drain claim orphaned so it
// cannot inflate runs_live or starve --lanes N dispatch capacity.
type DeadPIDRun struct {
	RunID       string
	ItemID      string
	LaneID      string
	NodeID      string
	RunnerPID   int
	RunnerStart string
}

type orphanedRunEffectPayload struct {
	ResumeAfterRestart bool `json:"resume_after_restart,omitempty"`
	// Provenance records why an orphaned run is continuing in its recorded session.
	Provenance string `json:"provenance,omitempty"`
	// RunLost states in words which confirmation of a resumable session failed for a
	// run whose process vanished across a loop restart. A run that carries it is held
	// as run-lost, not dispatched again from the start.
	RunLost string `json:"run_lost,omitempty"`
}

type examinationReleasedPayload struct {
	Cause    string `json:"cause,omitempty"`
	Evidence string `json:"evidence,omitempty"`
}

// NotRecorded is how a field of a reclaimed run's terminal record that nobody
// recorded is written.
const NotRecorded = "not recorded"

// LoopOwner identifies one OS process without mistaking a reused PID for it.
// Domain binds the evidence to the boot and PID namespace where it was observed.
type LoopOwner = presence.Owner

var (
	ProcessStart          = run.ProcessStart
	CurrentLoopOwner      = presence.CurrentOwner
	OwnerReads            = &presence.OwnerReads
	ProcessGone           = run.ProcessGone
	OwnerDead             = presence.OwnerDead
	ProcessStoreIdentity  = run.ProcessStoreIdentity
	RunProcessEnvironment = run.RunProcessEnvironment
	IsRunFaceArgv         = run.IsRunFaceArgv
)

// A loop can die while its worker survives. Do not release that worker's tree.
// The run face and its descendants carry both the run ID and the store identity.
func WithoutProcessEnv(env []string, keys ...string) []string {
	out := []string{}
	for _, value := range env {
		keep := true
		for _, key := range keys {
			if strings.HasPrefix(value, key+"=") {
				keep = false
				break
			}
		}
		if keep {
			out = append(out, value)
		}
	}
	return out
}

// ProcScans counts full process-table scans, so a test can pin how many a pass makes.
var ProcScans atomic.Int64

// RunFaceOwner identifies one marked run process (face or worker) by PID, start time,
// and run ID.
type RunFaceOwner struct {
	LoopOwner
	Resume bool
	RunID  string
}

// LiveRunFaces finds only the run face, not its adapter descendants.
func LiveRunFaces(path, id string, here *LoopOwner) ([]*RunFaceOwner, error) {
	return markedRunProcesses(path, id, here, true)
}

// LiveRunWorkers finds every process of this user carrying the run and store
// markers: the adapter and its descendants when the run face is gone. Each is
// identified by pid and start time, so a recycled pid is rejected before a kill.
func LiveRunWorkers(path, id string, here *LoopOwner) ([]*RunFaceOwner, error) {
	return markedRunProcesses(path, id, here, false)
}

func markedRunProcesses(path, id string, here *LoopOwner, facesOnly bool) ([]*RunFaceOwner, error) {
	path, err := ProcessStoreIdentity(path)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir("/proc")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var owners []*RunFaceOwner
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		dir := filepath.Join("/proc", entry.Name())
		start, err := ProcessStart(pid)
		if ProcessGone(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if start == "" {
			continue
		}
		env, err := RunProcessEnvironment(dir, here.UID)
		if ProcessGone(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		hasRun, hasStore, resume := false, false, false
		var runID string
		for _, v := range bytes.Split(env, []byte{0}) {
			if strings.HasPrefix(string(v), "TILLR_RUN_ID=") {
				runID = strings.TrimPrefix(string(v), "TILLR_RUN_ID=")
				hasRun = runID != "" && (id == "" || runID == id)
			}
			hasStore = hasStore || string(v) == "TILLR_LOOP_STORE="+path
			resume = resume || string(v) == "TILLR_RUN_RESUME=true"
		}
		if !hasRun || !hasStore {
			continue
		}
		argv, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if ProcessGone(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if facesOnly && !IsRunFaceArgv(argv) {
			continue
		}
		owner := *here
		owner.PID, owner.Start = pid, start
		owners = append(owners, &RunFaceOwner{LoopOwner: owner, Resume: resume, RunID: runID})
	}
	return owners, nil
}

// LiveRunIDs answers, from one process-table scan, every run ID a live process
// carries for this store: run faces and their adapters inherit both markers.
func LiveRunIDs(storePath string) (map[string]bool, error) {
	live, _, err := LiveRunProcessIDs(storePath)
	return live, err
}

// LiveRunProcessIDs is LiveRunIDs and, from the same scan, the run IDs whose run face
// itself is alive (IsRunFaceArgv), as opposed to only an adapter or a stray child of one.
func LiveRunProcessIDs(storePath string) (live, faces map[string]bool, err error) {
	return liveRunProcessIDs(storePath, nil)
}

func liveRunProcessIDs(storePath string, scans *atomic.Int64) (live, faces map[string]bool, err error) {
	ProcScans.Add(1)
	if scans != nil {
		scans.Add(1)
	}
	return run.LiveRunProcessIDs(storePath)
}

// ReapEvidence is the process-table evidence a pass reaps from, gathered before its
// write transaction opens. An owner absent from Dead was not judged, so it is not
// proven dead and its claim keeps its protection.
type ReapEvidence[W any] struct {
	Dead map[LoopOwner]bool
	// A prior session of this same PID can also lose its waiters (exec). Key
	// that evidence by run and session, never by PID: new claims are not dead.
	Prior map[string]string
	// A gap-capable serial workflow node with a staged session and output can
	// continue even when its detached face vanished without a pause record.
	RestartSessions map[string]bool
	// LostSessions maps a prior-session run whose resumable session was not confirmed to
	// the words naming the confirmation that failed.
	LostSessions map[string]string
	// Unlaunched marks serial claims interrupted before the loop even opened
	// the run face's streams. No face could have started from those claims.
	Unlaunched map[string]bool
	Live       map[string]bool
	// Faces is every run ID whose run face itself is alive (IsRunFaceArgv), from the same
	// scan as Live. Only a face keeps a dead examiner's lease: a stray child that merely
	// carries the run's markers is not the run.
	Faces map[string]bool
	// Stuck is each examined run whose lane is still leased to it with no expiry and
	// whose run face is gone (StuckExaminationLease), keyed by run ID to its lane. The
	// write re-verifies every one before it reclaims it.
	Stuck map[string]string
	// ResumeStuck is each run whose last recorded event is a run.resume that nothing
	// finished, whose lane is still leased to it with no expiry, and whose run face is
	// gone (orphanedResume), keyed by run ID to its lane.
	ResumeStuck map[string]string
	// OffRotation is each unfinished run that ended with its lane still leased to it with
	// no expiry, on a lane this loop does not run (OffRotationStranded), whose run face is
	// gone and whose claimants are dead, absent or this loop, keyed by run ID to its lane.
	// The write re-verifies every one before it reclaims it.
	OffRotation map[string]string
	// Reclaimed collects the lines the write's reclaims print once its transaction has
	// closed: no report is written inside a write transaction.
	// DetachedGates names candidate runs whose live or finished detached gate preserves
	// their unbounded lane lease across a dead loop.
	DetachedGates map[string]bool
	// ReleaseFailed names runs whose charter release-run hook failed or timed out,
	// so their lanes must remain leased/quarantined until retry succeeds.
	ReleaseFailed        map[string]bool
	StaleLeases          []StaleLease
	BlockedDeadRuns      []DeadBlockedRun
	OrphanedTriageRuns   []OrphanedTriageRun
	OrphanedReadOnlyRuns []OrphanedReadOnlyRun
	DeadPIDRuns          []DeadPIDRun
	Reclaimed            *[]string
	Here                 *LoopOwner
	TerminalItems        map[string]bool
	TerminalExamRuns     map[string]bool
	// ReapedSingle collects single-worker runs reaped from a dead loop so the caller
	// can finish their preservation, lane reset, and examination in Pass 1.
	ReapedSingle *[]W
	// ReapedOrphans collects every run marked orphaned in the reap, so the caller can close
	// the open graph observation of a run no examination will settle.
	ReapedOrphans *[]string
}

func (ev ReapEvidence[W]) OwnerDead(owner *LoopOwner) bool {
	return owner != nil && ev.Dead[*owner]
}

// PendingWorkView is the narrow read-only projection of a pending work entry needed
// by GatherReapEvidence and ReapDeadLoopRuns without importing package drain.
type PendingWorkView[W any] struct {
	Raw                W
	ItemID             string
	LaneID             string
	RunID              string
	ParentRunID        string
	ReadOnlyGroup      string
	LoopID             string
	Owner              *LoopOwner
	Examiner           *LoopOwner
	Done               bool
	Ready              bool
	Examining          bool
	Orphaned           bool
	LaneReleased       bool
	AwaitsPreservation bool
	HasWorkflow        bool
	HasParallel        bool
	ParallelRunIDs     []string
	SingleRecoverable  bool
	StampedBackend     string
	StampedSeat        string
	StampedWorkflow    string
	StampedNode        string
}

// GatherHost provides the loop capabilities needed by GatherReapEvidence.
type GatherHost[W any] struct {
	StorePath        string
	CurrentSessionID func() string
	IsActive         func(runID string) bool
	IsRotatedLane    func(lane string) bool
	IsDocumentDesk   func(lane string) bool
	ReadPending      func(r *store.Reader) ([]PendingWorkView[W], error)
	TerminalRecord   func(r *store.Reader, runID string) (*run.Record, error)
	HasDetachedGate  func(raw W) bool
	// FailedSessionConfirmation names, in words, the confirmation of a resumable
	// session that failed (session_id, log, brief or worktree); "" means confirmed.
	FailedSessionConfirmation func(ctx context.Context, raw W) (string, error)
	RunOutputFiles            func(runID string) []string
	ProcScans                 *atomic.Int64
	// Now is the loop clock; spawn grace for no-PID runs is measured against it.
	Now func() time.Time
}

// NoPIDSpawnGrace is how long a no-runner_pid run owned by this live loop may stay
// unrecorded before it counts as lost. A spawn that has not yet recorded its
// runner_pid or boundary is still starting, so it is never reaped inside this window.
const NoPIDSpawnGrace = 2 * time.Minute

// inNoPIDSpawnGrace reports whether a no-PID run is still starting under this live
// loop: owned by it, not finished, and inside spawn grace from its recorded start.
func inNoPIDSpawnGrace[W any](w PendingWorkView[W], here *LoopOwner, loopID string, startedAtMS int64, now time.Time) bool {
	if w.Owner == nil || here == nil || *w.Owner != *here || w.LoopID != loopID || w.Done || w.Orphaned {
		return false
	}
	return startedAtMS <= 0 || now.Sub(time.UnixMilli(startedAtMS)) < NoPIDSpawnGrace
}

// ReapTxHost provides the transactional capabilities needed by ReapDeadLoopRuns.
type ReapTxHost[W any] struct {
	ReadPending    func(r *store.Reader) ([]PendingWorkView[W], error)
	TerminalRecord func(r *store.Reader, runID string) (*run.Record, error)
	AppendEffect   func(tx *store.Tx, kind, objectID string, payload any, at time.Time) error
	ReapParallel   func(ctx context.Context, tx *store.Tx, raw W, ev ReapEvidence[W]) (bool, error)
	RetractClaim   func(tx *store.Tx, raw W, at time.Time) error
	CloneRaw       func(raw W) W
	Reportf        func(format string, args ...any)
}

func DispatchSessionEnded(r *store.Reader, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	var ended bool
	err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM drain_sessions WHERE session_id = ? AND ended_at IS NOT NULL)`, id).Scan(&ended)
	return ended, err
}

// GatherReapEvidence reads the pending claims, then judges their owners and scans
// the process table once, with no transaction open. The caller holds the run-start
// lock from here through its write, so no run face starts in between.
func GatherReapEvidence[W any](ctx context.Context, s *store.Store, h GatherHost[W]) (ReapEvidence[W], error) {
	ev := ReapEvidence[W]{
		Dead:             map[LoopOwner]bool{},
		Prior:            map[string]string{},
		RestartSessions:  map[string]bool{},
		LostSessions:     map[string]string{},
		Unlaunched:       map[string]bool{},
		Live:             map[string]bool{},
		Faces:            map[string]bool{},
		Stuck:            map[string]string{},
		ResumeStuck:      map[string]string{},
		OffRotation:      map[string]string{},
		DetachedGates:    map[string]bool{},
		TerminalItems:    map[string]bool{},
		TerminalExamRuns: map[string]bool{},
		Reclaimed:        &[]string{},
		ReapedSingle:     &[]W{},
		ReapedOrphans:    &[]string{},
	}
	now := time.Now
	if h.Now != nil {
		now = h.Now
	}
	var owners []LoopOwner
	stuck := map[string]PendingWorkView[W]{}
	resumed := map[string]PendingWorkView[W]{}
	stranded := map[string]PendingWorkView[W]{}
	detachedCandidates := map[string]PendingWorkView[W]{}
	type staleLeaseCandidate struct {
		laneID        string
		runID         string
		runEvidence   string
		allowExpiring bool
		// terminalItem is set when the run's item is closed, landed or resolved elsewhere:
		// no later step can finish the claim, so its pending work does not protect the lease.
		terminalItem bool
		runnerPID    int
		runnerStart  string
		works        []PendingWorkView[W]
		roMembers    []string
	}
	var staleCandidates []staleLeaseCandidate
	var blockedRunningCandidates []DeadBlockedRun
	var orphanedTriageCandidates []OrphanedTriageRun
	var orphanedReadOnlyCandidates []OrphanedReadOnlyRun
	var deadPIDCandidates []DeadPIDRun
	blockedSeen := map[string]bool{}
	here, err := CurrentLoopOwner()
	if err != nil {
		return ev, err
	}
	ev.Here = here
	hasTerminalExam := false
	// foreignRuns maps each run of a claim whose owner or examiner is this user's loop in
	// another process domain (a relaunched jail) to that owner's domain: this loop's
	// process table cannot see those runs, so their liveness is judged from their stream
	// files (presence.go) or boot mismatch.
	foreignRuns := map[string]string{}
	var ended map[LoopOwner]bool
	priorWork := map[string]PendingWorkView[W]{}
	roMemberPIDs := map[string]struct {
		pid   int
		start string
	}{}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		works, err := h.ReadPending(r)
		if err != nil {
			return err
		}
		unbounded, err := LeasesWithNoExpiry(r)
		if err != nil {
			return err
		}
		endedDispatches := map[string]bool{}
		for _, work := range works {
			if work.RunID != "" && !work.Done && !work.Ready && !work.Examining && work.Examiner == nil &&
				work.Owner != nil && *work.Owner == *here && work.LoopID != h.CurrentSessionID() && !h.IsActive(work.RunID) {
				endedSession, seen := endedDispatches[work.LoopID]
				if !seen {
					endedSession, err = DispatchSessionEnded(r, work.LoopID)
					if err != nil {
						return err
					}
					endedDispatches[work.LoopID] = endedSession
				}
				if endedSession {
					ev.Prior[work.RunID] = work.LoopID
					priorWork[work.RunID] = work
				}
			}
			if work.RunID != "" && (FromOtherDomain(work.Owner, here) || FromOtherDomain(work.Examiner, here)) {
				ownerDomain := ""
				if FromOtherDomain(work.Owner, here) {
					ownerDomain = work.Owner.Domain
				} else if FromOtherDomain(work.Examiner, here) {
					ownerDomain = work.Examiner.Domain
				}
				foreignRuns[work.RunID] = ownerDomain
				foreignRuns[work.ParentRunID] = ownerDomain
				for _, pid := range work.ParallelRunIDs {
					foreignRuns[pid] = ownerDomain
				}
			}
			if work.Done && work.RunID != "" && !h.IsActive(work.RunID) {
				if unbounded[work.RunID] == work.LaneID {
					stuck[work.RunID] = work
					if work.Examiner != nil {
						owners = append(owners, *work.Examiner)
					}
				}
			}
			if work.RunID != "" && !work.Done && !work.Examining && (work.Owner == nil || (here != nil && *work.Owner == *here)) && !work.HasParallel && !h.IsActive(work.RunID) && unbounded[work.RunID] == work.LaneID {
				// A continuation's run.resume event clears the dispatch owner, so no
				// owner's death can ever release its lane. Whether the resume is still
				// the run's last word is read here; the face is judged below.
				if open, err := ResumeUnfinished(r, work.RunID); err != nil {
					return err
				} else if open {
					resumed[work.RunID] = work
				}
			}
			if (work.Done && !work.Examining) || work.RunID == "" {
				continue
			}
			if OffRotationStranded(work, unbounded, h.IsActive, h.IsDocumentDesk, h.IsRotatedLane) {
				if rec, err := h.TerminalRecord(r, work.RunID); err != nil {
					return err
				} else if rec != nil {
					stranded[work.RunID] = work
				}
			}
			if !work.Done && !work.LaneReleased && work.RunID != "" && (work.Examiner != nil || work.Examining || unbounded[work.RunID] == work.LaneID) {
				detachedCandidates[work.RunID] = work
			}
			for _, owner := range []*LoopOwner{work.Owner, work.Examiner} {
				if owner != nil {
					owners = append(owners, *owner)
				}
			}
		}
		delete(foreignRuns, "")
		if len(foreignRuns) > 0 {
			if ended, err = EndedSessionOwners(r); err != nil {
				return err
			}
		}
		var hasItems, hasRuns, hasLanes, hasRunnerPIDCols int
		if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='items'`).Scan(&hasItems); err != nil {
			return err
		}
		if hasItems > 0 {
			tRows, err := r.Query(`SELECT item_id FROM items WHERE state IN ('closed', 'landed', 'resolved-elsewhere')`)
			if err != nil {
				return err
			}
			for tRows.Next() {
				var itemID string
				if err := tRows.Scan(&itemID); err != nil {
					tRows.Close()
					return err
				}
				ev.TerminalItems[itemID] = true
			}
			if err := tRows.Err(); err != nil {
				tRows.Close()
				return err
			}
			tRows.Close()
			for _, work := range works {
				if !work.Done && (work.Examining || work.Examiner != nil) && ev.TerminalItems[work.ItemID] && !h.IsActive(work.RunID) {
					hasTerminalExam = true
					ev.TerminalExamRuns[work.RunID] = true
				}
			}
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='runs'`).Scan(&hasRuns); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='lanes'`).Scan(&hasLanes); err != nil {
			return err
		}
		if hasRuns > 0 {
			if err := r.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('runs') WHERE name IN ('runner_pid', 'runner_start')`).Scan(&hasRunnerPIDCols); err != nil {
				return err
			}
		}
		var expiringLeases []struct{ laneID, runID string }
		if h.RunOutputFiles != nil && hasLanes > 0 {
			exRows, err := r.Query(`SELECT lane_id, run_id
				FROM lanes
				WHERE state = ? AND run_id IS NOT NULL AND run_id != '' AND leased_until IS NOT NULL`, run.LaneStateLeased)
			if err != nil {
				return err
			}
			for exRows.Next() {
				var p struct{ laneID, runID string }
				if err := exRows.Scan(&p.laneID, &p.runID); err != nil {
					exRows.Close()
					return err
				}
				expiringLeases = append(expiringLeases, p)
			}
			if err := exRows.Err(); err != nil {
				exRows.Close()
				return err
			}
			exRows.Close()
		}
		if h.RunOutputFiles != nil && (len(unbounded) > 0 || len(expiringLeases) > 0) {
			worksByRun := map[string][]PendingWorkView[W]{}
			for _, work := range works {
				if work.RunID != "" {
					worksByRun[work.RunID] = append(worksByRun[work.RunID], work)
				}
				if work.ParentRunID != "" && work.ParentRunID != work.RunID {
					worksByRun[work.ParentRunID] = append(worksByRun[work.ParentRunID], work)
				}
				if work.ReadOnlyGroup != "" && work.ReadOnlyGroup != work.RunID {
					worksByRun[work.ReadOnlyGroup] = append(worksByRun[work.ReadOnlyGroup], work)
				}
				for _, pid := range work.ParallelRunIDs {
					if pid != "" && pid != work.RunID {
						worksByRun[pid] = append(worksByRun[pid], work)
					}
				}
			}
			roMembersByLease := map[string][]string{}
			var hasROR int
			if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='read_only_runs'`).Scan(&hasROR); err != nil {
				return err
			}
			if hasROR > 0 {
				roRows, err := r.Query(`SELECT lane_id, group_id, run_id FROM read_only_runs WHERE settled = 0`)
				if err != nil {
					return err
				}
				for roRows.Next() {
					var lID, gID, mID string
					if err := roRows.Scan(&lID, &gID, &mID); err != nil {
						roRows.Close()
						return err
					}
					key := lID + "\x00" + gID
					roMembersByLease[key] = append(roMembersByLease[key], mID)
				}
				if err := roRows.Err(); err != nil {
					roRows.Close()
					return err
				}
				roRows.Close()
				if hasRuns > 0 && hasRunnerPIDCols == 2 {
					pRows, err := r.Query(`SELECT ro.run_id, r.runner_pid, r.runner_start
						FROM read_only_runs ro
						JOIN runs r ON r.run_id = ro.run_id
						WHERE ro.settled = 0 AND r.state = ? AND r.runner_pid IS NOT NULL AND r.runner_pid > 0 AND r.runner_start IS NOT NULL AND r.runner_start != ''`, run.StateRunning)
					if err != nil {
						return err
					}
					for pRows.Next() {
						var mID, start string
						var pid int
						if err := pRows.Scan(&mID, &pid, &start); err != nil {
							pRows.Close()
							return err
						}
						roMemberPIDs[mID] = struct {
							pid   int
							start string
						}{pid: pid, start: start}
					}
					if err := pRows.Err(); err != nil {
						pRows.Close()
						return err
					}
					pRows.Close()
				}
			}
			for runID, laneID := range unbounded {
				if runID == "" || h.IsActive(runID) {
					continue
				}
				runEv, ok, err := staleRunRowEvidence(r, runID)
				if err != nil {
					return err
				}
				if !ok {
					continue
				}
				terminal, pid, start, err := terminalItemRunRow(r, runID)
				if err != nil {
					return err
				}
				if !terminal {
					for _, w := range worksByRun[runID] {
						if ev.TerminalItems[w.ItemID] {
							terminal = true
							break
						}
					}
				}
				staleCandidates = append(staleCandidates, staleLeaseCandidate{
					laneID:       laneID,
					runID:        runID,
					runEvidence:  runEv,
					terminalItem: terminal,
					runnerPID:    pid,
					runnerStart:  start,
					works:        worksByRun[runID],
					roMembers:    roMembersByLease[laneID+"\x00"+runID],
				})
			}
			for _, p := range expiringLeases {
				if p.runID == "" || h.IsActive(p.runID) {
					continue
				}
				runEv, ok, err := staleRunRowEvidence(r, p.runID)
				if err != nil {
					return err
				}
				if !ok {
					continue
				}
				terminal, pid, start, err := terminalItemRunRow(r, p.runID)
				if err != nil {
					return err
				}
				staleCandidates = append(staleCandidates, staleLeaseCandidate{
					laneID:        p.laneID,
					runID:         p.runID,
					runEvidence:   runEv,
					allowExpiring: true,
					terminalItem:  terminal,
					runnerPID:     pid,
					runnerStart:   start,
					works:         worksByRun[p.runID],
					roMembers:     roMembersByLease[p.laneID+"\x00"+p.runID],
				})
			}
		}
		if hasItems > 0 && hasRuns > 0 {
			bQuery := `SELECT r.run_id, COALESCE(r.item_id,''), COALESCE(r.lane_id,''), COALESCE(r.node,''), NULL, NULL
				FROM runs r
				JOIN items i ON i.item_id = r.item_id
				WHERE i.state IN ('blocked', 'paused', 'closed', 'landed', 'resolved-elsewhere') AND r.state = ?`
			if hasRunnerPIDCols == 2 {
				bQuery = `SELECT r.run_id, COALESCE(r.item_id,''), COALESCE(r.lane_id,''), COALESCE(r.node,''), r.runner_pid, r.runner_start
					FROM runs r
					JOIN items i ON i.item_id = r.item_id
					WHERE i.state IN ('blocked', 'paused', 'closed', 'landed', 'resolved-elsewhere') AND r.state = ?`
			}
			bRows, err := r.Query(bQuery, run.StateRunning)
			if err != nil {
				return err
			}
			for bRows.Next() {
				var cand DeadBlockedRun
				var pid sql.NullInt64
				var start sql.NullString
				if err := bRows.Scan(&cand.RunID, &cand.ItemID, &cand.LaneID, &cand.NodeID, &pid, &start); err != nil {
					bRows.Close()
					return err
				}
				if pid.Valid && pid.Int64 > 0 && start.Valid && start.String != "" {
					cand.RunnerPID = int(pid.Int64)
					cand.RunnerStart = start.String
					cand.HasPID = true
				}
				if cand.RunID == "" || h.IsActive(cand.RunID) || blockedSeen[cand.RunID] {
					continue
				}
				blockedSeen[cand.RunID] = true
				blockedRunningCandidates = append(blockedRunningCandidates, cand)
			}
			if err := bRows.Err(); err != nil {
				bRows.Close()
				return err
			}
			bRows.Close()
			var hasNodes int
			if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='node_runs'`).Scan(&hasNodes); err != nil {
				return err
			}
			if hasNodes > 0 {
				nRows, err := r.Query(`SELECT n.run_id, n.item_id, n.node_id
					FROM node_runs n
					JOIN items i ON i.item_id = n.item_id
					WHERE i.state IN ('blocked', 'paused', 'closed', 'landed', 'resolved-elsewhere') AND n.outcome = 'running' AND n.run_id <> ''
					  AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.run_id = n.run_id AND r.state <> ?)`, run.StateRunning)
				if err != nil {
					return err
				}
				for nRows.Next() {
					var cand DeadBlockedRun
					if err := nRows.Scan(&cand.RunID, &cand.ItemID, &cand.NodeID); err != nil {
						nRows.Close()
						return err
					}
					if cand.RunID == "" || h.IsActive(cand.RunID) || blockedSeen[cand.RunID] {
						continue
					}
					blockedSeen[cand.RunID] = true
					blockedRunningCandidates = append(blockedRunningCandidates, cand)
				}
				if err := nRows.Err(); err != nil {
					nRows.Close()
					return err
				}
				nRows.Close()
			}
			for _, work := range works {
				if work.RunID != "" && blockedSeen[work.RunID] {
					if _, exists := detachedCandidates[work.RunID]; !exists {
						detachedCandidates[work.RunID] = work
					}
				}
			}
		}
		if hasRuns > 0 && hasLanes > 0 {
			tRows, err := r.Query(`SELECT r.run_id, COALESCE(r.item_id,''), COALESCE(r.lane_id,'')
				FROM runs r
				WHERE r.state = ?
				  AND (r.run_id LIKE 'ow-triage-%' OR r.lane_id LIKE 'triage-%')
				  AND NOT EXISTS (
				      SELECT 1 FROM lanes l
				      WHERE l.run_id = r.run_id AND l.state = ?
				  )`, run.StateRunning, run.LaneStateLeased)
			if err != nil {
				return err
			}
			for tRows.Next() {
				var cand OrphanedTriageRun
				if err := tRows.Scan(&cand.RunID, &cand.ItemID, &cand.LaneID); err != nil {
					tRows.Close()
					return err
				}
				if cand.RunID == "" || h.IsActive(cand.RunID) {
					continue
				}
				orphanedTriageCandidates = append(orphanedTriageCandidates, cand)
			}
			if err := tRows.Err(); err != nil {
				tRows.Close()
				return err
			}
			tRows.Close()

			var hasROR int
			if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='read_only_runs'`).Scan(&hasROR); err != nil {
				return err
			}
			var roQuery string
			if hasROR > 0 {
				roQuery = `SELECT r.run_id, COALESCE(r.item_id,''), COALESCE(r.lane_id,''), COALESCE(ro.group_id,'')
					FROM runs r
					LEFT JOIN read_only_runs ro ON ro.run_id = r.run_id
					WHERE r.state = ?
					  AND (ro.run_id IS NOT NULL OR COALESCE(r.seat,'') IN ('review', 'compliance'))
					  AND NOT EXISTS (
					      SELECT 1 FROM lanes l
					      WHERE l.state = ?
					        AND (l.run_id = r.run_id OR (ro.group_id IS NOT NULL AND ro.group_id != '' AND l.run_id = ro.group_id))
					  )`
			} else {
				roQuery = `SELECT r.run_id, COALESCE(r.item_id,''), COALESCE(r.lane_id,''), ''
					FROM runs r
					WHERE r.state = ?
					  AND COALESCE(r.seat,'') IN ('review', 'compliance')
					  AND NOT EXISTS (
					      SELECT 1 FROM lanes l
					      WHERE l.state = ? AND l.run_id = r.run_id
					  )`
			}
			roRows, err := r.Query(roQuery, run.StateRunning, run.LaneStateLeased)
			if err != nil {
				return err
			}
			for roRows.Next() {
				var cand OrphanedReadOnlyRun
				if err := roRows.Scan(&cand.RunID, &cand.ItemID, &cand.LaneID, &cand.GroupID); err != nil {
					roRows.Close()
					return err
				}
				if cand.RunID == "" || h.IsActive(cand.RunID) {
					continue
				}
				orphanedReadOnlyCandidates = append(orphanedReadOnlyCandidates, cand)
			}
			if err := roRows.Err(); err != nil {
				roRows.Close()
				return err
			}
			roRows.Close()
		}
		if hasRuns > 0 {
			var hasRunnerPIDCols int
			if err := r.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('runs') WHERE name IN ('runner_pid', 'runner_start')`).Scan(&hasRunnerPIDCols); err != nil {
				return err
			}
			if hasRunnerPIDCols == 2 {
				worksByRunID := map[string]PendingWorkView[W]{}
				for _, w := range works {
					if w.RunID != "" {
						worksByRunID[w.RunID] = w
					}
					for _, pid := range w.ParallelRunIDs {
						if pid != "" {
							worksByRunID[pid] = w
						}
					}
				}
				dpRows, err := r.Query(`SELECT r.run_id, COALESCE(r.item_id,''), COALESCE(r.lane_id,''), COALESCE(r.node,''), r.runner_pid, r.runner_start
					FROM runs r
					WHERE r.state = ?
					  AND r.runner_pid IS NOT NULL AND r.runner_pid > 0
					  AND r.runner_start IS NOT NULL AND r.runner_start != ''`, run.StateRunning)
				if err != nil {
					return err
				}
				for dpRows.Next() {
					var cand DeadPIDRun
					if err := dpRows.Scan(&cand.RunID, &cand.ItemID, &cand.LaneID, &cand.NodeID, &cand.RunnerPID, &cand.RunnerStart); err != nil {
						dpRows.Close()
						return err
					}
					if cand.RunID == "" || h.IsActive(cand.RunID) || foreignRuns[cand.RunID] != "" {
						continue
					}
					if w, ok := worksByRunID[cand.RunID]; ok {
						if w.AwaitsPreservation || w.Examining {
							continue
						}
						if _, exists := detachedCandidates[cand.RunID]; !exists {
							detachedCandidates[cand.RunID] = w
						}
					}
					deadPIDCandidates = append(deadPIDCandidates, cand)
				}
				if err := dpRows.Err(); err != nil {
					dpRows.Close()
					return err
				}
				dpRows.Close()
				// A running row with no recorded worker process, or a recorded PID with no start marker,
				// has no worker to wait on. It is a dangling record to reap whether or not its item is
				// parked; the reap pass closes it only while no live process carries its run id.
				wlRows, err := r.Query(`SELECT r.run_id, COALESCE(r.item_id,''), COALESCE(r.lane_id,''), COALESCE(r.node,''), COALESCE(r.runner_pid,0), COALESCE(r.runner_start,''), COALESCE(r.started_at,0)
					FROM runs r
					WHERE r.state = ?
					  AND (r.runner_pid IS NULL OR r.runner_pid <= 0
					       OR r.runner_start IS NULL OR r.runner_start = '')`, run.StateRunning)
				if err != nil {
					return err
				}
				for wlRows.Next() {
					var cand DeadPIDRun
					var startedAtMS int64
					if err := wlRows.Scan(&cand.RunID, &cand.ItemID, &cand.LaneID, &cand.NodeID, &cand.RunnerPID, &cand.RunnerStart, &startedAtMS); err != nil {
						wlRows.Close()
						return err
					}
					if cand.RunID == "" || h.IsActive(cand.RunID) || foreignRuns[cand.RunID] != "" {
						continue
					}
					if w, ok := worksByRunID[cand.RunID]; ok {
						if w.AwaitsPreservation || w.Examining {
							continue
						}
						if cand.RunnerPID <= 0 && inNoPIDSpawnGrace(w, here, h.CurrentSessionID(), startedAtMS, now()) {
							continue
						}
						if _, exists := detachedCandidates[cand.RunID]; !exists {
							detachedCandidates[cand.RunID] = w
						}
					}
					deadPIDCandidates = append(deadPIDCandidates, cand)
				}
				if err := wlRows.Err(); err != nil {
					wlRows.Close()
					return err
				}
				wlRows.Close()
			}
		}
		return nil
	}); err != nil {
		return ev, err
	}
	if h.HasDetachedGate != nil {
		for id, work := range detachedCandidates {
			if h.HasDetachedGate(work.Raw) {
				ev.DetachedGates[id] = true
			}
		}
	}
	identity := ""
	if len(foreignRuns) > 0 {
		if identity, err = ProcessStoreIdentity(h.StorePath); err != nil {
			return ev, err
		}
	}
	anyDead := false
	for _, owner := range owners {
		if _, seen := ev.Dead[owner]; seen {
			continue
		}
		o := owner
		var dead bool
		if FromOtherDomain(&o, here) {
			dead = ForeignOwnerGone(identity, o, *here, ended)
		} else if dead, err = OwnerDead(&o, here); err != nil {
			return ev, err
		}
		ev.Dead[owner] = dead
		anyDead = anyDead || dead
	}
	if anyDead || hasTerminalExam || len(ev.Prior) > 0 || len(stuck) > 0 || len(resumed) > 0 || len(stranded) > 0 || len(staleCandidates) > 0 || len(blockedRunningCandidates) > 0 || len(orphanedTriageCandidates) > 0 || len(orphanedReadOnlyCandidates) > 0 || len(deadPIDCandidates) > 0 {
		if ev.Live, ev.Faces, err = liveRunProcessIDs(h.StorePath, h.ProcScans); err != nil {
			return ev, err
		}
		// A run started from another domain is live, and its face counted live, while
		// its streams are written: added to what this namespace's scan saw, never
		// subtracted from it.
		for id, ownerDomain := range foreignRuns {
			if ForeignRunLive(h.RunOutputFiles, id, ownerDomain, here.Domain) {
				ev.Live[id], ev.Faces[id] = true, true
			}
		}
		for id, work := range priorWork {
			if !ev.Live[id] {
				if failed, err := h.FailedSessionConfirmation(ctx, work.Raw); err != nil {
					return ev, err
				} else if failed == "" {
					ev.RestartSessions[id] = true
				} else if !work.HasParallel && MissingRunStreams(h.RunOutputFiles, id) {
					ev.Unlaunched[id] = true
				} else if work.HasWorkflow || work.HasParallel {
					ev.LostSessions[id] = failed
				}
			}
		}
		for id, work := range stuck {
			if StuckExaminationLease(work.Examiner, ev.Faces[id], here, ev) {
				ev.Stuck[id] = work.LaneID
			}
		}
		for id, work := range resumed {
			if !ev.Faces[id] && !(h.RunOutputFiles != nil && ForeignRunLive(h.RunOutputFiles, id, foreignRuns[id], here.Domain)) {
				ev.ResumeStuck[id] = work.LaneID
			}
		}
		for id, work := range stranded {
			if !ev.DetachedGates[id] && !ev.Faces[id] && !(h.RunOutputFiles != nil && ForeignRunLive(h.RunOutputFiles, id, foreignRuns[id], here.Domain)) && OffRotationClaimGone(work.Owner, work.Examiner, here, ev) {
				ev.OffRotation[id] = work.LaneID
			}
		}
		for _, cand := range staleCandidates {
			if ev.Live[cand.runID] || ev.Faces[cand.runID] || ev.DetachedGates[cand.runID] {
				continue
			}
			if cand.terminalItem {
				if alive, err := run.RunnerProcessLive(cand.runnerPID, cand.runnerStart); err != nil || alive {
					continue
				}
			}
			protected := false
			for _, w := range cand.works {
				if cand.terminalItem {
					break
				}
				if w.AwaitsPreservation || ev.DetachedGates[w.RunID] {
					protected = true
					break
				}
				// A sequential workflow node that has already advanced past an exited predecessor
				// run must not protect the predecessor's dead unbounded lease; otherwise the next
				// node deadlocks on "lane has an active lease" while reaping refuses to free it.
				if w.RunID != "" && w.RunID != cand.runID && !w.HasParallel && w.ReadOnlyGroup != cand.runID {
					continue
				}
				ownerLiveInFlight := w.Owner != nil && !ev.OwnerDead(w.Owner) && (w.HasParallel || w.RunID != cand.runID || here == nil || *w.Owner != *here || MissingRunStreams(h.RunOutputFiles, cand.runID))
				if !w.Done && (w.Ready || w.Examining || w.Examiner != nil || ownerLiveInFlight || resumed[w.RunID].RunID != "") {
					protected = true
					break
				}
			}
			if protected {
				continue
			}
			memberLive := false
			for _, mID := range cand.roMembers {
				if h.IsActive(mID) || ev.Live[mID] || ev.Faces[mID] {
					memberLive = true
					break
				}
				if rp, ok := roMemberPIDs[mID]; ok {
					if alive, err := run.RunnerProcessLive(rp.pid, rp.start); err != nil || alive {
						memberLive = true
						break
					}
				}
				if open, err := streamsOpenForWriting(h.RunOutputFiles, mID); err != nil || open {
					memberLive = true
					break
				}
			}
			if memberLive {
				continue
			}
			if open, err := streamsOpenForWriting(h.RunOutputFiles, cand.runID); err != nil || open {
				continue
			}
			ev.StaleLeases = append(ev.StaleLeases, StaleLease{
				LaneID:        cand.laneID,
				RunID:         cand.runID,
				Evidence:      cand.runEvidence + ", no live process, and nothing holding run output streams open for writing",
				AllowExpiring: cand.allowExpiring,
			})
		}
		for _, cand := range blockedRunningCandidates {
			if h.IsActive(cand.RunID) || ev.Live[cand.RunID] || ev.Faces[cand.RunID] || ev.DetachedGates[cand.RunID] {
				continue
			}
			if cand.HasPID {
				if alive, err := run.RunnerProcessLive(cand.RunnerPID, cand.RunnerStart); err != nil || alive {
					continue
				}
			}
			if h.RunOutputFiles != nil {
				if open, err := streamsOpenForWriting(h.RunOutputFiles, cand.RunID); err != nil || open {
					continue
				}
			}
			ev.BlockedDeadRuns = append(ev.BlockedDeadRuns, cand)
		}
		for _, cand := range orphanedTriageCandidates {
			if h.IsActive(cand.RunID) || ev.Live[cand.RunID] || ev.Faces[cand.RunID] || ev.DetachedGates[cand.RunID] {
				continue
			}
			if h.RunOutputFiles != nil {
				if open, err := streamsOpenForWriting(h.RunOutputFiles, cand.RunID); err != nil || open {
					continue
				}
			}
			ev.OrphanedTriageRuns = append(ev.OrphanedTriageRuns, cand)
		}
		for _, cand := range orphanedReadOnlyCandidates {
			if h.IsActive(cand.RunID) || ev.Live[cand.RunID] || ev.Faces[cand.RunID] || ev.DetachedGates[cand.RunID] {
				continue
			}
			if h.RunOutputFiles != nil {
				if open, err := streamsOpenForWriting(h.RunOutputFiles, cand.RunID); err != nil || open {
					continue
				}
			}
			ev.OrphanedReadOnlyRuns = append(ev.OrphanedReadOnlyRuns, cand)
		}
		for _, cand := range deadPIDCandidates {
			if h.IsActive(cand.RunID) || ev.Live[cand.RunID] || ev.Faces[cand.RunID] || ev.DetachedGates[cand.RunID] {
				continue
			}
			if alive, err := run.RunnerProcessLive(cand.RunnerPID, cand.RunnerStart); err != nil || alive {
				continue
			}
			if cand.RunnerPID > 0 && cand.RunnerStart == "" && processExists(cand.RunnerPID) {
				continue
			}
			if h.RunOutputFiles != nil {
				if open, err := streamsOpenForWriting(h.RunOutputFiles, cand.RunID); err != nil || open {
					continue
				}
			}
			ev.DeadPIDRuns = append(ev.DeadPIDRuns, cand)
		}
	}
	return ev, nil
}

func isEndedRunState(state string) bool {
	return state == run.StateExited || state == run.StateFailedToStart || state == run.StateTimedOut
}

func isTerminalRunMachineState(state string) bool {
	return slices.Contains(run.DeclaredRunMachine().Terminal, state)
}

func closeDeadRunningRow(ctx context.Context, tx *store.Tx, runID, itemID, laneFallback, backendFallback, seatFallback, workflowFallback, nodeFallback string, at time.Time) error {
	var runState, machineState, laneID, backend, seat, workflow, node string
	var startedAtMS int64
	err := tx.QueryRow(`SELECT state, COALESCE(machine_state,''), COALESCE(lane_id,''), COALESCE(backend,''), COALESCE(seat,''), COALESCE(workflow,''), COALESCE(node,''), COALESCE(started_at,0) FROM runs WHERE run_id = ?`, runID).
		Scan(&runState, &machineState, &laneID, &backend, &seat, &workflow, &node, &startedAtMS)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (runState != run.StateRunning || isTerminalRunMachineState(machineState))) {
		return nil
	}
	if err != nil {
		return err
	}
	if laneID == "" {
		laneID = laneFallback
	}
	if backend == "" {
		backend = backendFallback
	}
	if seat == "" {
		seat = seatFallback
	}
	if workflow == "" {
		workflow = workflowFallback
	}
	if node == "" {
		node = nodeFallback
	}
	if laneID != "" && backend != "" {
		startedAt := at.UTC()
		if startedAtMS > 0 {
			startedAt = time.UnixMilli(startedAtMS).UTC()
		}
		rec := run.Record{
			RunID:        runID,
			ItemID:       itemID,
			LaneID:       laneID,
			Backend:      backend,
			Seat:         seat,
			Workflow:     workflow,
			Node:         node,
			State:        run.StateTimedOut,
			EndCause:     run.EndLeaseReclaimed,
			StartedAt:    startedAt.Format(time.RFC3339),
			FinishedAt:   at.UTC().Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{},
		}
		body, mErr := json.Marshal(rec)
		if mErr != nil {
			return mErr
		}
		if _, aErr := run.Apply(ctx, tx, record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          run.RecordKind,
			ID:            "run-record-" + runID + "-reap",
			Producer:      record.Producer{System: record.System, Utility: drainmodel.Utility, Version: drainmodel.Version},
			CreatedAt:     at.UTC(),
			Subject:       &record.Subject{Kind: "run", ID: runID},
			Payload:       body,
		}); aErr != nil {
			return aErr
		}
		return nil
	}
	return run.TimeOutLeaseReclaimedRun(tx, runID, at)
}

func staleRunRowEvidence(r interface {
	QueryRow(string, ...any) *sql.Row
}, runID string) (string, bool, error) {
	var state, machineState string
	err := r.QueryRow(`SELECT state, COALESCE(machine_state,'') FROM runs WHERE run_id = ?`, runID).Scan(&state, &machineState)
	if errors.Is(err, sql.ErrNoRows) {
		return "no run row", true, nil
	}
	if err != nil {
		return "", false, err
	}
	if isEndedRunState(state) {
		return "ended run row (" + state + ")", true, nil
	}
	if isTerminalRunMachineState(machineState) {
		return "terminal run row (" + machineState + ")", true, nil
	}
	return "", false, nil
}

// terminalItemRunRow reads whether runID belongs to an item that is closed, landed or
// resolved elsewhere, with the runner PID and start recorded on its runs row. A missing
// row is not terminal.
func terminalItemRunRow(r interface {
	QueryRow(string, ...any) *sql.Row
}, runID string) (bool, int, string, error) {
	var terminal bool
	var pid sql.NullInt64
	var start sql.NullString
	err := r.QueryRow(`SELECT i.state IN ('closed', 'landed', 'resolved-elsewhere'), r.runner_pid, r.runner_start
		FROM runs r JOIN items i ON i.item_id = r.item_id
		WHERE r.run_id = ?`, runID).Scan(&terminal, &pid, &start)
	if errors.Is(err, sql.ErrNoRows) {
		var roTerminal bool
		roErr := r.QueryRow(`SELECT i.state IN ('closed', 'landed', 'resolved-elsewhere')
			FROM read_only_runs ro JOIN items i ON i.item_id = ro.item_id
			WHERE ro.group_id = ?
			LIMIT 1`, runID).Scan(&roTerminal)
		if errors.Is(roErr, sql.ErrNoRows) || (roErr != nil && strings.Contains(roErr.Error(), "no such table")) {
			return false, 0, "", nil
		}
		if roErr != nil {
			return false, 0, "", roErr
		}
		return roTerminal, 0, "", nil
	}
	if err != nil {
		return false, 0, "", err
	}
	return terminal, int(pid.Int64), start.String, nil
}

// releaseRunOrGroupLanes releases any lane leased to runID, and when runID is a
// settled read_only_runs member whose group has no unsettled members left, also
// releases any lane leased to its group_id.
func releaseRunOrGroupLanes[W any](tx *store.Tx, hasReadOnly bool, runID string, at time.Time, h ReapTxHost[W], evidence string) (bool, error) {
	leaseKeys := []string{runID}
	if hasReadOnly {
		var groupID string
		err := tx.Reader().QueryRow(`SELECT COALESCE(group_id, '') FROM read_only_runs WHERE run_id = ? LIMIT 1`, runID).Scan(&groupID)
		if err == nil && groupID != "" && groupID != runID {
			var unsettled int
			if uErr := tx.Reader().QueryRow(`SELECT COUNT(*) FROM read_only_runs WHERE group_id = ? AND settled = 0`, groupID).Scan(&unsettled); uErr != nil {
				return false, uErr
			}
			if unsettled == 0 {
				leaseKeys = append(leaseKeys, groupID)
			}
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	}
	releasedAny := false
	for _, leaseRunID := range leaseKeys {
		lRows, lErr := tx.Reader().Query(`SELECT lane_id FROM lanes WHERE run_id = ? AND state = ? ORDER BY lane_id`, leaseRunID, run.LaneStateLeased)
		if lErr != nil {
			return releasedAny, lErr
		}
		var leasedLanes []string
		for lRows.Next() {
			var lID string
			if sErr := lRows.Scan(&lID); sErr != nil {
				lRows.Close()
				return releasedAny, sErr
			}
			leasedLanes = append(leasedLanes, lID)
		}
		if lErr := lRows.Err(); lErr != nil {
			lRows.Close()
			return releasedAny, lErr
		}
		lRows.Close()
		for _, leasedLane := range leasedLanes {
			released, rErr := run.ReleaseLaneByRun(tx, leasedLane, leaseRunID, false, at)
			if rErr != nil {
				return releasedAny, rErr
			}
			if released {
				releasedAny = true
				if aErr := h.AppendEffect(tx, LaneReleasedKind, leaseRunID, laneReleasedPayload{
					LaneID:   leasedLane,
					RunID:    leaseRunID,
					Cause:    LaneReleaseReap,
					Evidence: evidence,
				}, at); aErr != nil {
					return releasedAny, aErr
				}
			}
		}
	}
	return releasedAny, nil
}

func streamsOpenForWriting(locate func(string) []string, runID string) (bool, error) {
	if locate == nil {
		return true, nil
	}
	for _, path := range locate(runID) {
		state, err := OpenForWriting(path)
		if err != nil || state == StreamWritten {
			return true, err
		}
	}
	return false, nil
}

// OffRotationStranded answers whether an unfinished run holds a lane this loop does not run
// under a lease with no expiry.
func OffRotationStranded[W any](work PendingWorkView[W], unbounded map[string]string, isActive func(string) bool, isDocumentDesk func(string) bool, isRotatedLane func(string) bool) bool {
	if work.Done || work.LaneReleased || work.AwaitsPreservation || work.RunID == "" || work.HasParallel {
		return false
	}
	if isActive(work.RunID) || unbounded[work.RunID] != work.LaneID || isDocumentDesk(work.LaneID) {
		return false
	}
	return !isRotatedLane(work.LaneID)
}

// OffRotationClaimGone answers whether nobody who could still be working an off-rotation run
// holds a claim on it: its dispatch owner and its examiner are absent, proven dead, or this
// loop, which already knows the run is not in flight (OffRotationStranded).
func OffRotationClaimGone[W any](owner, examiner *LoopOwner, here *LoopOwner, ev ReapEvidence[W]) bool {
	for _, o := range []*LoopOwner{owner, examiner} {
		if o == nil || ev.OwnerDead(o) {
			continue
		}
		if o.PID == here.PID && o.Start == here.Start && o.Domain == here.Domain {
			continue
		}
		return false
	}
	return true
}

// ReclaimOffRotationLease releases the lane of a run that ended on a lane outside the loop's
// rotation, guarded by the exact lease the evidence saw, and clears the claim that kept it.
func ReclaimOffRotationLease[W any](tx *store.Tx, work PendingWorkView[W], at time.Time, h ReapTxHost[W]) error {
	id, lane := work.RunID, work.LaneID
	released, err := run.ReleaseLaneByRun(tx, lane, id, true, at)
	if err != nil || !released {
		return err
	}
	if work.Examiner != nil {
		if err := h.AppendEffect(tx, ExaminationOwnerKind, id, (*LoopOwner)(nil), at); err != nil {
			return err
		}
	}
	if err := h.AppendEffect(tx, LaneReleasedKind, id, laneReleasedPayload{LaneID: lane, Cause: LaneReleaseReap}, at); err != nil {
		return err
	}
	if h.Reportf != nil {
		h.Reportf("loop: reclaimed lane %s: run %s ended there, the lane is outside this loop's rotation, and nothing holds the run; it settles where it ended\n", lane, id)
	}
	return nil
}

// RestartClaimOverEndedRun answers whether the run's latest dispatch claim is a workflow
// restart recorded after the run's terminal record. A restarted evaluator node keeps its run
// id (pendingDecision), so after a relaunch reclaims a live verify run, the restart's claim
// leases the lane to a run whose terminal record is already written. When that claim's loop
// dies before the run starts, the terminal record speaks for the earlier segment only: on
// 2026-11-28 the reaper read it as the claim's end and kept the claim's lease, and the item
// sat `running  no-lane` behind a run that did not exist across every later restart.
func RestartClaimOverEndedRun(r interface {
	QueryRow(string, ...any) *sql.Row
}, id string) (bool, error) {
	var ended sql.NullInt64
	if err := r.QueryRow(`SELECT event_seq FROM runs WHERE run_id = ?`, id).Scan(&ended); err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, err
	}
	var claimed int64
	var restart sql.NullBool
	err := r.QueryRow(`SELECT seq, json_extract(payload, '$.decision.workflow_restart') FROM events
		WHERE object_type = 'run' AND object_id = ? AND kind = ? ORDER BY seq DESC LIMIT 1`, id, DispatchStartedKind).Scan(&claimed, &restart)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return restart.Valid && restart.Bool && ended.Valid && ended.Int64 > 0 && claimed > ended.Int64, nil
}

// ResumeUnfinished answers whether the run's last run.resume or run.finish event is a
// run.resume: a continuation was claimed and has recorded no end since.
func ResumeUnfinished(r interface {
	QueryRow(string, ...any) *sql.Row
}, id string) (bool, error) {
	var kind string
	err := r.QueryRow(`SELECT kind FROM events WHERE object_type = 'run' AND object_id = ? AND kind IN (?, ?) ORDER BY seq DESC LIMIT 1`, id, run.ResumeKind, run.FinishKind).Scan(&kind)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return kind == run.ResumeKind, err
}

// ReclaimOrphanedResume releases the lane of a continuation whose run face died with
// nothing recorded (orphanedResume), guarded by the exact lease and the same last event the
// evidence saw.
func ReclaimOrphanedResume[W any](tx *store.Tx, work PendingWorkView[W], at time.Time, h ReapTxHost[W]) error {
	id, lane := work.RunID, work.LaneID
	if open, err := ResumeUnfinished(tx, id); err != nil || !open {
		return err
	}
	released, err := run.ReleaseLaneByRun(tx, lane, id, true, at)
	if err != nil || !released {
		return err
	}
	if err := h.AppendEffect(tx, LaneReleasedKind, id, laneReleasedPayload{
		LaneID:   lane,
		Cause:    LaneReleaseReap,
		Evidence: "interrupted-and-continued: resumed run face vanished with no end recorded; releasing lane to continue recorded session",
	}, at); err != nil {
		return err
	}
	if h.Reportf != nil {
		h.Reportf("loop: reclaimed lane %s: run %s resumed after a restart and its run face is gone with no end recorded; it settles and resumes again\n", lane, id)
	}
	return nil
}

// LeasesWithNoExpiry answers every lane leased with no expiry, keyed by the run it is
// leased to: the shape an examination's claim leaves, which ReapExpiredLeases never
// reclaims.
func LeasesWithNoExpiry(r *store.Reader) (map[string]string, error) {
	rows, err := r.Query(`SELECT run_id, lane_id FROM lanes WHERE state = ? AND run_id IS NOT NULL AND leased_until IS NULL`, run.LaneStateLeased)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	leases := map[string]string{}
	for rows.Next() {
		var runID, lane string
		if err := rows.Scan(&runID, &lane); err != nil {
			return nil, err
		}
		leases[runID] = lane
	}
	return leases, rows.Err()
}

// StuckExaminationLease answers whether an examined run's lease is stranded: its
// examination is recorded done, no examination in this loop holds it (the caller excluded
// l.active), its examiner is absent, dead or this loop, and its run face is gone.
func StuckExaminationLease[W any](examiner *LoopOwner, faceLive bool, here *LoopOwner, ev ReapEvidence[W]) bool {
	if faceLive {
		return false
	}
	return examiner == nil || ev.OwnerDead(examiner) || (examiner.PID == here.PID && examiner.Start == here.Start && examiner.Domain == here.Domain)
}

// ReclaimStuckLease releases an examined run's stranded lane (StuckExaminationLease), guarded
// by the exact lease the evidence saw, and records it as drain.lane-released with cause reap.
func ReclaimStuckLease[W any](tx *store.Tx, work PendingWorkView[W], at time.Time, ev ReapEvidence[W], h ReapTxHost[W]) error {
	id, lane := work.RunID, work.LaneID
	released, err := run.ReleaseLaneByRun(tx, lane, id, true, at)
	if err != nil || !released {
		return err
	}
	if err := h.AppendEffect(tx, LaneReleasedKind, id, laneReleasedPayload{
		LaneID:   lane,
		Cause:    LaneReleaseReap,
		Evidence: "interrupted-and-continued: examination completed and its lane remained leased after loop exit",
	}, at); err != nil {
		return err
	}
	*ev.Reclaimed = append(*ev.Reclaimed, fmt.Sprintf("loop: reclaimed lane %s: run %s was examined but its lane was still leased to it, and its run face is gone\n", lane, id))
	return nil
}

// ReapDeadLoopRuns closes only proven-dead loop-owned claims. A claim from another
// process domain is proven dead only by the evidence presence.go reads; legacy leases,
// unjudged owners and claims whose worker is still alive keep their protection.
//
// It reads no process table: every liveness answer comes from ev, gathered before
// the transaction, and each write is guarded by the exact claim it re-reads here.
func ReapDeadLoopRuns[W any](ctx context.Context, tx *store.Tx, at time.Time, ev ReapEvidence[W], h ReapTxHost[W]) error {
	if len(ev.Dead) > 0 {
		sRows, err := tx.Query(`SELECT session_id, loop_owner FROM drain_sessions WHERE ended_at IS NULL AND loop_owner IS NOT NULL`)
		if err != nil {
			return err
		}
		var deadSessions []string
		for sRows.Next() {
			var sid string
			var raw []byte
			if err := sRows.Scan(&sid, &raw); err != nil {
				sRows.Close()
				return err
			}
			var owner LoopOwner
			if err := json.Unmarshal(raw, &owner); err == nil && ev.Dead[owner] {
				deadSessions = append(deadSessions, sid)
			}
		}
		if err := sRows.Err(); err != nil {
			sRows.Close()
			return err
		}
		sRows.Close()
		for _, sid := range deadSessions {
			if _, err := tx.Exec(`UPDATE drain_sessions SET ended_at = ? WHERE session_id = ?`, at.UnixMilli(), sid); err != nil {
				return err
			}
		}
	}
	works, err := h.ReadPending(tx.Reader())
	if err != nil {
		return err
	}
	for _, work := range works {
		if work.RunID != "" && !ev.ReleaseFailed[work.RunID] {
			if lane, ok := ev.ResumeStuck[work.RunID]; ok && lane == work.LaneID {
				if err := ReclaimOrphanedResume(tx, work, at, h); err != nil {
					return err
				}
			}
		}
		if work.RunID != "" && !ev.ReleaseFailed[work.RunID] {
			if lane, ok := ev.OffRotation[work.RunID]; ok && lane == work.LaneID {
				if err := ReclaimOffRotationLease(tx, work, at, h); err != nil {
					return err
				}
			}
		}
		if work.Done && work.RunID != "" && !ev.ReleaseFailed[work.RunID] {
			if lane, ok := ev.Stuck[work.RunID]; ok && lane == work.LaneID {
				if err := ReclaimStuckLease(tx, work, at, ev, h); err != nil {
					return err
				}
			}
		}
		if (work.Done && !work.Examining) || work.RunID == "" {
			continue
		}
		if !work.Done && (work.Examining || work.Examiner != nil) && ev.TerminalExamRuns[work.RunID] && !ev.Live[work.RunID] && !ev.Faces[work.RunID] && !ev.DetachedGates[work.RunID] && !ev.ReleaseFailed[work.RunID] {
			examinerFree := work.Examiner == nil || ev.OwnerDead(work.Examiner) || (ev.Here != nil && *work.Examiner == *ev.Here)
			ownerFree := work.Owner == nil || ev.OwnerDead(work.Owner) || (ev.Here != nil && *work.Owner == *ev.Here)
			if examinerFree && ownerFree {
				if work.Examiner != nil {
					if err := h.AppendEffect(tx, ExaminationOwnerKind, work.RunID, (*LoopOwner)(nil), at); err != nil {
						return err
					}
				}
				if work.Examining {
					if err := h.AppendEffect(tx, ExaminationReleasedKind, work.RunID, examinationReleasedPayload{
						Cause:    LaneReleaseReap,
						Evidence: "terminal-item: item reached terminal state with pending examination lease; releasing examination claim",
					}, at); err != nil {
						return err
					}
				}
				released, err := run.ReleaseLaneAnyRun(tx, work.LaneID, []string{work.RunID, work.ParentRunID, work.ReadOnlyGroup}, false, true, at)
				if err != nil {
					return err
				}
				if released {
					if err := h.AppendEffect(tx, LaneReleasedKind, work.RunID, laneReleasedPayload{
						LaneID:   work.LaneID,
						RunID:    work.RunID,
						Cause:    LaneReleaseReap,
						Evidence: "terminal-item: item reached terminal state with pending examination lease; releasing lane",
					}, at); err != nil {
						return err
					}
				}
				if ev.Reclaimed != nil {
					*ev.Reclaimed = append(*ev.Reclaimed, fmt.Sprintf("loop: reclaimed pending examination for terminal item %s (run %s on %s)\n", work.ItemID, work.RunID, work.LaneID))
				}
				continue
			}
		}
		if work.Examining && work.HasParallel {
			live := false
			for _, pid := range work.ParallelRunIDs {
				live = live || ev.Faces[pid]
			}
			if live {
				continue
			}
		}
		if work.Examiner != nil {
			if !ev.OwnerDead(work.Examiner) {
				continue
			}
			if ev.OwnerDead(work.Examiner) {
				// An examination is claimed only for a run that has ended, so the run face
				// is the one process that can still own this lease (a continuation resuming
				// the run). A stray child carrying the run's markers does not: on 2026-11-17
				// one kept a dead examiner's lane leased, and its candidate unjudged, for
				// hours (TestADeadExaminersCandidateIsJudgedInItsOwnLaneDespiteAStrayChild).
				if !ev.Faces[work.RunID] {
					if err := h.AppendEffect(tx, ExaminationOwnerKind, work.RunID, (*LoopOwner)(nil), at); err != nil {
						return err
					}
					if work.Examining {
						if err := h.AppendEffect(tx, ExaminationReleasedKind, work.RunID, examinationReleasedPayload{
							Cause:    LaneReleaseReap,
							Evidence: "interrupted-and-continued: in-progress examination lost its examiner; releasing examination claim",
						}, at); err != nil {
							return err
						}
					}
					if !work.AwaitsPreservation && !ev.DetachedGates[work.RunID] && !ev.ReleaseFailed[work.RunID] {
						released, err := run.ReleaseLaneByRun(tx, work.LaneID, work.RunID, false, at)
						if err != nil {
							return err
						}
						if released {
							if err := h.AppendEffect(tx, LaneReleasedKind, work.RunID, laneReleasedPayload{
								LaneID:   work.LaneID,
								Cause:    LaneReleaseReap,
								Evidence: "interrupted-and-continued: in-progress examination lost its examiner; releasing lane",
							}, at); err != nil {
								return err
							}
						}
					}
				}
				if work.Examining {
					continue
				}
			}
		}
		id := work.RunID
		priorSession := ev.Prior[id] != "" && ev.Prior[id] == work.LoopID && !work.Ready && !work.Examining && work.Examiner == nil
		if !ev.OwnerDead(work.Owner) && !priorSession {
			continue
		}
		if !work.Examining {
			if handled, err := h.ReapParallel(ctx, tx, work.Raw, ev); err != nil {
				return err
			} else if handled {
				continue
			}
		}
		if ev.Live[id] {
			continue
		}
		markOrphaned := func() error {
			effect := orphanedRunEffectPayload{ResumeAfterRestart: priorSession && ev.RestartSessions[id]}
			if effect.ResumeAfterRestart {
				effect.Provenance = "interrupted-and-continued: run face vanished across loop restart; session_id, brief, and worktree match"
			} else if priorSession {
				effect.RunLost = ev.LostSessions[id]
			}
			if err := h.AppendEffect(tx, LoopOrphanedKind, id, effect, at); err != nil {
				return err
			}
			if ev.ReapedOrphans != nil {
				*ev.ReapedOrphans = append(*ev.ReapedOrphans, id)
			}
			if effect.ResumeAfterRestart && ev.Reclaimed != nil {
				*ev.Reclaimed = append(*ev.Reclaimed, fmt.Sprintf("loop: continuing orphaned run %s on %s in recorded session: %s\n", id, work.LaneID, effect.Provenance))
			} else if effect.RunLost != "" && ev.Reclaimed != nil {
				*ev.Reclaimed = append(*ev.Reclaimed, fmt.Sprintf("loop: holding run %s on %s as run-lost: its run face vanished across the loop restart and %s\n", id, work.LaneID, effect.RunLost))
			} else if priorSession && !effect.ResumeAfterRestart && ev.Reclaimed != nil {
				*ev.Reclaimed = append(*ev.Reclaimed, fmt.Sprintf("loop: restarting run %s on %s: its run face vanished across the loop restart and no resumable session was confirmed\n", id, work.LaneID))
			}
			return nil
		}
		if work.Examining {
			// Examination is not another execution of the node. Recover its
			// lease without inventing a terminal node record or spending a run.
			if work.ParentRunID != "" && ev.Live[work.ParentRunID] {
				continue
			}
			if !work.AwaitsPreservation && !ev.DetachedGates[id] && !ev.ReleaseFailed[id] {
				released, err := run.ReleaseLaneAnyRun(tx, work.LaneID, []string{id, work.ParentRunID, work.ReadOnlyGroup}, false, true, at)
				if err != nil {
					return err
				}
				if released {
					if err := h.AppendEffect(tx, LaneReleasedKind, id, laneReleasedPayload{
						LaneID:   work.LaneID,
						RunID:    id,
						Cause:    LaneReleaseReap,
						Evidence: "interrupted-and-continued: in-progress examination lost its loop owner; releasing lane for re-examination",
					}, at); err != nil {
						return err
					}
				}
			}
			if work.Examiner != nil {
				if err := h.AppendEffect(tx, ExaminationOwnerKind, id, (*LoopOwner)(nil), at); err != nil {
					return err
				}
			}
			if err := h.AppendEffect(tx, ExaminationReleasedKind, id, examinationReleasedPayload{
				Cause:    LaneReleaseReap,
				Evidence: "interrupted-and-continued: in-progress examination lost its loop owner; releasing examination claim",
			}, at); err != nil {
				return err
			}
			if ev.Reclaimed != nil {
				*ev.Reclaimed = append(*ev.Reclaimed, fmt.Sprintf("loop: reclaimed in-progress examination for run %s on %s: its loop owner died; releasing claim for re-examination\n", id, work.LaneID))
			}
			continue
		}
		var terminal int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM runs WHERE run_id = ? AND (state != ? OR machine_state IN (?, ?, ?, ?))`,
			id, run.StateRunning, run.RunMachineSucceeded, run.RunMachineFailed, run.RunMachineInterrupted, run.RunMachineCancelled).Scan(&terminal); err != nil {
			return err
		}
		if terminal > 0 {
			// A restarted evaluator node keeps its run id, so its restart claim names a run
			// that already ended. That earlier end is not this claim's: the claim is
			// reaped as one with no terminal record (below), or its lease outlives it.
			if over, err := RestartClaimOverEndedRun(tx.Reader(), id); err != nil {
				return err
			} else if over {
				terminal = 0
			}
		}
		if terminal > 0 {
			resumed, err := RunHasActiveResume(tx.Reader(), id)
			if err != nil {
				return err
			}
			if resumed {
				if !ev.ReleaseFailed[id] {
					ok, err := run.ExpireLaneLease(tx, work.LaneID, id, at)
					if err != nil {
						return err
					}
					if ok {
						if _, err := run.ReapExpiredLeases(ctx, tx, at); err != nil {
							return err
						}
					}
				}
				var existingMachineState string
				if err := tx.QueryRow(`SELECT COALESCE(machine_state,'') FROM runs WHERE run_id = ?`, id).Scan(&existingMachineState); err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				if existingMachineState == run.RunMachineSucceeded || existingMachineState == run.RunMachineCancelled {
					continue
				}
				prev, err := h.TerminalRecord(tx.Reader(), id)
				if err != nil {
					return err
				}
				backend := ""
				var route, harness, seat, workflow, node, startedAt string
				var artifactRefs []run.ArtifactRef
				var usage *run.Usage
				if prev != nil {
					backend = prev.Backend
					route = prev.Route
					harness = prev.Harness
					seat = prev.Seat
					workflow = prev.Workflow
					node = prev.Node
					startedAt = prev.StartedAt
					artifactRefs = prev.ArtifactRefs
					usage = prev.Usage
				}
				if work.StampedBackend != "" {
					backend = work.StampedBackend
				}
				// A field nobody recorded is written as not recorded. It is never taken from
				// the request or from now: the run face died without saying it.
				if seat == "" {
					seat = NotRecorded
				}
				if node == "" {
					node = NotRecorded
				}
				if startedAt == "" {
					// The store holds only a number for the start, so the earliest recorded
					// fact stands in: the time the run was resumed. Never now.
					startedAt, err = ResumeRecordedAt(tx.Reader(), id)
					if err != nil {
						return err
					}
				}
				if usage != nil && usage.Tokens == nil && usage.CostUSD == nil && usage.Details == nil {
					usage = nil
				}
				interruptedRec := run.Record{
					RunID:        id,
					ItemID:       work.ItemID,
					LaneID:       work.LaneID,
					Backend:      backend,
					Route:        route,
					Harness:      harness,
					Seat:         seat,
					Workflow:     workflow,
					Node:         node,
					State:        run.StateTimedOut,
					EndCause:     run.EndLeaseReclaimed,
					Resumed:      true,
					StartedAt:    startedAt,
					FinishedAt:   at.UTC().Format(time.RFC3339),
					ArtifactRefs: artifactRefs,
					Usage:        usage,
				}
				if interruptedRec.Usage == nil {
					interruptedRec.SpendStatus = "unreported"
					interruptedRec.SpendNote = "the resumed run face left no terminal record; its lease was reclaimed"
				}
				body, err := json.Marshal(interruptedRec)
				if err != nil {
					return err
				}
				if _, err := run.Apply(ctx, tx, record.Envelope{
					RecordVersion: record.SupportedVersion,
					Kind:          run.RecordKind,
					ID:            "run-record-" + id + "-reap",
					Producer:      record.Producer{System: record.System, Utility: drainmodel.Utility, Version: drainmodel.Version},
					CreatedAt:     at.UTC(),
					Subject:       &record.Subject{Kind: "run", ID: id},
					Payload:       body,
				}); err != nil {
					return err
				}
				if err := markOrphaned(); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE node_runs SET outcome = 'interrupted' WHERE run_id = ? AND outcome = 'running'`, id); err != nil {
					return err
				}
				if ev.ReapedSingle != nil && work.SingleRecoverable {
					*ev.ReapedSingle = append(*ev.ReapedSingle, h.CloneRaw(work.Raw))
				}
				continue
			}
			// A terminal result alone does not establish that the supervisor
			// interrupted it. Ordinary stops intentionally leave workers alive.
			if work.HasWorkflow && !work.Orphaned {
				rec, err := h.TerminalRecord(tx.Reader(), id)
				if err != nil {
					return err
				}
				// The runner can record its signal after the loop has died,
				// leaving no loop-stop marker. Proven owner death and no live
				// worker still make this interrupted node safe to replay.
				if rec != nil && rec.EndCause == run.EndSignal {
					if err := markOrphaned(); err != nil {
						return err
					}
				}
			}
			if work.Orphaned && ev.ReapedSingle != nil && work.SingleRecoverable {
				*ev.ReapedSingle = append(*ev.ReapedSingle, h.CloneRaw(work.Raw))
			}
			continue
		}
		if priorSession && ev.Unlaunched[id] {
			// ClaimLease records an allocation before staging, not proof that a
			// process started. If exec overtook the handoff, restore the offer
			// without inventing a finish or consuming the node's run ID.
			if err := h.RetractClaim(tx, work.Raw, at); err != nil {
				return err
			}
			continue
		}
		// Reap under the same transaction and guarded by this exact claim. No
		// unbounded lease becomes expiring merely because another loop started.
		if !ev.ReleaseFailed[id] {
			ok, err := run.ExpireLaneLease(tx, work.LaneID, id, at)
			if err != nil {
				return err
			}
			if !ok {
				// If the lane lease was already released or reassigned while a dead
				// running row remained in runs, close that row and mark the run
				// orphaned so it cannot stay phantom-live or starve --lanes N.
				var runningRow int
				if err := tx.QueryRow(`SELECT COUNT(*) FROM runs WHERE run_id = ? AND state = ?`, id, run.StateRunning).Scan(&runningRow); err != nil {
					return err
				}
				if runningRow == 0 {
					continue
				}
				if err := closeDeadRunningRow(ctx, tx, id, work.ItemID, work.LaneID, work.StampedBackend, work.StampedSeat, work.StampedWorkflow, work.StampedNode, at); err != nil {
					return err
				}
			} else {
				if _, err := run.ReapExpiredLeases(ctx, tx, at); err != nil {
					return err
				}
				if err := closeDeadRunningRow(ctx, tx, id, work.ItemID, work.LaneID, work.StampedBackend, work.StampedSeat, work.StampedWorkflow, work.StampedNode, at); err != nil {
					return err
				}
			}
		} else {
			if err := run.TimeOutLeaseReclaimedRun(tx, id, at); err != nil {
				return err
			}
		}
		if err := markOrphaned(); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE node_runs SET outcome = 'interrupted' WHERE run_id = ? AND outcome = 'running'`, id); err != nil {
			return err
		}
		if ev.ReapedSingle != nil && work.SingleRecoverable {
			*ev.ReapedSingle = append(*ev.ReapedSingle, h.CloneRaw(work.Raw))
		}
	}
	var hasRORForStale int
	if len(ev.StaleLeases) > 0 {
		if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='read_only_runs'`).Scan(&hasRORForStale); err != nil {
			return err
		}
	}
	for _, stale := range ev.StaleLeases {
		if ev.ReleaseFailed[stale.RunID] {
			continue
		}
		if _, ok, err := staleRunRowEvidence(tx, stale.RunID); err != nil {
			return err
		} else if !ok {
			continue
		}
		released, err := run.ReleaseLaneByRun(tx, stale.LaneID, stale.RunID, !stale.AllowExpiring, at)
		if err != nil {
			return err
		}
		if !released {
			continue
		}
		if hasRORForStale > 0 {
			mRows, mErr := tx.Reader().Query(`SELECT run_id FROM read_only_runs WHERE group_id = ? AND settled = 0`, stale.RunID)
			if mErr != nil {
				return mErr
			}
			var memberIDs []string
			for mRows.Next() {
				var mID string
				if sErr := mRows.Scan(&mID); sErr != nil {
					mRows.Close()
					return sErr
				}
				memberIDs = append(memberIDs, mID)
			}
			if mErr := mRows.Err(); mErr != nil {
				mRows.Close()
				return mErr
			}
			mRows.Close()
			for _, mID := range memberIDs {
				if sErr := run.SettleReadOnlyRun(tx, mID); sErr != nil {
					return sErr
				}
			}
		}
		if err := h.AppendEffect(tx, LaneReleasedKind, stale.RunID, laneReleasedPayload{
			LaneID:   stale.LaneID,
			RunID:    stale.RunID,
			Cause:    LaneReleaseReap,
			Evidence: stale.Evidence,
		}, at); err != nil {
			return err
		}
		if ev.Reclaimed != nil {
			*ev.Reclaimed = append(*ev.Reclaimed, fmt.Sprintf("loop: reclaimed lane %s: run %s has %s\n", stale.LaneID, stale.RunID, stale.Evidence))
		}
	}
	var hasNodeRuns, hasReadOnlyRuns int
	if len(ev.BlockedDeadRuns) > 0 {
		if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='node_runs'`).Scan(&hasNodeRuns); err != nil {
			return err
		}
		if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='read_only_runs'`).Scan(&hasReadOnlyRuns); err != nil {
			return err
		}
	}
	for _, cand := range ev.BlockedDeadRuns {
		var itemState string
		err := tx.QueryRow(`SELECT state FROM items WHERE item_id = ?`, cand.ItemID).Scan(&itemState)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && itemState != "blocked" && itemState != "paused" && itemState != "closed" && itemState != "landed" && itemState != "resolved-elsewhere") {
			continue
		}
		if err != nil {
			return err
		}
		var runState, machineState, laneID, backend, seat, workflow, node string
		var startedAtMS int64
		err = tx.QueryRow(`SELECT state, COALESCE(machine_state,''), COALESCE(lane_id,''), COALESCE(backend,''), COALESCE(seat,''), COALESCE(workflow,''), COALESCE(node,''), COALESCE(started_at,0) FROM runs WHERE run_id = ?`, cand.RunID).
			Scan(&runState, &machineState, &laneID, &backend, &seat, &workflow, &node, &startedAtMS)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		alreadyTerminal := err == nil && isTerminalRunMachineState(machineState)
		settledAny := false
		if err == nil && runState == run.StateRunning && !alreadyTerminal {
			if !ev.ReleaseFailed[cand.RunID] && laneID != "" && backend != "" {
				startedAt := at.UTC()
				if startedAtMS > 0 {
					startedAt = time.UnixMilli(startedAtMS).UTC()
				}
				rec := run.Record{
					RunID:        cand.RunID,
					ItemID:       cand.ItemID,
					LaneID:       laneID,
					Backend:      backend,
					Seat:         seat,
					Workflow:     workflow,
					Node:         node,
					State:        run.StateTimedOut,
					EndCause:     run.EndLeaseReclaimed,
					StartedAt:    startedAt.Format(time.RFC3339),
					FinishedAt:   at.UTC().Format(time.RFC3339),
					ArtifactRefs: []run.ArtifactRef{},
				}
				body, mErr := json.Marshal(rec)
				if mErr != nil {
					return mErr
				}
				if _, aErr := run.Apply(ctx, tx, record.Envelope{
					RecordVersion: record.SupportedVersion,
					Kind:          run.RecordKind,
					ID:            "run-record-" + cand.RunID + "-reap",
					Producer:      record.Producer{System: record.System, Utility: drainmodel.Utility, Version: drainmodel.Version},
					CreatedAt:     at.UTC(),
					Subject:       &record.Subject{Kind: "run", ID: cand.RunID},
					Payload:       body,
				}); aErr != nil {
					return aErr
				}
			} else {
				if uErr := run.TimeOutLeaseReclaimedRun(tx, cand.RunID, at); uErr != nil {
					return uErr
				}
			}
			settledAny = true
		}
		if hasNodeRuns > 0 && !alreadyTerminal {
			res, nErr := tx.Exec(`UPDATE node_runs SET outcome = 'interrupted' WHERE run_id = ? AND outcome = 'running'`, cand.RunID)
			if nErr != nil {
				return nErr
			}
			if n, _ := res.RowsAffected(); n > 0 {
				settledAny = true
			}
		}
		if hasReadOnlyRuns > 0 {
			if sErr := run.SettleReadOnlyRun(tx, cand.RunID); sErr != nil {
				return sErr
			}
		}
		if !ev.ReleaseFailed[cand.RunID] {
			releasedAny, rErr := releaseRunOrGroupLanes(tx, hasReadOnlyRuns > 0, cand.RunID, at, h, fmt.Sprintf("item %s is %s and worker process is dead", cand.ItemID, itemState))
			if rErr != nil {
				return rErr
			}
			if releasedAny {
				settledAny = true
			}
		}
		if settledAny && ev.Reclaimed != nil {
			*ev.Reclaimed = append(*ev.Reclaimed, fmt.Sprintf("loop: settled dead run %s for %s item %s: worker process is dead\n", cand.RunID, itemState, cand.ItemID))
		}
	}
	for _, cand := range ev.OrphanedTriageRuns {
		var leased int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM lanes WHERE run_id = ? AND state = ?`, cand.RunID, run.LaneStateLeased).Scan(&leased); err != nil {
			return err
		}
		if leased > 0 {
			continue
		}
		var runState, machineState, laneID, backend, seat, workflow, node string
		var startedAtMS int64
		err := tx.QueryRow(`SELECT state, COALESCE(machine_state,''), COALESCE(lane_id,''), COALESCE(backend,''), COALESCE(seat,''), COALESCE(workflow,''), COALESCE(node,''), COALESCE(started_at,0) FROM runs WHERE run_id = ?`, cand.RunID).
			Scan(&runState, &machineState, &laneID, &backend, &seat, &workflow, &node, &startedAtMS)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (runState != run.StateRunning || isTerminalRunMachineState(machineState))) {
			continue
		}
		if err != nil {
			return err
		}
		if !ev.ReleaseFailed[cand.RunID] && laneID != "" && backend != "" {
			startedAt := at.UTC()
			if startedAtMS > 0 {
				startedAt = time.UnixMilli(startedAtMS).UTC()
			}
			rec := run.Record{
				RunID:        cand.RunID,
				ItemID:       cand.ItemID,
				LaneID:       laneID,
				Backend:      backend,
				Seat:         seat,
				Workflow:     workflow,
				Node:         node,
				State:        run.StateTimedOut,
				EndCause:     run.EndLeaseReclaimed,
				StartedAt:    startedAt.Format(time.RFC3339),
				FinishedAt:   at.UTC().Format(time.RFC3339),
				ArtifactRefs: []run.ArtifactRef{},
			}
			body, mErr := json.Marshal(rec)
			if mErr != nil {
				return mErr
			}
			if _, aErr := run.Apply(ctx, tx, record.Envelope{
				RecordVersion: record.SupportedVersion,
				Kind:          run.RecordKind,
				ID:            "run-record-" + cand.RunID + "-reap",
				Producer:      record.Producer{System: record.System, Utility: drainmodel.Utility, Version: drainmodel.Version},
				CreatedAt:     at.UTC(),
				Subject:       &record.Subject{Kind: "run", ID: cand.RunID},
				Payload:       body,
			}); aErr != nil {
				return aErr
			}
		} else {
			if uErr := run.TimeOutLeaseReclaimedRun(tx, cand.RunID, at); uErr != nil {
				return uErr
			}
		}
		if ev.Reclaimed != nil {
			*ev.Reclaimed = append(*ev.Reclaimed, fmt.Sprintf("loop: settled orphaned triage run %s on %s: no live lease or process\n", cand.RunID, laneID))
		}
	}
	var hasRORForOrphans int
	if len(ev.OrphanedReadOnlyRuns) > 0 {
		if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='read_only_runs'`).Scan(&hasRORForOrphans); err != nil {
			return err
		}
	}
	for _, cand := range ev.OrphanedReadOnlyRuns {
		var leased int
		if cand.GroupID != "" {
			if err := tx.QueryRow(`SELECT COUNT(*) FROM lanes WHERE run_id IN (?, ?) AND state = ?`, cand.RunID, cand.GroupID, run.LaneStateLeased).Scan(&leased); err != nil {
				return err
			}
		} else {
			if err := tx.QueryRow(`SELECT COUNT(*) FROM lanes WHERE run_id = ? AND state = ?`, cand.RunID, run.LaneStateLeased).Scan(&leased); err != nil {
				return err
			}
		}
		if leased > 0 {
			continue
		}
		var runState, machineState, laneID, backend, seat, workflow, node string
		var startedAtMS int64
		err := tx.QueryRow(`SELECT state, COALESCE(machine_state,''), COALESCE(lane_id,''), COALESCE(backend,''), COALESCE(seat,''), COALESCE(workflow,''), COALESCE(node,''), COALESCE(started_at,0) FROM runs WHERE run_id = ?`, cand.RunID).
			Scan(&runState, &machineState, &laneID, &backend, &seat, &workflow, &node, &startedAtMS)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (runState != run.StateRunning || isTerminalRunMachineState(machineState))) {
			continue
		}
		if err != nil {
			return err
		}
		if !ev.ReleaseFailed[cand.RunID] && laneID != "" && backend != "" {
			startedAt := at.UTC()
			if startedAtMS > 0 {
				startedAt = time.UnixMilli(startedAtMS).UTC()
			}
			rec := run.Record{
				RunID:        cand.RunID,
				ItemID:       cand.ItemID,
				LaneID:       laneID,
				Backend:      backend,
				Seat:         seat,
				Workflow:     workflow,
				Node:         node,
				State:        run.StateTimedOut,
				EndCause:     run.EndLeaseReclaimed,
				StartedAt:    startedAt.Format(time.RFC3339),
				FinishedAt:   at.UTC().Format(time.RFC3339),
				ArtifactRefs: []run.ArtifactRef{},
			}
			body, mErr := json.Marshal(rec)
			if mErr != nil {
				return mErr
			}
			if _, aErr := run.Apply(ctx, tx, record.Envelope{
				RecordVersion: record.SupportedVersion,
				Kind:          run.RecordKind,
				ID:            "run-record-" + cand.RunID + "-reap",
				Producer:      record.Producer{System: record.System, Utility: drainmodel.Utility, Version: drainmodel.Version},
				CreatedAt:     at.UTC(),
				Subject:       &record.Subject{Kind: "run", ID: cand.RunID},
				Payload:       body,
			}); aErr != nil {
				return aErr
			}
		} else {
			if uErr := run.TimeOutLeaseReclaimedRun(tx, cand.RunID, at); uErr != nil {
				return uErr
			}
		}
		if hasRORForOrphans > 0 {
			if sErr := run.SettleReadOnlyRun(tx, cand.RunID); sErr != nil {
				return sErr
			}
		}
		if ev.Reclaimed != nil {
			*ev.Reclaimed = append(*ev.Reclaimed, fmt.Sprintf("loop: settled orphaned read-only run %s on %s: no live lease or process\n", cand.RunID, laneID))
		}
	}
	if len(ev.DeadPIDRuns) > 0 {
		var hasNodeRunsDP, hasReadOnlyRunsDP int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='node_runs'`).Scan(&hasNodeRunsDP); err != nil {
			return err
		}
		if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='read_only_runs'`).Scan(&hasReadOnlyRunsDP); err != nil {
			return err
		}
		worksByRunID := map[string]PendingWorkView[W]{}
		for _, w := range works {
			if w.RunID != "" {
				worksByRunID[w.RunID] = w
			}
		}
		for _, cand := range ev.DeadPIDRuns {
			var runState, machineState, laneID string
			var runnerPID sql.NullInt64
			var runnerStart sql.NullString
			err := tx.QueryRow(`SELECT state, COALESCE(machine_state,''), COALESCE(lane_id,''), runner_pid, runner_start FROM runs WHERE run_id = ?`, cand.RunID).
				Scan(&runState, &machineState, &laneID, &runnerPID, &runnerStart)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && runState != run.StateRunning) {
				continue
			}
			if err != nil {
				return err
			}
			if cand.RunnerPID == 0 {
				// A workerless candidate must still record no worker process, and no live process may
				// carry its run id. A recorded PID with unknown liveness is never proof of a dead worker.
				if (runnerPID.Valid && runnerPID.Int64 > 0) || ev.Live[cand.RunID] {
					continue
				}
			} else if cand.RunnerStart == "" {
				// A positive PID with no start marker is dead only when that PID has no process entry
				// and no live process carries its run id. A PID that still exists is unverifiable.
				if !runnerPID.Valid || int(runnerPID.Int64) != cand.RunnerPID || (runnerStart.Valid && runnerStart.String != "") || ev.Live[cand.RunID] || processExists(cand.RunnerPID) {
					continue
				}
			} else if !runnerPID.Valid || int(runnerPID.Int64) != cand.RunnerPID || !runnerStart.Valid || runnerStart.String != cand.RunnerStart {
				continue
			}
			w, hasWork := worksByRunID[cand.RunID]
			alreadyTerminal := isTerminalRunMachineState(machineState)
			if !alreadyTerminal {
				if !ev.ReleaseFailed[cand.RunID] {
					if err := closeDeadRunningRow(ctx, tx, cand.RunID, cand.ItemID, cand.LaneID, w.StampedBackend, w.StampedSeat, w.StampedWorkflow, w.StampedNode, at); err != nil {
						return err
					}
				} else {
					if err := run.TimeOutLeaseReclaimedRun(tx, cand.RunID, at); err != nil {
						return err
					}
				}
				if hasNodeRunsDP > 0 {
					if _, err := tx.Exec(`UPDATE node_runs SET outcome = 'interrupted' WHERE run_id = ? AND outcome = 'running'`, cand.RunID); err != nil {
						return err
					}
				}
			}
			if hasReadOnlyRunsDP > 0 {
				if err := run.SettleReadOnlyRun(tx, cand.RunID); err != nil {
					return err
				}
			}
			releasedAnyLane := false
			if !ev.ReleaseFailed[cand.RunID] {
				var rErr error
				releasedAnyLane, rErr = releaseRunOrGroupLanes(tx, hasReadOnlyRunsDP > 0, cand.RunID, at, h, deadRunReason(cand.RunnerPID))
				if rErr != nil {
					return rErr
				}
			}
			if !alreadyTerminal && hasWork && !w.Done && !w.Orphaned {
				if err := h.AppendEffect(tx, LoopOrphanedKind, cand.RunID, orphanedRunEffectPayload{}, at); err != nil {
					return err
				}
				if ev.ReapedOrphans != nil {
					*ev.ReapedOrphans = append(*ev.ReapedOrphans, cand.RunID)
				}
				if ev.ReapedSingle != nil && w.SingleRecoverable {
					*ev.ReapedSingle = append(*ev.ReapedSingle, h.CloneRaw(w.Raw))
				}
			}
			if laneID == "" {
				laneID = cand.LaneID
			}
			if ev.Reclaimed != nil && (!alreadyTerminal || releasedAnyLane) {
				*ev.Reclaimed = append(*ev.Reclaimed, fmt.Sprintf("loop: settled dead-PID run %s (pid=%d) on %s: runner process is dead\n", cand.RunID, cand.RunnerPID, laneID))
			}
		}
	}
	return nil
}

// processExists answers whether a PID still has a process entry. Any error other than a
// vanished entry counts as existing, so a PID that cannot be judged is never proof of death.
// A zombie still has an entry and so still counts as existing.
func processExists(pid int) bool {
	_, err := ProcessStart(pid)
	return !ProcessGone(err)
}

// deadRunReason names why a reaped running row holds no berth: a dead runner process, or,
// for a workerless row, no recorded worker process at all.
func deadRunReason(pid int) string {
	if pid == 0 {
		return "run has no recorded worker process"
	}
	return fmt.Sprintf("runner process pid=%d is dead", pid)
}

// ResumeRecordedAt reads when the run's latest resume was recorded, as an RFC 3339 time.
func ResumeRecordedAt(r *store.Reader, id string) (string, error) {
	var ts int64
	if err := r.QueryRow(`SELECT ts FROM events WHERE object_type='run' AND object_id=? AND kind=? ORDER BY seq DESC LIMIT 1`, id, run.ResumeKind).Scan(&ts); err != nil {
		return "", err
	}
	return time.UnixMilli(ts).UTC().Format(time.RFC3339), nil
}

func RunHasActiveResume(r *store.Reader, id string) (bool, error) {
	var latest string
	err := r.QueryRow(`SELECT kind FROM events WHERE object_type='run' AND object_id=? AND kind IN (?,?) ORDER BY seq DESC LIMIT 1`, id, run.ResumeKind, run.FinishKind).Scan(&latest)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return latest == run.ResumeKind, nil
}

// MissingRunStreams checks whether every stream file returned by locate is absent.
// ProcessSteps opens these streams before Start and keeps them after exit. Only
// their confirmed absence counts; a locator we don't know or an inaccessible
// path cannot distinguish an unlaunched claim from a lost worker.
func MissingRunStreams(locate func(runID string) []string, id string) bool {
	if locate == nil {
		return false
	}
	paths := locate(id)
	for _, path := range paths {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return false
		}
	}
	return len(paths) > 0
}

// NoSavedSession names the failed session_id confirmation for a run that is not a
// single workflow node saved at a gap, so has no session to continue.
func NoSavedSession(parallel bool) string {
	if parallel {
		return "session_id: a read-only parallel node keeps no resumable session"
	}
	return "session_id: the run has no session saved at a gap to continue"
}

// FailedSessionConfirmation checks local staging outside the write transaction and
// names, in words, the first confirmation that failed: the worktree, the log, the
// brief or the session_id. "" means the session is confirmed. A staged id alone is
// not evidence that a worker ever started.
func FailedSessionConfirmation(root, id, lane, laneTarget, briefFile string) (string, error) {
	if info, err := os.Stat(laneTarget); err != nil || !info.IsDir() {
		return "worktree: the lane's worktree " + laneTarget + " is not a directory", nil
	}
	log, err := os.Stat(filepath.Join(lane, id+".log"))
	if err != nil || log.Size() == 0 {
		return "log: the run's log " + id + ".log is missing or empty", nil
	}
	if _, err := os.Stat(filepath.Join(lane, briefFile)); err != nil {
		return "brief: the brief " + briefFile + " is missing from the lane", nil
	}
	session, err := drainmodel.ReadSessionID(lane)
	if err != nil || session == "" {
		return "session_id: the lane records no session id", nil
	}
	// A reused lane's session file is not proof of ownership. Staging archived
	// the session of this exact run before handing it off.
	stagedSession, err := drainmodel.ReadSessionID(drainmodel.RunDir(root, id))
	if err != nil || session != stagedSession {
		return "session_id: the lane's session id is not the one staged for this run", nil
	}
	return "", nil
}
