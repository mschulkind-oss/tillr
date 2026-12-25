package run

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-run/shims"
)

const (
	laneShimsDirName   = "shims"
	laneShimsBinName   = "bin"
	laneShimsConfig    = "config.env"
	laneShimsReadyName = ".ready"
	laneBashEnvName    = "lane-bash-env.sh"
	shimRefusalLogName = "shim-refusals.jsonl"
	// defaultWholeSuiteTestCeiling is the most tests an unnarrowed go test may run in one
	// package without a whole-suite grant when .tillr.toml sets no ceiling.
	defaultWholeSuiteTestCeiling = 25
)

// alwaysPinnedLaneShimKeys are pinned even when empty, so a worker's environment cannot
// supply a value the repository left unset (an empty module list must stay empty).
var alwaysPinnedLaneShimKeys = map[string]bool{
	"TILLR_SEAT":                   true,
	"TILLR_GO_WHOLE_SUITE_CEILING": true,
	"TILLR_GO_WHOLE_SUITE_MODULES": true,
	"TILLR_SPILL_TMPDIR":           true,
	"TILLR_CHILD_OUTPUT_DIR":       true,
}

// LaneShimSpec names what one run's shim layer pins. Every path is made canonical (symlinks
// resolved) before it is written to config.env.
type LaneShimSpec struct {
	DurableDir     string // the run's scratch directory; the shim tree lives under it
	RepoRoot       string
	LaneRoot       string
	TargetDir      string
	OutputDir      string
	TraceDir       string
	StoreDir       string
	LaneBranch     string
	ExecID         string   // run-constant TILLR_LANE_EXEC_ID
	WorkDir        string   // used to find the shared git common directory
	LogDir         string   // where shim-refusals.jsonl goes when TraceDir is empty
	GitLanding     bool     // the run delivers by landing on a git trunk: the git shim's refusals apply
	ProtectedPaths []string // additional protected paths from .tillr.toml [lanes] protected_paths (D-SIP1)
	// ChildOutputDir is the pi-subagents output directory of this run's pi child agents
	// (piChildOutputDir, D-LS14); empty for any other adapter. It is pinned even when empty.
	ChildOutputDir string
	// WholeSuiteTestCeiling and WholeSuiteModules come from .tillr.toml [lanes]
	// whole_suite_test_ceiling and whole_suite_modules; a zero ceiling means the default.
	WholeSuiteTestCeiling int64
	WholeSuiteModules     []string
	Access                string // "read_only" or "write"; read_only refuses git/worktree mutations
	NodeID                string // workflow node id for refusal diagnostics
	Seat                  string // seat name for refusal diagnostics
	TillrRunBin           string // optional path to tillr-run binary for multi-call git shim
}

// InstallLaneShims stages the read-only shim tree (reusing a content-hashed Tier-2 cache
// under $TILLR_SCRATCH_DIR/tillr-run/shims/<hash> when TILLR_SCRATCH_DIR is set, or falling
// back to <DurableDir>/shims when unset), writes the per-run read-only config.env under
// <DurableDir>/shims/config.env, and answers env with PATH, TILLR_SEAT_BASH_ENV and BASH_ENV
// wired to it. It runs after the triage and git guards so it can sit between them on PATH.
func InstallLaneShims(spec LaneShimSpec, env []string) ([]string, error) {
	durable, err := filepath.Abs(spec.DurableDir)
	if err != nil {
		return nil, Internalf("resolving the shim scratch directory %q: %v", spec.DurableDir, err)
	}
	durable = canonicalPath(durable)
	cfgDir := filepath.Join(durable, laneShimsDirName)
	tillrRunBin := resolveShimTillrRunBin(spec.TillrRunBin, env)
	shimDir, err := stageShimTree(cfgDir, tillrRunBin)
	if err != nil {
		return nil, err
	}
	binDir := filepath.Join(shimDir, laneShimsBinName)
	cfgPath := filepath.Join(cfgDir, laneShimsConfig)

	traceDir := spec.TraceDir
	if traceDir == "" {
		traceDir = lookupEnvValue(env, "TILLR_TRACE_DIR")
	}
	logPath := filepath.Join(durable, shimRefusalLogName)
	switch {
	case traceDir != "":
		// The trace dir is the run's record directory under .tillr/loop, which a fresh or cleaned
		// repository does not have yet; create it so the refusal log lands there.
		if err := os.MkdirAll(traceDir, 0o755); err == nil {
			logPath = filepath.Join(canonicalPath(traceDir), shimRefusalLogName)
		}
	case spec.LogDir != "":
		if err := os.MkdirAll(spec.LogDir, 0o755); err == nil {
			logPath = filepath.Join(canonicalPath(spec.LogDir), shimRefusalLogName)
		}
	}
	commonDir := ""
	if spec.WorkDir != "" {
		commonDir = canonicalPath(discoverGitCommonDir(spec.WorkDir, env))
	}
	triageBin := ""
	if lookupEnvValue(env, "TILLR_SEAT") == triageSeatName {
		triageBin = canonicalPath(filepath.Join(durable, triageBinDirName))
	}
	access := spec.Access
	if access == "" {
		access = lookupEnvValue(env, "TILLR_ACCESS")
	}
	nodeID := spec.NodeID
	if nodeID == "" {
		nodeID = lookupEnvValue(env, "TILLR_NODE_ID")
	}
	seat := spec.Seat
	if seat == "" {
		seat = lookupEnvValue(env, "TILLR_SEAT")
	}
	resolvedProtected := ResolveProtectedPaths(spec.RepoRoot, spec.ProtectedPaths, env)
	wholeSuiteCeiling := spec.WholeSuiteTestCeiling
	if wholeSuiteCeiling < 1 {
		wholeSuiteCeiling = defaultWholeSuiteTestCeiling
	}
	pins := []struct{ key, val string }{
		{"TILLR_SHIM_DIR", shimDir},
		{"TILLR_SHIM_BIN", binDir},
		{"TILLR_SHIM_CONFIG", cfgPath},
		{"TILLR_REPO_COMMON_DIR", commonDir},
		{"TILLR_REPO_ROOT", canonicalPath(spec.RepoRoot)},
		{"TILLR_LANE_ROOT", canonicalPath(spec.LaneRoot)},
		{"TILLR_TARGET_DIR", canonicalPath(spec.TargetDir)},
		{"TILLR_SCRATCH_DIR", durable},
		{"TILLR_OUTPUT_DIR", canonicalPath(spec.OutputDir)},
		{"TILLR_TRACE_DIR", canonicalPath(traceDir)},
		{"TILLR_SHIM_LOG", logPath},
		{"TILLR_LANE_BRANCH", spec.LaneBranch},
		{"TILLR_LOOP_STORE", canonicalPath(spec.StoreDir)},
		{"TILLR_LANE_EXEC_ID", spec.ExecID},
		{"TILLR_RUNNER_LINEAGE", laneRunnerLineage()},
		{"TILLR_RUN_ID", lookupEnvValue(env, "TILLR_RUN_ID")},
		{"TILLR_LANE_ID", lookupEnvValue(env, "TILLR_LANE_ID")},
		{"TILLR_ITEM_ID", lookupEnvValue(env, "TILLR_ITEM_ID")},
		{"TILLR_ACCESS", access},
		{"TILLR_NODE_ID", nodeID},
		{"TILLR_SEAT", seat},
		{"TILLR_TRIAGE_GUARD_BIN", triageBin},
		{"TILLR_PROTECTED_PATHS", strings.Join(resolvedProtected, "\n")},
		{"TILLR_GO_WHOLE_SUITE_CEILING", strconv.FormatInt(wholeSuiteCeiling, 10)},
		{"TILLR_GO_WHOLE_SUITE_MODULES", strings.Join(spec.WholeSuiteModules, " ")},
		{"TILLR_SPILL_TMPDIR", activeSpillTMPDIR(spec.RepoRoot, env)},
		{"TILLR_CHILD_OUTPUT_DIR", canonicalPathWithMissing(spec.ChildOutputDir)},
	}
	if spec.GitLanding {
		pins = append(pins, struct{ key, val string }{"TILLR_GIT_LANDING", "1"})
	}
	var cfg bytes.Buffer
	cfg.WriteString("# tillr-run wrote this read-only file: boundary paths the lane shims trust.\n")
	for _, p := range pins {
		if p.val == "" && !alwaysPinnedLaneShimKeys[p.key] {
			continue
		}
		cfg.WriteString("export " + p.key + "=" + shellQuote(p.val) + "\n")
	}
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		return nil, Internalf("creating the shim config directory %q: %v", cfgDir, err)
	}
	if err := writeReadOnly(cfgPath, cfg.Bytes(), 0o444); err != nil {
		return nil, err
	}
	for _, p := range pins {
		if p.key == "TILLR_SCRATCH_DIR" || p.key == "TILLR_LANE_EXEC_ID" || p.key == "TILLR_SHIM_BIN" || p.key == "TILLR_SHIM_LOG" || p.key == "TILLR_SHIM_DIR" || p.key == "TILLR_SHIM_CONFIG" || p.key == "TILLR_REPO_COMMON_DIR" || p.key == "TILLR_LANE_ROOT" {
			env = withoutEnv(env, p.key)
			env = append(env, p.key+"="+p.val)
		}
	}
	return WireLaneShimEnv(durable, env), nil
}

// WireLaneShimEnv points PATH, TILLR_SEAT_BASH_ENV and BASH_ENV at an already staged shim
// tree for durableDir; it answers env unchanged when none is staged. native/bash.go calls it
// per tool call because the git and triage guards re-prepend themselves to PATH.
func WireLaneShimEnv(durableDir string, env []string) []string {
	durable := canonicalPath(durableDir)
	cfgDir := filepath.Join(durable, laneShimsDirName)
	cfgPath := filepath.Join(cfgDir, laneShimsConfig)
	if _, err := os.Stat(cfgPath); err != nil {
		return env
	}
	shimDir := resolveWiredShimDir(cfgDir, cfgPath, env)
	binDir := filepath.Join(shimDir, laneShimsBinName)
	laneEnv := filepath.Join(shimDir, laneBashEnvName)
	if shimDir != cfgDir {
		env = append(withoutEnv(env, "TILLR_SHIM_CONFIG"), "TILLR_SHIM_CONFIG="+cfgPath)
		env = append(withoutEnv(env, "TILLR_SHIM_DIR"), "TILLR_SHIM_DIR="+shimDir)
		env = append(withoutEnv(env, "TILLR_SHIM_BIN"), "TILLR_SHIM_BIN="+binDir)
	}

	triageBin := canonicalPath(filepath.Join(durable, triageBinDirName))
	var rest []string
	for _, dir := range filepath.SplitList(lookupEnvValue(env, "PATH")) {
		if dir != "" && (filepath.Clean(dir) == binDir || isLaneShimBin(dir)) {
			continue
		}
		rest = append(rest, dir)
	}
	// [<triage-guard/bin>:]<shims/bin>:<git-guard>:<caller PATH>
	var ordered []string
	if len(rest) > 0 && filepath.Clean(rest[0]) == triageBin {
		ordered = append(ordered, rest[0], binDir)
		rest = rest[1:]
	} else {
		ordered = append(ordered, binDir)
	}
	ordered = append(ordered, rest...)
	env = withoutEnv(env, "PATH")
	env = append(env, "PATH="+strings.Join(ordered, string(os.PathListSeparator)))

	if seat := lookupEnvValue(env, "TILLR_SEAT_BASH_ENV"); seat != "" && seat != laneEnv {
		env = append(withoutEnv(env, "TILLR_PREV_SEAT_BASH_ENV"), "TILLR_PREV_SEAT_BASH_ENV="+seat)
	}
	env = append(withoutEnv(env, "TILLR_SEAT_BASH_ENV"), "TILLR_SEAT_BASH_ENV="+laneEnv)

	cur := lookupEnvValue(env, "BASH_ENV")
	switch {
	case cur == laneEnv:
	case filepath.Base(cur) == "bash-shim.sh":
		// The tracer sources TILLR_SEAT_BASH_ENV, which is now this layer.
		env = append(withoutEnv(env, "TILLR_BASH_SHIM"), "TILLR_BASH_SHIM="+cur)
	default:
		if cur != "" {
			env = append(withoutEnv(env, "TILLR_PREV_BASH_ENV"), "TILLR_PREV_BASH_ENV="+cur)
		}
		env = append(withoutEnv(env, "BASH_ENV"), "BASH_ENV="+laneEnv)
	}
	return env
}

func resolveWiredShimDir(cfgDir, cfgPath string, env []string) string {
	if candidate := strings.TrimSpace(lookupEnvValue(env, "TILLR_SHIM_DIR")); candidate != "" {
		cand := canonicalPath(candidate)
		if _, err := os.Stat(filepath.Join(cand, laneBashEnvName)); err == nil {
			return cand
		}
	}
	if candidate := readShimDirFromConfig(cfgPath); candidate != "" {
		cand := canonicalPath(candidate)
		if _, err := os.Stat(filepath.Join(cand, laneBashEnvName)); err == nil {
			return cand
		}
	}
	return cfgDir
}

func readShimDirFromConfig(cfgPath string) string {
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return ""
	}
	const prefix = "export TILLR_SHIM_DIR="
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		val := strings.TrimSpace(strings.TrimPrefix(line, prefix))
		if len(val) >= 2 && val[0] == '\'' && val[len(val)-1] == '\'' {
			val = strings.ReplaceAll(val[1:len(val)-1], `'\''`, `'`)
		}
		return val
	}
	return ""
}

func isShebangScript(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [2]byte
	n, err := f.Read(hdr[:])
	return err == nil && n == 2 && hdr[0] == '#' && hdr[1] == '!'
}

var verifiedShimTillrRunBins sync.Map

func isVerifiedMulticallTillrRun(cand string, info os.FileInfo) bool {
	key := fmt.Sprintf("%s\x00%d\x00%d", cand, info.Size(), info.ModTime().UnixNano())
	if v, ok := verifiedShimTillrRunBins.Load(key); ok {
		return v.(bool)
	}
	ok := probeMulticallTillrRun(cand)
	verifiedShimTillrRunBins.Store(key, ok)
	return ok
}

func probeMulticallTillrRun(cand string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cand)
	cmd.Args = []string{"git"}
	cmd.Env = []string{"TILLR_SHIM_GIT_PROBE=1"}
	out, err := cmd.Output()
	return err == nil && strings.TrimSpace(string(out)) == "tillr-shim-git"
}

func resolveShimTillrRunBin(explicit string, env []string) string {
	validate := func(cand string, needProbe bool) string {
		if cand == "" {
			return ""
		}
		if abs, err := filepath.Abs(cand); err == nil {
			cand = abs
		}
		info, err := os.Stat(cand)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			return ""
		}
		if isShebangScript(cand) {
			return ""
		}
		if needProbe && !isVerifiedMulticallTillrRun(cand, info) {
			return ""
		}
		return cand
	}

	if cand := strings.TrimSpace(explicit); cand != "" {
		return validate(cand, true)
	}
	if exe, err := os.Executable(); err == nil && IsTillrRunExecutable(filepath.Base(exe)) {
		if v := validate(exe, false); v != "" {
			return v
		}
	}
	if cand := strings.TrimSpace(lookupEnvValue(env, "TILLR_RUN_BIN")); cand != "" {
		return validate(cand, true)
	}
	if exe, err := os.Executable(); err == nil {
		if cand := ResolveTillrRunBin(exe, lookupEnvValue(env, "PATH")); cand != "" {
			return validate(cand, true)
		}
	}
	return ""
}

func stageShimTree(durableShimDir, tillrRunBin string) (string, error) {
	return stageShimTreeWithBin(shims.FS, durableShimDir, tillrRunBin)
}

func shimPayloadHash(fsys fs.FS) (string, error) {
	return shimPayloadHashWithBin(fsys, "")
}

func shimPayloadHashWithBin(fsys fs.FS, tillrRunBin string) (string, error) {
	var names []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			names = append(names, p)
		}
		return nil
	})
	if err != nil {
		return "", Internalf("reading the embedded shims: %v", err)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return "", Internalf("reading embedded shim %q: %v", name, err)
		}
		mode := "0444"
		if path.Dir(name) == laneShimsBinName {
			mode = "0555"
		}
		fmt.Fprintf(h, "%s\x00%s\x00%d\x00", name, mode, len(data))
		h.Write(data)
		h.Write([]byte{0})
	}
	if tillrRunBin != "" {
		if info, err := os.Stat(tillrRunBin); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			fmt.Fprintf(h, "git-symlink\x00%s\x00%d\x00%d\x00", tillrRunBin, info.Size(), info.ModTime().UnixNano())
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

func shimTreeReady(dir, hash string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, laneShimsReadyName))
	if err != nil || strings.TrimSpace(string(raw)) != hash {
		return false
	}
	st, err := os.Stat(filepath.Join(dir, laneShimsBinName))
	return err == nil && st.IsDir()
}

func stageShimTreeFromFS(fsys fs.FS, durableShimDir string) (string, error) {
	return stageShimTreeWithBin(fsys, durableShimDir, "")
}

func stageShimTreeWithBin(fsys fs.FS, durableShimDir, tillrRunBin string) (string, error) {
	hash, err := shimPayloadHashWithBin(fsys, tillrRunBin)
	if err != nil {
		return "", err
	}
	if scratchDir := strings.TrimSpace(os.Getenv("TILLR_SCRATCH_DIR")); scratchDir != "" {
		sharedBase := filepath.Join(canonicalPath(scratchDir), "tillr-run", "shims")
		sharedDir := filepath.Join(sharedBase, hash)
		if shimTreeReady(sharedDir, hash) {
			return sharedDir, nil
		}
		if err := os.MkdirAll(sharedBase, 0o755); err != nil {
			return "", Internalf("creating the shared shim cache directory %q: %v", sharedBase, err)
		}
		stagingDir, err := os.MkdirTemp(sharedBase, ".staging-"+hash+"-*")
		if err != nil {
			return "", Internalf("creating staging shim directory under %q: %v", sharedBase, err)
		}
		cleanupStaging := func() {
			_ = os.Chmod(stagingDir, 0o755)
			_ = os.Chmod(filepath.Join(stagingDir, laneShimsBinName), 0o755)
			_ = os.RemoveAll(stagingDir)
		}
		if err := writeShimTreeFiles(fsys, stagingDir, hash, tillrRunBin); err != nil {
			cleanupStaging()
			return "", err
		}
		if err := os.Rename(stagingDir, sharedDir); err != nil {
			cleanupStaging()
			if shimTreeReady(sharedDir, hash) {
				return sharedDir, nil
			}
			return "", Internalf("installing shared shim directory %q: %v", sharedDir, err)
		}
		return sharedDir, nil
	}

	if shimTreeReady(durableShimDir, hash) {
		return durableShimDir, nil
	}
	// A previous staging of the same run left read-only entries; make them replaceable.
	_ = os.Chmod(durableShimDir, 0o755)
	_ = os.Chmod(filepath.Join(durableShimDir, laneShimsBinName), 0o755)
	if err := writeShimTreeFiles(fsys, durableShimDir, hash, tillrRunBin); err != nil {
		return "", err
	}
	return durableShimDir, nil
}

func writeShimTreeFiles(fsys fs.FS, shimDir, hash, tillrRunBin string) error {
	if err := os.MkdirAll(filepath.Join(shimDir, laneShimsBinName), 0o755); err != nil {
		return Internalf("creating the shim directory %q: %v", shimDir, err)
	}
	var names []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			names = append(names, p)
		}
		return nil
	})
	if err != nil {
		return Internalf("reading the embedded shims: %v", err)
	}
	sort.Strings(names)
	for _, name := range names {
		dst := filepath.Join(shimDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return Internalf("creating %q: %v", filepath.Dir(dst), err)
		}
		if tillrRunBin != "" && name == laneShimsBinName+"/git" {
			_ = os.Remove(dst)
			if err := os.Symlink(tillrRunBin, dst); err != nil {
				return Internalf("symlinking %q -> %q: %v", dst, tillrRunBin, err)
			}
			continue
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return Internalf("reading embedded shim %q: %v", name, err)
		}
		mode := os.FileMode(0o444)
		if path.Dir(name) == laneShimsBinName {
			mode = 0o555
		}
		if err := writeReadOnly(dst, data, mode); err != nil {
			return err
		}
	}
	if err := writeReadOnly(filepath.Join(shimDir, laneShimsReadyName), []byte(hash+"\n"), 0o444); err != nil {
		return err
	}
	return os.Chmod(filepath.Join(shimDir, laneShimsBinName), 0o555)
}

// writeReadOnly replaces path with data at mode, going through a rename so a shell already
// running the old file keeps a consistent copy.
func writeReadOnly(p string, data []byte, mode os.FileMode) error {
	tmp := p + ".new"
	_ = os.Remove(tmp)
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return Internalf("writing %q: %v", tmp, err)
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return Internalf("chmod %q: %v", tmp, err)
	}
	if err := os.Rename(tmp, p); err != nil {
		return Internalf("installing %q: %v", p, err)
	}
	return nil
}

// activeSpillTMPDIR returns the run's own spilled TMPDIR when env's TMPDIR is a spill-* directory
// directly under <repoRoot>/.yolo/durable/tillr-tmp (the directory tillr-run spills into when /tmp is
// short), and "" otherwise. It is pinned in config.env, so a worker that later changes TMPDIR
// cannot move the shims' exception to another spill.
func activeSpillTMPDIR(repoRoot string, env []string) string {
	tmp := lookupEnvValue(env, "TMPDIR")
	if tmp == "" || repoRoot == "" {
		return ""
	}
	tmp = canonicalPath(tmp)
	base := filepath.Base(tmp)
	if filepath.Dir(tmp) != filepath.Join(canonicalPath(repoRoot), ".yolo", "durable", "tillr-tmp") ||
		!strings.HasPrefix(base, "spill-") || len(base) == len("spill-") {
		return ""
	}
	return tmp
}

// piChildOutputDir is the directory a pi-subagents child of a run in worktree writes its output
// file into: <agent directory>/sessions/--<worktree>--/subagent-artifacts/outputs, where the
// worktree is its physical path without the leading slash, each /, \\ and : written as -, the
// same name run-pi gives its session directory. It is resolved with canonicalPathWithMissing
// because the directory may not exist yet. An empty agentDir names nothing and yields "".
func piChildOutputDir(agentDir, worktree string) string {
	if agentDir == "" || worktree == "" {
		return ""
	}
	name := strings.NewReplacer("/", "-", "\\", "-", ":", "-").Replace(strings.TrimPrefix(canonicalPath(worktree), "/"))
	return canonicalPathWithMissing(filepath.Join(agentDir, "sessions", "--"+name+"--", "subagent-artifacts", "outputs"))
}

func canonicalPath(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}

// ResolveProtectedPaths resolves [lanes] protected_paths entries for one run:
// ~ and ~/... expand against HOME in env (falling back to os.UserHomeDir),
// relative paths join against repoRoot, and the longest existing prefix of each
// path has symlinks resolved physically while preserving normalized missing tails.
// When an entry itself is a symlink, both its physical target and its parent-resolved
// symlink path are returned so both destination-following writes (install, cp, ln,
// truncate) and non-following unlinks or renames (rm, mv) match the rule.
func ResolveProtectedPaths(repoRoot string, raw []string, env []string) []string {
	if len(raw) == 0 {
		return nil
	}
	home := strings.TrimSpace(lookupEnvValue(env, "HOME"))
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	absRepo := strings.TrimSpace(repoRoot)
	if absRepo != "" {
		if a, err := filepath.Abs(absRepo); err == nil {
			absRepo = a
		}
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, entry := range raw {
		if strings.TrimSpace(entry) == "" || strings.ContainsAny(entry, "\x00\r\n") {
			continue
		}
		p := entry
		switch {
		case p == "~" || p == "~/":
			if home == "" {
				continue
			}
			p = home
		case strings.HasPrefix(p, "~/"):
			if home == "" {
				continue
			}
			p = filepath.Join(home, p[2:])
		case strings.HasPrefix(p, "~"):
			continue
		}
		if !filepath.IsAbs(p) {
			if absRepo != "" {
				p = filepath.Join(absRepo, p)
			} else if a, err := filepath.Abs(p); err == nil {
				p = a
			}
		}
		p = filepath.Clean(p)
		add(canonicalWithExistingPrefix(p))
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			add(filepath.Join(canonicalWithExistingPrefix(filepath.Dir(p)), filepath.Base(p)))
		}
	}
	return out
}

func canonicalWithExistingPrefix(absPath string) string {
	cur := filepath.Clean(absPath)
	var tail []string
	for {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				real = filepath.Join(real, tail[i])
			}
			return filepath.Clean(real)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(absPath)
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// laneRunnerLineage lists this process and its ancestors, space separated, so a kill shim can
// refuse to signal the runner's own chain.
func laneRunnerLineage() string {
	var pids []string
	pid := os.Getpid()
	for i := 0; i < 64 && pid > 1; i++ {
		pids = append(pids, strconv.Itoa(pid))
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			break
		}
		s := string(raw)
		end := strings.LastIndexByte(s, ')')
		if end < 0 {
			break
		}
		fields := strings.Fields(s[end+1:])
		if len(fields) < 2 {
			break
		}
		ppid, err := strconv.Atoi(fields[1])
		if err != nil {
			break
		}
		pid = ppid
	}
	return strings.Join(pids, " ")
}
