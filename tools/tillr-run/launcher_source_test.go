package main_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var launcherStatusRe = regexp.MustCompile(`^([a-z0-9-]+): tree=(\S+) hash=([0-9a-f]{64}) (built|reused)$`)

func launcherRepoRoot(t *testing.T) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Dir(filepath.Dir(cwd))
	if filepath.Base(filepath.Dir(cwd)) != "tools" {
		suffix := filepath.Join("yolo-packs", "tillr", "files", "local", "share", "tillr", "tillr-run")
		if strings.HasSuffix(cwd, string(filepath.Separator)+suffix) {
			repo = strings.TrimSuffix(cwd, string(filepath.Separator)+suffix)
		} else {
			t.Skip("launcher sources are not included in the installed module")
		}
	}
	return repo
}

func cleanLauncherEnv(home, pathPrefix string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TILLR_INSTALL_ROOT=") ||
			strings.HasPrefix(kv, "TILLR_SOURCE_ROOT=") ||
			strings.HasPrefix(kv, "XDG_CACHE_HOME=") ||
			strings.HasPrefix(kv, "HOME=") ||
			strings.HasPrefix(kv, "PATH=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"HOME="+home,
		"XDG_CACHE_HOME="+filepath.Join(home, "cache"),
		"PATH="+pathPrefix+":"+os.Getenv("PATH"),
	)
}

func parseLauncherStatus(t *testing.T, stderr string) (bin, tree, hash, state string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(stderr), "\n") {
		if m := launcherStatusRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			return m[1], m[2], m[3], m[4]
		}
	}
	t.Fatalf("missing launcher status line in stderr:\n%s", stderr)
	return "", "", "", ""
}

func TestSourceLauncherScratchCheckoutRebuildAndWarmReuse(t *testing.T) {
	repo := launcherRepoRoot(t)
	launcher := filepath.Join(repo, "yolo-packs", "tillr", "programs", "tillr-view", "run")

	home := t.TempDir()
	scratch := t.TempDir()
	toolsDir := filepath.Join(scratch, "tools")
	modDir := filepath.Join(toolsDir, "tillr-view")
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(modDir, "main.go")
	if err := os.WriteFile(srcFile, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fakebin := filepath.Join(home, "bin")
	if err := os.MkdirAll(fakebin, 0o755); err != nil {
		t.Fatal(err)
	}
	goLog := filepath.Join(home, "go.log")
	goStub := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >> \"" + goLog + "\"\n" +
		"if [ \"$1\" = build ]; then\n" +
		"  v=$(cat \"$PWD/main.go\")\n" +
		"  printf '%s\\n' '#!/bin/sh' \"printf '%s\\\\n' '$v'\" > \"$3\"\n" +
		"  chmod +x \"$3\"\n" +
		"else exit 1; fi\n"
	if err := os.WriteFile(filepath.Join(fakebin, "go"), []byte(goStub), 0o755); err != nil {
		t.Fatal(err)
	}

	run := func(sourceRoot string, extraEnv ...string) (string, string, error) {
		cmd := exec.Command(launcher)
		cmd.Dir = home
		env := cleanLauncherEnv(home, fakebin)
		if sourceRoot != "" {
			env = append(env, "TILLR_SOURCE_ROOT="+sourceRoot)
		}
		cmd.Env = append(env, extraEnv...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		return strings.TrimSpace(stdout.String()), stderr.String(), err
	}

	// Relative TILLR_SOURCE_ROOT must be refused.
	if _, stderr, err := run("relative/tools"); err == nil {
		t.Fatalf("expected relative TILLR_SOURCE_ROOT to fail, stderr=%s", stderr)
	}

	// Cold call: builds and reports tree, hash, built.
	out, stderr, err := run(toolsDir)
	if err != nil {
		t.Fatalf("cold call failed: %v\nstderr:\n%s", err, stderr)
	}
	if out != "v1" {
		t.Fatalf("cold stdout = %q, want v1", out)
	}
	_, tree1, hash1, state1 := parseLauncherStatus(t, stderr)
	realTools, err := filepath.EvalSymlinks(toolsDir)
	if err != nil {
		t.Fatal(err)
	}
	if tree1 != realTools || state1 != "built" {
		t.Fatalf("cold status = (tree=%q, state=%q), want (%q, built)", tree1, state1, realTools)
	}

	// Warm call: reuses build and starts zero go processes. The reused status line is
	// printed only under TILLR_LAUNCHER_VERBOSE, so the warm checks opt in.
	if err := os.Remove(goLog); err != nil {
		t.Fatal(err)
	}
	out, stderr, err = run(toolsDir, "TILLR_LAUNCHER_VERBOSE=1")
	if err != nil {
		t.Fatalf("warm call failed: %v\nstderr:\n%s", err, stderr)
	}
	if out != "v1" {
		t.Fatalf("warm stdout = %q, want v1", out)
	}
	_, tree2, hash2, state2 := parseLauncherStatus(t, stderr)
	if tree2 != realTools || hash2 != hash1 || state2 != "reused" {
		t.Fatalf("warm status = (tree=%q, hash=%q, state=%q), want (%q, %q, reused)", tree2, hash2, state2, realTools, hash1)
	}
	if _, err := os.Stat(goLog); !os.IsNotExist(err) {
		raw, _ := os.ReadFile(goLog)
		t.Fatalf("warm call invoked go:\n%s", raw)
	}

	// Edit source: rebuilds with a new hash and reports built.
	if err := os.WriteFile(srcFile, []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, stderr, err = run(toolsDir)
	if err != nil {
		t.Fatalf("rebuild call failed: %v\nstderr:\n%s", err, stderr)
	}
	if out != "v2" {
		t.Fatalf("rebuild stdout = %q, want v2", out)
	}
	_, tree3, hash3, state3 := parseLauncherStatus(t, stderr)
	if tree3 != realTools || hash3 == hash1 || state3 != "built" {
		t.Fatalf("rebuild status = (tree=%q, hash=%q, state=%q), want (%q, !=%q, built)", tree3, hash3, state3, realTools, hash1)
	}

	// Second call after rebuild: warm reuse with 0 go processes.
	if err := os.Remove(goLog); err != nil {
		t.Fatal(err)
	}
	out, stderr, err = run(toolsDir, "TILLR_LAUNCHER_VERBOSE=1")
	if err != nil {
		t.Fatalf("post-rebuild warm call failed: %v\nstderr:\n%s", err, stderr)
	}
	if out != "v2" {
		t.Fatalf("post-rebuild warm stdout = %q, want v2", out)
	}
	_, _, hash4, state4 := parseLauncherStatus(t, stderr)
	if hash4 != hash3 || state4 != "reused" {
		t.Fatalf("post-rebuild warm status = (hash=%q, state=%q), want (%q, reused)", hash4, state4, hash3)
	}
	if _, err := os.Stat(goLog); !os.IsNotExist(err) {
		raw, _ := os.ReadFile(goLog)
		t.Fatalf("post-rebuild warm call invoked go:\n%s", raw)
	}
}

func TestSourceLauncherLinkedWorktreeResolvesMainCheckoutTools(t *testing.T) {
	repo := launcherRepoRoot(t)
	launcher := filepath.Join(repo, "yolo-packs", "tillr", "programs", "tillr-view", "run")

	home := t.TempDir()
	mainCheckout := t.TempDir()
	linkedWorktree := filepath.Join(t.TempDir(), "lane-wt")

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	runGit(mainCheckout, "init", "-b", "main")
	runGit(mainCheckout, "config", "user.name", "Test User")
	runGit(mainCheckout, "config", "user.email", "test@example.com")
	mainTools := filepath.Join(mainCheckout, "tools")
	if err := os.MkdirAll(filepath.Join(mainTools, "tillr-view"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainTools, "tillr-view", "go.mod"), []byte("module example.com/tillr-view\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainTools, "tillr-view", "main.go"), []byte("main-tree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(mainCheckout, "add", ".")
	runGit(mainCheckout, "commit", "-m", "init")
	runGit(mainCheckout, "worktree", "add", linkedWorktree, "-b", "lane-branch")

	// Modify linked worktree's tools/tillr-view/main.go; the launcher must ignore it
	// and build from the main checkout's tools/.
	if err := os.WriteFile(filepath.Join(linkedWorktree, "tools", "tillr-view", "main.go"), []byte("linked-ungated\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fakebin := filepath.Join(home, "bin")
	if err := os.MkdirAll(fakebin, 0o755); err != nil {
		t.Fatal(err)
	}
	goLog := filepath.Join(home, "go.log")
	goStub := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >> \"" + goLog + "\"\n" +
		"if [ \"$1\" = build ]; then\n" +
		"  v=$(cat \"$PWD/main.go\")\n" +
		"  printf '%s\\n' '#!/bin/sh' \"printf '%s\\\\n' '$v'\" > \"$3\"\n" +
		"  chmod +x \"$3\"\n" +
		"else exit 1; fi\n"
	if err := os.WriteFile(filepath.Join(fakebin, "go"), []byte(goStub), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(launcher)
	cmd.Dir = linkedWorktree
	cmd.Env = cleanLauncherEnv(home, fakebin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("linked worktree launcher call failed: %v\nstderr:\n%s", err, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != "main-tree" {
		t.Fatalf("linked worktree stdout = %q, want main-tree", got)
	}
	realMainTools, err := filepath.EvalSymlinks(mainTools)
	if err != nil {
		t.Fatal(err)
	}
	_, tree, _, state := parseLauncherStatus(t, stderr.String())
	if tree != realMainTools || state != "built" {
		t.Fatalf("linked worktree status = (tree=%q, state=%q), want (%q, built)", tree, state, realMainTools)
	}
}

func TestSourceLauncherRefusesForeignCheckoutSlot(t *testing.T) {
	repo := launcherRepoRoot(t)
	srcLauncher := filepath.Join(repo, "yolo-packs", "tillr", "programs", "tillr-view", "run")
	launcherBytes, err := os.ReadFile(srcLauncher)
	if err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	checkoutA := t.TempDir()
	checkoutB := t.TempDir()

	for _, co := range []string{checkoutA, checkoutB} {
		if err := os.MkdirAll(filepath.Join(co, "tools", "tillr-view"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(co, "tools", "tillr-view", "go.mod"), []byte("module example.com/tillr-view\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(co, "tools", "tillr-view", "main.go"), []byte(filepath.Base(co)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(co, "yolo-packs", "tillr", "programs", "tillr-view", "run")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, launcherBytes, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	fakebin := filepath.Join(home, "bin")
	if err := os.MkdirAll(fakebin, 0o755); err != nil {
		t.Fatal(err)
	}
	goStub := "#!/bin/sh\nif [ \"$1\" = build ]; then\n  printf '%s\\n' '#!/bin/sh' 'echo ok' > \"$3\"\n  chmod +x \"$3\"\nelse exit 1; fi\n"
	if err := os.WriteFile(filepath.Join(fakebin, "go"), []byte(goStub), 0o755); err != nil {
		t.Fatal(err)
	}

	// Subtest A: launcher slot symlink points to checkoutB while invoked with checkoutA source.
	slotB := filepath.Join(fakebin, "tillr-view-b")
	if err := os.Symlink(filepath.Join(checkoutB, "yolo-packs", "tillr", "programs", "tillr-view", "run"), slotB); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(slotB)
	cmd.Dir = home
	cmd.Env = append(cleanLauncherEnv(home, fakebin), "TILLR_SOURCE_ROOT="+filepath.Join(checkoutA, "tools"))
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("expected foreign-checkout launcher slot to be refused, got ok:\n%s", out)
	} else if !strings.Contains(string(out), "refusing launcher slot") {
		t.Fatalf("unexpected refusal output:\n%s", out)
	}

	// Subtest B: cache current slot symlink points into checkoutB (outside cache).
	realToolsA, err := filepath.EvalSymlinks(filepath.Join(checkoutA, "tools"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(realToolsA))
	rootKey := hex.EncodeToString(sum[:])[:16]
	cacheDir := filepath.Join(home, "cache", "tillr", "bin")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	currentSlot := filepath.Join(cacheDir, "current-tillr-view-"+rootKey)
	if err := os.Symlink(filepath.Join(checkoutB, "tools", "tillr-view", "main.go"), currentSlot); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(srcLauncher)
	cmd.Dir = home
	cmd.Env = append(cleanLauncherEnv(home, fakebin), "TILLR_SOURCE_ROOT="+filepath.Join(checkoutA, "tools"))
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("expected foreign cache slot symlink to be refused, got ok:\n%s", out)
	} else if !strings.Contains(string(out), "refusing launcher slot") {
		t.Fatalf("unexpected refusal output:\n%s", out)
	}

	// Subtest C: launcher slot symlink pointing to checkoutA (this checkout) is allowed.
	if err := os.Remove(currentSlot); err != nil {
		t.Fatal(err)
	}
	slotA := filepath.Join(fakebin, "tillr-view-a")
	if err := os.Symlink(filepath.Join(checkoutA, "yolo-packs", "tillr", "programs", "tillr-view", "run"), slotA); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(slotA)
	cmd.Dir = home
	cmd.Env = append(cleanLauncherEnv(home, fakebin), "TILLR_SOURCE_ROOT="+filepath.Join(checkoutA, "tools"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("same-checkout launcher slot should succeed: %v\n%s", err, out)
	}
}

func TestSourceLauncherCompileFailureDeletesTempAndDoesNotFallBack(t *testing.T) {
	repo := launcherRepoRoot(t)
	launcher := filepath.Join(repo, "yolo-packs", "tillr", "programs", "tillr-view", "run")

	home := t.TempDir()
	scratch := t.TempDir()
	toolsDir := filepath.Join(scratch, "tools")
	modDir := filepath.Join(toolsDir, "tillr-view")
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(modDir, "main.go")
	if err := os.WriteFile(srcFile, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fakebin := filepath.Join(home, "bin")
	if err := os.MkdirAll(fakebin, 0o755); err != nil {
		t.Fatal(err)
	}
	goodGo := "#!/bin/sh\nif [ \"$1\" = build ]; then\n  printf '%s\\n' '#!/bin/sh' 'echo prior-build' > \"$3\"\n  chmod +x \"$3\"\nelse exit 1; fi\n"
	if err := os.WriteFile(filepath.Join(fakebin, "go"), []byte(goodGo), 0o755); err != nil {
		t.Fatal(err)
	}

	run := func() (string, string, error) {
		cmd := exec.Command(launcher)
		cmd.Dir = home
		cmd.Env = append(cleanLauncherEnv(home, fakebin), "TILLR_SOURCE_ROOT="+toolsDir)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}

	// Build prior working binary.
	out, stderr, err := run()
	if err != nil {
		t.Fatalf("initial build failed: %v\n%s", err, stderr)
	}
	if strings.TrimSpace(out) != "prior-build" {
		t.Fatalf("initial stdout = %q, want prior-build", out)
	}

	// Change source and make go build fail after creating partial temp output.
	if err := os.WriteFile(srcFile, []byte("broken\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	badGo := "#!/bin/sh\n" +
		"if [ \"$1\" = build ]; then\n" +
		"  echo 'partial' > \"$3\"\n" +
		"  echo 'main.go:1: syntax error' >&2\n" +
		"  exit 2\n" +
		"fi\n"
	if err := os.WriteFile(filepath.Join(fakebin, "go"), []byte(badGo), 0o755); err != nil {
		t.Fatal(err)
	}

	out, stderr, err = run()
	if err == nil {
		t.Fatalf("expected compile failure to exit non-zero, got stdout=%q stderr=%q", out, stderr)
	}
	if strings.Contains(out, "prior-build") {
		t.Fatalf("launcher fell back to prior build on compile failure: stdout=%q", out)
	}
	if !strings.Contains(stderr, "syntax error") {
		t.Fatalf("expected compiler error on stderr, got:\n%s", stderr)
	}

	// No temporary .<pid> files should remain in the cache directory.
	cacheDir := filepath.Join(home, "cache", "tillr", "bin")
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "tillr-view-") && strings.Contains(name, ".") && !strings.HasSuffix(name, ".obs") {
			t.Fatalf("leftover temporary build artifact in cache: %s", name)
		}
	}
}

func TestSourceLauncherIgnoresNonGoToolsDirAndFallsBackToInstalledRoot(t *testing.T) {
	repo := launcherRepoRoot(t)
	launcher := filepath.Join(repo, "yolo-packs", "tillr", "programs", "tillr-drain", "run")

	home := t.TempDir()
	consumerRepo := t.TempDir()

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	// Consumer git checkout with a non-Go tools/tillr-drain directory (no go.mod).
	runGit(consumerRepo, "init", "-b", "main")
	runGit(consumerRepo, "config", "user.name", "Test User")
	runGit(consumerRepo, "config", "user.email", "test@example.com")
	consumerToolsMod := filepath.Join(consumerRepo, "tools", "tillr-drain")
	if err := os.MkdirAll(consumerToolsMod, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(consumerToolsMod, "README.md"), []byte("non-go consumer dir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(consumerRepo, "add", ".")
	runGit(consumerRepo, "commit", "-m", "init consumer repo")

	// Installed pack root under $HOME/.local/share/tillr.
	installedRoot := filepath.Join(home, ".local", "share", "tillr")
	installedMod := filepath.Join(installedRoot, "tillr-drain")
	if err := os.MkdirAll(installedMod, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installedMod, "go.mod"), []byte("module example.com/tillr-drain\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installedMod, "main.go"), []byte("installed-tree\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fakebin := filepath.Join(home, "bin")
	if err := os.MkdirAll(fakebin, 0o755); err != nil {
		t.Fatal(err)
	}
	goStub := "#!/bin/sh\n" +
		"if [ \"$1\" = build ]; then\n" +
		"  v=$(cat \"$PWD/main.go\")\n" +
		"  printf '%s\\n' '#!/bin/sh' \"printf '%s\\\\n' '$v'\" > \"$3\"\n" +
		"  chmod +x \"$3\"\n" +
		"else exit 1; fi\n"
	if err := os.WriteFile(filepath.Join(fakebin, "go"), []byte(goStub), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(launcher)
	cmd.Dir = consumerRepo
	cmd.Env = cleanLauncherEnv(home, fakebin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("consumer repo launcher call failed: %v\nstderr:\n%s", err, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != "installed-tree" {
		t.Fatalf("consumer repo stdout = %q, want installed-tree", got)
	}
	realInstalledRoot, err := filepath.EvalSymlinks(installedRoot)
	if err != nil {
		t.Fatal(err)
	}
	_, tree, _, state := parseLauncherStatus(t, stderr.String())
	if tree != realInstalledRoot || state != "built" {
		t.Fatalf("consumer repo status = (tree=%q, state=%q), want (%q, built)", tree, state, realInstalledRoot)
	}
}
