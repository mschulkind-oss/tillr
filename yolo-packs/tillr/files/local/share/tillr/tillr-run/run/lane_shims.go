package run

import (
	"bytes"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-run/shims"
)

const (
	laneShimsDirName   = "shims"
	laneShimsBinName   = "bin"
	laneShimsConfig    = "config.env"
	laneBashEnvName    = "lane-bash-env.sh"
	shimRefusalLogName = "shim-refusals.jsonl"
)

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
	Access         string   // "read_only" or "write"; read_only refuses git/worktree mutations
	NodeID         string   // workflow node id for refusal diagnostics
	Seat           string   // seat name for refusal diagnostics
}

// InstallLaneShims stages <DurableDir>/shims (bin 0555, lane-bash-env.sh, lib, and a
// read-only config.env) and answers env with PATH, TILLR_SEAT_BASH_ENV and BASH_ENV wired
// to it. It runs after the triage and git guards so it can sit between them on PATH.
func InstallLaneShims(spec LaneShimSpec, env []string) ([]string, error) {
	durable, err := filepath.Abs(spec.DurableDir)
	if err != nil {
		return nil, Internalf("resolving the shim scratch directory %q: %v", spec.DurableDir, err)
	}
	durable = canonicalPath(durable)
	shimDir := filepath.Join(durable, laneShimsDirName)
	binDir := filepath.Join(shimDir, laneShimsBinName)
	if err := stageShimTree(shimDir); err != nil {
		return nil, err
	}

	traceDir := spec.TraceDir
	if traceDir == "" {
		traceDir = lookupEnvValue(env, "TILLR_TRACE_DIR")
	}
	logPath := filepath.Join(durable, shimRefusalLogName)
	switch {
	case traceDir != "":
		logPath = filepath.Join(canonicalPath(traceDir), shimRefusalLogName)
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
	pins := []struct{ key, val string }{
		{"TILLR_SHIM_DIR", shimDir},
		{"TILLR_SHIM_BIN", binDir},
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
	}
	if spec.GitLanding {
		pins = append(pins, struct{ key, val string }{"TILLR_GIT_LANDING", "1"})
	}
	var cfg bytes.Buffer
	cfg.WriteString("# tillr-run wrote this read-only file: boundary paths the lane shims trust.\n")
	for _, p := range pins {
		if p.val == "" && p.key != "TILLR_SEAT" {
			continue
		}
		cfg.WriteString("export " + p.key + "=" + shellQuote(p.val) + "\n")
	}
	cfgPath := filepath.Join(shimDir, laneShimsConfig)
	if err := writeReadOnly(cfgPath, cfg.Bytes(), 0o444); err != nil {
		return nil, err
	}
	for _, p := range pins {
		if p.key == "TILLR_LANE_EXEC_ID" || p.key == "TILLR_SHIM_BIN" || p.key == "TILLR_SHIM_LOG" || p.key == "TILLR_SHIM_DIR" {
			env = withoutEnv(env, p.key)
			env = append(env, p.key+"="+p.val)
		}
	}
	return WireLaneShimEnv(durable, env), nil
}

// WireLaneShimEnv points PATH, TILLR_SEAT_BASH_ENV and BASH_ENV at an already staged shim
// tree under durableDir; it answers env unchanged when none is staged. native/bash.go calls it
// per tool call because the git and triage guards re-prepend themselves to PATH.
func WireLaneShimEnv(durableDir string, env []string) []string {
	durable := canonicalPath(durableDir)
	shimDir := filepath.Join(durable, laneShimsDirName)
	binDir := filepath.Join(shimDir, laneShimsBinName)
	laneEnv := filepath.Join(shimDir, laneBashEnvName)
	if _, err := os.Stat(filepath.Join(shimDir, laneShimsConfig)); err != nil {
		return env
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

func stageShimTree(shimDir string) error {
	// A previous staging of the same run left read-only entries; make them replaceable.
	_ = os.Chmod(shimDir, 0o755)
	_ = os.Chmod(filepath.Join(shimDir, laneShimsBinName), 0o755)
	if err := os.MkdirAll(filepath.Join(shimDir, laneShimsBinName), 0o755); err != nil {
		return Internalf("creating the shim directory %q: %v", shimDir, err)
	}
	var names []string
	err := fs.WalkDir(shims.FS, ".", func(p string, d fs.DirEntry, err error) error {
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
		data, err := shims.FS.ReadFile(name)
		if err != nil {
			return Internalf("reading embedded shim %q: %v", name, err)
		}
		mode := os.FileMode(0o444)
		if path.Dir(name) == laneShimsBinName {
			mode = 0o555
		}
		dst := filepath.Join(shimDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return Internalf("creating %q: %v", filepath.Dir(dst), err)
		}
		if err := writeReadOnly(dst, data, mode); err != nil {
			return err
		}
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
