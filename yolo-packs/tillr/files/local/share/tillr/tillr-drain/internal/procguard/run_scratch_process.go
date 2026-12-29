package procguard

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// RunScratchProcessKind records state-change observations of live non-zombie
// processes whose /proc/<pid>/cmdline names an ended run's scratch directory.
const RunScratchProcessKind = "drain.run-scratch-process"

const runScratchGrace = 5 * time.Second

func init() {
	if err := event.Register(RunScratchProcessKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// RunScratchProcessEntry describes one live process matching an ended run's scratch directory.
type RunScratchProcessEntry struct {
	PID         int    `json:"pid"`
	StartTime   uint64 `json:"start_time"`
	ProcessKey  string `json:"process_key"`
	Cmdline     string `json:"cmdline"`
	MatchedPath string `json:"matched_path"`
}

// RunScratchProcessFact is the payload of a RunScratchProcessKind event.
type RunScratchProcessFact struct {
	SessionID      string                   `json:"session_id"`
	RunID          string                   `json:"run_id"`
	ItemID         string                   `json:"item_id,omitempty"`
	LaneID         string                   `json:"lane_id"`
	ScratchDir     string                   `json:"scratch_dir"`
	LiveCount      int                      `json:"live_count"`
	ProcessKeys    string                   `json:"process_keys"`
	ProcessSummary string                   `json:"process_summary"`
	Processes      []RunScratchProcessEntry `json:"processes"`
}

type scratchRunState struct {
	processKeys string
	itemID      string
	laneID      string
	scratchDir  string
}

type endedScratchRun struct {
	runID       string
	itemID      string
	laneID      string
	scratchDir  string
	scratchDirs []preparedDir
}

func recordRunScratchProcessesIfDue(ctx context.Context, p CPUTrackerParams, snap *ProcessCPUSnapshot, procRoot string, selfPID int, at time.Time) {
	if snap == nil || p.StorePath == "" {
		return
	}
	if !snap.lastRunScratchProbe.IsZero() && at.Sub(snap.lastRunScratchProbe) < processCPUInterval {
		return
	}
	info, err := os.Stat(p.StorePath)
	if err != nil || info.Size() == 0 {
		return
	}

	var inFlight map[string]bool
	if p.InFlightRunIDs != nil {
		inFlight = p.InFlightRunIDs()
	}

	s, err := store.OpenRead(ctx, p.StorePath)
	if err != nil {
		return
	}
	seq, headErr := s.EventHeadSeq()
	busy := len(inFlight) != 0
	const idleRediscovery = 5 * time.Minute
	if headErr == nil && snap.hasRunScratchScan && !busy && !snap.runScratchWasBusy &&
		len(snap.activeScratchRuns) == 0 && seq == snap.runScratchSeq &&
		(snap.runScratchGraceEnds.IsZero() || at.Before(snap.runScratchGraceEnds)) && at.Sub(snap.lastRunScratchAt) < idleRediscovery {
		s.Close()
		snap.lastRunScratchProbe = at
		return
	}
	seededState, seededNow, liveRunIDs, liveExecIDs, endedRuns, nextGrace, ok := loadRunScratchSnapshot(ctx, s, p.LaneRoot, !snap.runScratchSeeded, inFlight, at)
	s.Close()
	if !ok {
		return
	}
	snap.runScratchSeq = seq
	snap.runScratchWasBusy = busy || headErr != nil
	snap.runScratchGraceEnds = nextGrace
	if seededNow {
		snap.activeScratchRuns = seededState
		snap.runScratchSeeded = true
	}
	if snap.activeScratchRuns == nil {
		snap.activeScratchRuns = map[string]scratchRunState{}
	}

	if len(endedRuns) == 0 && len(snap.activeScratchRuns) == 0 {
		snap.lastRunScratchAt, snap.lastRunScratchProbe = at, at
		snap.hasRunScratchScan = true
		return
	}

	matchedByRun := scanRunScratchProcesses(procRoot, selfPID, uint32(os.Geteuid()), liveRunIDs, liveExecIDs, endedRuns)

	var sessionID string
	var initialized bool
	if p.SessionInfo != nil {
		sessionID, initialized = p.SessionInfo()
	}
	if sessionID == "" {
		sessionID = "loop"
	}

	toEmit := buildRunScratchTransitions(sessionID, endedRuns, snap.activeScratchRuns, matchedByRun)
	if len(toEmit) == 0 {
		snap.lastRunScratchAt, snap.lastRunScratchProbe = at, at
		snap.hasRunScratchScan = true
		return
	}

	w, err := store.Open(ctx, p.StorePath, !initialized, p.SessionOptions...)
	if err != nil {
		if ctx.Err() == nil && p.Reportf != nil {
			p.Reportf("loop: run scratch process was not recorded: %v\n", err)
		}
		return
	}
	err = w.WriteTx(ctx, func(tx *store.Tx) error {
		tx.SuppressNotify()
		for i := range toEmit {
			fact := toEmit[i]
			body, marshalErr := json.Marshal(fact)
			if marshalErr != nil {
				return marshalErr
			}
			runID := fact.RunID
			if _, appendErr := tx.Append(event.Event{
				Kind:       RunScratchProcessKind,
				ObjectType: "run",
				ObjectID:   &runID,
				Payload:    body,
				At:         at,
			}); appendErr != nil {
				return appendErr
			}
		}
		return nil
	})
	if closeErr := w.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		if ctx.Err() == nil && p.Reportf != nil {
			p.Reportf("loop: run scratch process was not recorded: %v\n", err)
		}
		return
	}

	for _, fact := range toEmit {
		if fact.LiveCount > 0 {
			snap.activeScratchRuns[fact.RunID] = scratchRunState{
				processKeys: fact.ProcessKeys,
				itemID:      fact.ItemID,
				laneID:      fact.LaneID,
				scratchDir:  fact.ScratchDir,
			}
		} else {
			delete(snap.activeScratchRuns, fact.RunID)
		}
	}
	snap.lastRunScratchAt, snap.lastRunScratchProbe = at, at
	snap.hasRunScratchScan = true
}

func loadRunScratchSnapshot(
	ctx context.Context,
	s *store.Store,
	laneRoot string,
	needSeed bool,
	inFlight map[string]bool,
	at time.Time,
) (seededState map[string]scratchRunState, seededNow bool, liveRunIDs, liveExecIDs map[string]bool, endedRuns []endedScratchRun, nextGrace time.Time, ok bool) {
	liveRunIDs = make(map[string]bool, len(inFlight))
	for id := range inFlight {
		if id != "" {
			liveRunIDs[id] = true
		}
	}
	liveExecIDs = map[string]bool{}
	cutoffMS := at.Add(-runScratchGrace).UnixMilli()

	err := s.ReadTx(ctx, func(r *store.Reader) error {
		if needSeed {
			seededState = seedActiveScratchRunsFromReader(r)
			seededNow = true
		}

		laneRows, qErr := r.Query(`SELECT run_id FROM lanes WHERE state = ? AND run_id IS NOT NULL AND run_id != ''`, run.LaneStateLeased)
		if qErr == nil {
			defer laneRows.Close()
			for laneRows.Next() {
				var id string
				if laneRows.Scan(&id) == nil && id != "" {
					liveRunIDs[id] = true
				}
			}
		}

		roRows, qErr := r.Query(`SELECT r.run_id FROM read_only_runs r JOIN lanes l ON l.lane_id = r.lane_id WHERE r.settled = 0 AND l.state = ?`, run.LaneStateLeased)
		if qErr == nil {
			defer roRows.Close()
			for roRows.Next() {
				var id string
				if roRows.Scan(&id) == nil && id != "" {
					liveRunIDs[id] = true
				}
			}
		}

		if len(liveRunIDs) > 0 {
			allocRows, qErr := r.Query(`SELECT object_id, payload FROM events WHERE kind = ?`, run.AllocateKind)
			if qErr == nil {
				defer allocRows.Close()
				for allocRows.Next() {
					var objID *string
					var raw []byte
					if allocRows.Scan(&objID, &raw) != nil {
						continue
					}
					var p allocatePayload
					if json.Unmarshal(raw, &p) != nil {
						continue
					}
					runID := p.RunID
					if runID == "" && objID != nil {
						runID = *objID
					}
					if liveRunIDs[runID] && p.ExecID != "" {
						liveExecIDs[p.ExecID] = true
					}
				}
			}
		}

		var nextFinished int64
		if err := r.QueryRow(`SELECT COALESCE(MIN(finished_at), 0) FROM runs WHERE finished_at > ?`, cutoffMS).Scan(&nextFinished); err != nil {
			return err
		}
		if nextFinished > 0 {
			nextGrace = time.UnixMilli(nextFinished).Add(runScratchGrace)
		}
		runRows, qErr := r.Query(`SELECT run_id, COALESCE(item_id, ''), lane_id, COALESCE(artifact_refs, '[]') FROM runs WHERE finished_at > 0 AND finished_at <= ?`, cutoffMS)
		if qErr != nil {
			return qErr
		}
		defer runRows.Close()
		resolveCache := newSymlinkResolveCache()
		for runRows.Next() {
			var runID, itemID, laneID, refsRaw string
			if runRows.Scan(&runID, &itemID, &laneID, &refsRaw) != nil || runID == "" {
				continue
			}
			if liveRunIDs[runID] {
				continue
			}
			rawDirs, canonical := buildRunScratchDirsWithCache(laneRoot, laneID, runID, refsRaw, resolveCache)
			if len(rawDirs) == 0 {
				continue
			}
			endedRuns = append(endedRuns, endedScratchRun{
				runID:       runID,
				itemID:      itemID,
				laneID:      laneID,
				scratchDir:  canonical,
				scratchDirs: rawDirs,
			})
		}
		return runRows.Err()
	})
	if err != nil {
		return nil, false, nil, nil, nil, time.Time{}, false
	}
	return seededState, seededNow, liveRunIDs, liveExecIDs, endedRuns, nextGrace, true
}

func seedActiveScratchRunsFromReader(r *store.Reader) map[string]scratchRunState {
	seeded := map[string]scratchRunState{}
	rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? ORDER BY seq ASC`, RunScratchProcessKind)
	if err != nil {
		return seeded
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if rows.Scan(&raw) != nil {
			continue
		}
		var fact RunScratchProcessFact
		if json.Unmarshal(raw, &fact) != nil || fact.RunID == "" {
			continue
		}
		if fact.LiveCount > 0 {
			seeded[fact.RunID] = scratchRunState{
				processKeys: fact.ProcessKeys,
				itemID:      fact.ItemID,
				laneID:      fact.LaneID,
				scratchDir:  fact.ScratchDir,
			}
		} else {
			delete(seeded, fact.RunID)
		}
	}
	return seeded
}

func buildRunScratchDirs(laneRoot, laneID, runID, refsRaw string) ([]preparedDir, string) {
	return buildRunScratchDirsWithCache(laneRoot, laneID, runID, refsRaw, nil)
}

func buildRunScratchDirsWithCache(laneRoot, laneID, runID, refsRaw string, cache *symlinkResolveCache) ([]preparedDir, string) {
	var candidates []string
	var canonical string
	if laneRoot != "" && laneID != "" {
		canonical = filepath.Clean(run.DurableDir(filepath.Join(laneRoot, laneID), runID))
		if canonical != "" && canonical != "/" {
			candidates = append(candidates, canonical)
		}
	}
	for _, ref := range decodeScratchRefs(refsRaw) {
		clean := filepath.Clean(ref)
		if clean == "" || clean == "/" {
			continue
		}
		if canonical == "" {
			canonical = clean
		}
		candidates = append(candidates, clean)
	}
	prepared := prepareDirsWithCache(candidates, cache)
	for i := range prepared {
		if prepared[i].resolved == "/" {
			prepared[i].resolved = ""
			prepared[i].resolvedBase = ""
			prepared[i].resolvedPar = ""
		}
	}
	return prepared, canonical
}

func scanRunScratchProcesses(
	procRoot string,
	selfPID int,
	uid uint32,
	liveRunIDs, liveExecIDs map[string]bool,
	endedRuns []endedScratchRun,
) map[string][]RunScratchProcessEntry {
	out := map[string][]RunScratchProcessEntry{}
	if len(endedRuns) == 0 {
		return out
	}
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return out
	}
	resolveCache := newSymlinkResolveCache()
	for _, entry := range entries {
		name := entry.Name()
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 1 || strconv.Itoa(pid) != name || pid == selfPID {
			continue
		}
		_, startStr, live, err := readSurvivorProcStat(procRoot, pid)
		if err != nil || !live || startStr == "" {
			continue
		}
		startTime, err := strconv.ParseUint(startStr, 10, 64)
		if err != nil {
			continue
		}
		dir := filepath.Join(procRoot, name)
		owned, gone, err := sameUIDProcess(dir, uid)
		if gone || err != nil || !owned {
			continue
		}
		rawCmdline, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil || len(rawCmdline) == 0 {
			continue
		}
		parsedCmd := parseCmdlineArgs(bytes.Split(rawCmdline, []byte{0}))
		if len(parsedCmd.rawArgs) == 0 {
			continue
		}

		var runMatches []struct {
			runID       string
			matchedPath string
		}
		for _, er := range endedRuns {
			for _, pd := range er.scratchDirs {
				if matchedPath, ok := parsedCmd.matchedPreparedDir(pd, resolveCache); ok {
					runMatches = append(runMatches, struct {
						runID       string
						matchedPath string
					}{runID: er.runID, matchedPath: matchedPath})
					break
				}
			}
		}
		if len(runMatches) == 0 {
			continue
		}

		env, err := RunProcessEnvironment(dir, uid)
		if ProcessGone(err) {
			continue
		}
		if err == nil && len(env) > 0 {
			markers := parseProcEnvMarkers(env)
			if liveRunIDs[markers.runID] || liveRunIDs[markers.rootRunID] || liveExecIDs[markers.execID] || liveExecIDs[markers.rootExecID] {
				continue
			}
		}

		cmdline := strings.TrimSpace(strings.ReplaceAll(string(rawCmdline), "\x00", " "))
		processKey := strconv.Itoa(pid) + ":" + strconv.FormatUint(startTime, 10)
		for _, m := range runMatches {
			out[m.runID] = append(out[m.runID], RunScratchProcessEntry{
				PID:         pid,
				StartTime:   startTime,
				ProcessKey:  processKey,
				Cmdline:     cmdline,
				MatchedPath: m.matchedPath,
			})
		}
	}
	return out
}

func cmdlineMatchedPreparedDir(args [][]byte, dir preparedDir) (string, bool) {
	return parseCmdlineArgs(args).matchedPreparedDir(dir, nil)
}

func buildRunScratchTransitions(
	sessionID string,
	endedRuns []endedScratchRun,
	active map[string]scratchRunState,
	matchedByRun map[string][]RunScratchProcessEntry,
) []RunScratchProcessFact {
	endedByID := make(map[string]endedScratchRun, len(endedRuns))
	for _, er := range endedRuns {
		endedByID[er.runID] = er
	}

	var out []RunScratchProcessFact
	matchedIDs := make([]string, 0, len(matchedByRun))
	for runID := range matchedByRun {
		matchedIDs = append(matchedIDs, runID)
	}
	slices.Sort(matchedIDs)

	for _, runID := range matchedIDs {
		entries := matchedByRun[runID]
		slices.SortFunc(entries, func(a, b RunScratchProcessEntry) int {
			return cmp.Compare(a.PID, b.PID)
		})
		keys := make([]string, len(entries))
		summaries := make([]string, len(entries))
		for i, e := range entries {
			keys[i] = e.ProcessKey
			summaries[i] = fmt.Sprintf("%d (%s)", e.PID, e.Cmdline)
		}
		processKeys := strings.Join(keys, ",")
		if prev, ok := active[runID]; ok && prev.processKeys == processKeys {
			continue
		}
		er := endedByID[runID]
		out = append(out, RunScratchProcessFact{
			SessionID:      sessionID,
			RunID:          runID,
			ItemID:         er.itemID,
			LaneID:         er.laneID,
			ScratchDir:     er.scratchDir,
			LiveCount:      len(entries),
			ProcessKeys:    processKeys,
			ProcessSummary: strings.Join(summaries, ", "),
			Processes:      entries,
		})
	}

	clearedIDs := make([]string, 0, len(active))
	for runID := range active {
		if len(matchedByRun[runID]) == 0 {
			clearedIDs = append(clearedIDs, runID)
		}
	}
	slices.Sort(clearedIDs)
	for _, runID := range clearedIDs {
		prev := active[runID]
		out = append(out, RunScratchProcessFact{
			SessionID:      sessionID,
			RunID:          runID,
			ItemID:         prev.itemID,
			LaneID:         prev.laneID,
			ScratchDir:     prev.scratchDir,
			LiveCount:      0,
			ProcessKeys:    "",
			ProcessSummary: "",
			Processes:      []RunScratchProcessEntry{},
		})
	}
	return out
}
