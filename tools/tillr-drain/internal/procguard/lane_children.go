package procguard

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// LaneChildrenHooks connects RecheckLaneChildren to drain's lane-rotation state.
type LaneChildrenHooks struct {
	LoadLaneConditions    func(ctx context.Context) error
	Lanes                 func() []string
	HeldChildrenLanes     func() []string
	ResolveRunLeftBy      func(ctx context.Context, lane, runID string) string
	HoldLaneChildren      func(ctx context.Context, lane string, pids []int, leftBy, endedRunID string) error
	HoldLaneChildrenProcs func(ctx context.Context, lane string, procs []SurvivingProcess, leftBy, endedRunID string) error
	HasLaneCondition      func(lane string) bool
	RestoreLane           func(ctx context.Context, lane string) error
}

const runFaceExitGrace = 5 * time.Second

// RecheckLaneChildren reads the process table once for all ended runs. Store release
// is independent of rotation: an idle lane must not be reused while an old run's
// marked processes can still write there. This also recovers holds after a crash
// between release and recording the refusal, and after a supervisor restart.
func RecheckLaneChildren(ctx context.Context, storePath, laneRoot string, h LaneChildrenHooks) error {
	return RecheckLaneChildrenWithProcRoot(ctx, storePath, laneRoot, "", h)
}

// RecheckLaneChildrenWithProcRoot is RecheckLaneChildren with an explicit procRoot
// (defaulting to /proc when empty) for synthetic /proc testing.
func RecheckLaneChildrenWithProcRoot(ctx context.Context, storePath, laneRoot, procRoot string, h LaneChildrenHooks) error {
	if err := h.LoadLaneConditions(ctx); err != nil {
		return err
	}
	resolvedStore, err := ProcessStoreIdentity(storePath)
	if err != nil {
		return err
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return err
	}
	ended := map[string]string{}
	endedAt := map[string]int64{}
	liveRuns := map[string]bool{}
	leasedLanes := map[string]bool{}
	scratchByRun := map[string][]string{}
	execIDsByRun := map[string]map[string]bool{}
	runTmpByRun := map[string][]string{}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		// endedAt is the seq of the latest record that ended each run: its runs row's
		// finish event, or a release. A run.resume after it is a continuation of the same
		// run that has not ended yet (tillr-run claimLane), so that run is live again.
		rows, err := r.Query(`SELECT run_id, lane_id, event_seq, artifact_refs FROM runs UNION SELECT run_id, lane_id, 0, '[]' FROM read_only_runs WHERE settled=1`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, lane, refsRaw string
			var seq int64
			if err := rows.Scan(&id, &lane, &seq, &refsRaw); err != nil {
				return err
			}
			ended[id] = lane
			endedAt[id] = max(endedAt[id], seq)
			if refs := decodeScratchRefs(refsRaw); len(refs) > 0 {
				scratchByRun[id] = append(scratchByRun[id], refs...)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		// Legacy leases can be released without a terminal row. The recorded
		// release still binds their run to its lane, including after a restart.
		releases, err := r.Query(`SELECT seq, kind, object_id, payload FROM events WHERE kind IN (?, ?) ORDER BY seq`, run.ReleaseKind, LaneReleasedKind)
		if err != nil {
			return err
		}
		defer releases.Close()
		for releases.Next() {
			var seq int64
			var kind, id string
			var raw []byte
			if err := releases.Scan(&seq, &kind, &id, &raw); err != nil {
				return err
			}
			if kind == run.ReleaseKind {
				var release run.Release
				if err := json.Unmarshal(raw, &release); err != nil {
					return err
				}
				if release.Result == run.ReleaseReleased && release.RunID != "" {
					ended[release.RunID] = release.LaneID
					endedAt[release.RunID] = max(endedAt[release.RunID], seq)
				}
			} else {
				var release laneReleasedPayload
				if err := json.Unmarshal(raw, &release); err != nil {
					return err
				}
				ended[id] = release.LaneID
				endedAt[id] = max(endedAt[id], seq)
			}
		}
		if err := releases.Err(); err != nil {
			return err
		}
		releases.Close()
		resumes, err := r.Query(`SELECT object_id, MAX(seq) FROM events WHERE kind = ? AND object_type = 'run' GROUP BY object_id`, run.ResumeKind)
		if err != nil {
			return err
		}
		defer resumes.Close()
		for resumes.Next() {
			var id string
			var seq int64
			if err := resumes.Scan(&id, &seq); err != nil {
				return err
			}
			if _, ok := ended[id]; ok && seq > endedAt[id] {
				delete(ended, id)
				liveRuns[id] = true
			}
		}
		if err := resumes.Err(); err != nil {
			return err
		}
		resumes.Close()
		// A run that currently holds a lane lease or is an unsettled read-only group
		// member is live right now, even if an earlier run with the same ID ended.
		active, err := r.Query(`SELECT run_id FROM lanes WHERE state = ? AND run_id IS NOT NULL AND run_id != '' UNION SELECT run_id FROM read_only_runs WHERE settled = 0`, run.LaneStateLeased)
		if err != nil {
			return err
		}
		defer active.Close()
		for active.Next() {
			var id string
			if err := active.Scan(&id); err != nil {
				return err
			}
			delete(ended, id)
			liveRuns[id] = true
		}
		if err := active.Err(); err != nil {
			return err
		}
		active.Close()

		leasedRows, err := r.Query(`SELECT lane_id FROM lanes WHERE state = ?`, run.LaneStateLeased)
		if err != nil {
			return err
		}
		defer leasedRows.Close()
		for leasedRows.Next() {
			var lane string
			if err := leasedRows.Scan(&lane); err != nil {
				return err
			}
			leasedLanes[lane] = true
		}
		if err := leasedRows.Err(); err != nil {
			return err
		}
		leasedRows.Close()

		allocRows, err := r.Query(`SELECT object_id, payload FROM events WHERE kind = ?`, run.AllocateKind)
		if err != nil {
			return err
		}
		defer allocRows.Close()
		for allocRows.Next() {
			var objID *string
			var raw []byte
			if err := allocRows.Scan(&objID, &raw); err != nil {
				return err
			}
			var p allocatePayload
			if json.Unmarshal(raw, &p) != nil {
				continue
			}
			rid := p.RunID
			if rid == "" && objID != nil {
				rid = *objID
			}
			if rid == "" {
				continue
			}
			if _, isEnded := ended[rid]; !isEnded {
				continue
			}
			if p.ExecID != "" {
				if execIDsByRun[rid] == nil {
					execIDsByRun[rid] = map[string]bool{}
				}
				execIDsByRun[rid][p.ExecID] = true
			}
			if p.RunTmpDir != "" {
				runTmpByRun[rid] = append(runTmpByRun[rid], p.RunTmpDir)
			}
		}
		return allocRows.Err()
	})
	s.Close()
	if err != nil {
		return err
	}

	specs := make([]RunSurvivorSpec, 0, len(ended))
	for runID, lane := range ended {
		var scratch []string
		scratch = append(scratch, scratchByRun[runID]...)
		if laneRoot != "" && lane != "" {
			scratch = append(scratch,
				filepath.Join(laneRoot, lane, "durable", runID),
				filepath.Join(laneRoot, lane, "scratch", runID),
			)
		}
		var laneDir string
		if laneRoot != "" && lane != "" && !leasedLanes[lane] {
			laneDir = filepath.Join(laneRoot, lane)
		}
		specs = append(specs, RunSurvivorSpec{
			RunID:       runID,
			LaneID:      lane,
			ExecIDs:     execIDsByRun[runID],
			ScratchDirs: scratch,
			RunTmpDirs:  runTmpByRun[runID],
			LaneDir:     laneDir,
		})
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].RunID < specs[j].RunID })

	checkLanes := map[string]bool{}
	for _, lane := range h.Lanes() {
		checkLanes[lane] = true
	}
	if h.HeldChildrenLanes != nil {
		for _, lane := range h.HeldChildrenLanes() {
			checkLanes[lane] = true
		}
	}
	unleasedLanes := map[string]string{}
	if laneRoot != "" {
		for lane := range checkLanes {
			if !leasedLanes[lane] {
				unleasedLanes[lane] = filepath.Join(laneRoot, lane)
			}
		}
		for _, lane := range ended {
			if lane != "" && !leasedLanes[lane] {
				unleasedLanes[lane] = filepath.Join(laneRoot, lane)
			}
		}
	}

	var matches []MatchedSurvivor
	waited := map[processKey]bool{}
	for {
		var err error
		matches, err = ScanRunSurvivors(SurvivorMatchInput{
			ProcRoot:                 procRoot,
			SelfPID:                  os.Getpid(),
			UID:                      uint32(os.Geteuid()),
			StorePath:                resolvedStore,
			LiveRunIDs:               liveRuns,
			Runs:                     specs,
			UnleasedLanes:            unleasedLanes,
			RequireOwnedProcessMatch: true,
		})
		if err != nil {
			return err
		}
		if procRoot != "" {
			break
		}
		var faces []SurvivingProcess
		for _, m := range matches {
			if m.Process.IsRunFace && !waited[processKey{PID: m.Process.PID, Start: m.Process.Start}] {
				faces = append(faces, m.Process)
			}
		}
		if len(faces) == 0 {
			break
		}
		waitCtx, cancel := context.WithTimeout(ctx, runFaceExitGrace)
		for _, face := range faces {
			if waitErr := WaitProcessExit(waitCtx, face.PID, face.Start); waitErr != nil && ctx.Err() != nil {
				cancel()
				return ctx.Err()
			}
			waited[processKey{PID: face.PID, Start: face.Start}] = true
		}
		cancel()
	}

	procsByLane := map[string][]SurvivingProcess{}
	pidsByLane := map[string][]int{}
	bestRun := map[string]string{}
	bestSeq := map[string]int64{}
	hasBest := map[string]bool{}
	for _, m := range matches {
		lane := m.LaneID
		if lane == "" {
			continue
		}
		procsByLane[lane] = append(procsByLane[lane], m.Process)
		pidsByLane[lane] = append(pidsByLane[lane], m.Process.PID)
		if m.RunID != "" {
			seq := endedAt[m.RunID]
			if !hasBest[lane] || seq > bestSeq[lane] || (seq == bestSeq[lane] && m.RunID > bestRun[lane]) {
				bestRun[lane] = m.RunID
				bestSeq[lane] = seq
				hasBest[lane] = true
			}
		}
	}
	for lane := range procsByLane {
		checkLanes[lane] = true
	}
	sortedLanes := make([]string, 0, len(checkLanes))
	for lane := range checkLanes {
		sortedLanes = append(sortedLanes, lane)
	}
	sort.Strings(sortedLanes)
	for _, lane := range sortedLanes {
		if len(procsByLane[lane]) > 0 {
			leftBy := h.ResolveRunLeftBy(ctx, lane, bestRun[lane])
			if h.HoldLaneChildrenProcs != nil {
				if err := h.HoldLaneChildrenProcs(ctx, lane, procsByLane[lane], leftBy, bestRun[lane]); err != nil {
					return err
				}
			} else if h.HoldLaneChildren != nil {
				if err := h.HoldLaneChildren(ctx, lane, pidsByLane[lane], leftBy, bestRun[lane]); err != nil {
					return err
				}
			}
		} else if h.HasLaneCondition(lane) {
			if err := h.RestoreLane(ctx, lane); err != nil {
				return err
			}
		}
	}
	return nil
}

// ProcessInCheckout resolves symlinks and compares path components, not string
// prefixes: lane-1-other is not lane-1. Revalidates start time after reading cwd
// to reject PID reuse.
func ProcessInCheckout(p *RunFaceOwner, path string) (bool, error) {
	cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", p.PID))
	if ProcessGone(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	root, err := filepath.EvalSymlinks(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return false, err
	}
	// Linux appends this suffix when the working directory has been unlinked.
	cwd = strings.TrimSuffix(cwd, " (deleted)")
	rel, err := filepath.Rel(root, cwd)
	if err != nil {
		return false, err
	}
	start, err := ProcessStart(p.PID)
	if ProcessGone(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return start == p.Start && start != "" && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)), nil
}

// FormatLaneChildrenRefusal formats the sorted-PID remediation and detail message
// for a lane held due to surviving children of an ended run.
func FormatLaneChildrenRefusal(lane string, pids []int) (remediation, message string) {
	sort.Ints(pids)
	ids := make([]string, len(pids))
	for i, pid := range pids {
		ids[i] = strconv.Itoa(pid)
	}
	remediation = "wait for these processes to exit, or end them with `kill " + strings.Join(ids, " ") + "`; the next pass rechecks the lane"
	message = fmt.Sprintf("ended runs still have live marked processes in lane %s: PIDs %s", lane, strings.Join(ids, ", "))
	return remediation, message
}

// FormatLaneChildrenRefusalProcs formats the sorted-PID remediation and detail message
// including PPID and command summary for each surviving process.
func FormatLaneChildrenRefusalProcs(lane string, procs []SurvivingProcess) (remediation, message string) {
	sorted := append([]SurvivingProcess(nil), procs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].PID < sorted[j].PID })
	ids := make([]string, len(sorted))
	for i, p := range sorted {
		ids[i] = strconv.Itoa(p.PID)
	}
	remediation = "wait for these processes to exit, or end them with `kill " + strings.Join(ids, " ") + "`; the next pass rechecks the lane"
	message = fmt.Sprintf("ended runs still have live marked processes in lane %s: %s", lane, FormatSurvivingProcesses(sorted))
	return remediation, message
}
