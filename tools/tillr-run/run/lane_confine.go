package run

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/ephemeraltag"
)

// sharedCacheEnvVars lists language/package-manager cache environment variables
// whose directories must remain writable inside a confined lane namespace even
// when they live under <repo>/.tillr (for example <laneRoot>/.caches/uv).
var sharedCacheEnvVars = []string{
	"UV_CACHE_DIR",
	"PIP_CACHE_DIR",
	"NPM_CONFIG_CACHE",
	"npm_config_cache",
	"PNPM_STORE_DIR",
	"CARGO_HOME",
	"CARGO_TARGET_DIR",
	"SCCACHE_DIR",
	"GOCACHE",
	"GOMODCACHE",
}

// sharedCacheDirs collects the shared Tier-2 language cache root (<laneRoot>/.caches)
// and any explicit language cache directories configured in env.
func sharedCacheDirs(laneRoot string, env []string) []string {
	var dirs []string
	seen := map[string]bool{}
	add := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		clean := filepath.Clean(d)
		if seen[clean] {
			return
		}
		seen[clean] = true
		dirs = append(dirs, clean)
	}
	if root := strings.TrimSpace(laneRoot); root != "" {
		add(filepath.Join(root, ".caches"))
	}
	for _, key := range sharedCacheEnvVars {
		add(lookupEnvValue(env, key))
	}
	return dirs
}

// laneTempDirs collects TMPDIR, TILLR_RUN_TMPDIR, and GOTMPDIR from env so confined
// lane runs keep their scratch temp directories writable even when nested under .tillr.
func laneTempDirs(env []string) []string {
	var dirs []string
	seen := map[string]bool{}
	for _, key := range []string{"TMPDIR", "TILLR_RUN_TMPDIR", "GOTMPDIR"} {
		d := strings.TrimSpace(lookupEnvValue(env, key))
		if d == "" {
			continue
		}
		clean := filepath.Clean(d)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		dirs = append(dirs, clean)
	}
	return dirs
}

// canonicalPathWithMissing resolves symlinks on the longest existing ancestor of p
// and rejoins any not-yet-created tail, so isUnder checks work before os.MkdirAll.
func canonicalPathWithMissing(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	var tail []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				real = filepath.Join(real, tail[i])
			}
			return filepath.Clean(real)
		}
	}
}

// confinementDiagnosticName is the structured record a run leaves when it cannot be put in a
// private PID and mount namespace (design OQ-LS3): the shims still apply, the kernel layer
// does not, and the record says so rather than leaving the absence to be discovered.
const confinementDiagnosticName = "confinement.jsonl"

// LaneConfinement names what one lane run's private namespace pins.
type LaneConfinement struct {
	RepoRoot    string
	CommonDir   string // the shared git common directory; empty when unknown
	ArtifactDir string
	BriefDir    string
	TargetDir   string
	ScratchDir  string
	OutputDir   string
	TraceDir    string
	ShimLogDir  string
	CacheDirs   []string
	TempDirs    []string
	ReadOnly    bool
}

// errNSStatusClosed means the status pipe closed before the supervisor reported a start status.
var errNSStatusClosed = errors.New("confined target status pipe closed before a start status")

type laneStatusPipe interface {
	waitStart() error
	waitSignal() (int, bool)
	close()
}

// laneMountOps lists the bind mounts for a lane run, in the order they must be applied:
// .tillr read-only, the run's own writable directories carved back out of it, the protected
// refs and gate directory, then the staged shims.
func laneMountOps(c LaneConfinement) []MountOp {
	var mounts []MountOp
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	tillrDir := filepath.Join(canonicalPath(c.RepoRoot), ".tillr")
	if exists(tillrDir) {
		mounts = append(mounts, MountOp{Src: tillrDir, Dst: tillrDir, ReadOnly: true})
	}
	targetCanon := canonicalPathWithMissing(c.TargetDir)
	artifactCanon := canonicalPathWithMissing(c.ArtifactDir)
	seen := map[string]bool{}
	for _, dir := range []string{c.ArtifactDir, c.BriefDir, c.TargetDir, c.ScratchDir, c.OutputDir, c.TraceDir, c.ShimLogDir} {
		if dir == "" {
			continue
		}
		dir = canonicalPathWithMissing(dir)
		if seen[dir] || !isUnder(dir, tillrDir) {
			continue
		}
		seen[dir] = true
		_ = os.MkdirAll(dir, 0o755)
		if dir != targetCanon && !isUnder(dir, targetCanon) {
			ephemeraltag.MarkNoBackup(dir)
		}
		ro := c.ReadOnly && dir == targetCanon && targetCanon != artifactCanon
		mounts = append(mounts, MountOp{Src: dir, Dst: dir, ReadOnly: ro})
	}
	for i, group := range [][]string{c.CacheDirs, c.TempDirs} {
		for _, dir := range group {
			if dir == "" {
				continue
			}
			dir = canonicalPathWithMissing(dir)
			if seen[dir] || !isUnder(dir, tillrDir) {
				continue
			}
			if c.ReadOnly && targetCanon != "" && (dir == targetCanon || isUnder(dir, targetCanon)) {
				continue
			}
			seen[dir] = true
			_ = os.MkdirAll(dir, 0o755)
			if targetCanon == "" || (dir != targetCanon && !isUnder(dir, targetCanon)) {
				if i == 0 {
					ephemeraltag.MarkCacheDir(dir)
				} else {
					ephemeraltag.MarkNoBackup(dir)
				}
			}
			mounts = append(mounts, MountOp{Src: dir, Dst: dir, ReadOnly: false})
		}
	}
	if c.ReadOnly && targetCanon != "" && targetCanon != artifactCanon && !seen[targetCanon] {
		if exists(targetCanon) {
			mounts = append(mounts, MountOp{Src: targetCanon, Dst: targetCanon, ReadOnly: true})
		}
	}
	if c.CommonDir != "" {
		common := canonicalPath(c.CommonDir)
		protected := []string{
			filepath.Join("refs", "tillr"),
			"tillr-gate",
		}
		// Only pin shared trunk/delivery branches when TargetDir is a linked worktree
		// rather than a standalone repository whose own HEAD may be main.
		if common != filepath.Join(canonicalPath(c.TargetDir), ".git") {
			protected = append(protected,
				filepath.Join("refs", "heads", "main"),
				filepath.Join("refs", "heads", "patch"),
			)
		}
		for _, rel := range protected {
			p := filepath.Join(common, rel)
			if exists(p) {
				mounts = append(mounts, MountOp{Src: p, Dst: p, ReadOnly: true})
			}
		}
	}
	if c.ScratchDir != "" {
		shimDir := filepath.Join(canonicalPath(c.ScratchDir), laneShimsDirName)
		if exists(shimDir) {
			mounts = append(mounts, MountOp{Src: shimDir, Dst: shimDir, ReadOnly: true})
		}
	}
	return mounts
}

func isUnder(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && rel != ".." && !(len(rel) > 2 && rel[:3] == "../")
}

// recordConfinementFallback appends a structured diagnostic to dir/confinement.jsonl. A
// failure to write it is returned so the caller can surface it, never swallowed.
func recordConfinementFallback(dir, runID, reason string) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	line, err := json.Marshal(map[string]string{
		"kind":     "confinement.fallback",
		"run_id":   runID,
		"reason":   reason,
		"fallback": "PATH and BASH_ENV shims only",
		"at":       time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, confinementDiagnosticName), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(line, '\n'))
	return err
}

// confineLaneRun puts a landing run in a private PID and mount namespace where the kernel
// permits it. Where it does not, the run goes on with the PATH and BASH_ENV shims alone and
// a structured diagnostic says so. A run on the repository's own checkout is not a lane
// worktree and is left alone.
func confineLaneRun(cmd *exec.Cmd, laneRoot, artifactDir, briefDir, workDir, durableDir string, env []string, runID string) laneStatusPipe {
	repoRoot := triageRepoRoot(laneRoot, env)
	if canonicalPath(workDir) == canonicalPath(repoRoot) {
		return nil
	}
	var shimLogDir string
	if logPath := lookupEnvValue(env, "TILLR_SHIM_LOG"); logPath != "" {
		if d := filepath.Dir(logPath); d != "." {
			shimLogDir = d
		}
	}
	c := LaneConfinement{
		RepoRoot:    repoRoot,
		CommonDir:   discoverGitCommonDir(workDir, env),
		ArtifactDir: artifactDir,
		BriefDir:    briefDir,
		TargetDir:   workDir,
		ScratchDir:  durableDir,
		OutputDir:   lookupEnvValue(env, "TILLR_OUTPUTS_DIR"),
		TraceDir:    lookupEnvValue(env, "TILLR_TRACE_DIR"),
		ShimLogDir:  shimLogDir,
		CacheDirs:   sharedCacheDirs(laneRoot, env),
		TempDirs:    laneTempDirs(env),
		ReadOnly:    lookupEnvValue(env, "TILLR_ACCESS") == AccessReadOnly,
	}
	reason, err := prepareLaneConfinementCmd(cmd, c)
	if err != nil {
		reason = err
	}
	if reason == nil {
		return attachNSStatusPipe(cmd)
	}
	dir := filepath.Dir(lookupEnvValue(env, "TILLR_SHIM_LOG"))
	if dir == "." {
		dir = durableDir
	}
	if werr := recordConfinementFallback(dir, runID, reason.Error()); werr != nil {
		fmt.Fprintf(os.Stderr, "tillr-run: confinement unavailable (%v) and its diagnostic could not be written: %v\n", reason, werr)
	}
	return nil
}
