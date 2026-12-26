package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestRepoGateLauncherEvictsLeastRecentlyUsedWhenCapped proves TILLR_REPO_GATE_CACHE_MAX_BYTES
// caps the shared repo-gate cache after a fresh build: the least recently used binaries are
// removed first, the binary just published and any entry that fits under the cap survive.
func TestRepoGateLauncherEvictsLeastRecentlyUsedWhenCapped(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	script, err := os.ReadFile(filepath.Join(root, "tools", "gate", "repo-gate"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gateDir := filepath.Join(dir, "gate")
	if err := os.MkdirAll(gateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(gateDir, "repo-gate")
	for path, body := range map[string]string{
		launcher:                          string(script),
		filepath.Join(gateDir, "go.mod"):  "module fixture\n\ngo 1.21\n",
		filepath.Join(gateDir, "main.go"): "package main\n\nfunc main() {}\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cache := filepath.Join(dir, "cache")
	cacheDir := filepath.Join(cache, "tillr", "repo-gate")
	goCache := os.Getenv("GOCACHE")
	if goCache == "" {
		if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
			goCache = strings.TrimSpace(string(out))
		}
	}
	run := func(extra ...string) {
		t.Helper()
		cmd := repoGateFixtureCommand(launcher)
		env := append(os.Environ(), "XDG_CACHE_HOME="+cache, "HOME="+dir)
		env = append(env, extra...)
		if goCache != "" {
			env = append(env, "GOCACHE="+goCache)
		}
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("launcher: %v\n%s", err, out)
		}
	}

	// Cold build with no cap: the first cached binary is the initial entry.
	run()
	binaries, err := filepath.Glob(filepath.Join(cacheDir, "repo-gate-*"))
	if err != nil || len(binaries) != 1 {
		t.Fatalf("expected one cached binary: %v %v", binaries, err)
	}
	first := binaries[0]
	info, err := os.Stat(first)
	if err != nil {
		t.Fatal(err)
	}
	firstSize := info.Size()
	now := time.Now()
	if err := os.Chtimes(first, now.Add(-4*time.Hour), now.Add(-4*time.Hour)); err != nil {
		t.Fatal(err)
	}

	// Three 1 GiB sparse entries, oldest to newest, all older than the cold binary's
	// successor so eviction order is decided by mtime alone.
	const gib = int64(1) << 30
	seed := func(digit string, when time.Time) string {
		t.Helper()
		p := filepath.Join(cacheDir, "repo-gate-"+strings.Repeat(digit, 64))
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(gib); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
		return p
	}
	oldest := seed("a", now.Add(-3*time.Hour))
	middle := seed("b", now.Add(-2*time.Hour))
	newest := seed("c", now.Add(-1*time.Hour))

	// Edit the source so the next launch is a fresh build. The cap sits between the new
	// binary plus one 1 GiB entry and the new binary plus two, so exactly the two oldest
	// entries and the cold binary must go.
	if err := os.WriteFile(filepath.Join(gateDir, "main.go"), []byte("package main\n\nfunc main() { println(\"edited\") }\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	capBytes := firstSize + gib + gib/2
	run("TILLR_REPO_GATE_CACHE_MAX_BYTES=" + strconv.FormatInt(capBytes, 10))

	for _, p := range []string{first, oldest, middle} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("expected least recently used %s to be evicted, stat err=%v", filepath.Base(p), err)
		}
	}
	if _, err := os.Stat(newest); err != nil {
		t.Errorf("expected the newest entry to survive the cap, got %v", err)
	}
	current, err := filepath.Glob(filepath.Join(cacheDir, "current-repo-gate-*"))
	if err != nil || len(current) != 1 {
		t.Fatalf("current link: %v %v", current, err)
	}
	target, err := filepath.EvalSymlinks(current[0])
	if err != nil {
		t.Fatalf("current link must still resolve to the published binary: %v", err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Errorf("published binary %s must survive eviction: %v", target, err)
	}
}
