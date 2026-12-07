package procguard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// RunSurvivorSpec describes the environment and path identities of one run
// (ended or targeted for settlement check) used to attribute surviving processes.
type RunSurvivorSpec struct {
	RunID       string
	LaneID      string
	ExecIDs     map[string]bool
	ScratchDirs []string
	RunTmpDirs  []string
	LaneDir     string // non-empty only when LaneID has no live lease
}

// SurvivorMatchInput configures a single /proc scan for surviving processes.
type SurvivorMatchInput struct {
	ProcRoot      string
	SelfPID       int
	UID           uint32
	StorePath     string
	LiveRunIDs    map[string]bool
	Runs          []RunSurvivorSpec
	UnleasedLanes map[string]string // laneID -> laneDir when lane has no live lease
}

// MatchedSurvivor records a live non-zombie process attributed to a run and/or lane.
type MatchedSurvivor struct {
	Process SurvivingProcess
	RunID   string
	LaneID  string
}

type preparedDir struct {
	raw      string
	resolved string
}

type preparedRunSpec struct {
	runID       string
	laneID      string
	execIDs     map[string]bool
	scratchDirs []preparedDir
	runTmpDirs  []preparedDir
	laneDir     *preparedDir
}

func prepareDir(dir string) *preparedDir {
	if dir == "" {
		return nil
	}
	raw := filepath.Clean(dir)
	p := &preparedDir{raw: raw}
	if res, err := filepath.EvalSymlinks(raw); err == nil {
		p.resolved = filepath.Clean(res)
	}
	return p
}

func prepareDirs(dirs []string) []preparedDir {
	if len(dirs) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(dirs))
	out := make([]preparedDir, 0, len(dirs))
	for _, d := range dirs {
		if d == "" {
			continue
		}
		clean := filepath.Clean(d)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		if p := prepareDir(clean); p != nil {
			out = append(out, *p)
		}
	}
	return out
}

func readSurvivorProcStat(procRoot string, pid int) (ppid int, start string, live bool, err error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, "", false, err
	}
	end := strings.LastIndexByte(string(raw), ')')
	if end < 0 {
		return 0, "", false, fmt.Errorf("process %d has malformed stat", pid)
	}
	fields := strings.Fields(string(raw[end+1:]))
	if len(fields) < 20 {
		return 0, "", false, fmt.Errorf("process %d stat has no start time", pid)
	}
	if fields[0] == "Z" || fields[0] == "X" {
		return 0, "", false, nil
	}
	ppid, err = strconv.Atoi(fields[1])
	if err != nil {
		return 0, "", false, fmt.Errorf("process %d has malformed ppid %q: %w", pid, fields[1], err)
	}
	return ppid, fields[19], true, nil
}

func ancestorPIDs(procRoot string, selfPID int) map[int]bool {
	ancestors := map[int]bool{selfPID: true}
	cur := selfPID
	for range 64 {
		if cur <= 1 {
			break
		}
		ppid, _, live, err := readSurvivorProcStat(procRoot, cur)
		if err != nil || !live || ppid <= 0 {
			break
		}
		if ancestors[ppid] {
			break
		}
		ancestors[ppid] = true
		cur = ppid
	}
	return ancestors
}

type procEnvMarkers struct {
	runID      string
	store      string
	rootRunID  string
	rootStore  string
	execID     string
	rootExecID string
	rootLaneID string
}

func parseProcEnvMarkers(env []byte) procEnvMarkers {
	var m procEnvMarkers
	for _, entry := range bytes.Split(env, []byte{0}) {
		s := string(entry)
		k, v, ok := strings.Cut(s, "=")
		if !ok {
			continue
		}
		switch k {
		case "TILLR_RUN_ID":
			m.runID = v
		case "TILLR_LOOP_STORE":
			m.store = v
		case "TILLR_ROOT_RUN_ID":
			m.rootRunID = v
		case "TILLR_ROOT_LOOP_STORE":
			m.rootStore = v
		case "TILLR_RUN_EXEC_ID":
			m.execID = v
		case "TILLR_ROOT_RUN_EXEC_ID":
			m.rootExecID = v
		case "TILLR_ROOT_LANE_ID":
			m.rootLaneID = v
		}
	}
	return m
}

func (m procEnvMarkers) hasRunMarker(storePath string) bool {
	if storePath == "" {
		return m.execID != "" || m.rootExecID != "" || m.runID != "" || m.rootRunID != "" || m.rootLaneID != ""
	}
	return (m.execID != "" && m.store == storePath) ||
		(m.rootExecID != "" && m.rootStore == storePath) ||
		(m.runID != "" && m.store == storePath) ||
		(m.rootRunID != "" && m.rootStore == storePath) ||
		(m.rootLaneID != "" && m.rootStore == storePath)
}

func isSelfChildWithoutRunMarkers(procRoot string, selfPID, pid, ppid int, markers procEnvMarkers, storePath string, uid uint32, ancestors map[int]bool) bool {
	if selfPID <= 1 || markers.hasRunMarker(storePath) {
		return false
	}
	if ppid == selfPID {
		return true
	}
	seen := map[int]bool{pid: true}
	cur := ppid
	for range 64 {
		if cur == selfPID {
			return true
		}
		if cur <= 1 || ancestors[cur] || seen[cur] {
			return false
		}
		seen[cur] = true
		dir := filepath.Join(procRoot, strconv.Itoa(cur))
		owned, gone, err := sameUIDProcess(dir, uid)
		if gone || err != nil || !owned {
			return false
		}
		env, err := RunProcessEnvironment(dir, uid)
		if err != nil {
			return false
		}
		if parseProcEnvMarkers(env).hasRunMarker(storePath) {
			return false
		}
		nextPPID, _, live, err := readSurvivorProcStat(procRoot, cur)
		if err != nil || !live || nextPPID <= 0 {
			return false
		}
		cur = nextPPID
	}
	return false
}

func readProcLink(path string) (string, bool, error) {
	target, err := os.Readlink(path)
	if ProcessGone(err) {
		return "", true, nil
	}
	if errors.Is(err, os.ErrPermission) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return strings.TrimSuffix(target, " (deleted)"), false, nil
}

func pathWithinPreparedDir(candidate string, dir preparedDir) bool {
	if candidate == "" {
		return false
	}
	clean := filepath.Clean(candidate)
	if withinCleanDir(clean, dir.raw) || (dir.resolved != "" && withinCleanDir(clean, dir.resolved)) {
		return true
	}
	if res, err := filepath.EvalSymlinks(clean); err == nil {
		resClean := filepath.Clean(res)
		if withinCleanDir(resClean, dir.raw) || (dir.resolved != "" && withinCleanDir(resClean, dir.resolved)) {
			return true
		}
	}
	return false
}

func withinCleanDir(candidate, dir string) bool {
	if dir == "" {
		return false
	}
	if candidate == dir {
		return true
	}
	if dir == "/" {
		return strings.HasPrefix(candidate, "/")
	}
	return strings.HasPrefix(candidate, dir+string(filepath.Separator))
}

func isPathBoundaryBefore(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '=', ':', '\'', '"', '(', ',', ';':
		return true
	default:
		return false
	}
}

func isPathBoundaryAfter(b byte) bool {
	switch b {
	case '/', ' ', '\t', '\n', '\r', '\'', '"', ';', ')', ':', ',':
		return true
	default:
		return false
	}
}

func stringContainsDirBoundary(s, dir string) bool {
	if s == "" || dir == "" {
		return false
	}
	offset := 0
	for {
		idx := strings.Index(s[offset:], dir)
		if idx < 0 {
			return false
		}
		abs := offset + idx
		end := abs + len(dir)
		beforeOK := abs == 0 || isPathBoundaryBefore(s[abs-1])
		afterOK := end == len(s) || isPathBoundaryAfter(s[end])
		if beforeOK && afterOK {
			return true
		}
		offset = abs + 1
	}
}

func cmdlineMatchesPreparedDir(args [][]byte, dir preparedDir) bool {
	for _, rawArg := range args {
		if len(rawArg) == 0 {
			continue
		}
		arg := string(rawArg)
		if strings.HasPrefix(arg, "/") && pathWithinPreparedDir(arg, dir) {
			return true
		}
		if _, val, ok := strings.Cut(arg, "="); ok && strings.HasPrefix(val, "/") && pathWithinPreparedDir(val, dir) {
			return true
		}
		if stringContainsDirBoundary(arg, dir.raw) {
			return true
		}
		if dir.resolved != "" && dir.resolved != dir.raw && stringContainsDirBoundary(arg, dir.resolved) {
			return true
		}
	}
	return false
}

func procPathsMatchDir(cwd, exe string, cmdArgs [][]byte, dir preparedDir) bool {
	if pathWithinPreparedDir(cwd, dir) || pathWithinPreparedDir(exe, dir) {
		return true
	}
	return cmdlineMatchesPreparedDir(cmdArgs, dir)
}

func procPathsMatchAny(cwd, exe string, cmdArgs [][]byte, dirs []preparedDir) bool {
	for _, d := range dirs {
		if procPathsMatchDir(cwd, exe, cmdArgs, d) {
			return true
		}
	}
	return false
}

// ScanRunSurvivors scans ProcRoot once for live non-zombie same-UID processes
// matching any run in Runs or unleased lane in UnleasedLanes, excluding self,
// ancestors, self's own unmarked child/descendant processes, PID 1, and
// processes belonging to LiveRunIDs.
func ScanRunSurvivors(in SurvivorMatchInput) ([]MatchedSurvivor, error) {
	procRoot := in.ProcRoot
	if procRoot == "" {
		procRoot = "/proc"
	}
	selfPID := in.SelfPID
	if selfPID == 0 {
		selfPID = os.Getpid()
	}
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, err
	}
	ancestors := ancestorPIDs(procRoot, selfPID)

	runs := make([]preparedRunSpec, len(in.Runs))
	for i, r := range in.Runs {
		runs[i] = preparedRunSpec{
			runID:       r.RunID,
			laneID:      r.LaneID,
			execIDs:     r.ExecIDs,
			scratchDirs: prepareDirs(r.ScratchDirs),
			runTmpDirs:  prepareDirs(r.RunTmpDirs),
			laneDir:     prepareDir(r.LaneDir),
		}
	}
	unleased := make(map[string]preparedDir, len(in.UnleasedLanes))
	for lane, dir := range in.UnleasedLanes {
		if p := prepareDir(dir); p != nil {
			unleased[lane] = *p
		}
	}

	var out []MatchedSurvivor
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 1 || ancestors[pid] {
			continue
		}
		ppid, start, live, err := readSurvivorProcStat(procRoot, pid)
		if ProcessGone(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("checking process %d: %w", pid, err)
		}
		if !live || start == "" {
			continue
		}

		dir := filepath.Join(procRoot, entry.Name())
		owned, gone, err := sameUIDProcess(dir, in.UID)
		if gone {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("checking process %d: %w", pid, err)
		}
		if !owned {
			continue
		}
		env, err := RunProcessEnvironment(dir, in.UID)
		if ProcessGone(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("checking process %d: %w", pid, err)
		}
		markers := parseProcEnvMarkers(env)
		if in.LiveRunIDs[markers.runID] || in.LiveRunIDs[markers.rootRunID] {
			continue
		}

		cwd, gone, err := readProcLink(filepath.Join(dir, "cwd"))
		if gone {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("checking process %d cwd: %w", pid, err)
		}
		exe, gone, err := readProcLink(filepath.Join(dir, "exe"))
		if gone {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("checking process %d exe: %w", pid, err)
		}
		rawCmdline, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if ProcessGone(err) {
			continue
		}
		if err != nil && !errors.Is(err, os.ErrPermission) {
			return nil, fmt.Errorf("checking process %d cmdline: %w", pid, err)
		}
		cmdArgs := bytes.Split(rawCmdline, []byte{0})

		var matchedRunID, matchedLaneID string
		matched := false
		matchedRunTmp := false
		for _, r := range runs {
			hitRunTmp := procPathsMatchAny(cwd, exe, cmdArgs, r.runTmpDirs)
			if (markers.runID != "" && markers.runID == r.runID && in.StorePath != "" && markers.store == in.StorePath) ||
				(markers.rootRunID != "" && markers.rootRunID == r.runID && in.StorePath != "" && markers.rootStore == in.StorePath) ||
				(markers.execID != "" && r.execIDs[markers.execID]) ||
				(markers.rootExecID != "" && r.execIDs[markers.rootExecID]) ||
				procPathsMatchAny(cwd, exe, cmdArgs, r.scratchDirs) ||
				hitRunTmp ||
				(r.laneDir != nil && procPathsMatchDir(cwd, exe, cmdArgs, *r.laneDir)) {
				matched = true
				matchedRunTmp = hitRunTmp
				matchedRunID = r.runID
				matchedLaneID = r.laneID
				break
			}
		}
		if !matched && len(unleased) > 0 {
			if markers.rootLaneID != "" && in.StorePath != "" && markers.rootStore == in.StorePath {
				if _, ok := unleased[markers.rootLaneID]; ok {
					matched = true
					matchedLaneID = markers.rootLaneID
				}
			}
			if !matched {
				for lane, laneDir := range unleased {
					if procPathsMatchDir(cwd, exe, cmdArgs, laneDir) {
						matched = true
						matchedLaneID = lane
						break
					}
				}
			}
		}
		if !matched {
			continue
		}
		if !matchedRunTmp && isSelfChildWithoutRunMarkers(procRoot, selfPID, pid, ppid, markers, in.StorePath, in.UID, ancestors) {
			continue
		}

		cmd, isFace, gone, err := formatProcessCommand(dir, rawCmdline)
		if gone {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("checking process %d: %w", pid, err)
		}
		out = append(out, MatchedSurvivor{
			Process: SurvivingProcess{
				PID:       pid,
				PPID:      ppid,
				Start:     start,
				Command:   cmd,
				IsRunFace: isFace,
			},
			RunID:  matchedRunID,
			LaneID: matchedLaneID,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Process.PID < out[j].Process.PID })
	return out, nil
}

func formatProcessCommand(dir string, raw []byte) (string, bool, bool, error) {
	isFace := IsRunFaceArgv(raw)
	cmd := strings.TrimSpace(strings.ReplaceAll(string(raw), "\x00", " "))
	if cmd != "" {
		return cmd, isFace, false, nil
	}
	comm, err := os.ReadFile(filepath.Join(dir, "comm"))
	if ProcessGone(err) {
		return "", false, true, nil
	}
	if err != nil {
		return "", false, false, err
	}
	return strings.TrimSpace(string(comm)), isFace, false, nil
}

func sameUIDProcess(dir string, uid uint32) (bool, bool, error) {
	info, err := os.Stat(dir)
	if ProcessGone(err) {
		return false, true, nil
	}
	if err != nil {
		return false, false, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false, false, fmt.Errorf("process ownership unavailable for %s", dir)
	}
	return stat.Uid == uid, false, nil
}

type allocatePayload struct {
	RunID     string `json:"run_id"`
	LaneID    string `json:"lane_id"`
	ExecID    string `json:"exec_id"`
	RunTmpDir string `json:"run_tmpdir"`
}

type artifactRefEntry struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
}

func decodeScratchRefs(raw string) []string {
	if raw == "" || raw == "[]" {
		return nil
	}
	var refs []artifactRefEntry
	if err := json.Unmarshal([]byte(raw), &refs); err != nil {
		return nil
	}
	var out []string
	for _, ref := range refs {
		if ref.Kind == "scratch" && ref.Ref != "" {
			out = append(out, ref.Ref)
		}
	}
	return out
}
