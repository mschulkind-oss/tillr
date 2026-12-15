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
	"sync/atomic"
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
	ProcRoot                 string
	SelfPID                  int
	UID                      uint32
	StorePath                string
	LiveRunIDs               map[string]bool
	Runs                     []RunSurvivorSpec
	UnleasedLanes            map[string]string // laneID -> laneDir when lane has no live lease
	RequireOwnedProcessMatch bool              // do not attribute via argv/exe path alone
}

// MatchedSurvivor records a live non-zombie process attributed to a run and/or lane.
type MatchedSurvivor struct {
	Process SurvivingProcess
	RunID   string
	LaneID  string
}

type preparedDir struct {
	raw          string
	resolved     string
	rawBase      string
	resolvedBase string
	rawParent    string
	resolvedPar  string
}

type preparedRunSpec struct {
	runID       string
	laneID      string
	execIDs     map[string]bool
	scratchDirs []preparedDir
	runTmpDirs  []preparedDir
	laneDir     *preparedDir
}

// evalSymlinksCalls counts filepath.EvalSymlinks invocations in procguard path
// matching so tests and benchmarks can assert syscall reductions directly.
var evalSymlinksCalls atomic.Int64

type symlinkResolveCache struct {
	resolved map[string]string
}

func newSymlinkResolveCache() *symlinkResolveCache {
	return &symlinkResolveCache{resolved: make(map[string]string, 64)}
}

func evalSymlinksTracked(path string) (string, error) {
	evalSymlinksCalls.Add(1)
	return filepath.EvalSymlinks(path)
}

func (c *symlinkResolveCache) resolve(clean string) (string, bool) {
	if c == nil {
		res, err := evalSymlinksTracked(clean)
		if err != nil {
			return "", false
		}
		return filepath.Clean(res), true
	}
	if res, ok := c.resolved[clean]; ok {
		return res, res != ""
	}
	res, err := evalSymlinksTracked(clean)
	if err != nil {
		c.resolved[clean] = ""
		return "", false
	}
	resClean := filepath.Clean(res)
	c.resolved[clean] = resClean
	return resClean, true
}

func newPreparedDir(raw, resolved string) preparedDir {
	p := preparedDir{
		raw:       raw,
		resolved:  resolved,
		rawBase:   filepath.Base(raw),
		rawParent: filepath.Dir(raw),
	}
	if resolved != "" {
		p.resolvedBase = filepath.Base(resolved)
		p.resolvedPar = filepath.Dir(resolved)
	}
	return p
}

func prepareDir(dir string) *preparedDir {
	return prepareDirWithCache(dir, nil)
}

func prepareDirWithCache(dir string, cache *symlinkResolveCache) *preparedDir {
	if dir == "" {
		return nil
	}
	raw := filepath.Clean(dir)
	var resolved string
	if res, ok := cache.resolve(raw); ok {
		resolved = res
	}
	p := newPreparedDir(raw, resolved)
	return &p
}

func prepareDirs(dirs []string) []preparedDir {
	return prepareDirsWithCache(dirs, nil)
}

func prepareDirsWithCache(dirs []string, cache *symlinkResolveCache) []preparedDir {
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
		if p := prepareDirWithCache(clean, cache); p != nil {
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
	return pathWithinCleanDirCached(filepath.Clean(candidate), dir, nil)
}

func pathWithinCleanDirCached(clean string, dir preparedDir, cache *symlinkResolveCache) bool {
	if clean == "" {
		return false
	}
	if withinCleanDir(clean, dir.raw) || (dir.resolved != "" && withinCleanDir(clean, dir.resolved)) {
		return true
	}
	if !mayMatchViaSymlink(clean, dir) {
		return false
	}
	if resClean, ok := cache.resolve(clean); ok {
		if withinCleanDir(resClean, dir.raw) || (dir.resolved != "" && withinCleanDir(resClean, dir.resolved)) {
			return true
		}
	}
	return false
}

func mayMatchViaSymlink(clean string, dir preparedDir) bool {
	if len(clean) <= 1 || clean[0] != '/' {
		return false
	}
	rawBase := dir.rawBase
	if rawBase == "" && dir.raw != "" {
		rawBase = filepath.Base(dir.raw)
	}
	if rawBase != "" && rawBase != "/" && rawBase != "." && pathContainsSegment(clean, rawBase) {
		return true
	}
	resolvedBase := dir.resolvedBase
	if resolvedBase == "" && dir.resolved != "" {
		resolvedBase = filepath.Base(dir.resolved)
	}
	if resolvedBase != "" && resolvedBase != "/" && resolvedBase != "." && resolvedBase != rawBase && pathContainsSegment(clean, resolvedBase) {
		return true
	}
	rawParent := dir.rawParent
	if rawParent == "" && dir.raw != "" {
		rawParent = filepath.Dir(dir.raw)
	}
	if rawParent != "" && rawParent != "/" && rawParent != "." && withinCleanDir(clean, rawParent) {
		return true
	}
	resolvedPar := dir.resolvedPar
	if resolvedPar == "" && dir.resolved != "" {
		resolvedPar = filepath.Dir(dir.resolved)
	}
	if resolvedPar != "" && resolvedPar != "/" && resolvedPar != "." && resolvedPar != rawParent && withinCleanDir(clean, resolvedPar) {
		return true
	}
	return false
}

func pathContainsSegment(clean, seg string) bool {
	if seg == "" || len(clean) < len(seg) {
		return false
	}
	offset := 0
	for {
		idx := strings.Index(clean[offset:], seg)
		if idx < 0 {
			return false
		}
		abs := offset + idx
		end := abs + len(seg)
		beforeOK := abs == 0 || clean[abs-1] == '/'
		afterOK := end == len(clean) || clean[end] == '/'
		if beforeOK && afterOK {
			return true
		}
		offset = abs + 1
	}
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
	return len(candidate) > len(dir) && candidate[len(dir)] == filepath.Separator && strings.HasPrefix(candidate, dir)
}

type parsedCmdline struct {
	rawArgs    []string
	cleanPaths []string
	hasSlash   bool
}

func parseCmdlineArgs(args [][]byte) parsedCmdline {
	if len(args) == 0 {
		return parsedCmdline{}
	}
	out := parsedCmdline{
		rawArgs: make([]string, 0, len(args)),
	}
	for _, rawArg := range args {
		if len(rawArg) == 0 {
			continue
		}
		arg := string(rawArg)
		out.rawArgs = append(out.rawArgs, arg)
		if strings.IndexByte(arg, '/') < 0 {
			continue
		}
		out.hasSlash = true
		if len(arg) > 1 && arg[0] == '/' {
			out.cleanPaths = append(out.cleanPaths, filepath.Clean(arg))
		} else if _, val, ok := strings.Cut(arg, "="); ok && len(val) > 1 && val[0] == '/' {
			out.cleanPaths = append(out.cleanPaths, filepath.Clean(val))
		}
	}
	return out
}

func (p parsedCmdline) matchedPreparedDir(dir preparedDir, cache *symlinkResolveCache) (string, bool) {
	if len(p.rawArgs) == 0 {
		return "", false
	}
	if !p.hasSlash && strings.HasPrefix(dir.raw, "/") && (dir.resolved == "" || strings.HasPrefix(dir.resolved, "/")) {
		return "", false
	}
	for _, clean := range p.cleanPaths {
		if pathWithinCleanDirCached(clean, dir, cache) {
			return dir.raw, true
		}
	}
	for _, arg := range p.rawArgs {
		if len(arg) >= len(dir.raw) && stringContainsDirBoundary(arg, dir.raw) {
			return dir.raw, true
		}
		if dir.resolved != "" && dir.resolved != dir.raw && len(arg) >= len(dir.resolved) && stringContainsDirBoundary(arg, dir.resolved) {
			return dir.resolved, true
		}
	}
	return "", false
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
	_, ok := parseCmdlineArgs(args).matchedPreparedDir(dir, nil)
	return ok
}

func procPathWithinAnyDir(candidate string, dirs []preparedDir, cache *symlinkResolveCache) bool {
	for _, dir := range dirs {
		if candidate != "" && pathWithinCleanDirCached(candidate, dir, cache) {
			return true
		}
	}
	return false
}

func processHasRunAncestor(procRoot string, pid int, runID, storePath string) bool {
	return ancestorRunIDs(procRoot, pid, storePath, nil, map[int]cachedProcIdentity{}, map[string]bool{runID: true}, nil)[runID]
}

type cachedProcIdentity struct {
	ppid      int
	start     string
	markers   procEnvMarkers
	live      bool
	envLoaded bool
	envErr    error
}

// ancestorRunIDs reads each ancestor's stat and environment at most once in a
// scan and resolves every ended run from the same bounded ancestry walk.
func ancestorRunIDs(procRoot string, pid int, storePath string, ancestors map[int]bool, cache map[int]cachedProcIdentity, runsByID map[string]bool, runsByExecID map[string][]string) map[string]bool {
	matched := map[string]bool{}
	seen := map[int]bool{}
	for range 64 {
		if pid <= 1 || ancestors[pid] || seen[pid] {
			break
		}
		seen[pid] = true
		info, ok := cache[pid]
		if !ok {
			ppid, start, live, err := readSurvivorProcStat(procRoot, pid)
			if err != nil {
				break
			}
			info = cachedProcIdentity{ppid: ppid, start: start, live: live}
			if env, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "environ")); err == nil {
				info.markers = parseProcEnvMarkers(env)
			} else if !errors.Is(err, os.ErrPermission) {
				info.envErr = err
			}
			info.envLoaded = true
			cache[pid] = info
		}
		if !info.live {
			break
		}
		m := info.markers
		if storePath != "" {
			if m.runID != "" && m.store == storePath && runsByID[m.runID] {
				matched[m.runID] = true
			}
			if m.rootRunID != "" && m.rootStore == storePath && runsByID[m.rootRunID] {
				matched[m.rootRunID] = true
			}
			if m.execID != "" && m.store == storePath {
				for _, runID := range runsByExecID[m.execID] {
					matched[runID] = true
				}
			}
			if m.rootExecID != "" && m.rootStore == storePath {
				for _, runID := range runsByExecID[m.rootExecID] {
					matched[runID] = true
				}
			}
		}
		pid = info.ppid
	}
	return matched
}

func procPathsMatchDirCached(cwdClean, exeClean string, cmd parsedCmdline, dir preparedDir, cache *symlinkResolveCache) bool {
	if (cwdClean != "" && pathWithinCleanDirCached(cwdClean, dir, cache)) || (exeClean != "" && pathWithinCleanDirCached(exeClean, dir, cache)) {
		return true
	}
	_, ok := cmd.matchedPreparedDir(dir, cache)
	return ok
}

func procPathsMatchAnyCached(cwdClean, exeClean string, cmd parsedCmdline, dirs []preparedDir, cache *symlinkResolveCache) bool {
	for _, d := range dirs {
		if procPathsMatchDirCached(cwdClean, exeClean, cmd, d, cache) {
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
	resolveCache := newSymlinkResolveCache()

	runs := make([]preparedRunSpec, len(in.Runs))
	for i, r := range in.Runs {
		runs[i] = preparedRunSpec{
			runID:       r.RunID,
			laneID:      r.LaneID,
			execIDs:     r.ExecIDs,
			scratchDirs: prepareDirsWithCache(r.ScratchDirs, resolveCache),
			runTmpDirs:  prepareDirsWithCache(r.RunTmpDirs, resolveCache),
			laneDir:     prepareDirWithCache(r.LaneDir, resolveCache),
		}
	}
	unleased := make(map[string]preparedDir, len(in.UnleasedLanes))
	for lane, dir := range in.UnleasedLanes {
		if p := prepareDirWithCache(dir, resolveCache); p != nil {
			unleased[lane] = *p
		}
	}

	runsByID := make(map[string]bool, len(runs))
	runsByExecID := make(map[string][]string)
	for _, r := range runs {
		if r.runID != "" {
			runsByID[r.runID] = true
		}
		for execID, ok := range r.execIDs {
			if ok && execID != "" && r.runID != "" {
				runsByExecID[execID] = append(runsByExecID[execID], r.runID)
			}
		}
	}
	procCache := make(map[int]cachedProcIdentity, len(entries))
	var out []MatchedSurvivor
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 1 || ancestors[pid] {
			continue
		}
		info, cached := procCache[pid]
		if !cached {
			ppid, start, live, err := readSurvivorProcStat(procRoot, pid)
			if ProcessGone(err) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("checking process %d: %w", pid, err)
			}
			info = cachedProcIdentity{ppid: ppid, start: start, live: live}
			procCache[pid] = info
		}
		ppid, start, live := info.ppid, info.start, info.live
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
		if !info.envLoaded {
			env, err := RunProcessEnvironment(dir, in.UID)
			if ProcessGone(err) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("checking process %d: %w", pid, err)
			}
			info.markers = parseProcEnvMarkers(env)
			info.envLoaded = true
			procCache[pid] = info
		} else if info.envErr != nil {
			if ProcessGone(info.envErr) {
				continue
			}
			return nil, fmt.Errorf("checking process %d: %w", pid, info.envErr)
		}
		markers := info.markers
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
		parsedCmd := parseCmdlineArgs(bytes.Split(rawCmdline, []byte{0}))
		var cwdClean, exeClean string
		if cwd != "" {
			cwdClean = filepath.Clean(cwd)
		}
		if exe != "" {
			exeClean = filepath.Clean(exe)
		}

		var matchedRunID, matchedLaneID string
		matched := false
		matchedRunTmp := false
		var ancestorRuns map[string]bool
		if in.RequireOwnedProcessMatch && in.StorePath != "" {
			ancestorRuns = ancestorRunIDs(procRoot, ppid, in.StorePath, ancestors, procCache, runsByID, runsByExecID)
		}
		for _, r := range runs {
			hitRunTmp := false
			if in.RequireOwnedProcessMatch {
				hitRunTmp = procPathsMatchAnyCached(cwdClean, "", parsedCmdline{}, r.runTmpDirs, resolveCache)
			} else {
				hitRunTmp = procPathsMatchAnyCached(cwdClean, exeClean, parsedCmd, r.runTmpDirs, resolveCache)
			}
			marked := (markers.runID != "" && markers.runID == r.runID && in.StorePath != "" && markers.store == in.StorePath) ||
				(markers.rootRunID != "" && markers.rootRunID == r.runID && in.StorePath != "" && markers.rootStore == in.StorePath) ||
				(in.RequireOwnedProcessMatch && in.StorePath != "" && ((markers.execID != "" && r.execIDs[markers.execID] && markers.store == in.StorePath) ||
					(markers.rootExecID != "" && r.execIDs[markers.rootExecID] && markers.rootStore == in.StorePath)))
			var ownedPath bool
			if in.RequireOwnedProcessMatch {
				ownedPath = procPathWithinAnyDir(cwdClean, r.scratchDirs, resolveCache) ||
					procPathWithinAnyDir(cwdClean, r.runTmpDirs, resolveCache) ||
					(r.laneDir != nil && pathWithinCleanDirCached(cwdClean, *r.laneDir, resolveCache))
			}
			if marked || (in.RequireOwnedProcessMatch && (ownedPath || ancestorRuns[r.runID])) ||
				(!in.RequireOwnedProcessMatch && ((markers.execID != "" && r.execIDs[markers.execID]) ||
					(markers.rootExecID != "" && r.execIDs[markers.rootExecID]) ||
					procPathsMatchAnyCached(cwdClean, exeClean, parsedCmd, r.scratchDirs, resolveCache) || hitRunTmp ||
					(r.laneDir != nil && procPathsMatchDirCached(cwdClean, exeClean, parsedCmd, *r.laneDir, resolveCache)))) {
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
					pathMatches := false
					if in.RequireOwnedProcessMatch {
						pathMatches = pathWithinCleanDirCached(cwdClean, laneDir, resolveCache)
					} else {
						pathMatches = procPathsMatchDirCached(cwdClean, exeClean, parsedCmd, laneDir, resolveCache)
					}
					if pathMatches {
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
