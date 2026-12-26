package run

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func laneFixture(t *testing.T) (LaneConfinement, string) {
	t.Helper()
	repo := canonicalPath(t.TempDir())
	common := filepath.Join(repo, ".git")
	for _, d := range []string{"refs/tillr", "refs/heads/patch", "tillr-gate"} {
		if err := os.MkdirAll(filepath.Join(common, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(common, "refs/heads/main"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lane := filepath.Join(repo, ".tillr", "lanes", "item-a")
	c := LaneConfinement{
		RepoRoot:    repo,
		CommonDir:   common,
		ArtifactDir: lane,
		BriefDir:    lane,
		TargetDir:   filepath.Join(lane, "worktree"),
		ScratchDir:  filepath.Join(lane, "scratch", "run-1"),
		OutputDir:   filepath.Join(repo, ".tillr", "loop", "run-1", "artifacts"),
		TraceDir:    filepath.Join(repo, ".tillr", "loop", "run-1"),
	}
	for _, d := range []string{c.TargetDir, filepath.Join(c.ScratchDir, "shims")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return c, repo
}

func TestLaneMountOpsOrderAndProtectedPaths(t *testing.T) {
	c, repo := laneFixture(t)
	ops := laneMountOps(c)
	idx := func(dst string, ro bool) int {
		for i, m := range ops {
			if m.Dst == dst && m.ReadOnly == ro {
				return i
			}
		}
		t.Fatalf("missing mount %s ro=%v in %+v", dst, ro, ops)
		return -1
	}
	tillr := idx(filepath.Join(repo, ".tillr"), true)
	for _, w := range []string{c.ArtifactDir, c.TargetDir, c.ScratchDir, c.OutputDir, c.TraceDir} {
		if idx(w, false) < tillr {
			t.Fatalf("writable %s precedes the read-only .tillr mount", w)
		}
	}
	for _, rel := range []string{"refs/tillr", "tillr-gate", "refs/heads/main", "refs/heads/patch"} {
		idx(filepath.Join(c.CommonDir, rel), true)
	}
	idx(filepath.Join(c.ScratchDir, "shims"), true)
}

func TestLaneMountOpsCarvesOutShimLogDirWhenTraceDirUnset(t *testing.T) {
	c, repo := laneFixture(t)
	c.ShimLogDir = c.TraceDir
	c.TraceDir = ""
	ops := laneMountOps(c)
	idx := func(dst string, ro bool) int {
		for i, m := range ops {
			if m.Dst == dst && m.ReadOnly == ro {
				return i
			}
		}
		t.Fatalf("missing mount %s ro=%v in %+v", dst, ro, ops)
		return -1
	}
	tillr := idx(filepath.Join(repo, ".tillr"), true)
	if idx(c.ShimLogDir, false) < tillr {
		t.Fatalf("writable shim log dir %s precedes the read-only .tillr mount", c.ShimLogDir)
	}
}

func TestLaneMountOpsCarvesOutSharedTier2Caches(t *testing.T) {
	c, repo := laneFixture(t)
	laneRoot := filepath.Join(repo, ".tillr", "lanes")
	cachesRoot := filepath.Join(laneRoot, ".caches")
	uvCache := filepath.Join(cachesRoot, "uv")
	pipCache := filepath.Join(cachesRoot, "pip")
	npmCache := filepath.Join(cachesRoot, "npm")
	npmLowerCache := filepath.Join(cachesRoot, "npm-lower")
	pnpmCache := filepath.Join(cachesRoot, "pnpm")
	cargoHome := filepath.Join(cachesRoot, "cargo")
	env := []string{
		"UV_CACHE_DIR=" + uvCache,
		"PIP_CACHE_DIR=" + pipCache,
		"NPM_CONFIG_CACHE=" + npmCache,
		"npm_config_cache=" + npmLowerCache,
		"PNPM_STORE_DIR=" + pnpmCache,
		"CARGO_HOME=" + cargoHome,
	}
	c.CacheDirs = sharedCacheDirs(laneRoot, env)
	ops := laneMountOps(c)
	idx := func(dst string, ro bool) int {
		for i, m := range ops {
			if m.Dst == dst && m.ReadOnly == ro {
				return i
			}
		}
		t.Fatalf("missing mount %s ro=%v in %+v", dst, ro, ops)
		return -1
	}
	tillr := idx(filepath.Join(repo, ".tillr"), true)
	for _, dir := range []string{cachesRoot, uvCache, pipCache, npmCache, npmLowerCache, pnpmCache, cargoHome} {
		if idx(dir, false) < tillr {
			t.Fatalf("writable cache dir %s precedes the read-only .tillr mount", dir)
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Fatalf("expected cache dir %s to be created before sandbox setup: %v", dir, err)
		}
	}

	// Read-only lane runs must never mount a cache dir inside TargetDir writable.
	c.ReadOnly = true
	insideTarget := filepath.Join(c.TargetDir, "evil-uv-cache")
	c.CacheDirs = append(c.CacheDirs, insideTarget)
	roOps := laneMountOps(c)
	for _, m := range roOps {
		if m.Dst == insideTarget && !m.ReadOnly {
			t.Fatalf("read-only lane mounted cache dir inside TargetDir writable: %+v", m)
		}
	}
}

func TestLaneMountOpsCarvesOutTempDirs(t *testing.T) {
	c, repo := laneFixture(t)
	tmpDir := filepath.Join(repo, ".tillr", "ephemeral", "tr-123-1")
	runTmpDir := filepath.Join(repo, ".tillr", "lanes", "item-a", "run-tmp")
	goTmpDir := filepath.Join(repo, ".tillr", "ephemeral", "go-tmp")
	env := []string{
		"TMPDIR=" + tmpDir,
		"TILLR_RUN_TMPDIR=" + runTmpDir,
		"GOTMPDIR=" + goTmpDir,
	}
	c.TempDirs = laneTempDirs(env)
	ops := laneMountOps(c)
	idx := func(dst string, ro bool) int {
		for i, m := range ops {
			if m.Dst == dst && m.ReadOnly == ro {
				return i
			}
		}
		t.Fatalf("missing mount %s ro=%v in %+v", dst, ro, ops)
		return -1
	}
	tillr := idx(filepath.Join(repo, ".tillr"), true)
	for _, dir := range []string{tmpDir, runTmpDir, goTmpDir} {
		if idx(dir, false) < tillr {
			t.Fatalf("writable temp dir %s precedes the read-only .tillr mount", dir)
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Fatalf("expected temp dir %s to be created before sandbox setup: %v", dir, err)
		}
	}

	// Read-only lane runs must still mount TMPDIR under .tillr/ephemeral writable,
	// while never mounting a temp dir inside TargetDir writable.
	c.ReadOnly = true
	insideTarget := filepath.Join(c.TargetDir, "evil-tmp")
	c.TempDirs = append(c.TempDirs, insideTarget)
	roOps := laneMountOps(c)
	foundTmp := false
	for _, m := range roOps {
		if m.Dst == tmpDir && !m.ReadOnly {
			foundTmp = true
		}
		if m.Dst == insideTarget && !m.ReadOnly {
			t.Fatalf("read-only lane mounted temp dir inside TargetDir writable: %+v", m)
		}
	}
	if !foundTmp {
		t.Fatalf("read-only lane did not mount TMPDIR %s writable in %+v", tmpDir, roOps)
	}
}

func TestConfinementFallbackDiagnosticIsStructured(t *testing.T) {
	dir := t.TempDir()
	if err := recordConfinementFallback(dir, "run-9", "CLONE_NEWPID|CLONE_NEWNS unavailable: operation not permitted"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, confinementDiagnosticName))
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]string
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &rec); err != nil {
		t.Fatal(err)
	}
	if rec["kind"] != "confinement.fallback" || rec["run_id"] != "run-9" || !strings.Contains(rec["reason"], "not permitted") {
		t.Fatalf("record = %v", rec)
	}
}
