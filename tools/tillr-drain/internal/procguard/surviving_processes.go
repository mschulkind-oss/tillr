package procguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
	"golang.org/x/sys/unix"
)

// ReasonRunProcessesLive holds an item whose ended run still has live marked processes
// carrying its TILLR_RUN_ID and TILLR_LOOP_STORE markers. The lane is retained as it
// stands — not reset, and not examined — while every other item and lane carries on.
const ReasonRunProcessesLive = "run-processes-live"

type SurvivingProcess struct {
	PID       int
	PPID      int
	Start     string
	Command   string
	IsRunFace bool
}

func (p SurvivingProcess) String() string {
	if p.Command == "" {
		return fmt.Sprintf("%d (ppid=%d)", p.PID, p.PPID)
	}
	return fmt.Sprintf("%d (ppid=%d, %s)", p.PID, p.PPID, p.Command)
}

func FormatSurvivingProcesses(procs []SurvivingProcess) string {
	parts := make([]string, len(procs))
	for i, p := range procs {
		parts[i] = p.String()
	}
	return strings.Join(parts, ", ")
}

type SurvivingProcessesError struct {
	RunID     string
	Step      string
	Processes []SurvivingProcess
}

func (e *SurvivingProcessesError) Error() string {
	return fmt.Sprintf("cannot %s for %s while its processes survive: %s", e.Step, e.RunID, FormatSurvivingProcesses(e.Processes))
}

// SurvivingOptions configures SurvivingRunProcessesWithOptions.
type SurvivingOptions struct {
	LaneRoot string
	ProcRoot string
}

// SurvivingRunProcesses scans /proc for live non-zombie processes of this user
// attributed to runID via environment markers or run paths, returning them sorted
// by PID.
func SurvivingRunProcesses(storePath, runID string) ([]SurvivingProcess, error) {
	return SurvivingRunProcessesWithOptions(storePath, runID, SurvivingOptions{})
}

// SurvivingRunProcessesWithOptions scans ProcRoot (defaulting to /proc) for live
// non-zombie same-UID processes attributed to runID, excluding processes belonging
// to other currently live runs.
func SurvivingRunProcessesWithOptions(storePath, runID string, opts SurvivingOptions) ([]SurvivingProcess, error) {
	if runID == "" {
		return nil, nil
	}
	resolved, err := ProcessStoreIdentity(storePath)
	if err != nil {
		return nil, err
	}
	spec, liveRuns := loadRunSurvivorSpec(context.Background(), storePath, opts.LaneRoot, runID)
	delete(liveRuns, runID)
	matches, err := ScanRunSurvivors(SurvivorMatchInput{
		ProcRoot:   opts.ProcRoot,
		SelfPID:    os.Getpid(),
		UID:        uint32(os.Geteuid()),
		StorePath:  resolved,
		LiveRunIDs: liveRuns,
		Runs:       []RunSurvivorSpec{spec},
	})
	if err != nil {
		return nil, err
	}
	procs := make([]SurvivingProcess, len(matches))
	for i, m := range matches {
		procs[i] = m.Process
	}
	return procs, nil
}

func loadRunSurvivorSpec(ctx context.Context, storePath, laneRoot, runID string) (RunSurvivorSpec, map[string]bool) {
	spec := RunSurvivorSpec{
		RunID:   runID,
		ExecIDs: map[string]bool{},
	}
	liveRuns := map[string]bool{}
	info, err := os.Stat(storePath)
	if err != nil || info.Size() == 0 {
		return spec, liveRuns
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return spec, liveRuns
	}
	defer s.Close()

	var laneID string
	var laneLeased bool
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT run_id FROM lanes WHERE state = ? AND run_id IS NOT NULL AND run_id != '' UNION SELECT run_id FROM read_only_runs WHERE settled = 0`, run.LaneStateLeased)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var id string
				if rows.Scan(&id) == nil && id != "" {
					liveRuns[id] = true
				}
			}
		}

		var refsRaw string
		if r.QueryRow(`SELECT COALESCE(lane_id, ''), COALESCE(artifact_refs, '[]') FROM runs WHERE run_id = ?`, runID).Scan(&laneID, &refsRaw) == nil {
			spec.ScratchDirs = append(spec.ScratchDirs, decodeScratchRefs(refsRaw)...)
		}

		allocRows, err := r.Query(`SELECT payload FROM events WHERE kind = ? AND (object_id = ? OR (json_valid(payload) AND json_extract(payload, '$.run_id') = ?))`, run.AllocateKind, runID, runID)
		if err == nil {
			defer allocRows.Close()
			for allocRows.Next() {
				var raw []byte
				if allocRows.Scan(&raw) != nil {
					continue
				}
				var p allocatePayload
				if json.Unmarshal(raw, &p) != nil {
					continue
				}
				if p.ExecID != "" {
					spec.ExecIDs[p.ExecID] = true
				}
				if p.RunTmpDir != "" {
					spec.RunTmpDirs = append(spec.RunTmpDirs, p.RunTmpDir)
				}
				if laneID == "" && p.LaneID != "" {
					laneID = p.LaneID
				}
			}
		}

		if laneID != "" {
			var state string
			if r.QueryRow(`SELECT state FROM lanes WHERE lane_id = ?`, laneID).Scan(&state) == nil && state == run.LaneStateLeased {
				laneLeased = true
			}
		}
		return nil
	})

	spec.LaneID = laneID
	if laneRoot != "" && laneID != "" {
		spec.ScratchDirs = append(spec.ScratchDirs,
			filepath.Join(laneRoot, laneID, "durable", runID),
			filepath.Join(laneRoot, laneID, "scratch", runID),
		)
		if !laneLeased {
			spec.LaneDir = filepath.Join(laneRoot, laneID)
		}
	}
	return spec, liveRuns
}

type processKey struct {
	PID   int
	Start string
}

// WaitProcessExit blocks until the process identified by (pid, start) exits, or until
// ctx is canceled. It waits on the kernel's pidfd exit notification rather than polling
// on elapsed time.
func WaitProcessExit(ctx context.Context, pid int, start string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("opening pidfd for process %d: %w", pid, err)
	}
	defer unix.Close(fd)

	// Recheck start time after opening pidfd so a PID reused before PidfdOpen is
	// never waited on as the original run face.
	currentStart, err := ProcessStart(pid)
	if ProcessGone(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("verifying process %d: %w", pid, err)
	}
	if currentStart == "" || currentStart != start {
		return nil
	}

	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	if ctx.Done() != nil {
		wakeFD, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
		if err != nil {
			return fmt.Errorf("creating wakeup eventfd for process %d: %w", pid, err)
		}
		done := make(chan struct{})
		waiterDone := make(chan struct{})
		go func() {
			defer close(waiterDone)
			select {
			case <-ctx.Done():
				var buf [8]byte
				buf[0] = 1
				_, _ = unix.Write(wakeFD, buf[:])
			case <-done:
			}
		}()
		defer func() {
			close(done)
			<-waiterDone
			_ = unix.Close(wakeFD)
		}()
		fds = append(fds, unix.PollFd{Fd: int32(wakeFD), Events: unix.POLLIN})
	}

	for {
		n, err := unix.Poll(fds, -1)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return fmt.Errorf("waiting for process %d exit: %w", pid, err)
		}
		if n <= 0 {
			continue
		}
		if fds[0].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR) != 0 {
			return nil
		}
		if len(fds) > 1 && fds[1].Revents != 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			return nil
		}
	}
}

// AwaitSurvivingRunProcesses scans for live marked processes of runID. If the run's own
// run face (tillr-run exec) is still in the act of exiting after writing its terminal
// record, it waits for that face's exit before judging whether any marked processes
// actually survived.
func AwaitSurvivingRunProcesses(ctx context.Context, storePath, runID string) ([]SurvivingProcess, error) {
	return AwaitSurvivingRunProcessesWithOptions(ctx, storePath, runID, SurvivingOptions{})
}

// AwaitSurvivingRunProcessesWithOptions is AwaitSurvivingRunProcesses with explicit SurvivingOptions.
func AwaitSurvivingRunProcessesWithOptions(ctx context.Context, storePath, runID string, opts SurvivingOptions) ([]SurvivingProcess, error) {
	waited := map[processKey]bool{}
	for {
		procs, err := SurvivingRunProcessesWithOptions(storePath, runID, opts)
		if err != nil {
			return nil, err
		}
		if len(procs) == 0 {
			return nil, nil
		}
		var faces []SurvivingProcess
		for _, p := range procs {
			if p.IsRunFace && !waited[processKey{PID: p.PID, Start: p.Start}] {
				faces = append(faces, p)
			}
		}
		if len(faces) == 0 {
			return procs, nil
		}
		for _, face := range faces {
			if err := WaitProcessExit(ctx, face.PID, face.Start); err != nil {
				return nil, err
			}
			waited[processKey{PID: face.PID, Start: face.Start}] = true
		}
	}
}

// FindSurvivingRunProcesses checks each distinct non-empty runID in order and
// returns the first one that has surviving processes (or an error).
func FindSurvivingRunProcesses(ctx context.Context, storePath string, runIDs ...string) (string, []SurvivingProcess, error) {
	return FindSurvivingRunProcessesWithLaneRoot(ctx, storePath, "", runIDs...)
}

// FindSurvivingRunProcessesWithLaneRoot is FindSurvivingRunProcesses with an explicit laneRoot.
func FindSurvivingRunProcessesWithLaneRoot(ctx context.Context, storePath, laneRoot string, runIDs ...string) (string, []SurvivingProcess, error) {
	seen := map[string]bool{}
	opts := SurvivingOptions{LaneRoot: laneRoot}
	for _, runID := range runIDs {
		if runID == "" || seen[runID] {
			continue
		}
		seen[runID] = true
		procs, err := AwaitSurvivingRunProcessesWithOptions(ctx, storePath, runID, opts)
		if err != nil {
			return runID, nil, err
		}
		if len(procs) > 0 {
			return runID, procs, nil
		}
	}
	return "", nil, nil
}

// RetainSurvivingOutcome records the result of trying to hold an item for surviving processes.
type RetainSurvivingOutcome struct {
	TerminalPIDs  []int
	TerminalProcs []SurvivingProcess
	Fault         bool
}

// RetainSurvivingProcesses logs the retained lane, invokes hold when itemID is non-empty,
// and classifies terminal-item vs fault outcomes.
func RetainSurvivingProcesses(itemID, lane, runID string, procs []SurvivingProcess, reportf func(string, ...any), hold func(detail string) error, isTerminal func(error) bool) RetainSurvivingOutcome {
	list := FormatSurvivingProcesses(procs)
	ids := make([]string, len(procs))
	for i, p := range procs {
		ids[i] = strconv.Itoa(p.PID)
	}
	detail := fmt.Sprintf("ended run %s still has live marked processes: %s; end them with `kill %s`", runID, list, strings.Join(ids, " "))
	if reportf != nil {
		reportf("loop: lane %s retained: %s\n", lane, detail)
	}
	var err error
	if itemID == "" {
		err = errors.New("no item to hold for the retained lane")
	} else {
		err = hold(detail)
	}
	if isTerminal(err) {
		pids := make([]int, len(procs))
		for i, p := range procs {
			pids[i] = p.PID
		}
		return RetainSurvivingOutcome{TerminalPIDs: pids, TerminalProcs: procs}
	}
	if err != nil {
		if reportf != nil {
			reportf("loop: lane %s retained, and its item could not be held: %v\n", lane, err)
		}
		return RetainSurvivingOutcome{Fault: true}
	}
	return RetainSurvivingOutcome{}
}
