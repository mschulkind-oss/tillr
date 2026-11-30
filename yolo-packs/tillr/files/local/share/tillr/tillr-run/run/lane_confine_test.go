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
