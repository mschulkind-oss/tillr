package packsync

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// launcherQuietFixture is an immutable installed pack tree with a fake go toolchain, so
// the launcher's cold build and warm reuse run offline with no source walk to speak of.
func launcherQuietFixture(t *testing.T) (launcher, home, cacheDir, fakeBin string) {
	t.Helper()
	launcher = filepath.Join(findRepoRoot(), "yolo-packs", "tillr", "programs", "tillr-view", "run")
	home = t.TempDir()
	cacheDir = filepath.Join(home, "cache")
	fakeBin = filepath.Join(home, "fakebin")
	root := filepath.Join(home, ".local", "share", "tillr")
	for _, dir := range []string{
		filepath.Join(root, "tillr-view"),
		filepath.Join(root, "tillr", "buildstamp"),
		fakeBin,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(root, ".pack-stamp"):                             "pack-v1\n",
		filepath.Join(root, "tillr-view", "go.mod"):                    "module example.com/tillr-view\n\ngo 1.24\n",
		filepath.Join(root, "tillr-view", "main.go"):                   "package main\nfunc main() {}\n",
		filepath.Join(root, "tillr", "buildstamp", "support-revision"): "sha256:1111\n",
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFakeGoStub(t, fakeBin, `#!/bin/sh
if [ "$1" = build ]; then
  printf '%s\n' '#!/bin/sh' 'echo ok' > "$3"
  chmod +x "$3"
else
  exit 1
fi
`)
	return launcher, home, cacheDir, fakeBin
}

func runLauncherQuiet(t *testing.T, launcher, home, cacheDir, fakeBin string, extraEnv ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := exec.Command(launcher)
	cmd.Dir = home
	cmd.Env = append(launcherTestEnv(home, cacheDir, fakeBin), extraEnv...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return out.String(), errBuf.String(), err
}

func TestLauncherBannerOnlyOnBuildOrVerbose(t *testing.T) {
	launcher, home, cacheDir, fakeBin := launcherQuietFixture(t)

	// Positive control: a cold build prints the tree=... hash=... banner with state built.
	_, stderr, err := runLauncherQuiet(t, launcher, home, cacheDir, fakeBin)
	if err != nil {
		t.Fatalf("cold build failed: %v\n%s", err, stderr)
	}
	if !strings.Contains(stderr, "tree=") || !strings.Contains(stderr, "hash=") || !strings.Contains(stderr, " built") {
		t.Fatalf("cold build should print the built banner, got stderr=%q", stderr)
	}

	// A cache hit is quiet.
	stdout, stderr, err := runLauncherQuiet(t, launcher, home, cacheDir, fakeBin)
	if err != nil {
		t.Fatalf("warm run failed: %v\n%s", err, stderr)
	}
	if stderr != "" {
		t.Fatalf("warm cache hit should print no banner, got stderr=%q", stderr)
	}
	if strings.TrimSpace(stdout) != "ok" {
		t.Fatalf("warm run should still exec the binary, got stdout=%q", stdout)
	}

	// Negative control: TILLR_LAUNCHER_VERBOSE brings the reused banner back on a cache hit.
	_, stderr, err = runLauncherQuiet(t, launcher, home, cacheDir, fakeBin, "TILLR_LAUNCHER_VERBOSE=1")
	if err != nil {
		t.Fatalf("verbose warm run failed: %v\n%s", err, stderr)
	}
	if !strings.Contains(stderr, "tree=") || !strings.Contains(stderr, "reused") {
		t.Fatalf("verbose cache hit should print the reused banner, got stderr=%q", stderr)
	}
}

func TestLauncherPrebuildCompilesWithoutRunningTheBinary(t *testing.T) {
	launcher, home, cacheDir, fakeBin := launcherQuietFixture(t)
	binCacheDir := filepath.Join(cacheDir, "tillr", "bin")

	// Positive: prebuild mode builds into the cache, exits zero and never execs the binary.
	stdout, stderr, err := runLauncherQuiet(t, launcher, home, cacheDir, fakeBin, "TILLR_LAUNCHER_PREBUILD=1")
	if err != nil {
		t.Fatalf("prebuild failed: %v\n%s", err, stderr)
	}
	if stdout != "" {
		t.Fatalf("prebuild must not run the binary, got stdout=%q", stdout)
	}
	entries, err := os.ReadDir(binCacheDir)
	if err != nil {
		t.Fatalf("prebuild left no cache directory: %v", err)
	}
	built := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "tillr-view-") && !strings.Contains(e.Name(), ".") {
			built = true
		}
	}
	if !built {
		t.Fatalf("prebuild left no tillr-view binary in %s", binCacheDir)
	}

	// Warm hit: a second prebuild takes the fast path, still exits zero without running the
	// binary, and stays quiet without TILLR_LAUNCHER_VERBOSE.
	stdout, stderr, err = runLauncherQuiet(t, launcher, home, cacheDir, fakeBin, "TILLR_LAUNCHER_PREBUILD=1")
	if err != nil {
		t.Fatalf("warm prebuild failed: %v\n%s", err, stderr)
	}
	if stdout != "" {
		t.Fatalf("warm prebuild must not run the binary, got stdout=%q", stdout)
	}
	if stderr != "" {
		t.Fatalf("warm prebuild should print no banner, got stderr=%q", stderr)
	}

	// Negative control: without the prebuild switch the same launcher execs the binary.
	stdout, _, err = runLauncherQuiet(t, launcher, home, cacheDir, fakeBin)
	if err != nil {
		t.Fatalf("exec run failed: %v", err)
	}
	if strings.TrimSpace(stdout) != "ok" {
		t.Fatalf("launcher without prebuild should exec the binary, got stdout=%q", stdout)
	}
}
