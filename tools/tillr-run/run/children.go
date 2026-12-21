package run

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/mschulkind-oss/tillr/procgroup"
	"time"

	"golang.org/x/sys/unix"
)

const (
	runExecIDEnv       = "TILLR_RUN_EXEC_ID"
	rootRunExecIDEnv   = "TILLR_ROOT_RUN_EXEC_ID"
	rootRunIDEnv       = "TILLR_ROOT_RUN_ID"
	rootLoopStoreEnv   = "TILLR_ROOT_LOOP_STORE"
	runCleanupInterval = 10 * time.Millisecond
	runTermGrace       = 250 * time.Millisecond
	runKillTimeout     = 2 * time.Second
)

// NewExecID returns a random 128-bit hex execution identifier for marking
// child processes via TILLR_RUN_EXEC_ID.
func NewExecID() (string, error) {
	return newExecID()
}

// EndExecProcesses terminates the process group pid and any non-zombie
// processes carrying TILLR_RUN_EXEC_ID=execID across detached sessions and
// process groups.
func EndExecProcesses(pid int, execID string) error {
	return endRunProcessesMode(pid, execMark{execID: execID}, false, true)
}

func newExecID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", Internalf("generating execution id: %v", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

// execMark names the processes one execution owns. A process is the execution's when it
// carries its TILLR_RUN_EXEC_ID, or when it carries the run's TILLR_RUN_ID together with
// the TILLR_LOOP_STORE this runner itself was started under. The second form reaches the
// processes of an earlier execution of the same run (a resume) whose runner died without
// cleaning up: they hold the old execution id, so the id alone never finds them. Without
// a loop store the run id alone is not unique, so only the execution id is used.
type execMark struct {
	execID      string
	runID       string
	store       string
	isRoot      bool
	preExisting map[int]bool
}

func snapshotSelfChildren() map[int]bool {
	entries, err := os.ReadDir("/proc")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return nil
	}
	selfPID := os.Getpid()
	out := map[int]bool{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 1 || pid == selfPID {
			continue
		}
		_, ppid, _, _, err := readProcStat(pid)
		if err != nil {
			continue
		}
		if ppid == selfPID {
			out[pid] = true
		}
	}
	return out
}

func newExecMark(execID, runID, store string, isRoot bool) execMark {
	if store == "" {
		store = os.Getenv("TILLR_LOOP_STORE")
	}
	return execMark{execID: execID, runID: runID, store: store, isRoot: isRoot}
}

func (m execMark) empty() bool { return m.execID == "" && !m.byRun() }

func (m execMark) byRun() bool { return m.runID != "" && m.store != "" }

// matches reports whether the NUL-separated environment carries the mark.
func (m execMark) matches(env []byte) bool {
	hasRun, hasStore := false, false
	hasRootRun, hasRootStore := false, false
	for _, item := range bytes.Split(env, []byte{0}) {
		s := string(item)
		switch {
		case m.execID != "" && s == runExecIDEnv+"="+m.execID:
			return true
		case m.isRoot && m.execID != "" && s == rootRunExecIDEnv+"="+m.execID:
			return true
		case m.byRun() && s == "TILLR_RUN_ID="+m.runID:
			hasRun = true
		case m.byRun() && s == "TILLR_LOOP_STORE="+m.store:
			hasStore = true
		case m.isRoot && m.byRun() && s == rootRunIDEnv+"="+m.runID:
			hasRootRun = true
		case m.isRoot && m.byRun() && s == rootLoopStoreEnv+"="+m.store:
			hasRootStore = true
		}
	}
	return (hasRun && hasStore) || (hasRootRun && hasRootStore)
}

// isForeign reports whether a non-matching process carries execution markers
// belonging to a different run (for example a concurrent ProcessSteps.Run child
// or sibling in-process run.Exec in the same host process). Subreaper descendant
// walks must not enter or signal foreign run subtrees, while still reaping
// scrubbed (env -i) orphans that carry no run markers.
func (m execMark) isForeign(env []byte) bool {
	if m.matches(env) {
		return false
	}
	var runID, store, execID, rootExecID string
	for _, item := range bytes.Split(env, []byte{0}) {
		s := string(item)
		switch {
		case strings.HasPrefix(s, runExecIDEnv+"="):
			execID = strings.TrimPrefix(s, runExecIDEnv+"=")
		case strings.HasPrefix(s, rootRunExecIDEnv+"="):
			rootExecID = strings.TrimPrefix(s, rootRunExecIDEnv+"=")
		case strings.HasPrefix(s, "TILLR_RUN_ID="):
			runID = strings.TrimPrefix(s, "TILLR_RUN_ID=")
		case strings.HasPrefix(s, "TILLR_LOOP_STORE="):
			store = strings.TrimPrefix(s, "TILLR_LOOP_STORE=")
		}
	}
	if execID != "" || rootExecID != "" {
		return true
	}
	if runID != "" && (runID != m.runID || (store != "" && store != m.store)) {
		return true
	}
	if store != "" && m.store != "" && store != m.store {
		return true
	}
	return false
}

type markedProcess struct {
	pid   int
	pgid  int
	start string
}

func processGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

func readProcStat(pid int) (state string, ppid int, pgid int, start string, err error) {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", 0, 0, "", err
	}
	text := string(raw)
	end := strings.LastIndexByte(text, ')')
	if end < 0 {
		return "", 0, 0, "", fmt.Errorf("process %d has invalid stat", pid)
	}
	fields := strings.Fields(text[end+1:])
	if len(fields) < 20 {
		return "", 0, 0, "", fmt.Errorf("process %d has incomplete stat", pid)
	}
	ppid, err = strconv.Atoi(fields[1])
	if err != nil {
		return "", 0, 0, "", fmt.Errorf("process %d has invalid ppid %q: %w", pid, fields[1], err)
	}
	pgid, err = strconv.Atoi(fields[2])
	if err != nil {
		return "", 0, 0, "", fmt.Errorf("process %d has invalid pgid %q: %w", pid, fields[2], err)
	}
	return fields[0], ppid, pgid, fields[19], nil
}

// runnerLineage returns this process and its ancestors. They carry the run's markers by
// inheritance (the drain sets them on the runner it starts) and are never the run's
// leftovers, so a sweep by run id must not end them.
func runnerLineage() map[int]bool {
	lineage := map[int]bool{}
	for pid := os.Getpid(); pid > 1 && !lineage[pid]; {
		lineage[pid] = true
		raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
		if err != nil {
			break
		}
		text := string(raw)
		end := strings.LastIndexByte(text, ')')
		if end < 0 {
			break
		}
		fields := strings.Fields(text[end+1:])
		if len(fields) < 2 {
			break
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil {
			break
		}
		pid = ppid
	}
	return lineage
}

// procRoot is the process table scanned for run-owned processes.
var procRoot = "/proc"

func scanOwnedRunProcesses(mark execMark, includeDescendants bool) ([]markedProcess, error) {
	if !includeDescendants && mark.empty() {
		return nil, nil
	}
	entries, err := os.ReadDir(procRoot)
	if errors.Is(err, os.ErrNotExist) {
		// A system without procfs (macOS) has no process table to scan, so no other
		// run-owned process can be found; the worker's own process group is still signalled.
		return nil, nil
	}
	if err != nil {
		return nil, Externalf("reading %s: %v", procRoot, err)
	}
	lineage := runnerLineage()
	uid := uint32(os.Geteuid())
	childrenByPPID := map[int][]markedProcess{}
	seen := map[int]bool{}
	foreign := map[int]bool{}
	var found []markedProcess
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 1 || lineage[pid] {
			continue
		}
		dir := filepath.Join(procRoot, entry.Name())
		info, err := os.Stat(dir)
		if processGone(err) {
			continue
		}
		if err != nil {
			return nil, Externalf("inspecting process %d: %v", pid, err)
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != uid {
			continue
		}
		state, ppid, pgid, start, err := readProcStat(pid)
		if processGone(err) {
			continue
		}
		if err != nil {
			return nil, Externalf("reading stat for process %d: %v", pid, err)
		}
		if state == "Z" || state == "X" {
			continue
		}
		proc := markedProcess{pid: pid, pgid: pgid, start: start}
		if includeDescendants {
			childrenByPPID[ppid] = append(childrenByPPID[ppid], proc)
		}
		if !mark.empty() {
			env, err := os.ReadFile(filepath.Join(dir, "environ"))
			if processGone(err) || os.IsPermission(err) {
				continue
			}
			if err != nil {
				return nil, Externalf("reading environ for process %d: %v", pid, err)
			}
			if mark.matches(env) {
				seen[pid] = true
				found = append(found, proc)
			} else if includeDescendants && mark.isForeign(env) {
				foreign[pid] = true
			}
		}
	}
	if includeDescendants {
		selfPID := os.Getpid()
		selfPgid := syscall.Getpgrp()
		visited := map[int]bool{selfPID: true}
		queue := []int{selfPID}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, child := range childrenByPPID[cur] {
				if cur == selfPID && (mark.preExisting[child.pid] || child.pgid == selfPgid) {
					continue
				}
				if foreign[child.pid] {
					continue
				}
				if visited[child.pid] {
					continue
				}
				visited[child.pid] = true
				queue = append(queue, child.pid)
				if !seen[child.pid] {
					seen[child.pid] = true
					found = append(found, child)
				}
			}
		}
	}
	return found, nil
}

func signalMarkedProcess(p markedProcess, sig syscall.Signal, selfPgid int) error {
	fd, err := pidfdOpen(p.pid)
	if err == unix.ESRCH {
		return nil
	}
	if err != nil && err != unix.ENOSYS {
		return err
	}
	if err == nil {
		defer unix.Close(fd)
	}
	state, _, pgid, start, err := readProcStat(p.pid)
	if processGone(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if start != p.start || state == "Z" || state == "X" {
		return nil
	}
	if pgid > 1 && pgid != selfPgid {
		if kerr := procgroup.Signal(pgid, sig); kerr != nil && !errors.Is(kerr, syscall.ESRCH) && !errors.Is(kerr, procgroup.ErrRefused) {
			return kerr
		}
	}
	if fd >= 0 {
		if serr := pidfdSendSignal(fd, sig); serr != nil && serr != unix.ESRCH {
			return serr
		}
		return nil
	}
	if kerr := syscall.Kill(p.pid, sig); kerr != nil && !errors.Is(kerr, syscall.ESRCH) {
		return kerr
	}
	return nil
}

func pgidAlive(pgid int) bool {
	if pgid <= 1 {
		return false
	}
	return procgroup.Signal(pgid, 0) == nil
}

func formatSurvivingPIDs(procs []markedProcess) string {
	parts := make([]string, 0, len(procs))
	for _, p := range procs {
		parts = append(parts, strconv.Itoa(p.pid))
	}
	return strings.Join(parts, ", ")
}

// signalRunProcesses sends sig to the worker process group and any non-zombie
// processes owned by the run, including subreaper descendants and detached sessions.
func signalRunProcesses(pid int, mark execMark, sig syscall.Signal) error {
	if pid > 0 {
		if err := procgroup.Signal(pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) && !errors.Is(err, procgroup.ErrRefused) {
			return Externalf("signaling worker process group %d: %v", pid, err)
		}
	}
	procs, err := scanOwnedRunProcesses(mark, pid > 0)
	if err != nil {
		return err
	}
	selfPgid := syscall.Getpgrp()
	for _, p := range procs {
		if err := signalMarkedProcess(p, sig, selfPgid); err != nil {
			return Externalf("signaling marked run process %d: %v", p.pid, err)
		}
	}
	return nil
}

// endRunProcesses terminates the worker process group, subreaper descendants, and all
// non-zombie marked processes, reaping reparented zombies after cmd.Wait() has returned.
func endRunProcesses(pid int, mark execMark) error {
	return endRunProcessesMode(pid, mark, pid > 0, true)
}

// endRunProcessesNoReap terminates owned processes immediately with SIGKILL without
// calling wait4(-1), for use while cmd.Wait() is still running concurrently.
func endRunProcessesNoReap(pid int, mark execMark) error {
	if pid > 0 {
		if err := procgroup.Signal(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) && !errors.Is(err, procgroup.ErrRefused) {
			return Externalf("ending worker process group %d: %v", pid, err)
		}
	}
	selfPgid := syscall.Getpgrp()
	deadline := time.Now().Add(runKillTimeout)
	for {
		procs, err := scanOwnedRunProcesses(mark, pid > 0)
		if err != nil {
			return err
		}
		if len(procs) == 0 {
			return nil
		}
		for _, p := range procs {
			if err := signalMarkedProcess(p, syscall.SIGKILL, selfPgid); err != nil {
				return Externalf("ending marked run process %d: %v", p.pid, err)
			}
		}
		if !time.Now().Before(deadline) {
			return Externalf("processes survived teardown: %s", formatSurvivingPIDs(procs))
		}
		time.Sleep(runCleanupInterval)
	}
}

func endRunProcessesMode(pid int, mark execMark, includeDescendants, reap bool) error {
	ownedPIDs := map[int]struct{}{}
	recordOwned := func(procs []markedProcess) {
		for _, p := range procs {
			if p.pid > 0 {
				ownedPIDs[p.pid] = struct{}{}
			}
		}
	}
	if reap {
		reapSubreaperZombies(pid, ownedPIDs)
	}
	procs, err := scanOwnedRunProcesses(mark, includeDescendants)
	if err != nil {
		return err
	}
	recordOwned(procs)
	if len(procs) == 0 && (pid <= 0 || !pgidAlive(pid)) {
		return nil
	}
	selfPgid := syscall.Getpgrp()
	if pid > 0 {
		if err := procgroup.Signal(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) && !errors.Is(err, procgroup.ErrRefused) {
			return Externalf("signaling worker process group %d: %v", pid, err)
		}
	}
	for _, p := range procs {
		if err := signalMarkedProcess(p, syscall.SIGTERM, selfPgid); err != nil {
			return Externalf("signaling marked run process %d: %v", p.pid, err)
		}
	}
	if reap {
		reapSubreaperZombies(pid, ownedPIDs)
	}
	termDeadline := time.Now().Add(runTermGrace)
	for {
		procs, err = scanOwnedRunProcesses(mark, includeDescendants)
		if err != nil {
			return err
		}
		recordOwned(procs)
		if len(procs) == 0 && (pid <= 0 || !pgidAlive(pid)) {
			if reap {
				reapSubreaperZombies(pid, ownedPIDs)
			}
			return nil
		}
		if !time.Now().Before(termDeadline) {
			break
		}
		time.Sleep(runCleanupInterval)
		if reap {
			reapSubreaperZombies(pid, ownedPIDs)
		}
	}
	killDeadline := time.Now().Add(runKillTimeout)
	for {
		if pid > 0 {
			if err := procgroup.Signal(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) && !errors.Is(err, procgroup.ErrRefused) {
				return Externalf("ending worker process group %d: %v", pid, err)
			}
		}
		for _, p := range procs {
			if err := signalMarkedProcess(p, syscall.SIGKILL, selfPgid); err != nil {
				return Externalf("ending marked run process %d: %v", p.pid, err)
			}
		}
		if reap {
			reapSubreaperZombies(pid, ownedPIDs)
		}
		procs, err = scanOwnedRunProcesses(mark, includeDescendants)
		if err != nil {
			return err
		}
		recordOwned(procs)
		if len(procs) == 0 && (pid <= 0 || !pgidAlive(pid)) {
			if reap {
				reapSubreaperZombies(pid, ownedPIDs)
			}
			return nil
		}
		if !time.Now().Before(killDeadline) {
			return Externalf("processes survived teardown: %s", formatSurvivingPIDs(procs))
		}
		time.Sleep(runCleanupInterval)
	}
}
